package obligation

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

const (
	ana = "user:ana@example.com"
	ben = "user:ben@example.com"
)

// world is a real store with the queue's and the engine's places, and stand-ins for what is
// outside the reconciler: what a rule says (fakeRules), the runners (fakeTasks) and the asks
// (fakeAsks). The firing obligation records, the holds, the cursor, the marks, the cancel
// marks, the suspensions and the tasks' records are the real ones.
type world struct {
	t      testing.TB
	system entity.Store
	q      *queue.Queue

	mu        sync.Mutex
	shapes    map[string]*Shape      // by charter address
	matched   map[int64][]entity.Ref // by commit: the subjects that matched at it
	trouble   map[Pos]string         // positions whose patch cannot be worked out
	removes   map[Pos]bool           // positions whose patch removes the subject
	refused   string                 // why a task would be refused, "" if it is not
	denies    map[string]bool        // the principals whose writes the store refuses
	overdue   bool                   // a task asked to cancel has passed the time limit
	deaf      error                  // what asking a runner to cancel comes to, nil if it hears
	lost      map[string]bool        // tasks nothing can work any more
	asked     map[string]int         // how often each task's runner was asked to work it
	noDerives bool                   // the rules derive nothing
	told      []string               // hold, resume and cancel asks, in order
}

func newWorld(t testing.TB) *world {
	t.Helper()
	w := &world{t: t, system: entity.As(entitytest.OpenStore(t), entity.SystemDefault), shapes: map[string]*Shape{},
		matched: map[int64][]entity.Ref{}, trouble: map[Pos]string{}, removes: map[Pos]bool{}, lost: map[string]bool{}, asked: map[string]int{}, denies: map[string]bool{}, overdue: true}
	if err := entity.Track(t.Context(), w.system); err != nil {
		t.Fatal(err)
	}
	// Tasks' records are anybody's to create, as viffd's seed says.
	for _, kind := range []string{mirror.InstanceKind, mirror.RunKind} {
		ref := entity.ViffRef(mirror.System, kind)
		entitytest.Set(t, w.system, ref, entity.Obj{}.Payload())
		if err := entity.Establish(w.system, ref, entity.SystemDefault, entity.Ref{}, []entity.Grant{
			{At: ref.Segs(), Below: true, To: map[entity.Level][]string{entity.OwnerLevel: {entity.Everyone}}},
			{At: ref.Segs(), To: map[entity.Level][]string{entity.Read: {entity.Everyone}}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	// The stand-in asks' records are anybody's to create too.
	asks := entity.RefAt("asks")
	entitytest.Set(t, w.system, asks, entity.Obj{}.Payload())
	if err := entity.Establish(w.system, asks, entity.SystemDefault, entity.Ref{}, []entity.Grant{
		{At: asks.Segs(), Below: true, To: map[entity.Level][]string{entity.OwnerLevel: {entity.Everyone}}},
		{At: asks.Segs(), To: map[entity.Level][]string{entity.Read: {entity.Everyone}}},
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // twice, as at a restart
		if err := queue.Init(w.system); err != nil {
			t.Fatal(err)
		}
		if err := Init(w.system); err != nil {
			t.Fatal(err)
		}
	}
	w.q = &queue.Queue{System: w.system}
	return w
}

// engine is a new engine: what a start is.
func (w *world) engine() *Engine {
	return &Engine{System: w.system, Rules: (*fakeRules)(w), Tasks: (*fakeTasks)(w), Asks: (*fakeAsks)(w),
		As: func(principal string) entity.Store {
			return &denying{Store: entity.As(w.system, principal), w: w, who: principal}
		}}
}

// denying is a rule's store that refuses its writes while the world says so: what the
// permissions do when the rule's owner may no longer write.
type denying struct {
	entity.Store
	w   *world
	who string
}

func (d *denying) Write(wr entity.Write) (bool, int64, error) {
	d.w.mu.Lock()
	denies := d.w.denies[d.who]
	d.w.mu.Unlock()
	if denies {
		return false, 0, fmt.Errorf("%w: the rule's owner may not write %s", entity.ErrForbidden, wr.At.Ref)
	}
	return d.Store.Write(wr)
}

func (w *world) rev() int64 { return w.system.(interface{ Rev() int64 }).Rev() }

func (w *world) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

// install applies a rule of the given shape at a charter address, for by, and answers its
// revision.
func (w *world) install(by, at, rule string, shape *Shape) queue.Rev {
	w.t.Helper()
	w.must(shape.Check())
	w.mu.Lock()
	w.shapes[at] = shape
	w.mu.Unlock()
	n, err := queue.Add(w.system, by, queue.Request{Kind: queue.Apply, At: at, Charters: map[string]queue.Charter{
		at: {Rules: map[string]entity.Payload{rule: entity.Obj{"installed": w.rev()}.Payload()}}}})
	w.must(err)
	if _, did, _, err := w.q.Step(); err != nil || !did {
		w.t.Fatalf("installing %s at %s: did=%v err=%v", rule, at, did, err)
	}
	return queue.Rev{At: at, Rule: rule, N: n}
}

// touch is a commit by the world to a subject, which the rule matches at where matches says.
func (w *world) touch(subject entity.Ref, matches bool) int64 {
	w.t.Helper()
	// The subject is ana's, who owns the rules here: a rule writes its subject as its owner.
	_, rev, err := entity.As(w.system, ana).Write(entity.Write{At: subject.At(), Value: entity.Obj{"match": matches, "touched": w.rev()}.Payload()})
	w.must(err)
	if matches {
		w.mu.Lock()
		w.matched[rev] = append(w.matched[rev], subject)
		w.mu.Unlock()
	}
	return rev
}

func (w *world) suspend(rev queue.Rev, on bool) {
	w.t.Helper()
	s, err := suspend.New(rev.At, rev.Rule, suspend.Every, false)
	w.must(err)
	if !on {
		_, _, err := w.system.Write(entity.Write{At: suspend.Ref(s.ID()).At()})
		w.must(err)
		return
	}
	s.Held = map[string]suspend.Holder{ben: {Why: "a test", Rules: []string{suspend.RuleKey(rev.At, rev.Rule)}}}
	entitytest.Set(w.t, w.system, suspend.Ref(s.ID()), s.Payload())
}

func (w *world) record(id string) (Record, bool) {
	w.t.Helper()
	r, ok, err := Get(w.system, id)
	w.must(err)
	return r, ok
}

func (w *world) subject(ref entity.Ref) map[string]any {
	w.t.Helper()
	e, ok, err := w.system.Get(ref)
	w.must(err)
	if !ok {
		return nil
	}
	return entity.ToObj(e.Payload)
}

// endTask writes a task's end, as its runner would: done, failed or cancelled.
func (w *world) endTask(id string, status task.Status) {
	w.t.Helper()
	st, err := taskState(w.system, id)
	w.must(err)
	if _, landed, err := mirror.WriteEnd(w.system, id, st.run, entity.Obj{"status": string(status)}.Payload()); err != nil || !landed {
		w.t.Fatalf("ending %s %s: landed=%v err=%v", id, status, landed, err)
	}
}

// fakeRules is what a rule says. Every position's patch is one field, counted up from what the
// subject says now, so a patch made twice shows; and one derived entity.
type fakeRules world

func (f *fakeRules) Shape(rev queue.Rev) (*Shape, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.shapes[rev.At]
	if !ok {
		return nil, fmt.Errorf("no rule is installed at %q", rev.At)
	}
	return s, nil
}

func (f *fakeRules) Matched(rev queue.Rev, commit int64) ([]entity.Ref, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []entity.Ref
	for _, s := range f.matched[commit] {
		if s.Segs()[0] == chartersSubjects(rev.At) {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeRules) Standing(rev queue.Rev) ([]entity.Ref, error) {
	es, err := entity.ListAtErr(f.system, []string{chartersSubjects(rev.At)}, 2, nil)
	var out []entity.Ref
	for _, e := range es {
		if m, _ := entity.ToObj(e.Payload)["match"].(bool); m {
			out = append(out, e.Ref)
		}
	}
	return out, err
}

// chartersSubjects is the place the subjects of the rule at a charter address stand under.
func chartersSubjects(at string) string { return "subjects-" + at }

func (f *fakeRules) Matches(rev queue.Rev, subject entity.Ref) (bool, error) {
	e, ok, err := f.system.Get(subject)
	if err != nil || !ok {
		return false, err
	}
	m, _ := entity.ToObj(e.Payload)["match"].(bool)
	return m, nil
}

func written(p Pos) string { return "wrote" + posKey(p) }

func derivedAt(r Record) entity.Ref {
	return entity.RefAt("derived", ruleToken(r.Rev), r.Subject.Token(), posKey(r.At))
}

func (f *fakeRules) Work(r Record) (Work, error) {
	f.mu.Lock()
	trouble, removes := f.trouble[r.At], f.removes[r.At]
	f.mu.Unlock()
	if trouble != "" {
		return Work{Trouble: trouble}, nil
	}
	if removes {
		return Work{Removes: true}, nil
	}
	var n int64
	if e, ok, err := f.system.Get(r.Subject); err != nil {
		return Work{}, err
	} else if ok {
		n = num(entity.ToObj(e.Payload)[written(r.At)])
	}
	work := Work{Patch: entity.Obj{written(r.At): n + 1}.Payload()}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.noDerives {
		work.Derives = []Derived{{At: derivedAt(r), Value: entity.Obj{"from": r.ID()}.Payload()}}
	}
	return work, nil
}

// fakeTasks is the runners: one, which takes a task when it is asked to work it.
type fakeTasks world

const theRunner = "http://runner.example"

func (f *fakeTasks) Spec(r Record) (mirror.Meta, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return mirror.Meta{Prompt: "work at " + string(r.At)}, f.refused, nil
}

func (f *fakeTasks) Refuse(r Record, id, why string) error {
	end := entity.Obj{"status": string(task.Failed), "err": why}.Payload()
	if _, _, err := f.system.Write(entity.Write{At: mirror.Ref(id).At(), Value: end, When: []entity.Require{{Absent: true}}}); err != nil {
		return err
	}
	// A record that stands and has not ended is ended, as the server's Refuse ends it.
	_, _, err := f.system.Write(entity.Write{At: mirror.Ref(id).At(), Value: end,
		When: []entity.Require{{Pattern: entity.Obj{"status": string(task.Created)}.Payload()}}})
	return err
}

func (f *fakeTasks) Runner(r Record, id string) (string, string, string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return theRunner, "r1", "", f.refused, nil
}

func (f *fakeTasks) Work(r Record, id string) error {
	f.mu.Lock()
	f.asked[id]++
	f.mu.Unlock()
	e, ok, err := f.system.Get(mirror.Ref(id))
	if err != nil || !ok {
		return errors.Join(err, fmt.Errorf("asked to work %s, which has no record", id))
	}
	if entity.Str(e.Payload, "runner") != theRunner {
		return fmt.Errorf("asked to work %s, whose record names the runner %q", id, entity.Str(e.Payload, "runner"))
	}
	// The runner takes it: created becomes running, as the mirror writes when a runner has it.
	_, _, err = f.system.Write(entity.Write{At: mirror.Ref(id).At(), Value: entity.Obj{"status": string(task.Running)}.Payload(),
		When: []entity.Require{{Pattern: entity.Obj{"status": string(task.Created)}.Payload()}}})
	return err
}

func (f *fakeTasks) tell(what, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.told = append(f.told, what+" "+id)
	return nil
}

func (f *fakeTasks) Hold(id string) error   { return f.tell("hold", id) }
func (f *fakeTasks) Resume(id string) error { return f.tell("resume", id) }
func (f *fakeTasks) Cancel(id string) error {
	if err := f.tell("cancel", id); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.deaf
}

func (f *fakeTasks) Lost(id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lost[id], nil
}

func (f *fakeTasks) Overdue(id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.overdue, nil
}

// fakeAsks is the asks: a record each, at `asks.<id>`, whose status says where it is.
type fakeAsks world

func askRef(id string) entity.Ref { return entity.RefAt("asks", id) }

func (f *fakeAsks) Name(r Record, gate string) (string, error) {
	base := fmt.Sprintf("%s.%s@%s", ruleToken(r.Rev), gate, r.Subject.Token())
	for i := 1; ; i++ {
		id := base
		if i > 1 {
			id = fmt.Sprintf("%s-%d", base, i)
		}
		st, err := f.State(id)
		if err != nil || !st.Out.ended() {
			return id, err
		}
	}
}

func (f *fakeAsks) State(id string) (State, error) {
	e, ok, err := f.system.Get(askRef(id))
	if err != nil {
		return State{}, err
	}
	if !ok {
		return State{Out: Owed, AsRead: entity.Require{At: askRef(id).At(), Absent: true}}, nil
	}
	st := State{AsRead: entity.Require{At: askRef(id).At(), Pattern: entity.Exactly(e.Payload)}}
	switch entity.Str(e.Payload, "status") {
	case "created":
		st.Out = Created
	case "put":
		st.Out = InHand
	case "held":
		st.Out = Held
	case "proceed":
		st.Out = EndedDone
	case "deny":
		st.Out = EndedFailed
	default:
		st.Out = EndedCancelled
	}
	return st, nil
}

func (f *fakeAsks) Create(as entity.Store, r Record, gate, id string) (bool, error) {
	ok, _, err := as.Write(entity.Write{At: askRef(id).At(), Value: entity.Obj{"status": "created", "gate": gate}.Payload(), When: []entity.Require{entity.Created()}})
	return ok, err
}

func (f *fakeAsks) set(id, from, to string) (bool, error) {
	ok, _, err := f.system.Write(entity.Write{At: askRef(id).At(), Value: entity.Obj{"status": to}.Payload(),
		When: []entity.Require{{Pattern: entity.Obj{"status": from}.Payload()}}})
	return ok, err
}

func (f *fakeAsks) Put(r Record, id string) error {
	_, err := f.set(id, "created", "put")
	return err
}

func (f *fakeAsks) Withdraw(id string, suspension bool) (entity.Path, any) {
	if suspension {
		return askRef(id).At(), entity.Obj{"status": "held"}
	}
	return askRef(id).At(), entity.Obj{"status": "withdrawn"}
}

func (f *fakeAsks) Repose(as entity.Store, r Record, id string) (bool, error) {
	return f.set(id, "held", "created")
}

// settle is the world answering an ask: proceed, deny, or withdrawn for good.
func (w *world) settle(id, how string) {
	w.t.Helper()
	entitytest.Set(w.t, w.system, askRef(id), entity.Obj{"status": how}.Payload())
}
