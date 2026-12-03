package github_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	viffio "go.viff.dev/viff/pkg/io"
	"go.viff.dev/viff/pkg/io/github"
)

func newSource(t *testing.T, f *fakeGitHub, cfg github.Config) *github.GitHub {
	t.Helper()
	cfg.Token = "test-token"
	cfg.Base = f.serve(t)
	src, err := github.New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("github.New: %v", err)
	}
	return src
}

func payloads(rn viffio.Reflection) map[string]entity.Obj {
	out := map[string]entity.Obj{}
	for _, e := range rn.Entities {
		out[e.Ref.String()] = entity.ToObj(e.Payload)
	}
	return out
}

// THE MASS-DELETION TEST, and the reason it is first in this file as well as first in the plan.
//
// A targeted pass answers about one item. If it declared the live cover — `{repo, state: open}`
// — while carrying that one entity, converge would tombstone every other open issue in the
// repository: the cover says the answer is complete for the open set, and the answer holds one
// of them. That is the single mistake in this connector that destroys a slice, and it is
// reachable from an ordinary webhook delivery, so it is pinned rather than reasoned about.
func TestATargetedPassCoversOneItemAndNothingElse(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.issue(1, "first", "open", "2026-01-01T00:00:00Z")
	r.issue(2, "second", "open", "2026-01-02T00:00:00Z")
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})

	rn, err := src.Reflect(context.Background(), src.ItemRef("issue", "acme/app", 2))
	if err != nil {
		t.Fatal(err)
	}
	if len(rn.Entities) != 1 || rn.Entities[0].Ref != src.ItemRef("issue", "acme/app", 2) {
		t.Fatalf("a targeted pass answered with %d entities: %v", len(rn.Entities), payloads(rn))
	}
	if len(rn.Covers) != 1 {
		t.Fatalf("a targeted pass covers %d patterns, want exactly one", len(rn.Covers))
	}
	c := rn.Covers[0]
	// The cover must name the ITEM. A cover over the open set, or over the repo, is the
	// mass-deletion bug — so this is asserted by what the cover does rather than by its shape:
	// it must not match the issue this pass said nothing about.
	other := entity.Entity{
		Ref:     entity.RefAt("github", "acme", "app", "issue", "1"),
		Payload: entity.Obj{"repo": "acme/app", "number": 1, "state": "open"}.Payload(),
	}
	if c.MatchEntity(other) {
		t.Fatalf("a pass about #2 covers #1, so converge would tombstone it: %v",
			entity.ToObj(c.Predicate))
	}
	self := entity.Entity{
		Ref:     entity.RefAt("github", "acme", "app", "issue", "2"),
		Payload: entity.Obj{"repo": "acme/app", "number": 2, "state": "open"}.Payload(),
	}
	if !c.MatchEntity(self) {
		t.Fatalf("a pass about #2 does not cover #2, so a deleted issue would stand forever: %v",
			entity.ToObj(c.Predicate))
	}
}

// And the other half of the same rule: an item GitHub no longer has is covered and absent,
// which is what tombstones it. A targeted pass that answered with no cover at all would leave a
// deleted issue standing forever.
func TestATargetedPassTombstonesAnItemThatIsGone(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.issue(1, "first", "open", "2026-01-01T00:00:00Z")
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})
	r.remove(1)

	rn, err := src.Reflect(context.Background(), src.ItemRef("issue", "acme/app", 1))
	if err != nil {
		t.Fatalf("a deleted item should be an answer, not an error: %v", err)
	}
	if len(rn.Entities) != 0 {
		t.Fatalf("an item that is gone was answered with %v", payloads(rn))
	}
	if len(rn.Covers) != 1 {
		t.Fatal("an item that is gone must still be COVERED, or nothing tombstones it")
	}
}

// A pass that changes nothing writes nothing, which is the rule every payload in this connector
// is shaped by. converge compares the answer against the store, so a list in whatever order the
// API returned it — or anything derived from the time of the read — makes every entity differ on
// every pass: the whole slice rewritten every minute, every trigger over it fired, and
// lastReflect stamped forever.
//
// Driven through a real converge rather than by comparing two Reflections, because it is
// converge's comparison that decides, and this is the one test that would catch a payload that
// looks stable and is not.
func TestASecondPassOverUnchangedDataWritesNothing(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	i := r.issue(1, "first", "open", "2026-01-01T00:00:00Z")
	i.labels = []string{"sdlc", "api", "bug"} // unsorted on purpose
	p := r.pr(2, "a change", "open", "2026-01-02T00:00:00Z", "cafe1234")
	p.labels = []string{"review", "api"}
	r.issue(3, "done", "closed", "2026-01-03T00:00:00Z")
	r.run(4, "ci", "completed", "success", "cafe1234")
	r.discussion(5, "a question", false, "2026-01-04T00:00:00Z")
	r.comment(6, 1, "a comment", false, "2026-01-05T00:00:00Z")
	r.comment(7, 2, "a review comment", true, "2026-01-06T00:00:00Z")

	store := entitytest.Store(t)
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})
	rf := viffio.NewReflector(src, store, 0)

	wrote := func() int {
		n := -1
		rf.OnPass(func(pass viffio.Pass) {
			if pass.Err != nil {
				t.Fatalf("pass: %v", pass.Err)
			}
			n = pass.Wrote
		})
		if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if first := wrote(); first == 0 {
		t.Fatal("the first pass wrote nothing")
	}
	if second := wrote(); second != 0 {
		t.Fatalf("a second pass over unchanged data wrote %d — a payload is not stable", second)
	}
	// And the labels are sorted, which is what makes that true rather than lucky.
	got := entity.Strs(mustGet(t, store, entity.RefAt("github", "acme", "app", "issue", "1")), "labels")
	if len(got) != 3 || got[0] != "api" || got[1] != "bug" || got[2] != "sdlc" {
		t.Fatalf("labels = %v, want them sorted so a re-read is not a change", got)
	}
}

// The live set is covered as complete, so a partial list under it tombstones what it merely
// failed to read. -max-open is therefore an error rather than a truncation — and the pass fails
// with nothing written rather than half-answering.
func TestMaxOpenIsAnErrorNotATruncation(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	for n := 1; n <= 5; n++ {
		r.issue(n, "issue", "open", "2026-01-01T00:00:00Z")
	}
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}, MaxOpen: 3})

	_, err := src.Reflect(context.Background(), entity.Ref{})
	if err == nil {
		t.Fatal("a repository past -max-open should fail the pass, not answer partially")
	}
	for _, want := range []string{"complete", "max-open"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not mention %q: %v", want, err)
		}
	}
}

// GitHub returns pull requests from the issues endpoint, distinguished only by a `pull_request`
// key. Reflecting them as issues would put one thing under two kinds sharing a number, and would
// make "every open issue" a question that quietly includes review traffic.
func TestAPullRequestNeverAppearsAsAnIssue(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.issue(1, "a real issue", "open", "2026-01-01T00:00:00Z")
	r.pr(2, "a proposal", "open", "2026-01-02T00:00:00Z", "cafe1234")
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})

	rn, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	got := payloads(rn)
	if got[`github.acme.app.issue."2"`] != nil {
		t.Fatal("a pull request was reflected as an issue")
	}
	if got[`github.acme.app.pr."2"`] == nil {
		t.Fatalf("the pull request is missing: %v", got)
	}
	if got[`github.acme.app.issue."1"`] == nil {
		t.Fatalf("the issue is missing: %v", got)
	}
	// The join to a git source is the head sha, which is what makes "the commit this proposes"
	// a field read rather than a key anybody minted.
	if sha := entity.Str(rn.Entities[len(rn.Entities)-1].Payload, "headSha"); sha == "" {
		if got[`github.acme.app.pr."2"`]["headSha"] != "cafe1234" {
			t.Fatalf("a pull request carries no headSha: %v", got[`github.acme.app.pr."2"`])
		}
	}
	// A targeted pass at the issue number of a pull request writes nothing under the issue
	// kind, and still covers it — so an issue that became a PR is tombstoned rather than left.
	one, err := src.Reflect(context.Background(), src.ItemRef("issue", "acme/app", 2))
	if err != nil {
		t.Fatal(err)
	}
	if len(one.Entities) != 0 {
		t.Fatalf("a targeted issue pass answered for a pull request: %v", payloads(one))
	}
}

