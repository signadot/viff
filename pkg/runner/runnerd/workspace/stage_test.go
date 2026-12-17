package workspace

import (
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/systems"
)

// pushing is a launch's environment that gives the task a push to each repo: its work may
// leave, so work that did not is held.
func pushing(repos ...string) systems.Environment {
	e := systems.Environment{Systems: systems.Systems{}}
	for _, r := range repos {
		e.Systems["git"] = append(e.Systems["git"], systems.Block{Attributes: map[string]string{"repo": r},
			Verbs: map[string][]systems.Shape{"push": {{"ref": systems.Regexp("^refs/heads/")}}}})
	}
	return e
}

// A fetch must not prune staged work.
//
// This is the property the whole ref layout is chosen for. `ensure` fetches `refs/heads/*` and
// `refs/tags/*` with Prune set, and go-git's pruneRemotes removes local refs matching the REVERSE
// of a refspec it was given — so a namespace outside those two is untouchable. Put staged work under
// refs/heads and the next launch deletes it, silently, which is the exact failure this runner
// already had once with task branches in a shared mirror.
func TestFetchDoesNotPruneStagedWork(t *testing.T) {
	origin := initRepo(t)
	m := NewMirrors(t.TempDir(), TokenAuth(""))
	repos := []Repo{
		{Repo: runner.Repo{Repo: "acme/svc", From: "main"}, Remote: origin},
	}
	ws, err := m.Open(context.Background(), "p1", repos, t.TempDir(), Author{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.Root, "svc", "work.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	held := ws.Salvage(context.Background(), &runner.Launch{ID: "p1", Environment: pushing("acme/svc")})
	if held.Err != nil || len(held.Staged) != 1 {
		t.Fatalf("salvage: %+v", held)
	}
	ref := held.Staged[0]

	// A later launch on the same repository fetches the mirror again, with prune.
	if _, err := m.Open(context.Background(), "p2", repos, t.TempDir(), Author{}); err != nil {
		t.Fatal(err)
	}
	mirror, err := git.PlainOpen(m.Dir(origin))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mirror.Reference(plumbing.ReferenceName(ref), true); err != nil {
		t.Fatalf("a fetch pruned staged work at %s: %v", ref, err)
	}
}

// The retry sweeps only what a gate approved.
//
// Two namespaces exist for exactly this. `pending` is work whose delivery was approved and did not
// land; `held` is work that was refused or never got that far. A sweep over one namespace would
// push, later and silently, work an operator declined — which is the whole thing that making the
// push gateable was for.
func TestReflectRetriesApprovedWorkAndNeverHeldWork(t *testing.T) {
	origin := initRepo(t)
	m := NewMirrors(t.TempDir(), TokenAuth(""))
	repo := Repo{Repo: runner.Repo{Repo: "acme/svc", From: "main"}, Remote: origin}
	repos := []Repo{repo}

	// One task whose delivery was approved and failed, one whose delivery was refused.
	approved, err := m.Open(context.Background(), "ok1", repos, t.TempDir(), Author{})
	if err != nil {
		t.Fatal(err)
	}
	refused, err := m.Open(context.Background(), "no1", repos, t.TempDir(), Author{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ws := range []*Workspace{approved, refused} {
		if err := os.WriteFile(filepath.Join(ws.Root, "svc", "work.txt"), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The approved one is staged as pending — commit FIRST, then stage, which is the order
	// Deliver uses and the order that matters: staging an uncommitted tree stages the base, and
	// a test that got it backwards would pass on a commit nobody made.
	if _, err := approved.Trees[0].CommitWork(&runner.Launch{ID: "ok1"}, "the approved work"); err != nil {
		t.Fatal(err)
	}
	if err := m.stage(context.Background(), approved.Trees[0],
		StagedRef(StagePending, "ok1", "svc", "refs/heads/viff/auto/ok1"), tipOf(t, approved.Trees[0])); err != nil {
		t.Fatal(err)
	}
	held := refused.Salvage(context.Background(), &runner.Launch{ID: "no1", Environment: pushing("acme/svc")})
	if len(held.Staged) != 1 || !strings.Contains(held.Staged[0], "refs/held/") {
		t.Fatalf("a refused delivery did not go to held: %+v", held)
	}

	n, err := m.Reflect(context.Background(), origin, nil)
	if err != nil {
		t.Fatalf("reflect: %v", err)
	}
	if n != 1 {
		t.Fatalf("reflected %d refs, want exactly the approved one", n)
	}
	if msg := commitAt(t, origin, "refs/heads/viff/auto/ok1"); !strings.Contains(msg, "Viff-Task: ok1") {
		t.Errorf("the retry did not push the WORK (got %q) — an empty check here passes on the "+
			"base commit, which is what a stage-before-commit bug looks like", msg)
	}
	if commitAt(t, origin, "refs/heads/viff/auto/no1") != "" {
		t.Fatal("work a gate REFUSED was pushed by the retry — the sweep overrode the refusal")
	}
	// The pending ref is dropped once it lands; the held one stays where it is.
	mirror, _ := git.PlainOpen(m.Dir(origin))
	if _, err := mirror.Reference(plumbing.ReferenceName(StagedRef(StagePending, "ok1", "svc", "refs/heads/viff/auto/ok1")), true); err == nil {
		t.Error("a delivered ref is still pending, so it will be pushed again forever")
	}
	if _, err := mirror.Reference(plumbing.ReferenceName(held.Staged[0]), true); err != nil {
		t.Errorf("held work vanished: %v", err)
	}
	// And a second sweep has nothing to do.
	if n, err := m.Reflect(context.Background(), origin, nil); err != nil || n != 0 {
		t.Errorf("a second sweep moved %d refs (%v) — refs/pending is not self-limiting", n, err)
	}
}

// Salvage is what makes a refused or crashed task's work findable.
func TestSalvageHoldsWorkNobodyAuthorizedToLeave(t *testing.T) {
	origin := initRepo(t)
	m := NewMirrors(t.TempDir(), TokenAuth(""))
	repos := []Repo{
		{Repo: runner.Repo{Repo: "acme/svc", From: "main"}, Remote: origin},
		{Repo: runner.Repo{Repo: "acme/ref", From: "main"}, Remote: initRepo(t)}, // reference tree: nothing to hold
	}
	ws, err := m.Open(context.Background(), "s1", repos, t.TempDir(), Author{})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"svc", "ref"} {
		if err := os.WriteFile(filepath.Join(ws.Root, name, "work.txt"), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The environment gives no push to the reference repository: nothing of it leaves.
	l := &runner.Launch{ID: "s1", Environment: pushing("acme/svc")}
	l.Environment.Systems["git"] = append(l.Environment.Systems["git"], systems.Block{
		Attributes: map[string]string{"repo": "acme/ref"}, Verbs: map[string][]systems.Shape{"fetch": {{}}}})
	d := ws.Salvage(context.Background(), l)
	if d.Err != nil {
		t.Fatalf("salvage: %v", d.Err)
	}
	// Only the repository with somewhere to go is held: a reference tree's edits were never
	// going to leave, and staging them would imply they might.
	want := StagedRef(StageHeld, "s1", "svc", "") + "/" // and the commit it holds
	if len(d.Staged) != 1 || !strings.HasPrefix(d.Staged[0], want) {
		t.Fatalf("Staged = %v, want [%s<commit>]", d.Staged, want)
	}
	if commitAt(t, origin, "refs/heads/viff/auto/s1") != "" {
		t.Fatal("salvage pushed something to a remote")
	}
	if len(d.Loose) != 0 {
		t.Fatalf("Loose = %v, so the workspace would be kept anyway", d.Loose)
	}
	if msg := commitAt(t, m.Dir(origin), d.Staged[0]); !strings.Contains(msg, "Viff-Task: s1") {
		t.Fatalf("held work carries no provenance: %q", msg)
	}
}

// A retry rewrites its target only when the approval did: the namespace the work waits under
// says so, because the sweep runs without the launch that decided it — at startup, over every
// mirror this runner has, which the mirrors themselves enumerate.
func TestAForcedApprovalRetriesForcedAndTheMirrorsSayWhatThereIs(t *testing.T) {
	origin := initRepo(t)
	m := NewMirrors(t.TempDir(), TokenAuth(""))
	repos := []Repo{{Repo: runner.Repo{Repo: "acme/svc", From: "main"}, Remote: origin}}
	forced, err := m.Open(context.Background(), "f1", repos, t.TempDir(), Author{})
	if err != nil {
		t.Fatal(err)
	}
	ff, err := m.Open(context.Background(), "f2", repos, t.TempDir(), Author{})
	if err != nil {
		t.Fatal(err)
	}
	// Upstream moves after both checkouts, so neither branch descends from main any more.
	advanceOrigin(t, origin, "moved")
	for _, ws := range []*Workspace{forced, ff} {
		if err := os.WriteFile(filepath.Join(ws.Root, "svc", "work.txt"), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ws.Trees[0].CommitWork(&runner.Launch{ID: ws.Branch}, "work"); err != nil {
			t.Fatal(err)
		}
	}
	// One approved to rewrite a branch of its own from where it is, one to fast-forward main.
	train := pointAt(t, origin, "refs/heads/viff/train", "refs/heads/main")
	if d := forced.Stage(context.Background(), "f1", forced.Trees[0], "refs/heads/viff/train", train, tipOf(t, forced.Trees[0])); d.Err != nil {
		t.Fatal(d.Err)
	}
	if d := ff.Stage(context.Background(), "f2", ff.Trees[0], "refs/heads/main", plumbing.ZeroHash, tipOf(t, ff.Trees[0])); d.Err != nil {
		t.Fatal(d.Err)
	}
	remotes, err := m.Remotes()
	if err != nil || len(remotes) != 1 || remotes[0] != origin {
		t.Fatalf("Remotes = %v (%v), want the one origin", remotes, err)
	}
	n, err := m.Reflect(context.Background(), origin, nil)
	if n != 1 {
		t.Fatalf("reflected %d, want the forced one alone (%v)", n, err)
	}
	if err == nil || Refusal(err) == "" && !strings.Contains(err.Error(), "refused") {
		t.Errorf("the fast-forward of a moved main was not reported as the remote's refusal: %v", err)
	}
	if strings.Contains(commitAt(t, origin, "refs/heads/viff/train"), "moved") {
		t.Error("the forced retry did not land")
	}
	if !strings.Contains(commitAt(t, origin, "refs/heads/main"), "moved") {
		t.Fatal("main was rewritten by a retry that was approved as a fast-forward")
	}
	// The refused one is held, not retried forever; the landed one is gone.
	held, err := m.Staged(origin)
	if err != nil || len(held) != 1 || !strings.Contains(held[0].Ref, "refs/held/") || held[0].Task != "f2" {
		t.Errorf("staged after the sweep = %+v (%v), want f2 held and nothing else", held, err)
	}
}

// Salvage is decided per tree. A task that delivered one repository and left work in another
// has work that did not leave, and a task that delivered everything has none to hold twice: what
// an approved push staged out of a tree is what that tree's head still is.
func TestSalvageHoldsOnlyTheWorkThatDidNotLeave(t *testing.T) {
	a, b := initRepo(t), initRepo(t)
	m := NewMirrors(t.TempDir(), TokenAuth(""))
	repos := []Repo{
		{Repo: runner.Repo{Repo: "acme/a", From: "main"}, Remote: a},
		{Repo: runner.Repo{Repo: "acme/b", From: "main"}, Remote: b},
	}
	ws, err := m.Open(context.Background(), "s2", repos, t.TempDir(), Author{})
	if err != nil {
		t.Fatal(err)
	}
	l := &runner.Launch{ID: "s2", Environment: pushing("acme/a", "acme/b")}
	for _, name := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(ws.Root, name, "work.txt"), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// `a` is committed and staged for an approved push; `b` is edited and never pushed.
	ta := ws.Tree("a")
	if work, err := ta.CommitWork(l, ""); err != nil || !work {
		t.Fatalf("commit a: work=%v err=%v", work, err)
	}
	if d := ws.Stage(context.Background(), "s2", ta, "refs/heads/viff/auto/s2", plumbing.ZeroHash, tipOf(t, ta)); d.Err != nil {
		t.Fatal(d.Err)
	}

	d := ws.Salvage(context.Background(), l)
	if d.Err != nil {
		t.Fatalf("salvage: %v", d.Err)
	}
	want := StagedRef(StageHeld, "s2", "b", "") + "/"
	if len(d.Staged) != 1 || !strings.HasPrefix(d.Staged[0], want) {
		t.Fatalf("Staged = %v, want [%s<commit>]: b's work did not leave and a's did", d.Staged, want)
	}

	// Work committed on top of what was delivered has not left either.
	if err := os.WriteFile(filepath.Join(ws.Root, "a", "more.txt"), []byte("y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d = ws.Salvage(context.Background(), l)
	if d.Err != nil {
		t.Fatalf("salvage: %v", d.Err)
	}
	if !slices.ContainsFunc(d.Staged, func(r string) bool { return strings.HasPrefix(r, StagedRef(StageHeld, "s2", "a", "")+"/") }) {
		t.Fatalf("Staged = %v, want a's later work held", d.Staged)
	}
}

// WHAT IS STAGED IS WHAT WAS CHECKED: the commit the delivery check verified, named by its hash,
// though the task commits more in between — an unsigned commit the check would have refused never
// reaches the mirror. And nothing is written into the task's checkout to push it from.
func TestWhatIsStagedIsTheCommitThatWasChecked(t *testing.T) {
	origin := initRepo(t)
	m := NewMirrors(t.TempDir(), TokenAuth(""))
	repos := []Repo{{Repo: runner.Repo{Repo: "acme/svc", From: "main"}, Remote: origin}}
	ws, err := m.Open(context.Background(), "p1", repos, t.TempDir(), Author{})
	if err != nil {
		t.Fatal(err)
	}
	tree, l := ws.Trees[0], &runner.Launch{ID: "p1"}
	wt, err := tree.repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	id := IdentityFor(l)
	sig := &object.Signature{Name: id.Name, Email: id.Email, When: time.Now()}
	commit := func(file, msg string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(tree.Dir, file), []byte(file+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := wt.Commit(msg, &git.CommitOptions{Author: sig, Committer: sig}); err != nil {
			t.Fatal(err)
		}
	}
	commit("checked.txt", "checked\n\nViff-Task: p1\n")
	ok, why, checked, err := tree.AuthoredWork(l, "", plumbing.ZeroHash)
	if err != nil || !ok || why != "" {
		t.Fatalf("the check: ok=%v why=%q err=%v", ok, why, err)
	}
	commit("after.txt", "unsigned, after the check")

	d := ws.Stage(context.Background(), "p1", tree, "refs/heads/viff/auto/p1", plumbing.ZeroHash, checked)
	if d.Err != nil {
		t.Fatal(d.Err)
	}
	mirror, err := git.PlainOpen(m.Dir(origin))
	if err != nil {
		t.Fatal(err)
	}
	staged, err := mirror.Reference(plumbing.ReferenceName(d.Staged[0]), true)
	if err != nil || staged.Hash() != checked {
		t.Fatalf("staged %v (%v), want the checked commit %s", staged, err, checked)
	}
	refs, err := tree.repo.References()
	if err != nil {
		t.Fatal(err)
	}
	_ = refs.ForEach(func(r *plumbing.Reference) error {
		if strings.HasPrefix(r.Name().String(), "refs/viff/") {
			t.Errorf("staging left %s in the task's checkout", r.Name())
		}
		return nil
	})
}

// pointAt points a ref of a repository where another is, and says where that is.
func pointAt(t *testing.T, repoDir, ref, at string) plumbing.Hash {
	t.Helper()
	r, err := git.PlainOpen(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	h, err := r.Reference(plumbing.ReferenceName(at), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Storer.SetReference(plumbing.NewHashReference(plumbing.ReferenceName(ref), h.Hash())); err != nil {
		t.Fatal(err)
	}
	return h.Hash()
}

// A retry comes after the decision, so it is the push likeliest to find its branch moved. It
// replaces the commit it was approved to replace and no other.
func TestARetriedRewriteIsUnderItsLease(t *testing.T) {
	const target = "refs/heads/feature"
	for _, c := range []struct {
		name string
		// meanwhile is what happened at the forge after the push was approved.
		meanwhile func(t *testing.T, m *Mirrors, origin, staged string)
		landed    bool   // the sweep counts it landed
		tip       string // what the branch's tip says afterwards
		says      string
	}{
		{"nothing", func(*testing.T, *Mirrors, string, string) {}, true, "work", ""},
		{"somebody pushed", func(t *testing.T, _ *Mirrors, origin, _ string) {
			advanceOrigin(t, origin, "theirs")
			pointAt(t, origin, target, "refs/heads/main")
		}, false, "theirs", "somebody moved it since"},
		{"the branch was deleted", func(t *testing.T, _ *Mirrors, origin, _ string) {
			r, _ := git.PlainOpen(origin)
			if err := r.Storer.RemoveReference(target); err != nil {
				t.Fatal(err)
			}
		}, false, "", "is gone"},
		{"it had landed, and the answer was lost", func(t *testing.T, m *Mirrors, origin, staged string) {
			mr, _ := git.PlainOpen(m.Dir(origin))
			if err := git.NewRemote(mr.Storer, &config.RemoteConfig{Name: "x", URLs: []string{origin}}).Push(&git.PushOptions{
				RemoteName: "x", RefSpecs: []config.RefSpec{config.RefSpec("+" + staged + ":" + target)}}); err != nil {
				t.Fatal(err)
			}
		}, true, "work", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			origin := initRepo(t)
			had := pointAt(t, origin, target, "refs/heads/main")
			m := NewMirrors(t.TempDir(), TokenAuth(""))
			ws, err := m.Open(context.Background(), "f1", []Repo{{Repo: runner.Repo{Repo: "acme/svc", From: "main"}, Remote: origin}}, t.TempDir(), Author{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(ws.Root, "svc", "work.txt"), []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := ws.Trees[0].CommitWork(&runner.Launch{ID: "f1"}, "work"); err != nil {
				t.Fatal(err)
			}
			d := ws.Stage(context.Background(), "f1", ws.Trees[0], target, had, tipOf(t, ws.Trees[0]))
			if d.Err != nil {
				t.Fatal(d.Err)
			}
			if st, err := m.Staged(origin); err != nil || len(st) != 1 || st[0].To != target {
				t.Errorf("staged = %+v (%v), want it on its way to %s", st, err, target)
			}
			c.meanwhile(t, m, origin, d.Staged[0])

			n, err := m.Reflect(context.Background(), origin, nil)
			if (n == 1) != c.landed || (err == nil) != c.landed || c.says != "" && !strings.Contains(err.Error(), c.says) {
				t.Errorf("the sweep landed %d (%v), want landed %v saying %q", n, err, c.landed, c.says)
			}
			if got := commitAt(t, origin, target); (c.tip == "") != (got == "") || !strings.Contains(got, c.tip) {
				t.Errorf("the branch is at %q, want %q", got, c.tip)
			}
			left, err := m.Staged(origin)
			if err != nil || (len(left) == 0) != c.landed || !c.landed && !strings.HasPrefix(left[0].Ref, "refs/held/") {
				t.Errorf("left in the mirror: %+v (%v), want nothing where it landed and it held where not", left, err)
			}
		})
	}
}

// Work a runner from before leases approved to rewrite a branch says nothing of what it replaces.
// It is kept, and not pushed.
func TestAForcedRetryWithNoLeaseIsHeld(t *testing.T) {
	origin := initRepo(t)
	m := NewMirrors(t.TempDir(), TokenAuth(""))
	if _, err := m.Open(context.Background(), "f1", []Repo{{Repo: runner.Repo{Repo: "acme/svc", From: "main"}, Remote: origin}}, t.TempDir(), Author{}); err != nil {
		t.Fatal(err)
	}
	pointAt(t, m.Dir(origin), "refs/pending-force/f1/svc/refs/heads/feature", "refs/heads/main")
	advanceOrigin(t, origin, "theirs")
	pointAt(t, origin, "refs/heads/feature", "refs/heads/main")
	if n, err := m.Reflect(context.Background(), origin, nil); n != 0 || err == nil || !strings.Contains(err.Error(), "held") {
		t.Errorf("the sweep landed %d (%v), want it held", n, err)
	}
	if got := commitAt(t, origin, "refs/heads/feature"); !strings.Contains(got, "theirs") {
		t.Errorf("the branch is at %q", got)
	}
	if left, err := m.Staged(origin); err != nil || len(left) != 1 || !strings.HasPrefix(left[0].Ref, "refs/held/") {
		t.Errorf("left in the mirror: %+v (%v), want it held", left, err)
	}
}

// A sweep may settle the work between its staging and its push. What the task hears is what the
// remote says: landed where it is there, and refused where it is not.
func TestAPushTheSweepGotToFirst(t *testing.T) {
	for _, moved := range []bool{false, true} {
		origin := initRepo(t)
		had := pointAt(t, origin, "refs/heads/feature", "refs/heads/main")
		m := NewMirrors(t.TempDir(), TokenAuth(""))
		ws, err := m.Open(context.Background(), "f1", []Repo{{Repo: runner.Repo{Repo: "acme/svc", From: "main"}, Remote: origin}}, t.TempDir(), Author{})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws.Root, "svc", "work.txt"), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ws.Trees[0].CommitWork(&runner.Launch{ID: "f1"}, "work"); err != nil {
			t.Fatal(err)
		}
		work := tipOf(t, ws.Trees[0])
		d := ws.Stage(context.Background(), "f1", ws.Trees[0], "refs/heads/feature", had, work)
		if d.Err != nil {
			t.Fatal(d.Err)
		}
		if moved {
			advanceOrigin(t, origin, "theirs")
			pointAt(t, origin, "refs/heads/feature", "refs/heads/main")
		}
		_, _ = m.Reflect(context.Background(), origin, nil)
		why, err := m.Deliver(context.Background(), origin, d.Staged[0], "refs/heads/feature", had, work, nil)
		if err != nil || (why != "") != moved {
			t.Errorf("moved %v: refused %q, %v", moved, why, err)
		}
	}
}

// Who is being replaced is read from the checkout, whose objects are the task's to write: one whose
// content is not what its id says is not believed.
func TestAForgedCommitIsNotReplaced(t *testing.T) {
	origin := initRepo(t)
	m := NewMirrors(t.TempDir(), TokenAuth(""))
	ws, err := m.Open(context.Background(), "f1", []Repo{{Repo: runner.Repo{Repo: "acme/svc", From: "main"}, Remote: origin}}, t.TempDir(), Author{})
	if err != nil {
		t.Fatal(err)
	}
	tree := ws.Trees[0]
	if err := os.WriteFile(filepath.Join(tree.Dir, "work.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := tree.CommitWork(&runner.Launch{ID: "f1"}, "work"); err != nil {
		t.Fatal(err)
	}
	old, base := tipOf(t, tree), plumbing.NewHash(tree.Head)
	repo, err := git.PlainOpen(tree.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, wrote, err := replacing(repo, base, old, []plumbing.Hash{base}); err != nil || len(wrote) != 1 {
		t.Fatalf("replaced = %v (%v), want the one commit", wrote, err)
	}
	c, err := repo.CommitObject(old)
	if err != nil {
		t.Fatal(err)
	}
	c.Author.Name = "Somebody"
	o := &plumbing.MemoryObject{}
	if err := c.Encode(o); err != nil {
		t.Fatal(err)
	}
	r, _ := o.Reader()
	content, _ := io.ReadAll(r)
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	fmt.Fprintf(w, "commit %d\x00%s", len(content), content)
	_ = w.Close()
	at := filepath.Join(tree.Dir, ".git", "objects", old.String()[:2], old.String()[2:])
	_ = os.Remove(at)
	if err := os.WriteFile(at, z.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if repo, err = git.PlainOpen(tree.Dir); err != nil {
		t.Fatal(err)
	}
	if _, wrote, err := replacing(repo, base, old, nil); err == nil {
		t.Errorf("a forged commit was believed: %v", wrote)
	}
}
