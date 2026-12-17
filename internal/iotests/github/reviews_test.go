package github_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	viffio "go.viff.dev/viff/pkg/io"
	"go.viff.dev/viff/pkg/io/github"
)

func reviewRef(n int, id string) entity.Ref {
	return entity.RefAt("github", "acme", "app", "review", fmt.Sprint(n), id)
}

// A submitted review is a record under its pull request: what it said, and who said it, spelled as
// every other payload spells them.
func TestAReviewIsReflected(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	i := r.pr(7, "a change", "open", "2026-01-02T00:00:00Z", "aaa")
	i.reviews = []*fakeReview{
		{id: 70, state: "CHANGES_REQUESTED", login: "ana", body: "not like this", submitted: "2026-01-02T00:00:00Z"},
		{id: 71, state: "COMMENTED", login: "cursor[bot]", bot: true, body: "found 1", submitted: "2026-01-02T00:00:00Z"},
		{id: 72, state: "PENDING", login: "viff", body: "a draft", submitted: ""},
	}
	store := entitytest.Store(t)
	rf := viffio.NewReflector(newSource(t, f, github.Config{Repos: []string{"acme/app"}}), store, 0)
	if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
		t.Fatal(err)
	}
	p := mustGet(t, store, reviewRef(7, "70"))
	for k, want := range map[string]string{"repo": "acme/app", "state": "changes_requested",
		"author": "ana", "body": "not like this", "commitId": "c0ffee", "createdAt": "2026-01-02T00:00:00Z"} {
		if got := entity.Str(p, k); got != want {
			t.Errorf("%s is %q, want %q", k, got, want)
		}
	}
	if got := entity.Str(mustGet(t, store, reviewRef(7, "71")), "author"); got != "cursor[bot]" {
		t.Errorf("a bot's login is %q, want the one REST gives", got)
	}
	if _, ok, _ := store.Get(reviewRef(7, "72")); ok {
		t.Error("a review not submitted was reflected")
	}
}

// THE BUDGET: one request for many pull requests at the first pass, none while nothing moves, and
// after that only the pull request that did.
func TestReviewsAreAskedForOnlyWhereAPullRequestMoved(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	for n := 1; n <= 120; n++ {
		r.pr(n, "a change", "open", "2026-01-02T00:00:00Z", "aaa")
	}
	store := entitytest.Store(t)
	rf := viffio.NewReflector(newSource(t, f, github.Config{Repos: []string{"acme/app"}}), store, 0)
	pass := func() [][]int {
		t.Helper()
		r.reviewAsks = nil
		if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
			t.Fatal(err)
		}
		return r.reviewAsks
	}
	if got := pass(); len(got) != 5 || len(got[0]) != 25 || len(got[4]) != 20 {
		t.Fatalf("the first pass asked %d times, want 120 pull requests by 25s", len(got))
	}
	if got := pass(); len(got) != 0 {
		t.Fatalf("a pass where nothing moved asked %v", got)
	}
	i := r.find(42)
	i.updatedAt = "2026-01-03T00:00:00Z"
	i.reviews = append(i.reviews, &fakeReview{id: 420, state: "APPROVED", login: "ana", submitted: i.updatedAt})
	if got := pass(); len(got) != 1 || !slices.Equal(got[0], []int{42}) {
		t.Fatalf("after #42 moved the pass asked %v, want only #42", got)
	}
	if got := pass(); len(got) != 0 {
		t.Fatalf("the pass after that asked %v", got)
	}
	if _, ok, _ := store.Get(reviewRef(42, "420")); !ok {
		t.Fatal("a review read once is gone after a pass that did not ask for it")
	}

	// GitHub's times are to the second. One read in the second it moved may have missed a review
	// submitted later in it, so it is asked about again.
	i.updatedAt = time.Now().UTC().Format(time.RFC3339)
	if got := pass(); len(got) != 1 {
		t.Fatalf("asked %v", got)
	}
	if got := pass(); len(got) != 1 {
		t.Fatalf("a pull request read in the second it moved was taken as settled: asked %v", got)
	}
}