// An item that closes appears in the settled half carrying its new state, and leaves when
// enough newer ones have closed. Both halves are covered or neither works: covering only the
// live set leaves a husk per item ever closed, and covering the repo whole would tombstone the
// back catalogue on the first pass.
func TestAClosedItemIsWindowedAndAgesOut(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.issue(1, "still open", "open", "2026-01-01T00:00:00Z")
	r.issue(2, "just closed", "closed", "2026-01-02T00:00:00Z")
	store := entitytest.Store(t)
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}, Settled: 1})
	rf := viffio.NewReflector(src, store, 0)
	pass := func() {
		if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
			t.Fatal(err)
		}
	}
	pass()

	closed := entity.RefAt("github", "acme", "app", "issue", "2")
	if entity.Str(mustGet(t, store, closed), "state") != "closed" {
		t.Fatal("a closed issue is not in the settled half")
	}

	// A newer closure pushes it out of a window of one.
	r.issue(3, "closed later", "closed", "2026-01-03T00:00:00Z")
	pass()
	if _, ok, _ := store.Get(closed); ok {
		t.Fatal("an item that fell out of the settled window was not tombstoned")
	}
	if _, ok, _ := store.Get(entity.RefAt("github", "acme", "app", "issue", "3")); !ok {
		t.Fatal("the newer closure is missing")
	}
	// And the open one is untouched by any of it.
	if _, ok, _ := store.Get(entity.RefAt("github", "acme", "app", "issue", "1")); !ok {
		t.Fatal("the settled window reached an open issue")
	}
}

// Conditional requests are in this connector from the first commit rather than as a later
// optimisation, because at six requests per repository per pass a personal token is spent
// around a dozen repositories and a 304 does not count against the limit.
func TestASecondPassAsksConditionallyAndIsAnsweredFromTheCache(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.issue(1, "first", "open", "2026-01-01T00:00:00Z")
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})

	if _, err := src.Reflect(context.Background(), entity.Ref{}); err != nil {
		t.Fatal(err)
	}
	_, before := f.counts()
	rn, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	_, after := f.counts()
	if after <= before {
		t.Fatal("a second pass asked unconditionally: no request was answered 304")
	}
	// And the answer is the same one, decoded from the cached body rather than lost.
	if payloads(rn)[`github.acme.app.issue."1"`] == nil {
		t.Fatalf("a 304 lost the answer: %v", payloads(rn))
	}
}

// The system is the operator's to choose, because more than one of these gets deployed and the
// partition between them is drawn by whoever runs them. Everything a source writes and claims
// is spelled from it.
func TestTheSystemIsTheOperatorsToChoose(t *testing.T) {
	f := newFake()
	f.repo("acme/app").issue(1, "first", "open", "2026-01-01T00:00:00Z")
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}, Root: "github-internal"})

	if src.Root() != "github-internal" {
		t.Fatalf("Root() = %q", src.Root())
	}
	rn, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range rn.Entities {
		if !e.Ref.Under("github-internal") {
			t.Fatalf("an entity outside the chosen system: %s", e.Ref)
		}
	}
	for _, c := range rn.Covers {
		if lit, _ := entity.PathLiteral(c.Path[0]); lit != "github-internal" {
			t.Fatalf("a cover outside the chosen system: %+v", c)
		}
	}
	for _, o := range viffio.Describe(src).Owns {
		if !strings.HasPrefix(o.At, "github-internal.") {
			t.Fatalf("a claim outside the chosen system: %s", o.At)
		}
	}
	// Two systems are disjoint on the first segment, which is the whole reason this is a flag:
	// a deployer who wants no coordination owes nobody a disjointness proof.
	other := newSource(t, f, github.Config{Repos: []string{"acme/app"}})
	ok, err := viffio.Disjoint(viffio.Describe(src).Owns, viffio.Describe(other).Owns)
	if err != nil || !ok {
		t.Fatalf("two systems were not provably disjoint: ok=%v err=%v", ok, err)
	}
}

// The claim a source declares has to be the claim its reflection actually writes under, or the
// install proves something about a slice nobody touches — and it must not reach past the
// repositories the connector reflects, or it refuses a neighbour over entities nobody is writing.
func TestOwnsCoversWhatItReflectsAndNoMore(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.issue(1, "first", "open", "2026-01-01T00:00:00Z")
	r.pr(2, "a change", "open", "2026-01-02T00:00:00Z", "cafe1234")
	r.run(7, "ci", "completed", "success", "cafe1234")
	f.repo("acme/other")
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})

	claims, err := viffio.ParseOwns(viffio.Describe(src).Owns)
	if err != nil {
		t.Fatalf("github declares a claim that does not parse: %v", err)
	}
	rn, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range rn.Entities {
		places := viffio.Claimed(claims, e.Ref)
		if len(places) != 1 || places[0].Ref != e.Ref {
			t.Fatalf("%s is reflected; Claimed = %v, want the whole entity", e.Ref, places)
		}
	}
	// Not a neighbour's: another repository is another place, in the same organisation or not.
	for _, ref := range []entity.Ref{
		entity.RefAt("github", "acme", "other", "issue", "1"),
		entity.RefAt("github", "acme", "other", "repo"),
		entity.RefAt("github", "other", "app", "issue", "1"),
	} {
		if places := viffio.Claimed(claims, ref); len(places) != 0 {
			t.Fatalf("%s is claimed but not written: %v", ref, places)
		}
	}
	// Two repositories are two places, so their claims are apart with nothing else said.
	two := newSource(t, f, github.Config{Repos: []string{"acme/other"}})
	ok, err := viffio.Disjoint(viffio.Describe(src).Owns, viffio.Describe(two).Owns)
	if err != nil || !ok {
		t.Fatalf("two repositories were not provably disjoint: ok=%v err=%v", ok, err)
	}
}

// The repository entity is here rather than in a later step because it is what makes a
// github-only deployment useful standing alone: the default branch and where it points is the
// git-shaped fact most charters want, and it costs one un-paginated call where taking it from
// git costs a deployed mirror.
func TestTheRepoCarriesTheDefaultBranchAndTheJoin(t *testing.T) {
	f := newFake()
	f.repo("acme/app")
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})

	rn, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	got := payloads(rn)["github.acme.app.repo"]
	if got == nil {
		t.Fatalf("no repo entity: %v", payloads(rn))
	}
	if got["defaultBranch"] != "main" || got["defaultBranchSha"] != "aaaa1111" {
		t.Fatalf("the repo does not say where main is: %v", got)
	}
	// cloneUrl is the join to a git source, whose repo id is the operator's and so lines up
	// with nothing. It is not decoration.
	if got["cloneUrl"] != "https://github.com/acme/app.git" {
		t.Fatalf("the repo carries no cloneUrl: %v", got)
	}
}

// An unborn default branch is a fact about the repository, not a failure to read it: the entity
// is written without a sha rather than the pass failing.
func TestAnUnbornDefaultBranchIsNotAFailedPass(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.sha = ""
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})

	rn, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatalf("an unborn branch failed the pass: %v", err)
	}
	got := payloads(rn)["github.acme.app.repo"]
	if got == nil || got["defaultBranchSha"] != nil {
		t.Fatalf("repo = %v, want no sha and no failure", got)
	}
}

