package bind

import (
	"errors"
	"fmt"
	"github.com/signadot/tony-format/go-tony/ir/kpath"
	"slices"
	"sort"
	"sync"
	"time"

	"go.viff.dev/viff/internal/trigger/edge"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/systems"
)

// Rules is what the rule revisions of the charters say, for the reconciler (obligation.Rules):
// each revision's content is read from the request that carried it, and its condition is asked
// of the store as the revision reads it, which is as whoever it is sealed for.
//
// What it keeps decides nothing and may be lost at any time: the content of revisions, which
// never changes, and a run of the store's commits, which saves asking the store for them again.
type Rules struct {
	System entity.Store
	// As is the store a rule revision's principal reads through; entity.As of System if nil.
	As func(principal string) entity.Store
	// Denied is the refusal a firing at its rule's onDenied reads as `denied`: the gate, the
	// option chosen and by whom, from the asks' records. nil binds none.
	Denied func(r obligation.Record) (map[string]any, error)
	// Passed is the gates a firing passed, which its rule's own spawn carries, from the asks'
	// records. nil carries none.
	Passed func(r obligation.Record) ([]launch.Passed, error)
	// Unread is told a commit at which a revision's condition could not be evaluated because
	// it reads a place where nothing stands: the rule names nobody there. nil tells nobody.
	Unread func(rev queue.Rev, commit int64, err error)
	// Window is how long a read of the store's commits may take (commit, below); 0 is
	// WindowBudget.
	Window time.Duration

	mu       sync.Mutex
	triggers map[queue.Rev]rules.Trigger
	// commits is every commit of the store after from, up to through, in order.
	commits       []entity.Commit
	from, through int64
}

func (r *Rules) as(rev queue.Rev) entity.Store {
	if r.As != nil {
		return r.As(rev.Principal())
	}
	return entity.As(r.System, rev.Principal())
}

func (r *Rules) head() int64 { return r.System.(interface{ Rev() int64 }).Rev() }

// Trigger is the revision's rule, as its request carried it.
func (r *Rules) Trigger(rev queue.Rev) (rules.Trigger, error) {
	r.mu.Lock()
	t, ok := r.triggers[rev]
	r.mu.Unlock()
	if ok {
		return t, nil
	}
	def, _, ok, err := queue.Content(r.System, rev)
	if err != nil {
		return t, err
	}
	if !ok {
		return t, fmt.Errorf("rule %s has no content on record", rev)
	}
	if err := codec.FromNode(def, &t); err != nil {
		return t, fmt.Errorf("rule %s: %w", rev, err)
	}
	// A revision a task's tools made carries the task and what it could hand on then, which
	// each spawn of the rule is held within when it is bound.
	task, within, err := queue.InstalledBy(r.System, rev)
	if err != nil {
		return t, err
	}
	if t.Task = task; task != "" && within != nil {
		var env systems.Environment
		if err := env.FromTonyIR(within); err != nil {
			return t, fmt.Errorf("rule %s: what task %s could hand on: %w", rev, task, err)
		}
		t.TaskEnvironment = &env
	}
	r.mu.Lock()
	if r.triggers == nil {
		r.triggers = map[queue.Rev]rules.Trigger{}
	}
	r.triggers[rev] = t
	r.mu.Unlock()
	return t, nil
}

// Shape is the revision's shape for the walk.
func (r *Rules) Shape(rev queue.Rev) (*obligation.Shape, error) {
	t, err := r.Trigger(rev)
	if err != nil {
		return nil, err
	}
	return ShapeOf(t)
}

func (r *Rules) look(rev queue.Rev) (edge.Look, error) {
	t, err := r.Trigger(rev)
	return edge.Look{Rule: t, Book: obligation.Book(rev), Store: r.as(rev)}, err
}

// WindowBudget is how long the reconciler waits for a window of the store's commits: minutes,
// where a read of the store is given seconds.
//
// A window is a replay of the whole instance from the commit before the one looked at, and
// docd builds the instance as it stood there before it sends the first commit. While docd
// compacts the file that state is in, that took more than the store's own fifteen seconds on
// staging, every time, for as long as the compaction ran: 25 to 40 minutes, seven times in a
// day (git-issue 8rpr511ph12kr9e545ng). Each attempt after the first started the
// whole-instance read over, and on go-tony before v0.0.257, which did not stop a replay given
// up on, beside the ones still running; none of them was ever waited for. Waited for, one
// finishes. Nothing else can be done
// meanwhile, since the walk cannot pass a commit it has not read, and the window is read
// one at a time (r.mu). A window that runs out of time anyway is not asked for again until as
// long again has passed (viffd's backoff).
const WindowBudget = 5 * time.Minute

func (r *Rules) window() time.Duration {
	if r.Window > 0 {
		return r.Window
	}
	return WindowBudget
}

// commit is the store's commit numbered n, with what it changed; ok is false where the store
// has no commit of that number.
func (r *Rules) commit(n int64) (c entity.Commit, ok bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n <= r.from || n > r.through {
		// Everything after n-1, up to a head read first: what is read is whole up to there.
		head := r.head()
		commits, err := entity.SinceWithin(r.System, r.window(), n-1)
		if err != nil {
			return c, false, err
		}
		r.commits, r.from, r.through = commits, n-1, max(head, n-1)
	}
	i := sort.Search(len(r.commits), func(i int) bool { return r.commits[i].Rev >= n })
	if i == len(r.commits) || r.commits[i].Rev != n {
		return c, false, nil
	}
	return r.commits[i], true, nil
}

