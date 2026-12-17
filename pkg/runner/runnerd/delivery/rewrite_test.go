package delivery

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd/workspace"
)

// rewriting is somebody's pull request and a task that started at its head, which may force.
type rewriting struct {
	t      *testing.T
	origin string
	dir    string // the task's checkout
	cl     *Client
	// base is main; first and second are ana's two commits on `feature`.
	base, first, second plumbing.Hash
}

var (
	ana = workspace.Author{Name: "Ana", Email: "ana@example.com"}
	bo  = workspace.Author{Name: "Bo", Email: "bo@example.com"}
)

const theTrailers = "\n\nViff-Task: t1\n"

func openRewriting(t *testing.T) *rewriting {
	t.Helper()
	forge := t.TempDir()
	r := &rewriting{t: t, origin: initRepo(t, forge, "acme/svc")}
	r.base = r.tip("refs/heads/main")
	r.theyPush("refs/heads/main", ana, "first")
	r.first = r.tip("refs/heads/feature")
	r.theyPush("refs/heads/feature", ana, "second")
	r.second = r.tip("refs/heads/feature")
	ws, _, cl := openTaskUnder(t, forge, runner.Repo{From: "feature"}, pushing)
	r.dir, r.cl = filepath.Join(ws.Root, "svc"), cl
	return r
}

