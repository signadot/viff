package bind

import (
	"strings"
	"testing"

	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/strata"
	"go.viff.dev/viff/internal/trigger/vet"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/runner"
)

const ana = "user:ana@example.com"

// vet is today's vetting, as viffd will give it.
func vetted(store entity.Store, confine match.Subtree, reads []match.Subtree, as string, levels []strata.Stratum,
	rs []rules.Trigger, offer func(runner.Launch) error) (map[string]string, error) {
	return vet.Held(store, confine, reads, as, levels, rs, offer, vet.RunnersChecked)
}

func node(t *testing.T, src string) entity.Payload {
	t.Helper()
	n, err := codec.ParseNode([]byte(src), codec.Tony)
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, src)
	}
	return n
}

// Requests through the real queue, with today's checks as its check: each is applied or
// rejected, and a rejection says why on the head, and leaves what stood.
func TestTheQueueChecksACharterAsItIsCheckedToday(t *testing.T) {
	system := entity.As(entitytest.OpenStore(t), entity.SystemDefault)
	if err := queue.Init(system); err != nil {
		t.Fatal(err)
	}
	q := &queue.Queue{System: system, Check: Checks{Vet: vetted}.Check}
	rule := func(name, rest string) entity.Payload {
		return node(t, "name: "+name+"\ncondition:\n  subject: {path: \"demo.pr.*\"}\n"+rest)
	}
	level := node(t, "name: work\nlevel: 10\nmatch:\n- path: \"demo\"\n")
	apply := func(rules map[string]entity.Payload, levels map[string]entity.Payload) queue.Request {
		return queue.Request{Kind: queue.Apply, At: "demo", Charters: map[string]queue.Charter{"demo": {Rules: rules, Levels: levels}}}
	}
	// The charter's address is ana's; ben holds read and write there, and owns nothing.
	demo := entity.RefAt("demo")
	if err := entity.Establish(system, demo, ana, entity.Ref{}, []entity.Grant{
		{At: demo.Segs(), Below: true, To: map[entity.Level][]string{entity.ReadWrite: {ben}}},
		{At: demo.Segs(), To: map[entity.Level][]string{entity.ReadWrite: {ben}}}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name     string
		req      queue.Request
		rejected string   // "" is applied
		stands   []string // the rules that stand at demo afterwards
		by       string   // who asks; ana where it says nobody
	}{
		{"a rule that writes, in a level the charter has",
			apply(map[string]entity.Payload{"stage": rule("stage", "stratum: work\naction:\n  patch: {stage: seen}\n")}, map[string]entity.Payload{"work": level}),
			"", []string{"stage"}, ""},
		{"a rule whose action does nothing",
			apply(map[string]entity.Payload{"idle": rule("idle", "action: {}\n")}, nil),
			"the action does nothing", []string{"stage"}, ""},
		{"a rule the walk has no row for",
			apply(map[string]entity.Payload{"tidy": rule("tidy", "action:\n  patch: {a: 1}\n  onCancelled:\n    patch: {a: 0}\n    onDone:\n      patch: {a: 2}\n")}, nil),
			"onCancelled only writes", []string{"stage"}, ""},
		{"a rule that names a level the charter does not have",
			apply(map[string]entity.Payload{"late": rule("late", "stratum: later\naction:\n  patch: {stage: seen}\n")}, nil),
			"rule late cannot stand", []string{"stage"}, ""},
		{"a rule given under a name that is not its own",
			apply(map[string]entity.Payload{"other": rule("another", "action:\n  patch: {stage: seen}\n")}, nil),
			`says its name is "another"`, []string{"stage"}, ""},
		{"a field no rule has",
			apply(map[string]entity.Payload{"typo": rule("typo", "acton:\n  patch: {stage: seen}\naction:\n  patch: {stage: seen}\n")}, nil),
			"acton", []string{"stage"}, ""},
		{"removing the level a standing rule names",
			queue.Request{Kind: queue.Remove, At: "demo", Level: "work"},
			"rule stage cannot stand", []string{"stage"}, ""},
		{"a second good rule beside the first",
			apply(map[string]entity.Payload{"note": rule("note", "action:\n  patch: {noted: true}\n")}, nil),
			"", []string{"note", "stage"}, ""},
		// Who may change what stands: a rule revision is its installer's to replace or remove,
		// a level and the declaration the address's owner's, to add as to change; anybody adds a
		// rule; the system changes anything.
		{"another's rule replaced",
			apply(map[string]entity.Payload{"stage": rule("stage", "stratum: work\naction:\n  patch: {stage: taken}\n")}, nil),
			"replacing or removing it needs owner", []string{"note", "stage"}, ben},
		{"another's rule removed",
			queue.Request{Kind: queue.Remove, At: "demo", Rule: "note"},
			"replacing or removing it needs owner", []string{"note", "stage"}, ben},
		{"the charter's level changed by one who does not own its address",
			apply(nil, map[string]entity.Payload{"work": node(t, "name: work\nlevel: 20\nmatch:\n- path: \"demo\"\n")}),
			"changing a level of the charter there needs owner", []string{"note", "stage"}, ben},
		{"a level added by one who does not own the address",
			apply(nil, map[string]entity.Payload{"later": node(t, "name: later\nlevel: 30\nmatch:\n- path: \"demo.later\"\n")}),
			"changing a level of the charter there needs owner", []string{"note", "stage"}, ben},
		{"a declaration, where none stood, by one who does not own the address",
			queue.Request{Kind: queue.Apply, At: "demo", Charters: map[string]queue.Charter{"demo": {Declare: node(t, "reads: [demo]\n")}}},
			"changing what the charter there declares needs owner", []string{"note", "stage"}, ben},
		{"another's charter uninstalled",
			queue.Request{Kind: queue.Uninstall, At: "demo"},
			"replacing or removing it needs owner", []string{"note", "stage"}, ben},
		{"a rule of one's own added beside another's",
			apply(map[string]entity.Payload{"mine": rule("mine", "action:\n  patch: {bens: true}\n")}, nil),
			"", []string{"mine", "note", "stage"}, ben},
		{"and removed by its installer",
			queue.Request{Kind: queue.Remove, At: "demo", Rule: "mine"},
			"", []string{"note", "stage"}, ben},
		{"a rule removed by its installer",
			queue.Request{Kind: queue.Remove, At: "demo", Rule: "note"},
			"", []string{"stage"}, ""},
		{"a declaration, where none stood, by the address's owner",
			queue.Request{Kind: queue.Apply, At: "demo", Charters: map[string]queue.Charter{"demo": {Declare: node(t, "reads: [demo]\n")}}},
			"", []string{"stage"}, ""},
		{"the declaration changed by one who does not own the address",
			queue.Request{Kind: queue.Apply, At: "demo", Charters: map[string]queue.Charter{"demo": {Declare: node(t, "reads: [demo, elsewhere]\n")}}},
			"changing what the charter there declares needs owner", []string{"stage"}, ben},
		{"anything, by the system",
			queue.Request{Kind: queue.Uninstall, At: "demo"},
			"", nil, entity.SystemDefault},
	} {
		if c.by == "" {
			c.by = ana
		}
		n, err := queue.Add(system, c.by, c.req)
		if err != nil {
			t.Fatalf("%s: adding: %v", c.name, err)
		}
		if got, did, waiting, err := q.Step(); err != nil || !did || got != n {
			t.Fatalf("%s: the queue's step: n=%d did=%v waiting=%q err=%v", c.name, got, did, waiting, err)
		}
		ans, ok, err := queue.Answered(system, n)
		if err != nil || !ok {
			t.Fatalf("%s: no answer (%v)", c.name, err)
		}
		heads, err := queue.Heads(system)
		if err != nil {
			t.Fatal(err)
		}
		head := heads["demo"]
		if c.rejected == "" {
			if ans.Why != "" || head.Revision != n {
				t.Errorf("%s: answered %q (%s), the head at revision %d; want applied as %d", c.name, ans.Outcome, ans.Why, head.Revision, n)
			}
		} else if !strings.Contains(ans.Why, c.rejected) || head.LastErrorRevision != n || !strings.Contains(head.LastError, c.rejected) {
			t.Errorf("%s: answered %q (%s), the head's last error %q at %d; want rejected: %s", c.name, ans.Outcome, ans.Why, head.LastError, head.LastErrorRevision, c.rejected)
		}
		if got := strings.Join(sorted(head.Rules), " "); got != strings.Join(c.stands, " ") {
			t.Errorf("%s: the rules standing are %q, want %q", c.name, got, strings.Join(c.stands, " "))
		}
	}
}