// changed reports whether the commit numbered n changed ref. A commit the take is not looking
// at is read by the ref's own history from there, which is what the ref's path holds; read
// through commit, it was every commit of the store since, and a firing that had waited a day
// asked for a day of the store.
func (r *Rules) changed(n int64, ref entity.Ref) (bool, error) {
	r.mu.Lock()
	held := n > r.from && n <= r.through
	r.mu.Unlock()
	if held {
		c, ok, err := r.commit(n)
		return ok && c.Changed(ref), err
	}
	at, err := kpath.Parse(ref.KPath())
	if err != nil {
		return false, err
	}
	commits, err := r.System.Since(n-1, at)
	if err != nil {
		return false, err
	}
	i := sort.Search(len(commits), func(i int) bool { return commits[i].Rev >= n })
	return i < len(commits) && commits[i].Rev == n && commits[i].Changed(ref), nil
}

// headsRef is the place the charters' heads stand under.
var headsRef = entity.RefAt(queue.Slices()[0]...)

// madeStand reports whether the commit numbered n is the one that made the revision stand: it
// stands at it, and did not at the commit before.
func (r *Rules) madeStand(rev queue.Rev, c entity.Commit) (bool, error) {
	if !c.Changed(headsRef) {
		return false, nil
	}
	before, err := r.System.AsOf(c.Rev-1, queue.Slices()...)
	if err != nil {
		return false, err
	}
	stood, err := queue.Standing(before)
	return !slices.Contains(stood, rev), err
}

// Matched is the subjects the revision's condition names at a commit, as the old engine's
// dispatch has it: nobody unless the commit changed something the rule reads, as its owner may
// see it, beyond the rule's own bookkeeping; then, where its `on` rose at the commit and its
// `when` holds there, those of the subjects it selects in the state at the commit that the
// commit is a cause for (edge.Look.At): the ones it changed and the ones that came to be
// selected there. The commit that made the revision stand is a change to everything it reads.
//
// It is asked only of a revision standing at the commit (obligation.Engine.Take).
func (r *Rules) Matched(rev queue.Rev, commit int64) ([]entity.Ref, error) {
	c, ok, err := r.commit(commit)
	if err != nil || !ok {
		return nil, err
	}
	l, err := r.look(rev)
	if err != nil {
		return nil, err
	}
	whole, err := r.madeStand(rev, c)
	if err != nil {
		return nil, err
	}
	// What went wrong asking whether the rule's owner may read what the commit changed. The
	// commit is asked as it is walked (Only), so this is read after each walk of it.
	var unread error
	if !whole {
		// As the rule's owner sees it: a change to what they may not read does not wake it.
		who := entity.PrincipalOf(l.Store)
		seen := c.Only(func(ref entity.Ref) bool {
			ok, err := entity.Holds(l.Store, who, entity.Read, ref)
			if unread == nil {
				unread = err
			}
			return err == nil && ok
		})
		touches := l.Rule.Touches(seen)
		if unread != nil {
			return nil, notAnswered(rev, commit, unread)
		}
		if !touches {
			return nil, nil
		}
		c = seen
	}
	subjects, err := l.At(c, whole)
	if unread != nil {
		return nil, notAnswered(rev, commit, unread)
	}
	if errors.Is(err, refs.ErrAbsent) {
		// Its condition reads a place where nothing stands at the commit. That is the state
		// at the commit, and it will read the same however often it is asked: the rule names
		// nobody there, and it is told (Unread). A store that did not answer is an error, and
		// the commit is asked about again.
		if r.Unread != nil {
			r.Unread(rev, commit, err)
		}
		return nil, nil
	}
	return subjects, err
}

// notAnswered is the error of a commit asked about for a rule where whether its owner may read
// what the commit changed was not answered. That is not an answer of no: read as one, the rule
// is not matched there and the cursor passes the commit. The commit is asked about again.
func notAnswered(rev queue.Rev, commit int64, err error) error {
	return fmt.Errorf("whether the owner of %s may read what commit %d changed: %w", rev, commit, err)
}

// Standing is every subject the revision's condition names as things stand: what Matched
// answers at the commit that makes a revision stand, asked at the head. So a rule with an `on`
// names nobody unless its `on` rose at the head: an edge that rose where history no longer
// reaches is not seen, which is what the record of a gap says.
func (r *Rules) Standing(rev queue.Rev) ([]entity.Ref, error) {
	l, err := r.look(rev)
	if err != nil {
		return nil, err
	}
	return l.At(entity.Commit{Rev: r.head()}, true)
}

// Matches reports whether the revision still selects the subject as things stand: its `when`
// holds and its subject selects it. Not its `on`, which is an edge.
func (r *Rules) Matches(rev queue.Rev, subject entity.Ref) (bool, error) {
	l, err := r.look(rev)
	if err != nil {
		return false, err
	}
	ok, err := l.Selects(r.head(), subject)
	if errors.Is(err, refs.ErrAbsent) {
		return false, nil // what its condition reads no longer stands: it does not match
	}
	return ok, err
}