// A bad token is a task that does not start, in front of whoever just deployed it, rather than
// a source that installs clean and writes a failure into lastError once a minute forever.
func TestABadCredentialFailsAtStartup(t *testing.T) {
	f := newFake()
	f.repo("acme/app")
	_, err := github.New(context.Background(), github.Config{
		Token: "wrong", Base: f.serve(t), Repos: []string{"acme/app"},
	})
	if err == nil {
		t.Fatal("a bad token should fail New, not the first reflect")
	}
	// And a repository the credential cannot see is the same kind of answer.
	_, err = github.New(context.Background(), github.Config{
		Token: "test-token", Base: f.serve(t), Repos: []string{"acme/missing"},
	})
	if err == nil {
		t.Fatal("a repository that is not there should fail New")
	}
}

// A ref this source does not reflect answers with NO covers, which claims nothing and so
// tombstones nothing — the honest answer about somebody else's slice.
func TestAnotherSourcesSliceIsAnsweredWithNothing(t *testing.T) {
	f := newFake()
	f.repo("acme/app")
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})

	for _, ref := range []entity.Ref{
		entity.RefAt("github", "other", "app", "repo"),
		entity.RefAt("github", "other", "app", "issue", "1"),
		entity.RefAt("linear", "issue", "ENG-1"),
	} {
		rn, err := src.Reflect(context.Background(), ref)
		if err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		if len(rn.Covers) != 0 || len(rn.Entities) != 0 {
			t.Fatalf("%s answered %d covers and %d entities, want nothing",
				ref, len(rn.Covers), len(rn.Entities))
		}
	}
}

func mustGet(t *testing.T, s entity.Store, r entity.Ref) entity.Payload {
	t.Helper()
	e, ok, err := s.Get(r)
	if err != nil || !ok {
		t.Fatalf("get %s: ok=%v err=%v", r, ok, err)
	}
	return e.Payload
}

// Runs are a WINDOW and nothing else: the last `-runs` created are kept and what falls out is
// tombstoned. Slack's messages rather than issues' two halves — a completed run is never
// interesting again, and an unbounded stream of them is the warehouse a source is not meant to
// be.
func TestTheRunWindowSlidesAndTombstones(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.run(1, "ci", "completed", "success", "aaaa")
	r.run(2, "ci", "completed", "failure", "bbbb")
	store := entitytest.Store(t)
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}, Runs: 2})
	rf := viffio.NewReflector(src, store, 0)
	pass := func() {
		if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	if got := entity.Str(mustGet(t, store, src.RunRef("acme/app", 2)), "conclusion"); got != "failure" {
		t.Fatalf("run 2 conclusion = %q", got)
	}

	r.run(3, "ci", "completed", "success", "cccc")
	pass()
	if _, ok, _ := store.Get(src.RunRef("acme/app", 1)); ok {
		t.Fatal("a run that fell out of the window was not tombstoned")
	}
	for _, id := range []int64{2, 3} {
		if _, ok, _ := store.Get(src.RunRef("acme/app", id)); !ok {
			t.Fatalf("run %d is missing from the window", id)
		}
	}
}

// The raggedness the window costs, asserted rather than left to be discovered: a run still in
// flight when more than `-runs` newer ones have been created falls out and is tombstoned, so a
// charter waiting on its conclusion never sees one.
//
// It is here because it cannot be designed away with the API GitHub offers — the runs listing
// has no ordering of its own and its `status` filter takes a single value, so there is no read
// that returns "everything not finished", and an enumeration of statuses would leave whatever
// GitHub adds next uncovered and standing forever. This is Slack's aged-out thread parent, and
// the lever is the same: `-runs` wants to be comfortably more than a repository creates while
// its longest job runs.
func TestALongRunningRunFallsOutOfASmallWindow(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.run(1, "nightly", "in_progress", "", "aaaa") // still going
	store := entitytest.Store(t)
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}, Runs: 1})
	rf := viffio.NewReflector(src, store, 0)
	pass := func() {
		if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	if got := entity.Str(mustGet(t, store, src.RunRef("acme/app", 1)), "status"); got != "in_progress" {
		t.Fatalf("the in-flight run = %q", got)
	}
	r.run(2, "ci", "completed", "success", "bbbb")
	pass()
	if _, ok, _ := store.Get(src.RunRef("acme/app", 1)); ok {
		t.Skip("the window now keeps in-flight runs; this raggedness is fixed and the note wants updating")
	}
	// Documented, not desired. A larger window is the whole of the mitigation.
	src2 := newSource(t, f, github.Config{Repos: []string{"acme/app"}, Runs: 10})
	rn, err := src2.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if payloads(rn)[`github.acme.app.run."1"`] == nil {
		t.Fatal("a larger window does not keep the in-flight run, so the lever does not work")
	}
}

// CI state lands on the pull request as a field, and costs no request: it is derived from the
// runs already read, by head sha. Asking GitHub per pull request would cost one call each and
// put the budget somewhere it does not belong.
func TestTheCheckStateLandsOnThePullRequest(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.pr(1, "a change", "open", "2026-01-01T00:00:00Z", "cafe1234")
	r.run(10, "ci", "completed", "failure", "cafe1234")
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})

	got := func() entity.Obj {
		rn, err := src.Reflect(context.Background(), entity.Ref{})
		if err != nil {
			t.Fatal(err)
		}
		return payloads(rn)[`github.acme.app.pr."1"`]
	}
	if c := got()["checks"]; c != "failure" {
		t.Fatalf("the PR's checks = %v, want the run's conclusion", c)
	}
	// A re-run over the same sha is a newer run, and its answer is the current one.
	r.run(11, "ci", "completed", "success", "cafe1234")
	if c := got()["checks"]; c != "success" {
		t.Fatalf("after a re-run the PR's checks = %v, want the newest run's answer", c)
	}
	// A run still going says so rather than saying nothing.
	r.run(12, "ci", "in_progress", "", "cafe1234")
	if c := got()["checks"]; c != "in_progress" {
		t.Fatalf("while CI runs the PR's checks = %v", c)
	}
	// A pass about the pull request alone, or about a comment on it, writes the pull request
	// too, and a write replaces the record: each carries the check state a repository pass does,
	// or the field would go until the next one.
	r.comment(900, 1, "a comment", false, "2026-01-02T00:00:00Z")
	whole := got()
	for _, ref := range []entity.Ref{src.ItemRef("pr", "acme/app", 1), src.CommentRef("acme/app", 1, 900)} {
		one, err := src.Reflect(context.Background(), ref)
		if err != nil {
			t.Fatal(err)
		}
		if pr := payloads(one)[`github.acme.app.pr."1"`]; pr == nil || !entity.Equal(pr.Payload(), whole.Payload()) {
			t.Fatalf("a pass about %s has the pull request as\n  %v\nand a repository pass as\n  %v", ref, pr, whole)
		}
	}
	// And no check entities were invented to carry any of it.
	rn, _ := src.Reflect(context.Background(), entity.Ref{})
	for _, e := range rn.Entities {
		if segs := e.Ref.Segs(); len(segs) > 3 && (segs[3] == "check" || segs[3] == "checkRun") {
			t.Fatalf("a check kind appeared: %s", e.Ref)
		}
	}
}

// A pull request whose head has no run in the window carries no `checks` field — absent rather
// than wrong, which is the difference between "CI has not spoken about this" and "CI passed".
func TestAPullRequestWithNoRunCarriesNoCheckState(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.pr(1, "a change", "open", "2026-01-01T00:00:00Z", "cafe1234")
	r.run(10, "ci", "completed", "success", "0000other")
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})

	rn, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := payloads(rn)[`github.acme.app.pr."1"`]["checks"]; ok {
		t.Fatalf("a PR with no run of its own carries checks = %v", c)
	}
}