// theyPush puts one more commit on `feature`, on top of from.
func (r *rewriting) theyPush(from string, who workspace.Author, msg string) {
	r.t.Helper()
	work := r.t.TempDir()
	wr, err := git.PlainClone(work, false, &git.CloneOptions{URL: r.origin, ReferenceName: plumbing.ReferenceName(from)})
	if err != nil {
		r.t.Fatal(err)
	}
	h := commitAs(r.t, work, msg, who)
	if err := wr.Storer.SetReference(plumbing.NewHashReference("refs/heads/out", h)); err != nil {
		r.t.Fatal(err)
	}
	if err := wr.Push(&git.PushOptions{RemoteName: "origin", RefSpecs: []config.RefSpec{"refs/heads/out:refs/heads/feature"}}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rewriting) tip(ref string) plumbing.Hash {
	r.t.Helper()
	repo, err := git.PlainOpen(r.origin)
	if err != nil {
		r.t.Fatal(err)
	}
	h, err := repo.Reference(plumbing.ReferenceName(ref), true)
	if err != nil {
		r.t.Fatal(err)
	}
	return h.Hash()
}

// reset puts the task's checkout at a commit, as the start of a rebase does.
func (r *rewriting) reset(to plumbing.Hash) {
	r.t.Helper()
	repo, err := git.PlainOpen(r.dir)
	if err != nil {
		r.t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		r.t.Fatal(err)
	}
	if err := wt.Reset(&git.ResetOptions{Commit: to, Mode: git.HardReset}); err != nil {
		r.t.Fatal(err)
	}
}

// rewrite commits in the checkout as a rebase does: the author kept, the committer this checkout's.
func (r *rewriting) rewrite(author workspace.Author, msg string) {
	r.t.Helper()
	repo, err := git.PlainOpen(r.dir)
	if err != nil {
		r.t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.dir, "f-"+time.Now().Format("150405.000000000")), []byte(msg), 0o644); err != nil {
		r.t.Fatal(err)
	}
	if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		r.t.Fatal(err)
	}
	me := workspace.RunnerAuthor
	if _, err := wt.Commit(msg, &git.CommitOptions{
		Author:    &object.Signature{Name: author.Name, Email: author.Email, When: time.Now()},
		Committer: &object.Signature{Name: me.Name, Email: me.Email, When: time.Now()},
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rewriting) push(force string) Reply {
	r.t.Helper()
	rep, err := r.cl.Ask(Request{Op: "push", Fields: map[string]string{"repo": "svc", "branch": "feature", "force": force}})
	if err != nil {
		r.t.Fatal(err)
	}
	return rep
}

// A fix folded into somebody's commit leaves them its author, and the commit after it, rebased,
// too. The committer is the task's identity, and the trailers are its own.
func TestARewriteKeepsWhoWroteTheCommit(t *testing.T) {
	r := openRewriting(t)
	r.reset(r.base)
	r.rewrite(ana, "first, fixed"+theTrailers)
	r.rewrite(ana, "second"+theTrailers)
	if rep := r.push("false"); rep.OK {
		t.Fatalf("a rewrite that did not say so landed: %+v", rep)
	}
	if rep := r.push("true"); !rep.OK {
		t.Fatalf("the rewrite: %+v", rep)
	}
	repo, _ := git.PlainOpen(r.origin)
	c, err := repo.CommitObject(r.tip("refs/heads/feature"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Author.Email != ana.Email || c.Committer.Email != workspace.RunnerAuthor.Email {
		t.Errorf("the tip is authored by %s and committed by %s", c.Author.Email, c.Committer.Email)
	}

	// And again, over what the task itself put there.
	r.reset(r.base)
	r.rewrite(ana, "both in one"+theTrailers)
	if rep := r.push("true"); !rep.OK {
		t.Fatalf("a second rewrite, over the task's own: %+v", rep)
	}
}

// A commit beneath the rewritten one is as it was, so it needs no trailers: it is not the task's.
func TestARewriteLeavesWhatIsBeneathItAlone(t *testing.T) {
	r := openRewriting(t)
	r.reset(r.first)
	r.rewrite(ana, "second, fixed"+theTrailers)
	if rep := r.push("true"); !rep.OK {
		t.Fatalf("a rewrite of the last commit only: %+v", rep)
	}
}

// The author kept is one whose commit is replaced, and the trailers and the committer are not
// given up with it.
func TestARewriteMayNotNameAnybodyElse(t *testing.T) {
	for name, c := range map[string]struct {
		onto   func(r *rewriting) plumbing.Hash
		author workspace.Author
		msg    string
		says   string
	}{
		"somebody with no commit there":                 {func(r *rewriting) plumbing.Hash { return r.base }, bo, "x" + theTrailers, "author Bo <bo@example.com>"},
		"no trailers":                                   {func(r *rewriting) plumbing.Hash { return r.base }, ana, "x", "Viff-Task: t1"},
		"on top of her commits, which replaces nothing": {func(r *rewriting) plumbing.Hash { return r.second }, ana, "x" + theTrailers, "author Ana <ana@example.com>"},
	} {
		t.Run(name, func(t *testing.T) {
			r := openRewriting(t)
			r.reset(c.onto(r))
			r.rewrite(c.author, c.msg)
			if rep := r.push("true"); !strings.Contains(rep.Refused, c.says) {
				t.Errorf("%+v, want a refusal saying %q", rep, c.says)
			}
			if got := r.tip("refs/heads/feature"); got != r.second {
				t.Errorf("the branch moved to %s", got)
			}
		})
	}
}

// What somebody pushed while the task worked is not overwritten. Once the task has fetched it, the
// work redone on top of it lands.
func TestARewriteOfABranchThatMovedIsRefused(t *testing.T) {
	r := openRewriting(t)
	r.reset(r.base)
	r.rewrite(ana, "first, fixed"+theTrailers)
	r.theyPush("refs/heads/feature", bo, "third")
	third := r.tip("refs/heads/feature")
	if rep := r.push("true"); !strings.Contains(rep.Refused, "somebody moved it since") {
		t.Fatalf("a rewrite of a branch that moved: %+v", rep)
	}
	if got := r.tip("refs/heads/feature"); got != third {
		t.Fatalf("the branch moved to %s", got)
	}

	if rep, err := r.cl.Ask(Request{Op: "fetch", Fields: map[string]string{"repo": "svc"}}); err != nil || !rep.OK {
		t.Fatalf("the fetch: %+v %v", rep, err)
	}
	r.rewrite(ana, "second"+theTrailers)
	r.rewrite(bo, "third"+theTrailers)
	if rep := r.push("true"); !rep.OK {
		t.Fatalf("the work redone with what was pushed: %+v", rep)
	}
}

// A branch the checkout never had is not rewritten on the push's word alone.
func TestARewriteOfABranchNeverFetchedIsRefused(t *testing.T) {
	r := openRewriting(t)
	repo, _ := git.PlainOpen(r.origin)
	if err := repo.Storer.SetReference(plumbing.NewHashReference("refs/heads/later", r.second)); err != nil {
		t.Fatal(err)
	}
	r.rewrite(workspace.RunnerAuthor, "work"+theTrailers)
	rep, err := r.cl.Ask(Request{Op: "push", Fields: map[string]string{"repo": "svc", "branch": "later", "force": "true"}})
	if err != nil || !strings.Contains(rep.Refused, "has never had") {
		t.Fatalf("%+v %v", rep, err)
	}
}