// A refused read deletes nothing, and a review leaves with its pull request.
func TestReviewsStandWhenRefusedAndLeaveWithTheirPullRequest(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	i := r.pr(7, "a change", "closed", "2026-01-02T00:00:00Z", "aaa")
	i.reviews = []*fakeReview{{id: 70, state: "APPROVED", login: "ana", submitted: i.updatedAt}}
	store := entitytest.Store(t)
	rf := viffio.NewReflector(newSource(t, f, github.Config{Repos: []string{"acme/app"}, Settled: 1}), store, 0)
	pass := func() {
		t.Helper()
		if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	i.updatedAt = "2026-01-03T00:00:00Z"
	r.graphqlError = "Resource not accessible by integration"
	pass()
	if _, ok, _ := store.Get(reviewRef(7, "70")); !ok {
		t.Fatal("a refused read was taken for no reviews")
	}
	// Still refused, and the pull request leaves the settled window: its reviews go with it.
	r.pr(8, "another", "closed", "2026-01-04T00:00:00Z", "bbb")
	pass()
	if _, ok, _ := store.Get(reviewRef(7, "70")); ok {
		t.Fatal("the review outlived its pull request")
	}
}

// A pass about one pull request, which a pull_request_review delivery asks for, has its reviews and
// says nothing about another's.
func TestAPassAboutOnePullRequestHasItsReviews(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	a := r.pr(7, "a change", "open", "2026-01-02T00:00:00Z", "aaa")
	b := r.pr(8, "another", "open", "2026-01-02T00:00:00Z", "bbb")
	b.reviews = []*fakeReview{{id: 80, state: "APPROVED", login: "bo", submitted: b.updatedAt}}
	store := entitytest.Store(t)
	src := newSource(t, f, github.Config{Repos: []string{"acme/app"}})
	rf := viffio.NewReflector(src, store, 0)
	if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
		t.Fatal(err)
	}
	a.updatedAt = "2026-01-03T00:00:00Z"
	a.reviews = []*fakeReview{{id: 70, state: "APPROVED", login: "ana", submitted: a.updatedAt}}
	if err := rf.Reconcile(context.Background(), src.ItemRef("pr", "acme/app", 7)); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []entity.Ref{reviewRef(7, "70"), reviewRef(8, "80")} {
		if _, ok, _ := store.Get(ref); !ok {
			t.Errorf("%s does not stand", ref)
		}
	}
}

// What GitHub does not answer about one pull request costs that one, and deletes nothing of it:
// not the others of its request where GitHub names it, nor the other requests where one fails.
func TestAnUnansweredPullRequestHidesNoOther(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	for n := 1; n <= 60; n++ {
		i := r.pr(n, "a change", "open", "2026-01-02T00:00:00Z", "aaa")
		i.reviews = []*fakeReview{{id: int64(1000 + n), state: "APPROVED", login: "ana", submitted: i.updatedAt}}
	}
	store := entitytest.Store(t)
	rf := viffio.NewReflector(newSource(t, f, github.Config{Repos: []string{"acme/app"}}), store, 0)
	pass := func() (stand int) {
		t.Helper()
		if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
			t.Fatal(err)
		}
		for n := 1; n <= 60; n++ {
			if _, ok, _ := store.Get(reviewRef(n, fmt.Sprint(1000+n))); ok {
				stand++
			}
		}
		return stand
	}
	// One request of the three fails whole.
	r.reviewsTimeOut = []int{1}
	if got := pass(); got != 35 {
		t.Fatalf("%d reviews stand where one request of 25 failed, want the other 35", got)
	}
	r.reviewsTimeOut = nil
	if got := pass(); got != 60 {
		t.Fatalf("%d reviews stand once it is answered, want 60", got)
	}
	// GitHub answers null for one, and says so, beside good answers.
	r.reviewsNull = []int{30}
	for _, i := range r.items {
		i.updatedAt = "2026-01-03T00:00:00Z"
		i.reviews = append(i.reviews, &fakeReview{id: int64(2000 + i.number), state: "COMMENTED", login: "bo", submitted: i.updatedAt})
	}
	if got := pass(); got != 60 {
		t.Fatalf("%d reviews stand, want none deleted", got)
	}
	for n, want := range map[int]bool{29: true, 30: false, 31: true} {
		if _, ok, _ := store.Get(reviewRef(n, fmt.Sprint(2000+n))); ok != want {
			t.Errorf("the new review of #%d stands: %v, want %v", n, ok, want)
		}
	}
}

// A long thread keeps its newest reviews, and the verdicts beneath them.
func TestAVerdictOutlastsALongThread(t *testing.T) {
	f := newFake()
	r := f.repo("acme/app")
	i := r.pr(7, "a change", "open", "2026-01-02T00:00:00Z", "aaa")
	i.reviews = []*fakeReview{
		{id: 1, state: "COMMENTED", login: "ana", submitted: i.updatedAt},
		{id: 2, state: "CHANGES_REQUESTED", login: "ana", submitted: i.updatedAt},
	}
	for n := int64(100); n < 160; n++ {
		i.reviews = append(i.reviews, &fakeReview{id: n, state: "COMMENTED", login: "bo", submitted: i.updatedAt})
	}
	store := entitytest.Store(t)
	rf := viffio.NewReflector(newSource(t, f, github.Config{Repos: []string{"acme/app"}}), store, 0)
	if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"1": false, "2": true, "109": false, "110": true, "159": true} {
		if _, ok, _ := store.Get(reviewRef(7, id)); ok != want {
			t.Errorf("review %s stands: %v, want %v", id, ok, want)
		}
	}
}