// Discussions have their own number space, so `github.org.repo.issue."1"` and
// `github.org.repo.discussion."1"` are different things carrying the same number. That is fine —
// the kind is a level of the address — and worth pinning because `#1` alone reads like an identifier
// and is not one.
func TestADiscussionDoesNotCollideWithAnIssue(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.issue(1, "an issue", "open", "2026-01-01T00:00:00Z")
	r.discussion(1, "a discussion", false, "2026-01-02T00:00:00Z")
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})

	rn, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	got := payloads(rn)
	if got[`github.acme.app.issue."1"`]["title"] != "an issue" {
		t.Fatalf("the issue is wrong: %v", got[`github.acme.app.issue."1"`])
	}
	if got[`github.acme.app.discussion."1"`]["title"] != "a discussion" {
		t.Fatalf("the discussion is wrong: %v", got[`github.acme.app.discussion."1"`])
	}
}

// THE ASYMMETRY THIS STEP EXISTS FOR. A repository with Discussions turned off answers with an
// empty connection, exactly as one with no discussions does — so a source that took the list at
// face value would tombstone every discussion the repository had, the day somebody switched the
// feature off. It says nothing instead: the covers are dropped AND the entities with them, so
// whatever is standing stays.
//
// The issues get no such treatment, and that difference is the whole of what Covers is for.
func TestDiscussionsTurnedOffLeaveWhatIsStandingAlone(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.issue(1, "an issue", "open", "2026-01-01T00:00:00Z")
	r.discussion(9, "a discussion", false, "2026-01-02T00:00:00Z")
	store := entitytest.Store(t)
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})
	rf := viffio.NewReflector(src, store, 0)
	pass := func() {
		if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
			t.Fatalf("a repository without discussions should still reflect: %v", err)
		}
	}
	pass()
	disc := entity.RefAt("github", "acme", "app", "discussion", "9")
	if _, ok, _ := store.Get(disc); !ok {
		t.Fatal("the discussion was not reflected in the first place")
	}

	// Somebody turns the feature off.
	r.discussionsOff = true
	pass()
	if _, ok, _ := store.Get(disc); !ok {
		t.Fatal("discussions turned off deleted what was already reflected")
	}
	// And the rest of the repository still reflects, which is the other half: a pass that can
	// say nothing about discussions still has everything else to say.
	if _, ok, _ := store.Get(entity.RefAt("github", "acme", "app", "issue", "1")); !ok {
		t.Fatal("a repository with discussions off stopped reflecting its issues")
	}
}

// The same asymmetry for the other way a discussions read can decline: GraphQL answers HTTP 200
// with an errors array, which a client that checked only the status would read as a repository
// with no discussions in it — and an empty answer under a cover is an instruction to tombstone
// everything beneath it. source/linear/api.go names this trap first; this is the second
// connector to meet it.
func TestAGraphQLRefusalIsNotAnEmptyAnswer(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.issue(1, "an issue", "open", "2026-01-01T00:00:00Z")
	r.discussion(9, "a discussion", false, "2026-01-02T00:00:00Z")
	store := entitytest.Store(t)
	var logged []string
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"},
		Log: func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }})
	rf := viffio.NewReflector(src, store, 0)
	if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
		t.Fatal(err)
	}
	disc := entity.RefAt("github", "acme", "app", "discussion", "9")
	if _, ok, _ := store.Get(disc); !ok {
		t.Fatal("the discussion was not reflected in the first place")
	}

	r.graphqlError = "Resource not accessible by integration"
	if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
		t.Fatalf("a refused discussions read should not fail the pass: %v", err)
	}
	if _, ok, _ := store.Get(disc); !ok {
		t.Fatal("a GraphQL refusal was read as an empty answer and deleted the discussion")
	}
	// AND IT SAYS WHY, which is the half the entity surviving does not prove. With `errors`
	// unchecked the request still fails safe — `data` is null, so hasDiscussionsEnabled reads
	// false and the covers drop — but the operator is told the feature is switched off when
	// their token is the problem. Found by removing the check and watching this test pass
	// anyway, which is what the message assertion is for.
	if !strings.Contains(strings.Join(logged, "\n"), "Resource not accessible") {
		t.Fatalf("the refusal was not reported as one: %v", logged)
	}
}

// A discussion that closes appears in the settled half carrying its new state, and leaves when
// enough newer ones have closed — the same two-cover shape as an issue, since it is the same
// shape of thing.
func TestAClosedDiscussionIsWindowed(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.discussion(1, "still open", false, "2026-01-01T00:00:00Z")
	r.discussion(2, "answered", true, "2026-01-02T00:00:00Z")
	store := entitytest.Store(t)
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}, Settled: 1})
	rf := viffio.NewReflector(src, store, 0)
	pass := func() {
		if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	closed := entity.RefAt("github", "acme", "app", "discussion", "2")
	if entity.Str(mustGet(t, store, closed), "state") != "closed" {
		t.Fatal("a closed discussion is not in the settled half")
	}
	r.discussion(3, "closed later", true, "2026-01-03T00:00:00Z")
	pass()
	if _, ok, _ := store.Get(closed); ok {
		t.Fatal("a discussion that fell out of the settled window was not tombstoned")
	}
	if _, ok, _ := store.Get(entity.RefAt("github", "acme", "app", "discussion", "1")); !ok {
		t.Fatal("the settled window reached an open discussion")
	}
}

// ── the budget ───────────────────────────────────────────────────────────────

// THE THRESHOLDS, NAMED BEFORE THE NUMBERS ARE READ, because one chosen after seeing the data is
// not a threshold. A personal token has 5,000 requests an hour and viff resyncs every minute,
// so 60 passes an hour share that: about 83 chargeable requests per pass across every repository
// a deployment reflects.
//
//   - A WARM pass — nothing changed since the last one — must cost at most 3 chargeable
//     requests per repository. GitHub does not count a 304 against the primary limit, and the
//     whole reason conditional requests were built in at step 1 rather than bolted on at this
//     one is that a quiet repository should cost nearly nothing. Anything above this means an
//     endpoint is not caching and the arithmetic in the note collapses.
//   - A COLD pass — the first one, or after a restart — must cost at most 12. It happens once,
//     and it is what a cache costs to fill.
//
// Below those, the note's ~20 repositories per token stands; above them it does not, and GitHub
// App auth stops being deferred and becomes the next piece of work.
const (
	warmBudgetPerRepo = 3
	coldBudgetPerRepo = 12
)

// TestTheBudgetAPassCosts measures what a pass spends, warm and cold, and holds it to the
// thresholds above.
//
// It counts CHARGEABLE requests — issued less those answered 304 — because that is what the rate
// limit counts and what decides how many repositories a token covers. Requests issued is the
// wrong number to optimise: a pass that asks ten times and is answered 304 ten times has spent
// nothing.
func TestTheBudgetAPassCosts(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.issue(1, "an issue", "open", "2026-01-01T00:00:00Z")
	r.pr(2, "a change", "open", "2026-01-02T00:00:00Z", "cafe1234")
	r.run(3, "ci", "completed", "success", "cafe1234")
	r.discussion(4, "a question", false, "2026-01-03T00:00:00Z")

	// The credential check at startup fills part of the cache, so the cold pass is measured
	// from a source that has just been built — which is what a restart looks like.
	before, beforeNM := f.counts()
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})
	if _, err := src.Reflect(context.Background(), entity.Ref{}); err != nil {
		t.Fatal(err)
	}
	after, afterNM := f.counts()
	cold := (after - before) - (afterNM - beforeNM)

	before, beforeNM = after, afterNM
	if _, err := src.Reflect(context.Background(), entity.Ref{}); err != nil {
		t.Fatal(err)
	}
	after, afterNM = f.counts()
	warm := (after - before) - (afterNM - beforeNM)
	issued := after - before

	t.Logf("per repository per pass: cold %d chargeable; warm %d chargeable of %d issued",
		cold, warm, issued)
	t.Logf("at a one-minute resync that is %d chargeable an hour warm, so a 5,000/hour token "+
		"covers about %d repositories", warm*60, 5000/max(warm*60, 1))

	if cold > coldBudgetPerRepo {
		t.Fatalf("a cold pass costs %d chargeable requests, over the %d named above",
			cold, coldBudgetPerRepo)
	}
	if warm > warmBudgetPerRepo {
		t.Fatalf("a warm pass costs %d chargeable requests, over the %d named above — an "+
			"endpoint is not caching, and the note's arithmetic does not hold", warm, warmBudgetPerRepo)
	}
	if warm >= issued {
		t.Fatal("no request was answered 304, so nothing is being cached at all")
	}
}

// A warm pass answers what the cold one did. A cache that drifted from the truth would be worse
// than no cache: converge compares the answer against the store, so a stale 304 body is an
// entity quietly frozen at whatever it was.
func TestAWarmPassAnswersWhatTheColdOneDid(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.issue(1, "an issue", "open", "2026-01-01T00:00:00Z")
	r.pr(2, "a change", "open", "2026-01-02T00:00:00Z", "cafe1234")
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})

	first, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	a, b := payloads(first), payloads(second)
	if len(a) != len(b) {
		t.Fatalf("cold answered %d entities, warm answered %d", len(a), len(b))
	}
	for ref, want := range a {
		if !entity.Equal(want.Payload(), b[ref].Payload()) {
			t.Fatalf("%s differs between a cold and a warm pass:\n cold %v\n warm %v", ref, want, b[ref])
		}
	}

	// And a cold source reflecting the same fixture answers the same thing, which is what makes
	// losing the cache cost work rather than correctness.
	cold := newSource(t, f, github.Config{Repos: []string{"acme/app"}})
	third, err := cold.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	c := payloads(third)
	for ref, want := range a {
		if !entity.Equal(want.Payload(), c[ref].Payload()) {
			t.Fatalf("%s differs on a source with no cache:\n warm %v\n cold %v", ref, want, c[ref])
		}
	}
}

// A FAILURE IS NEVER CACHED, and never answered from the cache either. This is the law the whole
// seam turns on: an empty answer carrying covers is an instruction to tombstone everything under
// them, so a source that turned a bad minute into "the repository has no issues" would delete a
// slice — and one that cached that would keep deleting it.
func TestAFailureIsNotCachedAndDoesNotAnswerFromTheCache(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.issue(1, "an issue", "open", "2026-01-01T00:00:00Z")
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})
	if _, err := src.Reflect(context.Background(), entity.Ref{}); err != nil {
		t.Fatal(err)
	}

	// GitHub starts refusing. The pass fails rather than answering from what it holds.
	f.failWith = http.StatusForbidden
	if _, err := src.Reflect(context.Background(), entity.Ref{}); err == nil {
		t.Fatal("a refused pass answered anyway, from the cache")
	}

	// And the refusal left the cache alone: when GitHub recovers, the entity is still there.
	f.failWith = 0
	rn, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if payloads(rn)[`github.acme.app.issue."1"`] == nil {
		t.Fatalf("a failure poisoned the cache: %v", payloads(rn))
	}
}

// The lever the budget measurement turned up: discussions are the whole of a warm pass's cost,
// because they are GraphQL and a POST carries no ETag. Switching them off takes a quiet
// repository to nothing at all.
//
// And it must not read as "there are no discussions": a source saying nothing about them drops
// the covers with the entities, or turning this on would tombstone every discussion it had
// already reflected.
func TestSkippingDiscussionsCostsNothingAndDeletesNothing(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.issue(1, "an issue", "open", "2026-01-01T00:00:00Z")
	r.discussion(9, "a question", false, "2026-01-02T00:00:00Z")
	store := entitytest.Store(t)

	with := newSource(t, f, github.Config{Repos: []string{"acme/app"}})
	rf := viffio.NewReflector(with, store, 0)
	if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
		t.Fatal(err)
	}
	disc := entity.RefAt("github", "acme", "app", "discussion", "9")
	if _, ok, _ := store.Get(disc); !ok {
		t.Fatal("the discussion was not reflected in the first place")
	}

	// The operator switches them off, and what was reflected stays.
	without := newSource(t, f, github.Config{Repos: []string{"acme/app"}, SkipDiscussions: true})
	rf2 := viffio.NewReflector(without, store, 0)
	if err := rf2.Reconcile(context.Background(), entity.Ref{}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := store.Get(disc); !ok {
		t.Fatal("switching discussions off deleted what was already reflected")
	}

	// And a warm pass now costs nothing chargeable at all.
	if _, err := without.Reflect(context.Background(), entity.Ref{}); err != nil {
		t.Fatal(err)
	}
	before, beforeNM := f.counts()
	if _, err := without.Reflect(context.Background(), entity.Ref{}); err != nil {
		t.Fatal(err)
	}
	after, afterNM := f.counts()
	chargeable := (after - before) - (afterNM - beforeNM)
	t.Logf("warm pass with discussions off: %d chargeable of %d issued", chargeable, after-before)
	if chargeable != 0 {
		t.Fatalf("a warm pass with discussions off still costs %d chargeable requests", chargeable)
	}
}

// A source pointed at a system of its own writes, covers, claims AND HINTS there. The last is
// the one that is easy to miss: a delivery endpoint hinting `github.org.repo.issue."1"` reaches
// nothing when the source writes `github-internal.org.repo.issue."1"`, and the failure is silent — the hint 404s
// or lands on somebody else's registration, and only the resync converges.
func TestEverythingFollowsTheChosenSystemIncludingHints(t *testing.T) {
	f := newFake()
	f.repo("acme/app")
	h := &hinted{}
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}, Root: "gh-internal"})
	wh := src.Webhook(hookSecret, h.hint)

	post(t, wh, "issues", map[string]any{
		"repository": map[string]any{"full_name": "acme/app"},
		"issue":      map[string]any{"number": 42},
	})
	refs := h.only(t)
	if len(refs) != 1 || refs[0].String() != `gh-internal.acme.app.issue."42"` {
		t.Fatalf("a delivery hinted %v, want the source's own system", refs)
	}
}

// A FULL PASS AND A TARGETED PASS MUST AGREE ABOUT AN ENTITY, and this is the class of bug that
// makes them not: GitHub answers the same pull request from two endpoints with different field
// sets. The listing has no comment count; the single-pull read does. Carry it naively and a full
// pass writes the entity without it, a targeted pass writes it back with it, and every
// alternation is a write and a trigger firing — a rewrite storm with no upstream change at all.
//
// The no-op-pass test cannot catch this, because it only ever runs full passes. So the two are
// compared directly, and any field either path invents on its own fails here.
func TestAFullPassAndATargetedPassAgree(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	p := r.pr(7, "a change", "closed", "2026-01-01T00:00:00Z", "cafe1234")
	p.comments = 4
	// Unsorted on purpose, as the labels test's are: the payload's order is the source's
	// contract, so a re-read in GitHub's other order is not a change.
	p.reviewers = []string{"zed", "ana"}
	p.teams = []string{"platform", "infra"}
	i := r.issue(8, "an issue", "open", "2026-01-02T00:00:00Z")
	i.comments = 2
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})

	full, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	whole := payloads(full)

	for _, tc := range []struct{ kind, ref string }{
		{"pr", `github.acme.app.pr."7"`},
		{"issue", `github.acme.app.issue."8"`},
	} {
		num := 7
		if tc.kind == "issue" {
			num = 8
		}
		one, err := src.Reflect(context.Background(), src.ItemRef(tc.kind, "acme/app", num))
		if err != nil {
			t.Fatal(err)
		}
		got, want := payloads(one)[tc.ref], whole[tc.ref]
		if want == nil || got == nil {
			t.Fatalf("%s missing: full=%v targeted=%v", tc.ref, want, got)
		}
		if !entity.Equal(got.Payload(), want.Payload()) {
			t.Fatalf("%s differs between a full pass and a targeted one:\n  full     %v\n  targeted %v",
				tc.ref, want, got)
		}
	}
	// Whom a review waits on is on both passes, sorted, logins and slugs as GitHub names them.
	pr := whole[`github.acme.app.pr."7"`]
	if got := fmt.Sprint(pr["requestedReviewers"]); got != "[ana zed]" {
		t.Fatalf("requestedReviewers = %s, want [ana zed]", got)
	}
	if got := fmt.Sprint(pr["requestedTeams"]); got != "[infra platform]" {
		t.Fatalf("requestedTeams = %s, want [infra platform]", got)
	}
	// And a pull request carries no comment COUNT, which is what the two listings being
	// windowed separately made unsafe: a closed PR can sit inside the pulls window and past the
	// end of the issues one, and the count would read 0 there and flip as items updated. The
	// comments are entities instead, which is the better answer to what that field was for.
	if c, ok := whole[`github.acme.app.pr."7"`]["comments"]; ok {
		t.Fatalf("a pull request still carries a comment count: %v", c)
	}
}

// COMMENTS ARE ENTITIES, and Slack's messages are the precedent: a conversation is an unbounded
// stream, so the most recently updated `-comments` are kept and what falls out is tombstoned.
//
// Both listings are read — GitHub keeps conversation comments (which an issue has, and which a
// pull request's discussion is) at one repository-wide endpoint and review comments on a diff at
// another — which is what makes this two requests a pass rather than one per item.
func TestCommentsAreReflectedAndWindowed(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.issue(1, "an issue", "open", "2026-01-01T00:00:00Z")
	r.pr(2, "a change", "open", "2026-01-01T00:00:00Z", "cafe1234")
	r.comment(100, 1, "on the issue", false, "2026-01-02T00:00:00Z")
	r.comment(101, 2, "on the PR conversation", false, "2026-01-03T00:00:00Z")
	r.comment(102, 2, "on a line of the diff", true, "2026-01-04T00:00:00Z")

	store := entitytest.Store(t)
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}, Comments: 2})
	rf := viffio.NewReflector(src, store, 0)
	pass := func() {
		if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
			t.Fatal(err)
		}
	}
	pass()

	// The comment hangs off the item it is on, so "the comments on #2" is a prefix of one
	// address rather than a predicate over the repository.
	onIssue := src.CommentRef("acme/app", 1, 100)
	onPR := src.CommentRef("acme/app", 2, 101)
	review := src.CommentRef("acme/app", 2, 102)
	if got := onPR.String(); got != `github.acme.app.comment."2"."101"` {
		t.Fatalf("comment ref = %s", got)
	}
	for _, ref := range []entity.Ref{onIssue, onPR, review} {
		if _, ok, _ := store.Get(ref); !ok {
			t.Fatalf("%s was not reflected", ref)
		}
	}
	// The body is there — the count was never the point — and `kind` says which listing it came
	// from, while `on` is the number that joins it to its issue or pull request.
	p := mustGet(t, store, review)
	if entity.Str(p, "body") != "on a line of the diff" || entity.Str(p, "kind") != "review" {
		t.Fatalf("review comment = %v", entity.ToObj(p))
	}
	if entity.Str(mustGet(t, store, onPR), "kind") != "conversation" {
		t.Fatal("a PR conversation comment is not a review comment")
	}
	// Who wrote it, by the account's number as well as its login: the number survives a rename,
	// which is what an identity binding keys on.
	if c := entity.ToObj(mustGet(t, store, onPR)); c["author"] != "ana" || c["authorId"] != int64(101) {
		t.Fatalf("the comment's author is %v / %v, want ana and her account's number", c["author"], c["authorId"])
	}

	// The window slides: two newer conversation comments push the oldest out.
	r.comment(103, 1, "newer", false, "2026-01-05T00:00:00Z")
	r.comment(104, 1, "newest", false, "2026-01-06T00:00:00Z")
	pass()
	if _, ok, _ := store.Get(onIssue); ok {
		t.Fatal("a comment that fell out of the window was not tombstoned")
	}
	if _, ok, _ := store.Get(review); !ok {
		t.Fatal("the conversation window reached a review comment — they are windowed apart")
	}
}

// A REVIEW COMMENT SAYS WHERE IT IS AND WHAT IT ANSWERS: its file, its lines and side, the commit
// it was written against, the thread's first comment when it is a reply, and the hunk it was on,
// cut from the front to the lines that end at it. An outdated comment's null line is absent, and
// its hunk stays. A conversation comment gains none of them. The full pass and the targeted one
// agree on each, since both read the comment through one payload.
func TestAReviewCommentCarriesItsLocation(t *testing.T) {
	var long []string
	for i := 1; i <= 40; i++ {
		long = append(long, fmt.Sprintf("+line %d", i))
	}
	hunk := "@@ -1,0 +1,40 @@\n" + strings.Join(long, "\n")
	f := newFake()
	r := f.repo("acme/app")
	r.pr(7, "a change", "open", "2026-01-01T00:00:00Z", "cafe1234")
	r.comment(900, 7, "rename this", true, "2026-01-02T00:00:00Z").at = &fakeAt{
		path: "pkg/a.go", side: "RIGHT", commit: "cafe1234", hunk: hunk, line: 40}
	r.comment(901, 7, "done", true, "2026-01-03T00:00:00Z").at = &fakeAt{
		path: "pkg/a.go", side: "RIGHT", commit: "cafe1234", hunk: "@@ -1 +1 @@\n+x", line: 1, inReplyTo: 900}
	r.comment(902, 7, "these lines", true, "2026-01-04T00:00:00Z").at = &fakeAt{
		path: "pkg/a.go", side: "RIGHT", commit: "cafe1234", hunk: hunk, line: 40, startLine: 11}
	r.comment(903, 7, "outdated", true, "2026-01-05T00:00:00Z").at = &fakeAt{
		path: "pkg/b.go", side: "LEFT", commit: "beef5678", hunk: "@@ -3 +3 @@\n-old"}
	r.comment(904, 7, "a conversation comment", false, "2026-01-06T00:00:00Z")
	store := entitytest.Store(t)
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})
	if err := viffio.NewReflector(src, store, 0).Reconcile(context.Background(), entity.Ref{}); err != nil {
		t.Fatal(err)
	}
	get := func(id int64) map[string]any {
		return entity.ToObj(mustGet(t, store, src.CommentRef("acme/app", 7, id)))
	}
	lines := func(v any) []string { s, _ := v.(string); return strings.Split(s, "\n") }

	root := get(900)
	if root["path"] != "pkg/a.go" || fmt.Sprint(root["line"]) != "40" || root["side"] != "RIGHT" || root["commitId"] != "cafe1234" {
		t.Errorf("the comment's location: %v", root)
	}
	if _, ok := root["inReplyTo"]; ok {
		t.Errorf("a thread's first comment answers %v", root["inReplyTo"])
	}
	if _, ok := root["startLine"]; ok {
		t.Errorf("a one-line comment starts at %v", root["startLine"])
	}
	if h := lines(root["diffHunk"]); len(h) != 21 || h[0] != "@@ -1,0 +1,40 @@" || h[1] != "+line 21" || h[20] != "+line 40" || root["diffHunkTruncated"] != true {
		t.Errorf("the hunk, cut to the header and 20 lines ending at the comment: %q (truncated %v)", h, root["diffHunkTruncated"])
	}
	if reply := get(901); fmt.Sprint(reply["inReplyTo"]) != "900" || reply["diffHunk"] != "@@ -1 +1 @@\n+x" {
		t.Errorf("a reply: %v", reply)
	} else if _, ok := reply["diffHunkTruncated"]; ok {
		t.Error("a hunk that was not cut says it was")
	}
	// A multi-line comment keeps its lines and three before them: 30 + 3.
	if span := get(902); fmt.Sprint(span["startLine"]) != "11" || len(lines(span["diffHunk"])) != 34 || lines(span["diffHunk"])[1] != "+line 8" {
		t.Errorf("a multi-line comment: startLine %v, hunk %q", span["startLine"], lines(span["diffHunk"]))
	}
	outdated := get(903)
	if _, ok := outdated["line"]; ok {
		t.Errorf("an outdated comment's null line was written as %v", outdated["line"])
	}
	if outdated["diffHunk"] != "@@ -3 +3 @@\n-old" || outdated["path"] != "pkg/b.go" || outdated["side"] != "LEFT" {
		t.Errorf("an outdated comment: %v", outdated)
	}
	conv := get(904)
	for _, k := range []string{"path", "line", "startLine", "side", "commitId", "inReplyTo", "diffHunk", "diffHunkTruncated"} {
		if _, ok := conv[k]; ok {
			t.Errorf("a conversation comment carries %s: %v", k, conv[k])
		}
	}
	// The targeted pass a delivery asks for writes the same payload.
	ref := src.CommentRef("acme/app", 7, 902)
	one, err := src.Reflect(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if got := payloads(one)[ref.String()]; got == nil || !entity.Equal(got.Payload(), mustGet(t, store, ref)) {
		t.Errorf("the targeted pass differs: %v", got)
	}
}

// A comment joins to the thing it is on by REF rather than by a field saying which kind it was:
// `github.<org>.<name>.issue.<n>` and `github.<org>.<name>.pr.<n>` are two addresses and exactly
// one exists.
func TestACommentJoinsToItsItemByRef(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.issue(1, "an issue", "open", "2026-01-01T00:00:00Z")
	r.pr(2, "a change", "open", "2026-01-01T00:00:00Z", "cafe1234")
	r.comment(100, 2, "on the PR", false, "2026-01-02T00:00:00Z")
	store := entitytest.Store(t)
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})
	if err := viffio.NewReflector(src, store, 0).Reconcile(context.Background(), entity.Ref{}); err != nil {
		t.Fatal(err)
	}
	on := entity.Get(mustGet(t, store, src.CommentRef("acme/app", 2, 100)), "on")
	if fmt.Sprint(entity.ToObj(mustGet(t, store, src.CommentRef("acme/app", 2, 100)))["on"]) != "2" {
		t.Fatalf("the comment says it is on %v", on)
	}
	// The pull request is there under that number and the issue is not, which is the join.
	if _, ok, _ := store.Get(entity.RefAt("github", "acme", "app", "pr", "2")); !ok {
		t.Fatal("the pull request the comment is on is missing")
	}
	if _, ok, _ := store.Get(entity.RefAt("github", "acme", "app", "issue", "2")); ok {
		t.Fatal("an issue exists under a pull request's number")
	}
}

// A targeted comment pass covers exactly that comment, and agrees with the full pass about it —
// the two-endpoints-one-entity trap that bit the pull request, checked for the kind that is now
// read from four different urls.
func TestATargetedCommentPassAgreesAndCoversOnlyItself(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.pr(7, "a change", "open", "2026-01-01T00:00:00Z", "cafe1234")
	r.comment(900, 7, "a conversation comment", false, "2026-01-02T00:00:00Z")
	r.comment(901, 7, "a review comment", true, "2026-01-03T00:00:00Z")
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})

	full, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	whole := payloads(full)
	for _, id := range []int64{900, 901} {
		ref := src.CommentRef("acme/app", 7, id)
		one, err := src.Reflect(context.Background(), ref)
		if err != nil {
			t.Fatal(err)
		}
		got, want := payloads(one)[ref.String()], whole[ref.String()]
		if want == nil || got == nil {
			t.Fatalf("%s: full=%v targeted=%v", ref, want, got)
		}
		if !entity.Equal(got.Payload(), want.Payload()) {
			t.Fatalf("%s differs between a full pass and a targeted one:\n  full     %v\n  targeted %v",
				ref, want, got)
		}
		// And it says nothing about the other comment, which is the mass-deletion trap.
		other := entity.Entity{
			Ref:     src.CommentRef("acme/app", 7, 901-id+900),
			Payload: entity.Obj{"repo": "acme/app", "id": 901 - id + 900}.Payload(),
		}
		for _, c := range one.Covers {
			if c.MatchEntity(other) {
				t.Fatalf("a pass about comment %d covers another: %v", id, entity.ToObj(c.Predicate))
			}
		}
	}
	// The targeted pass carries the pull request the comment is on, and first: a delivery about
	// a comment can arrive before any pass has written its pull request (signadot/viff#23).
	one, err := src.Reflect(context.Background(), src.CommentRef("acme/app", 7, 900))
	if err != nil {
		t.Fatal(err)
	}
	if len(one.Entities) != 2 || one.Entities[0].Ref != src.ItemRef("pr", "acme/app", 7) {
		t.Fatalf("a pass about a comment carries %v, want its pull request and then it", one.Entities)
	}
	// A comment that is gone from both listings is covered and absent, which tombstones it.
	r.comments = nil
	gone, err := src.Reflect(context.Background(), src.CommentRef("acme/app", 7, 900))
	if err != nil {
		t.Fatal(err)
	}
	if len(gone.Entities) != 0 || len(gone.Covers) != 1 {
		t.Fatalf("a deleted comment answered %d entities under %d covers",
			len(gone.Entities), len(gone.Covers))
	}
}

// A REFLECTION CARRYING A REAL COMMENT BODY HAS TO SURVIVE THE WIRE, which is not the same
// question as whether the payload is right — and it is the one that was wrong.
//
// GitHub's web UI submits CRLF, so nearly every comment body carries `\r\n`. A string holding
// one renders as a tony block scalar whose next sibling key comes back at column zero, the
// document is imbalanced, and viff refuses the whole reflection as undecodable: every pass
// fails, the slice freezes at whatever it last held, and `viff iod` shows an io that is
// alive and reflecting nothing. Found against a real repository, one comment after it started
// working. Upstream: item 21 of tony-format#f69agjyeh12ksa25cnn0.
//
// Asserted through the ENCODE AND PARSE that the HTTP contract does, rather than on the payload,
// because a payload that is right and unserialisable is exactly what this was.
func TestARealCommentBodySurvivesTheWire(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.pr(1, "a change", "open", "2026-01-01T00:00:00Z", "cafe1234")
	// What GitHub actually sends: CRLF, and a trailing one.
	r.comment(900, 1, "test 2\r\n", false, "2026-01-02T00:00:00Z")
	r.comment(901, 1, "a\r\nb\r\n", true, "2026-01-03T00:00:00Z")
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})

	rn, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	node, err := codec.ToNode(rn)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	wire, err := codec.NodeBytes(node, codec.Tony)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	parsed, err := codec.ParseNode(wire, codec.Tony)
	if err != nil {
		t.Fatalf("a reflection carrying a real comment body did not survive the wire: %v\n%s",
			err, wire)
	}
	var back viffio.Reflection
	if err := codec.FromNode(parsed, &back); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(back.Entities) != len(rn.Entities) {
		t.Fatalf("the wire lost entities: %d of %d", len(back.Entities), len(rn.Entities))
	}
	// And the body is the text, with the line endings normalised rather than mangled.
	got := payloads(back)[`github.acme.app.comment."1"."901"`]
	if got == nil || got["body"] != "a\nb\n" {
		t.Fatalf("comment body = %q", got["body"])
	}
}

// A COMMENT IS WRITTEN AFTER THE ITEM IT IS ON, AND ONLY WHERE THE PASS CARRIES THAT ITEM
// (signadot/viff#23). A reflection is written an entity at a time, in order, and a rule about a
// comment reads its pull request: written first, the comment fired that rule at a read of
// nothing, and the pull request arriving was no change to the comment to fire it again.
//
// So a comment's item is carried with it, read by number where no listing returned it, and a
// comment GitHub has no item for waits, or goes.
func TestACommentIsWrittenAfterItsItemAndOnlyWithIt(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	r.issue(1, "an issue", "open", "2026-01-01T00:00:00Z")
	r.pr(2, "a change", "open", "2026-01-01T00:00:00Z", "cafe1234")
	r.comment(100, 1, "on the issue", false, "2026-01-02T00:00:00Z")
	r.comment(101, 2, "on the change", false, "2026-01-03T00:00:00Z")
	r.comment(102, 2, "on a line of it", true, "2026-01-04T00:00:00Z")
	// On a pull request GitHub does not answer for yet.
	r.comment(103, 3, "on one just opened", false, "2026-01-05T00:00:00Z")

	store := entitytest.Store(t)
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})
	rn, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	at := map[string]int{}
	for i, e := range rn.Entities {
		at[e.Ref.String()] = i
	}
	for comment, item := range map[entity.Ref]entity.Ref{
		src.CommentRef("acme/app", 1, 100): src.ItemRef("issue", "acme/app", 1),
		src.CommentRef("acme/app", 2, 101): src.ItemRef("pr", "acme/app", 2),
		src.CommentRef("acme/app", 2, 102): src.ItemRef("pr", "acme/app", 2),
	} {
		c, ok := at[comment.String()]
		if i, has := at[item.String()]; !ok || !has || c < i {
			t.Errorf("%s is at %d (carried %v) and its item %s at %d: want the item first", comment, c, ok, item, i)
		}
	}
	early := src.CommentRef("acme/app", 3, 103)
	if _, ok := at[early.String()]; ok {
		t.Errorf("%s is carried and its pull request is not", early)
	}

	rf := viffio.NewReflector(src, store, 0)
	pass := func() {
		t.Helper()
		if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	if _, ok, _ := store.Get(early); ok {
		t.Fatalf("%s stands and its pull request does not", early)
	}
	// The pass that returns the pull request has its comment.
	r.pr(3, "just opened", "open", "2026-01-05T00:00:00Z", "beef5678")
	pass()
	if _, ok, _ := store.Get(early); !ok {
		t.Fatalf("%s is not there once its pull request is", early)
	}
	// An item lasts as long as its comments are still arriving: closed and past the settled window, a pull
	// request with a comment in the comment window is read by its number and stays.
	r.pr(4, "settled long ago", "closed", "2025-01-01T00:00:00Z", "feed9012")
	r.pr(5, "settled since", "closed", "2026-01-06T00:00:00Z", "face3456")
	r.comment(104, 4, "an edit of a review comment, which GitHub counts as no update", true, "2026-01-07T00:00:00Z")
	narrow := viffio.NewReflector(newSource(t, f, github.Config{Repos: []string{"acme/app"}, Settled: 1}), store, 0)
	if err := narrow.Reconcile(context.Background(), entity.Ref{}); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []entity.Ref{src.ItemRef("pr", "acme/app", 4), src.CommentRef("acme/app", 4, 104)} {
		if _, ok, _ := store.Get(ref); !ok {
			t.Errorf("%s is not there: a pull request past the settled window with a comment in the window", ref)
		}
	}
	// And a comment leaves with its item, where GitHub no longer has the item.
	r.remove(2)
	pass()
	for _, ref := range []entity.Ref{src.CommentRef("acme/app", 2, 101), src.CommentRef("acme/app", 2, 102)} {
		if _, ok, _ := store.Get(ref); ok {
			t.Errorf("%s stands and its pull request has gone", ref)
		}
	}
	if _, ok, _ := store.Get(src.CommentRef("acme/app", 1, 100)); !ok {
		t.Error("a comment whose issue stands went with another's pull request")
	}
}

// A COMMENT OLDER THAN THE SETTLED WINDOW REACHES, ON AN ITEM PAST IT, IS LEFT OUT AND COSTS NO
// REQUEST. The comment window is a count, and in a quiet repository it reaches years past the
// settled items: reading each such comment's item by number was a request per item per pass,
// and a pass of several repositories outlasted the time a reflect is given, so nothing of GitHub
// was reflected at all.
func TestAnOldCommentOnASettledItemCostsNoRequest(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	// Forty items settled long ago, each with a comment of its day, half of them pull requests
	// with a review comment too.
	for n := 1; n <= 40; n++ {
		day := fmt.Sprintf("2024-01-%02dT00:00:00Z", 1+n%28)
		if n%2 == 0 {
			r.pr(n, "settled long ago", "closed", day, fmt.Sprintf("%08x", n))
			r.comment(int64(2000+n), n, "on a line of it", true, day)
		} else {
			r.issue(n, "settled long ago", "closed", day)
		}
		r.comment(int64(1000+n), n, "of its day", false, day)
	}
	// What the settled window holds: two of each kind, updated since.
	r.issue(50, "settled since", "closed", "2026-01-03T00:00:00Z")
	r.issue(51, "settled since", "closed", "2026-01-04T00:00:00Z")
	r.pr(52, "settled since", "closed", "2026-01-01T00:00:00Z", "cafe0052")
	r.pr(53, "settled since", "closed", "2026-01-02T00:00:00Z", "cafe0053")
	r.comment(3000, 50, "on one in the window", false, "2026-01-03T00:00:00Z")

	cfg := github.Config{Repos: []string{"acme/app"}, Settled: 2}
	src := newSource(t, f, cfg)
	before, _ := f.counts()
	rn, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	quiet, _ := f.counts()
	quiet -= before
	got := payloads(rn)
	for n := 1; n <= 40; n++ {
		for _, ref := range []entity.Ref{src.ItemRef("issue", "acme/app", n), src.ItemRef("pr", "acme/app", n),
			src.CommentRef("acme/app", n, int64(1000+n)), src.CommentRef("acme/app", n, int64(2000+n))} {
			if _, ok := got[ref.String()]; ok {
				t.Fatalf("%s is carried: settled before the window reaches, and its comments as old", ref)
			}
		}
	}
	if _, ok := got[src.CommentRef("acme/app", 50, 3000).String()]; !ok {
		t.Fatal("a comment on an item in the settled window is not carried")
	}

	// The same repository without the old comments asks as much: they cost nothing.
	bare := newFake()
	b := bare.repo("acme/app")
	b.issue(50, "settled since", "closed", "2026-01-03T00:00:00Z")
	b.issue(51, "settled since", "closed", "2026-01-04T00:00:00Z")
	b.pr(52, "settled since", "closed", "2026-01-01T00:00:00Z", "cafe0052")
	b.pr(53, "settled since", "closed", "2026-01-02T00:00:00Z", "cafe0053")
	b.comment(3000, 50, "on one in the window", false, "2026-01-03T00:00:00Z")
	bareSrc := newSource(t, bare, cfg)
	bareBefore, _ := bare.counts()
	if _, err := bareSrc.Reflect(context.Background(), entity.Ref{}); err != nil {
		t.Fatal(err)
	}
	if asked, _ := bare.counts(); quiet != asked-bareBefore {
		t.Fatalf("a pass over 40 settled items with old comments made %d requests, and one without them %d", quiet, asked-bareBefore)
	}

	// A comment newer than the window reaches, on items past it, has them read: a review
	// comment against the pull requests' reach, and a conversation comment against the further of
	// the two, which is older than the issues' own.
	r.comment(4000, 2, "an edit GitHub counts as no update", true, "2026-01-05T00:00:00Z")
	r.comment(4001, 1, "said since", false, "2026-01-02T00:00:00Z")
	rn, err = newSource(t, f, cfg).Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	got = payloads(rn)
	for _, ref := range []entity.Ref{
		src.ItemRef("pr", "acme/app", 2), src.CommentRef("acme/app", 2, 4000),
		// With its item, the item's older comments in the window are carried again too.
		src.CommentRef("acme/app", 2, 1002), src.CommentRef("acme/app", 2, 2002),
		src.ItemRef("issue", "acme/app", 1), src.CommentRef("acme/app", 1, 4001), src.CommentRef("acme/app", 1, 1001),
	} {
		if _, ok := got[ref.String()]; !ok {
			t.Errorf("%s is not carried: a comment newer than the settled window reaches is on its item", ref)
		}
	}
	if _, ok := got[src.ItemRef("pr", "acme/app", 4).String()]; ok {
		t.Error("a settled pull request with only old comments is carried beside one with a new comment")
	}
}
