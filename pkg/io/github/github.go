// Package github reflects the collaboration around a repository — its issues, pull requests,
// discussions, Actions runs and comments — into the `github:*` slice of the entity-viff.
//
// It is a deployed source: a program holding a token, serving the two routes source/iod
// serves, with viff dialling it and converging its answers.
//
// WHAT IT IS NOT is a second view of the code. A git source reflects what a repository
// CONTAINS — refs, commits, content-addressed and cursorless, from a fetch that costs no API
// budget — and this reflects what GitHub KNOWS about it. The default branch and where it points
// is the one fact that is genuinely both, and it is here because taking it from GitHub costs
// one un-paginated call where taking it from git costs a deployed mirror. Refs and commits stay
// on the far side of that line for the same reason in reverse: through the API they are the
// highest-cardinality paginated reads in the repository, and paying a rate limit for what git
// gives away free is the wrong trade at one repo and impossible at many.
//
// The surface — flags, credentials, the kinds and what each carries — is docs/reference/iod.md
// under `github`, and the argument for the cover shapes is in docs/io.md. What was designed
// and not built, and the trigger that would revive each piece, is
// git-issue 3eskdzrq.
package github

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.viff.dev/viff/pkg/entity"
	viffio "go.viff.dev/viff/pkg/io"
)

// DefaultRoot is the slice a GitHub source owns unless the operator says otherwise.
const DefaultRoot = "github"

// Defaults for one repository's read.
const (
	DefaultSettled  = 50
	DefaultMaxOpen  = 2000
	DefaultRuns     = 50
	DefaultComments = 200
)

// Config is what a GitHub source is built from.
type Config struct {
	// Token is the credential, sent as a bearer. A fine-grained PAT with read access to the
	// repositories' contents, issues and pull requests is what a dogfood deployment wants.
	Token string
	// App is a GitHub App's installation, which the source authenticates as instead of Token
	// when both are given: what the out half does is then the app's (`<slug>[bot]`) and not a
	// person's (app.go).
	App *AppAuth
	// Repos are the repositories to reflect, as `<org>/<name>`.
	Repos []string
	// Root is the slice this source writes, empty meaning DefaultRoot.
	//
	// THE OPERATOR'S TO CHOOSE, because more than one of these gets deployed — different
	// credentials, different budgets, different networks — and the partition between them is
	// drawn by whoever runs them rather than by how GitHub organises itself. Two deployments
	// sharing `github` is the ordinary case and needs only disjoint claims; one that wants no
	// coordination at all takes a root of its own, and two roots are disjoint on the first
	// segment. It is also the answer to a second GitHub instance, where `org/repo` #42 is unique
	// within a host and not across two. See docs/reference/iod.md under `github`.
	Root string
	// Settled is how many recently-closed issues and pull requests each repository keeps, and
	// fixed or dismissed Dependabot alerts with Alerts (0 → DefaultSettled). MaxOpen refuses a
	// repository with more open items than this (0 → DefaultMaxOpen) rather than answering
	// partially for a slice it covers completely.
	Settled, MaxOpen int
	// Runs is how many of a repository's most recent workflow runs it keeps (0 → DefaultRuns).
	Runs int
	// Comments is how many of a repository's most recently updated comments it keeps
	// (0 → DefaultComments), across issues and pull requests together.
	Comments int
	// SkipDiscussions stops this source reading discussions at all, and is the one lever the
	// budget measurement turned up.
	//
	// Every REST read here is conditional and a 304 does not count against the rate limit, so a
	// repository where nothing happened costs nothing — except for discussions, which are
	// GraphQL, and a POST carries no ETag. Measured, that is the whole of a warm pass: two
	// chargeable requests out of nine issued, both of them discussions. So a deployment that
	// does not care about them reflects an effectively unbounded number of repositories on one
	// token, and one that does is capped near forty. Nothing else moves that number.
	//
	// Skipping drops the discussion covers with the entities, exactly as an unavailable read
	// does: a source that says nothing about discussions must not be read as saying there are
	// none, or turning this on would tombstone every discussion it had reflected.
	SkipDiscussions bool
	// Alerts reflects each repository's Dependabot alerts (alerts.go). Off by default, and off
	// reads nothing and costs no request: the credential needs Dependabot alerts read, which a
	// deployment that does not want them should not have to grant.
	Alerts bool
	// Trees are the directories an open pull request reports when it changes them, as
	// `changes.<name>` at its head (trees.go).
	Trees []Tree

	// Base overrides the API root (GitHub Enterprise Server, or a test server). HTTPClient
	// overrides the transport.
	Base       string
	HTTPClient *http.Client
	// Log receives what a pass decided to carry on without. nil is silent.
	Log func(format string, args ...any)
}

// GitHub is the Source.
type GitHub struct {
	api       *api
	root      string
	repos     []string // `<org>/<name>`, sorted, so two passes answer in one order
	settled   int
	maxOpen   int
	runs      int
	comments  int
	noDiscus  bool
	alerts    bool
	trees     []Tree
	treeCache treeCache
	reviews   reviewCache
	log       func(string, ...any)
}

var _ viffio.Source = (*GitHub)(nil)

// New builds a GitHub source and asks the token whether it can see what it was pointed at.
//
// That question is the startup check, as Slack's auth.test and Linear's team read are: a
// revoked token or a misspelled repository is a task that does not start, in front of whoever
// just deployed it, rather than a source that installs clean and writes a failure into
// lastError once a minute forever.
func New(ctx context.Context, cfg Config) (*GitHub, error) {
	if cfg.Token == "" && cfg.App == nil {
		return nil, fmt.Errorf("github: a token or an app is required")
	}
	if len(cfg.Repos) == 0 {
		return nil, fmt.Errorf("github: at least one repository is required — a source that " +
			"reflects nothing would install, claim nothing, and never write")
	}
	client, err := newAPI(cfg.Token, cfg.App, cfg.Base, cfg.HTTPClient)
	if err != nil {
		return nil, err
	}
	g := &GitHub{
		api:      client,
		root:     cfg.Root,
		settled:  cfg.Settled,
		maxOpen:  cfg.MaxOpen,
		runs:     cfg.Runs,
		comments: cfg.Comments,
		noDiscus: cfg.SkipDiscussions,
		alerts:   cfg.Alerts,
		trees:    cfg.Trees,
		log:      cfg.Log,
	}
	if g.root == "" {
		g.root = DefaultRoot
	}
	// The root is the first segment of every address this source writes, so no punctuation of
	// an address survives — the same check viffio.Entity.Check makes, made here so a bad
	// `-root` fails the program rather than the install.
	if strings.ContainsAny(g.root, ":/.") {
		return nil, fmt.Errorf("github: root %q may not contain : / or . — it is the first "+
			"segment of every address this source writes", g.root)
	}
	if g.settled <= 0 {
		g.settled = DefaultSettled
	}
	if g.maxOpen <= 0 {
		g.maxOpen = DefaultMaxOpen
	}
	if g.runs <= 0 {
		g.runs = DefaultRuns
	}
	if g.comments <= 0 {
		g.comments = DefaultComments
	}
	if g.log == nil {
		g.log = func(string, ...any) {}
	}
	for _, r := range cfg.Repos {
		r = strings.TrimSpace(r)
		org, name, ok := strings.Cut(r, "/")
		if !ok || org == "" || name == "" || strings.Contains(name, "/") {
			return nil, fmt.Errorf("github: %q is not a repository — want <org>/<name>", r)
		}
		g.repos = append(g.repos, r)
	}
	sort.Strings(g.repos)
	// Ask the credential about each one, which is the check and also the first cache fill.
	for _, r := range g.repos {
		if _, _, err := g.api.readRepo(ctx, r); err != nil {
			return nil, fmt.Errorf("github: cannot read %s: %w", r, err)
		}
	}
	return g, nil
}

// Root is the owned slice.
func (g *GitHub) Root() string { return g.root }

// Repos is the set of repositories this source reflects.
func (g *GitHub) Repos() []string { return append([]string(nil), g.repos...) }

// Owns is the ownership claim an install proves disjointness with: ONE PLACE PER REPOSITORY,
// `github.<org>.<name>`, with no glob in it.
//
// A repository is two levels of the address because it is two levels at GitHub, and that is
// what makes the claim a place rather than a pattern over ids: everything this source writes
// about `signadot/viff` stands under `github.signadot.viff`, and `signadot/viff2` is a
// different place rather than an id that happens to share a prefix. A literal place is also
// what the install takes an owner record at (viffd's addSource).
func (g *GitHub) Owns() []viffio.Own {
	out := make([]viffio.Own, 0, len(g.repos))
	for _, r := range g.repos {
		out = append(out, viffio.Own{At: g.RepoRef(r).String()})
	}
	return out
}

// place is the address segments a repository's entities stand under, followed by more.
func (g *GitHub) place(repo string, more ...string) []string {
	org, name, _ := strings.Cut(repo, "/")
	return append([]string{g.root, org, name}, more...)
}

// cover is a cover under one repository's place.
func (g *GitHub) cover(repo string, more ...string) entity.Pattern {
	return viffio.Cover(g.place(repo, more...)...)
}

// RepoRef is the place one repository's entities stand under: a reconcile of it reconciles that
// repository whole, which is what a hint about a push or a repository event names.
func (g *GitHub) RepoRef(repo string) entity.Ref {
	return entity.RefAt(g.place(repo)...)
}

// SummaryRef is the entity describing the repository itself — its default branch and tip.
func (g *GitHub) SummaryRef(repo string) entity.Ref {
	return entity.RefAt(g.place(repo, "repo")...)
}

// RunRef is the ref of one workflow run.
func (g *GitHub) RunRef(repo string, id int64) entity.Ref {
	return entity.RefAt(g.place(repo, "run", strconv.FormatInt(id, 10))...)
}

// CommentRef is the ref of one comment: the item it is on, then GitHub's own id.
//
// Under the item's number rather than beside it, so a charter reading "the comments on #42" is
// a place — `github.<org>.<name>.comment."42".*` — rather than a payload predicate over the
// whole repository. The number is GitHub's one space for issues and pull requests alike, so it
// names the item without saying which.
func (g *GitHub) CommentRef(repo string, number int, id int64) entity.Ref {
	return entity.RefAt(g.place(repo, "comment", strconv.Itoa(number), strconv.FormatInt(id, 10))...)
}

// ItemRef is the ref of one issue, pull request or discussion.
func (g *GitHub) ItemRef(kind, repo string, number int) entity.Ref {
	return entity.RefAt(g.place(repo, kind, strconv.Itoa(number))...)
}

// under reads a ref as a place under one of this source's repositories: the repository, and the
// segments below its place. ok is false for a ref that is not under one it reflects.
func (g *GitHub) under(ref entity.Ref) (repo string, rest []string, ok bool) {
	segs := ref.Segs()
	if len(segs) < 3 || segs[0] != g.root {
		return "", nil, false
	}
	repo = segs[1] + "/" + segs[2]
	if !g.reflects(repo) {
		return "", nil, false
	}
	return repo, segs[3:], true
}

// Reflect reads what `<root>.*` should hold. A zero ref reads every repository; a ref at a
// repository's place reads that repository whole; an issue or pull-request ref reads just that
// item.
func (g *GitHub) Reflect(ctx context.Context, ref entity.Ref) (viffio.Reflection, error) {
	if segs := ref.Segs(); len(segs) > 0 && segs[0] != g.root {
		// Another source's slice. No targets means an empty reflection with NO covers, which
		// claims nothing and so tombstones nothing.
		return viffio.Reflection{}, nil
	}
	if item, ok := g.targetItem(ref); ok {
		return g.reflectItem(ctx, item)
	}
	if repo, id, ok := g.targetRun(ref); ok {
		return g.reflectRun(ctx, repo, id)
	}
	if repo, number, id, ok := g.targetComment(ref); ok {
		return g.reflectComment(ctx, repo, number, id)
	}
	if repo, number, ok := g.targetAlert(ref); ok {
		return g.reflectAlert(ctx, repo, number)
	}
	var out viffio.Reflection
	for _, repo := range g.targetRepos(ref) {
		rn, err := g.reflectRepo(ctx, repo)
		if err != nil {
			return viffio.Reflection{}, fmt.Errorf("github reflect %s: %w", repo, err)
		}
		out.Covers = append(out.Covers, rn.Covers...)
		out.Entities = append(out.Entities, rn.Entities...)
	}
	return out, nil
}

// targetRepos reads a ref as "which repositories": all of them for a ref naming no place under
// the root, those of one organisation for a ref at an organisation, else the one repository
// the ref is under — and none at all for a place this source does not reflect.
func (g *GitHub) targetRepos(ref entity.Ref) []string {
	segs := ref.Segs()
	if len(segs) < 2 {
		return g.repos
	}
	if len(segs) == 2 {
		var out []string
		for _, r := range g.repos {
			if org, _, _ := strings.Cut(r, "/"); org == segs[1] {
				out = append(out, r)
			}
		}
		return out
	}
	if repo, _, ok := g.under(ref); ok {
		return []string{repo}
	}
	return nil
}

// targetItem reads a ref as one issue or pull request, which is the finest a pass gets.
//
// It is worth having, and it is the first source where it is: git's targeted pass is a whole
// repository because git is content-addressed and a finer target costs the same, and Linear's
// is a whole team because that is what one query reads. GitHub answers a single issue in one
// request, so a targeted pass over a busy repository is one call rather than six.
type targetedItem struct {
	kind   string
	repo   string
	number int
}

func (g *GitHub) targetItem(ref entity.Ref) (targetedItem, bool) {
	repo, rest, ok := g.under(ref)
	if !ok || len(rest) != 2 || (rest[0] != "issue" && rest[0] != "pr") {
		return targetedItem{}, false
	}
	n, err := strconv.Atoi(rest[1])
	if err != nil || n <= 0 {
		return targetedItem{}, false
	}
	return targetedItem{kind: rest[0], repo: repo, number: n}, true
}

// reflectItem answers for ONE item, and covers exactly it.
//
// THE COVER IS THE WHOLE OF WHY THIS IS SEPARATE. A targeted pass that answered with the live
// cover — every open issue of the repository — while carrying one entity would tombstone every
// other open issue in it, which is the one mistake in this connector that destroys a slice. So
// the cover is the item's own address, and a pass about #42 can say nothing at all about #43.
//
// An item GitHub no longer has is covered and absent, which tombstones it — a deleted or
// transferred issue, which is exactly what a targeted pass should conclude.
//
// A PULL REQUEST CARRIES ITS CHECK STATE HERE AS IN A REPOSITORY PASS, from the same window of
// runs reduced the same way, at the request that window costs. A write replaces the record, so a
// pull request written without `checks` would lose it until the next repository pass, and a rule
// waiting on CI would see it go and come back.
func (g *GitHub) reflectItem(ctx context.Context, t targetedItem) (viffio.Reflection, error) {
	rn, err := g.reflectItemWith(ctx, t, nil)
	if err == nil && t.kind == "pr" {
		// With its reviews, which a `pull_request_review` delivery is about.
		g.withReviews(ctx, t.repo, &rn, false, g.cover(t.repo, "review", strconv.Itoa(t.number), "*"))
	}
	return rn, err
}

// reflectItemWith is reflectItem given the check state per head sha, where its caller has
// already read the runs; nil has it read them.
func (g *GitHub) reflectItemWith(ctx context.Context, t targetedItem, checks map[string]string) (viffio.Reflection, error) {
	rn := viffio.Reflection{Covers: []entity.Pattern{
		g.cover(t.repo, t.kind, strconv.Itoa(t.number)),
	}}
	if t.kind == "pr" {
		var p pull
		if err := g.api.get(ctx, "/repos/"+t.repo+"/pulls/"+strconv.Itoa(t.number), &p); err != nil {
			if NotFound(err) {
				return rn, nil // gone: covered and absent, which tombstones it
			}
			return viffio.Reflection{}, err
		}
		payload := pullPayload(t.repo, p)
		if p.Head != nil {
			if checks == nil {
				runs, err := g.api.listRuns(ctx, t.repo, g.runs)
				if err != nil {
					return viffio.Reflection{}, err
				}
				checks = checksByHeadSHA(runs)
			}
			if c, ok := checks[p.Head.SHA]; ok {
				payload["checks"] = c
			}
		}
		g.withTrees(ctx, t.repo, p, payload)
		rn.Add(g.ItemRef("pr", t.repo, p.Number), payload)
		return rn, nil
	}
	var i issue
	if err := g.api.get(ctx, "/repos/"+t.repo+"/issues/"+strconv.Itoa(t.number), &i); err != nil {
		if NotFound(err) {
			return rn, nil
		}
		return viffio.Reflection{}, err
	}
	if i.isPullRequest() {
		// The issues endpoint answers for a pull request under the same number. Writing it as
		// an issue would put one thing in two kinds; the pr half of the hint is what covers it.
		return rn, nil
	}
	rn.Add(g.ItemRef("issue", t.repo, i.Number), issuePayload(t.repo, i))
	return rn, nil
}

// reflectRepo reads one repository whole. Everything it returns stands under the repository's
// place — covers included — so one repository's pass never tombstones another's.
//
// TWO COVERS PER SET-SHAPED KIND, which is the decision this connector exists to make. Neither
// precedent fits: git keeps history (commits covered by nothing, so they stand forever) and
// Slack keeps a window (messages covered, so what falls out is tombstoned). Issues and pull
// requests are a third shape — an unbounded set whose LIVE part is bounded — so the live set is
// covered complete and the settled set is covered as a window. An item that closes appears in
// the settled half carrying its new state, ages, and leaves.
//
// Both halves must be covered or neither works. Covering the whole kind and answering with the
// live set plus a recent tail would tombstone the whole back catalogue on the first pass;
// covering only the live half would leave a husk per item ever closed while this source watched,
// which is the warehouse arriving slowly rather than at once.
func (g *GitHub) reflectRepo(ctx context.Context, repo string) (viffio.Reflection, error) {
	open := entity.Obj{"state": "open"}.Payload()
	closed := entity.Obj{"state": "closed"}.Payload()
	half := func(kind string, state entity.Payload) entity.Pattern {
		c := g.cover(repo, kind, "*")
		c.Predicate = state
		return c
	}
	// Declared BEFORE the read and unconditionally, as git's and Linear's are: a repository
	// whose every issue was closed must still cover its open issues, or the ones it no longer
	// has open would stand forever.
	rn := viffio.Reflection{Covers: []entity.Pattern{
		g.cover(repo, "repo"),
		half("issue", open),
		half("issue", closed),
		half("pr", open),
		half("pr", closed),
		// Runs are a WINDOW and nothing else — Slack's messages rather than issues' two
		// halves. A completed run is never interesting again and an unbounded stream of them
		// is the warehouse a source is not supposed to be, so the last `-runs` created are
		// kept and what falls out is tombstoned.
		//
		// Covered WHOLE rather than split by status, and that costs something worth naming.
		// GitHub's runs listing offers no ordering of its own and its `status` filter takes a
		// single value, so there is no read that returns "everything not finished" — an
		// enumeration of statuses would leave whatever GitHub adds next uncovered, standing
		// forever. So the window covers every status, and a run still in flight when more than
		// `-runs` newer ones have been created falls out of it and is tombstoned: a charter
		// waiting on that run never sees its conclusion. That is this connector's version of
		// Slack's aged-out thread parent, and the lever is the same — `-runs` wants to be
		// comfortably more than a repository creates while its longest job runs.
		g.cover(repo, "run", "*"),
		// Comments are a WINDOW, and Slack's messages are the precedent rather than issues' two
		// halves: a conversation is an unbounded stream, and an entity-viff holding all of one
		// is the warehouse a source is not supposed to be. The most recently updated `-comments`
		// are kept and what falls out is tombstoned — which also makes a comment DELETED inside
		// the window go, where an uncovered one would stand forever.
		g.cover(repo, "comment", "*", "*"),
	}}

	r, sha, err := g.api.readRepo(ctx, repo)
	if err != nil {
		return viffio.Reflection{}, err
	}
	rn.Add(g.SummaryRef(repo), repoPayload(repo, r, sha))

	// The live set, to exhaustion. Bounded by maxOpen, which errors rather than truncating.
	openIssues, err := g.api.listIssues(ctx, repo, "open", "", g.maxOpen, 0)
	if err != nil {
		return viffio.Reflection{}, err
	}
	// The settled window: the most recently updated closed items, which is a window and a
	// catch-up at once — see the note in api.go.
	closedIssues, err := g.api.listIssues(ctx, repo, "closed", "updated", 0, g.settled)
	if err != nil {
		return viffio.Reflection{}, err
	}
	for _, i := range append(openIssues, closedIssues...) {
		if i.isPullRequest() {
			// GitHub returns pull requests from the issues endpoint. Reflecting them here would
			// put one thing under two kinds sharing a number, and would make "every open issue"
			// a question that quietly includes review traffic.
			//
			// Its comment COUNT is not harvested either, though this row carries one and the
			// pulls listing does not. The two listings are windowed separately, so a closed pull
			// request can sit inside the pulls window and past the end of the issues one, and
			// the count would then read 0 and flip as items updated. The comments themselves are
			// entities now, which is the better answer to the question that field was for.
			continue
		}
		rn.Add(g.ItemRef("issue", repo, i.Number), issuePayload(repo, i))
	}

	openPulls, err := g.api.listPulls(ctx, repo, "open", "", g.maxOpen, 0)
	if err != nil {
		return viffio.Reflection{}, err
	}
	closedPulls, err := g.api.listPulls(ctx, repo, "closed", "updated", 0, g.settled)
	if err != nil {
		return viffio.Reflection{}, err
	}
	// DISCUSSIONS ARE A SEPARABLE CLAIM, and the asymmetry is the whole of what Covers is for.
	//
	// A repository with the feature turned off, or a token that cannot see it, or a GraphQL
	// endpoint having a bad minute, all mean the same thing: this pass has nothing true to say
	// about discussions. So it says nothing — the covers are dropped AND the entities with
	// them, which leaves whatever is standing exactly where it is rather than deleting a set
	// nobody looked at.
	//
	// The issues and pull requests get no such treatment, and the difference is not squeamish-
	// ness: a pass that lost them has nothing true left to say at all, so it fails. This is
	// Slack's people beside its channels, one connector later, and it is a job that would
	// otherwise have to be a flag.
	if ds, err := g.readDiscussions(ctx, repo); err != nil {
		g.log("github: %s: reflecting no discussions this pass: %v", repo, err)
	} else {
		rn.Covers = append(rn.Covers,
			half("discussion", open),
			half("discussion", closed))
		for _, d := range ds {
			rn.Add(g.ItemRef("discussion", repo, d.Number), discussionPayload(repo, d))
		}
	}

	// DEPENDABOT ALERTS ARE A SEPARABLE CLAIM TOO, for the discussions' reason: any failed read
	// of them (most often a 403, a credential without Dependabot alerts read or a repository with
	// the alerts switched off) is nothing true to say about alerts rather than "there are none".
	// With -alerts off nothing is asked and nothing is covered.
	if g.alerts {
		if as, err := g.readAlerts(ctx, repo); err != nil {
			g.log("github: %s: reflecting no Dependabot alerts this pass: %v", repo, err)
		} else {
			rn.Covers = append(rn.Covers, g.alertCovers(repo)...)
			for _, a := range as {
				rn.Add(g.AlertRef(repo, a.Number), alertPayload(repo, a))
			}
		}
	}

	// Both listings, and both or neither: an issue-comment read that succeeded beside a review-
	// comment read that failed would cover the whole window while carrying half of it, which
	// tombstones every review comment in the repository.
	conversation, err := g.api.listComments(ctx, repo, "issues", g.comments)
	if err != nil {
		return viffio.Reflection{}, err
	}
	review, err := g.api.listComments(ctx, repo, "pulls", g.comments)
	if err != nil {
		return viffio.Reflection{}, err
	}
	runs, err := g.api.listRuns(ctx, repo, g.runs)
	if err != nil {
		return viffio.Reflection{}, err
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].ID < runs[j].ID })
	for _, r := range runs {
		rn.Add(g.RunRef(repo, r.ID), runPayload(repo, r))
	}

	// CI state lands on the pull request as a field, not as entities of its own. "Is this PR
	// green" is a property of the proposal rather than of the seventeen check runs that
	// produced it, and a kind per check would multiply the busiest slice in the viff instance to answer
	// a question nobody asks in that form. A charter that wants the failing job follows `url`.
	//
	// Derived from the runs already read, by head sha, so it costs no request at all — where
	// asking GitHub per pull request would cost one each and put the budget somewhere it does
	// not belong. A pull request whose head has no run in the window carries no `checks` field,
	// which is absent rather than wrong.
	checks := checksByHeadSHA(runs)
	for _, p := range append(openPulls, closedPulls...) {
		payload := pullPayload(repo, p)
		if p.Head != nil {
			if c, ok := checks[p.Head.SHA]; ok {
				payload["checks"] = c
			}
		}
		g.withTrees(ctx, repo, p, payload)
		rn.Add(g.ItemRef("pr", repo, p.Number), payload)
	}

	// COMMENTS LAST, EACH AFTER THE ITEM IT IS ON. A reflection is written an entity at a time
	// in this order, and a rule about a comment reads the item it is on: a comment written
	// ahead of its pull request fires that rule at a read of nothing, and the pull request
	// arriving afterwards is no change to the comment, so nothing fires it again
	// (signadot/viff#23).
	//
	// AN ITEM LASTS AS LONG AS ITS COMMENTS ARE STILL ARRIVING. A comment whose item no listing
	// returned has its item read by number and carried, where the comment is no older than the
	// settled window reaches (stillArriving): on an item opened between this pass's listings,
	// or on one closed and past the settled window. That window is the most recently updated
	// closed items, and GitHub does not count every comment as an update of what it is on (an
	// edited review comment is none), so the window alone would let a pull request go while its
	// comments are still arriving. It costs a request per such item per pass, and there are few.
	//
	// A COMMENT OLDER THAN THE SETTLED WINDOW REACHES, ON AN ITEM PAST IT, IS LEFT OUT, and so
	// leaves with its item. The comment window is a count and the settled window is another,
	// and in a quiet repository the comments reach years further back than the items do: most
	// of them are on items long settled. Reading each of those by number is a request per item
	// per pass for good, a pass of several repositories then outlasts the time a reflect is
	// given, and nothing of GitHub is reflected at all.
	//
	// A comment GitHub has no item for is left out too, and so leaves, being covered and absent.
	reach := settledReach(g.settled, closedIssues, closedPulls)
	carried := map[int]bool{}
	for _, e := range rn.Entities {
		if n, ok := g.itemNumber(repo, e.Ref); ok {
			carried[n] = true
		}
	}
	for _, half := range []struct {
		comments []comment
		kind     string
	}{{conversation, "conversation"}, {review, "review"}} {
		for _, c := range half.comments {
			n := c.number()
			if _, asked := carried[n]; asked || n <= 0 {
				continue // n <= 0: a comment that names no item is on none
			}
			if !reach.stillArriving(c, half.kind) {
				// Not asked, and not marked: a later comment on the same item, newer than
				// the reach, still has it read.
				continue
			}
			item, err := g.commentedItem(ctx, repo, n, half.kind, checks)
			if err != nil {
				return viffio.Reflection{}, err
			}
			rn.Entities = append(rn.Entities, item.Entities...)
			carried[n] = len(item.Entities) > 0
		}
	}
	// Reviews after every pull request the pass carries: one read by number for
	// its comments has its reviews too, so a review stands exactly as long as its pull request.
	g.withReviews(ctx, repo, &rn, true, g.cover(repo, "review", "*", "*"))
	for _, c := range conversation {
		if carried[c.number()] {
			rn.Add(g.CommentRef(repo, c.number(), c.ID), commentPayload(repo, c, "conversation"))
		}
	}
	for _, c := range review {
		if carried[c.number()] {
			rn.Add(g.CommentRef(repo, c.number(), c.ID), commentPayload(repo, c, "review"))
		}
	}
	return rn, nil
}

// reach is how far back a pass's settled windows go: the time the oldest closed item of each
// listing was last updated, or the zero time for a listing that returned every closed item
// there is.
type reach struct{ issues, pulls time.Time }

// settledReach reads the reach of a pass's two settled listings. A listing shorter than the
// window is the whole closed set, and reaches back without limit.
func settledReach(window int, closedIssues []issue, closedPulls []pull) reach {
	var r reach
	oldest := func(at *time.Time, updated string) {
		if t, err := time.Parse(time.RFC3339, updated); err == nil && (at.IsZero() || t.Before(*at)) {
			*at = t
		}
	}
	if len(closedIssues) >= window {
		for _, i := range closedIssues {
			oldest(&r.issues, i.UpdatedAt)
		}
	}
	if len(closedPulls) >= window {
		for _, p := range closedPulls {
			oldest(&r.pulls, p.UpdatedAt)
		}
	}
	return r
}

// stillArriving is whether a comment, on an item no listing returned, is recent enough that the
// item is read by number: no older than the settled window of the item's kind reaches.
//
// An item no listing returned is one of three things. It was opened while the pass was reading,
// or GitHub no longer has it, and either way its comment is as new as anything in the pass. Or it
// is closed and was last updated before the reach of its kind's listing: then a comment older
// than that reach is an old comment on a settled item, and a newer one is a comment GitHub did
// not count as an update of the item.
//
// A review comment is on a pull request. A conversation comment is on an issue or a pull
// request, and its listing does not say which: where one kind's listing returned every closed
// item, the item is of the other kind, and otherwise the comment is measured against whichever
// of the two reaches further back. A comment whose time cannot be read is taken as new.
func (r reach) stillArriving(c comment, kind string) bool {
	at, err := time.Parse(time.RFC3339, c.UpdatedAt)
	if err != nil {
		return true
	}
	limit := r.pulls
	if kind != "review" {
		switch {
		case r.pulls.IsZero():
			limit = r.issues
		case r.issues.IsZero():
			limit = r.pulls
		case r.issues.Before(r.pulls):
			limit = r.issues
		}
	}
	return !at.Before(limit)
}

// commentedItem answers for the item a comment of a kind is on, read by its number: a review
// comment is on a pull request; a conversation comment is on an issue or on a pull request, and
// the issue read says which. No entity where GitHub has no such item. checks is reflectItemWith's.
func (g *GitHub) commentedItem(ctx context.Context, repo string, number int, commentKind string, checks map[string]string) (viffio.Reflection, error) {
	kinds := []string{"issue", "pr"}
	if commentKind == "review" {
		kinds = []string{"pr"}
	}
	for _, kind := range kinds {
		item, err := g.reflectItemWith(ctx, targetedItem{kind: kind, repo: repo, number: number}, checks)
		if err != nil || len(item.Entities) > 0 {
			return item, err
		}
	}
	return viffio.Reflection{}, nil
}

// itemNumber is the number of the issue or pull request a ref of repo's names, the two kinds a
// comment is on, which share one numbering.
func (g *GitHub) itemNumber(repo string, ref entity.Ref) (int, bool) {
	in, rest, under := g.under(ref)
	if !under || in != repo || len(rest) != 2 || (rest[0] != "issue" && rest[0] != "pr") {
		return 0, false
	}
	n, err := strconv.Atoi(rest[1])
	return n, err == nil && n > 0
}

// readDiscussions reads both halves, live and settled, or reports why it could not.
//
// Both reads or neither: a live half that succeeded beside a settled half that failed would
// cover the closed set as a window while carrying nothing of it, which tombstones every closed
// discussion the repository has. The covers are declared by the caller only when this returns.
func (g *GitHub) readDiscussions(ctx context.Context, repo string) ([]discussion, error) {
	if g.noDiscus {
		return nil, errDiscussionsSkipped
	}
	live, err := g.api.listDiscussions(ctx, repo, "OPEN", g.maxOpen, 0)
	if err != nil {
		return nil, err
	}
	settled, err := g.api.listDiscussions(ctx, repo, "CLOSED", 0, g.settled)
	if err != nil {
		return nil, err
	}
	return append(live, settled...), nil
}

// errDiscussionsSkipped is the operator having turned discussions off, which reaches converge by
// the same route an unavailable read does: covers dropped, entities dropped, whatever is
// standing left alone.
var errDiscussionsSkipped = fmt.Errorf("github: discussions are switched off for this source")

// checksByHeadSHA reduces the runs to one answer per head sha: what CI most recently said about
// that commit.
//
// The NEWEST run wins, by id, because a re-run is a new run over the same sha and its answer is
// the current one. Deterministic for the same reason every list in this file is sorted — a
// payload that depended on map order would differ between two reads of unchanged data, and
// every entity would be rewritten on every pass.
func checksByHeadSHA(runs []workflowRun) map[string]string {
	newest := map[string]workflowRun{}
	for _, r := range runs {
		if r.HeadSHA == "" {
			continue
		}
		if prev, ok := newest[r.HeadSHA]; !ok || r.ID > prev.ID {
			newest[r.HeadSHA] = r
		}
	}
	out := make(map[string]string, len(newest))
	for sha, r := range newest {
		out[sha] = runState(r)
	}
	return out
}

// runState is the one word a charter reads: what a run concluded, or what it is still doing.
func runState(r workflowRun) string {
	if r.Conclusion != "" {
		return r.Conclusion
	}
	return r.Status
}

// ── payloads ─────────────────────────────────────────────────────────────────
//
// NOTHING HERE MAY DIFFER BETWEEN TWO READS OF UNCHANGED DATA. converge compares the answer
// against the store, so a list in whatever order the API returned it, or anything derived from
// the time of the read, makes every entity differ on every pass: the whole slice is rewritten
// every minute, every trigger over it fires, and lastReflect is stamped forever. Every list
// below is sorted and nothing is clock-derived. Linear sorts an issue's labels for exactly this
// reason; GitHub carries more lists than Linear does.

func repoPayload(repo string, r repository, defaultBranchSha string) entity.Obj {
	org, name, _ := strings.Cut(repo, "/")
	p := entity.Obj{
		"repo": repo, "org": org, "name": name,
		"private": r.Private, "archived": r.Archived, "fork": r.Fork,
	}
	for k, v := range map[string]string{
		"defaultBranch": r.DefaultBranch, "defaultBranchSha": defaultBranchSha,
		// The remote a git mirror is cloned FROM, which is the one field that identifies this
		// repository across the `git:*` slice as well: a git source's repo id is the operator's,
		// so nothing else lines the two up, and a source inventing a cross-root key is what
		// this design forbids. A charter that wants them paired joins on this and writes a
		// derived entity, as scripts/lineage.sh does.
		"cloneUrl": r.CloneURL, "sshUrl": r.SSHURL,
		"description": text(r.Description), "homepage": r.Homepage, "url": r.HTMLURL,
	} {
		if v != "" {
			p[k] = v
		}
	}
	if len(r.Topics) > 0 {
		p["topics"] = sorted(r.Topics)
	}
	return p
}

// issuePayload is what a charter reads an issue as.
//
// `state` is `open`/`closed` — GitHub's own vocabulary, and what the covers are spelled with, so
// it is never absent. A rule matching a label or a milestone title is a rule that breaks when
// somebody tidies a board; a rule matching `state` is not.
func issuePayload(repo string, i issue) entity.Obj {
	p := entity.Obj{
		"repo": repo, "number": i.Number, "title": i.Title, "state": i.State,
		"comments": i.Comments,
	}
	if i.User != nil {
		p["author"] = i.User.Login
	}
	for k, v := range map[string]string{
		"url": i.HTMLURL, "createdAt": i.CreatedAt, "updatedAt": i.UpdatedAt,
		"closedAt": i.ClosedAt, "stateReason": i.StateReason, "body": text(i.Body),
	} {
		if v != "" {
			p[k] = v
		}
	}
	if i.Milestone != nil && i.Milestone.Title != "" {
		p["milestone"] = i.Milestone.Title
	}
	if names := labelNames(i.Labels); len(names) > 0 {
		p["labels"] = names
	}
	if logins := userLogins(i.Assignees); len(logins) > 0 {
		p["assignees"] = logins
	}
	return p
}

// pullPayload is what a charter reads a pull request as.
//
// `headSha` is the join to a git source: a `git.<repo>.commit.<sha>` is addressed by the same
// sha, so "the commit this proposes" is a field read rather than a key anybody minted.
//
// `requestedReviewers` and `requestedTeams` are whom a review is WAITING ON, and only that:
// GitHub drops a reviewer from the list when they submit a review and adds them back when one is
// requested again, so "my login is in it" is "this waits on me". A reviewer who has reviewed is
// not here; what they said is a record of its own, `review.<n>.<id>` (reviews.go).
func pullPayload(repo string, p pull) entity.Obj {
	out := entity.Obj{
		"repo": repo, "number": p.Number, "title": p.Title, "state": p.State,
		// The pulls listing has no `merged`, only `merged_at`, so a listed pull request would say
		// false for every one; the single-pull read has both.
		"draft": p.Draft, "merged": p.Merged || p.MergedAt != "",
	}
	if p.User != nil {
		out["author"] = p.User.Login
	}
	if p.Base != nil {
		out["base"] = p.Base.Ref
	}
	if p.Head != nil {
		out["head"] = p.Head.Ref
		out["headSha"] = p.Head.SHA
	}
	for k, v := range map[string]string{
		"url": p.HTMLURL, "createdAt": p.CreatedAt, "updatedAt": p.UpdatedAt,
		"closedAt": p.ClosedAt, "mergedAt": p.MergedAt, "body": text(p.Body),
	} {
		if v != "" {
			out[k] = v
		}
	}
	if names := labelNames(p.Labels); len(names) > 0 {
		out["labels"] = names
	}
	if logins := userLogins(p.Assignees); len(logins) > 0 {
		out["assignees"] = logins
	}
	if logins := userLogins(p.RequestedReviewers); len(logins) > 0 {
		out["requestedReviewers"] = logins
	}
	if slugs := teamSlugs(p.RequestedTeams); len(slugs) > 0 {
		out["requestedTeams"] = slugs
	}
	return out
}

// runPayload is what a charter reads a workflow run as.
//
// MATCH `conclusion`, NOT A TRANSITION, and this is the connector where somebody will expect
// otherwise. A run goes queued → in_progress → completed inside a minute, so a pass will
// frequently collapse all three into one write and a rule matching `status: in_progress` may
// never fire for a run that fired every trigger it was supposed to. That is not a defect to
// fix: viff promises the last observed state rather than every state, and the trigger model
// says the corresponding thing about creates and updates — express "only the first time" as a
// state latch, not an edge.
func runPayload(repo string, r workflowRun) entity.Obj {
	p := entity.Obj{
		"repo": repo, "id": r.ID, "status": r.Status,
		"runNumber": r.RunNumber, "attempt": r.RunAttempt,
	}
	if r.Actor != nil {
		p["actor"] = r.Actor.Login
	}
	for k, v := range map[string]string{
		"workflow": r.Name, "event": r.Event, "conclusion": r.Conclusion,
		"branch": r.HeadBranch,
		// The join to a git source and to the pull request this ran for, both by the same
		// field: a `git.<repo>.commit.<sha>` is addressed by this sha, and so is a PR's head.
		"headSha": r.HeadSHA, "url": r.HTMLURL,
		"startedAt": r.CreatedAt, "updatedAt": r.UpdatedAt,
	} {
		if v != "" {
			p[k] = v
		}
	}
	return p
}

// discussionPayload is what a charter reads a discussion as.
//
// `state` is spelled open/closed like an issue's rather than carrying GitHub's `closed` boolean
// straight through, because it is what the covers are spelled with and what a rule about "an
// open thing" matches — one vocabulary across the three set-shaped kinds rather than two.
//
// A discussion's number space is its OWN: `github.<org>.<name>.issue."1"` and
// `github.<org>.<name>.discussion."1"` are different things with the same number, which is fine
// because the kind is a level of the address — and worth saying because `#1` alone reads like an
// identifier and is not one.
func discussionPayload(repo string, d discussion) entity.Obj {
	state := "open"
	if d.Closed {
		state = "closed"
	}
	p := entity.Obj{
		"repo": repo, "number": d.Number, "title": d.Title, "state": state,
		"answered": d.IsAnswered, "comments": d.Comments.TotalCount,
	}
	if d.Author != nil {
		p["author"] = d.Author.Login
	}
	if d.Category != nil && d.Category.Name != "" {
		p["category"] = d.Category.Name
	}
	for k, v := range map[string]string{
		"url": d.URL, "createdAt": d.CreatedAt, "updatedAt": d.UpdatedAt,
		"closedAt": d.ClosedAt, "body": text(d.Body),
	} {
		if v != "" {
			p[k] = v
		}
	}
	return p
}

// commentPayload is what a charter reads a comment as.
//
// `on` is the number of the issue or pull request it hangs off, and the join is the ref rather
// than a guess: `github.<org>.<name>.issue.<n>` and `github.<org>.<name>.pr.<n>` are two
// addresses and exactly one of them exists, so a rule that has a comment can read the thing it is about
// without this payload having to say which kind it was.
//
// `kind` is the comment's own nature: a conversation comment — which is what an issue has and
// what a pull request's discussion is, since a PR's conversation IS an issue's — or a review
// comment, which hangs off a line of a diff.
//
// A review comment says where it is and what it answers, each where GitHub gives it: `path`,
// `line`, `startLine`, `startSide`, `side`, `commitId`, `inReplyTo` (the thread's first
// comment), and `diffHunk`, capped (reviewHunk). An outdated comment's line is null at GitHub and
// absent here, and its hunk is then the only record of the code it was on. A conversation
// comment gains none of them.
func commentPayload(repo string, c comment, kind string) entity.Obj {
	p := entity.Obj{"repo": repo, "on": c.number(), "id": c.ID, "kind": kind}
	if c.User != nil {
		p["author"] = c.User.Login
		// AND THE ACCOUNT'S NUMBER, which survives a rename: a comment is evidence of who wrote it,
		// and an identity binding keys on the number (git-issue 9b4azhtjh12kszwyqsn0).
		if c.User.ID != 0 {
			p["authorId"] = c.User.ID
		}
	}
	for k, v := range map[string]string{
		"body": text(c.Body), "url": c.HTMLURL,
		"createdAt": c.CreatedAt, "updatedAt": c.UpdatedAt,
	} {
		if v != "" {
			p[k] = v
		}
	}
	if kind != "review" {
		return p
	}
	hunk, cut := reviewHunk(text(c.DiffHunk), c.hunkAt())
	for k, v := range map[string]string{
		"path": c.Path, "side": c.Side, "commitId": c.CommitID, "diffHunk": hunk,
	} {
		if v != "" {
			p[k] = v
		}
	}
	if cut {
		p["diffHunkTruncated"] = true
	}
	if c.Line != nil {
		p["line"] = *c.Line
	}
	// A multi-line comment's first line, with its side: one may start on LEFT and end on RIGHT,
	// and an old file's line number beside `side: RIGHT` would read as a new file's.
	if c.StartLine != nil {
		p["startLine"] = *c.StartLine
		p["startSide"] = cmp.Or(c.StartSide, c.Side, "RIGHT")
	}
	if c.InReplyToID != 0 {
		p["inReplyTo"] = c.InReplyToID
	}
	return p
}

// How much of a review comment's hunk the payload keeps: the last hunkLines lines, or for a
// multi-line comment its lines and hunkContext before them if that is more. GitHub's hunk runs
// from the hunk's header to the commented line, which can be hundreds of lines into a large
// hunk, and a comment window holds 200 comments.
const (
	hunkLines   = 20
	hunkContext = 3
)

// hunkAt is where in its hunk a review comment stands: the side it ends on, and for a
// multi-line comment the side and line it starts on and how many lines of its side it spans.
type hunkAt struct {
	side, startSide string
	start, span     int  // 0 on a single-line comment
	original        bool // start is an original line, which is what the hunk's header numbers
}

// hunkAt reads a comment's place in its hunk from the lines it was written on, which its hunk is,
// and which GitHub keeps on an outdated comment whose line has gone null; the current ones stand
// in where those are absent, and are not the header's numbers.
func (c comment) hunkAt() hunkAt {
	at := hunkAt{side: cmp.Or(c.Side, "RIGHT"), original: true}
	at.startSide = cmp.Or(c.StartSide, at.side)
	start, line := c.OriginalStartLine, c.OriginalLine
	if start == nil || line == nil {
		start, line, at.original = c.StartLine, c.Line, false
	}
	if start == nil || *start <= 0 {
		return at
	}
	at.start = *start
	if line != nil && at.startSide == at.side && *line >= *start {
		at.span = *line - *start + 1
	}
	return at
}

// hunkHeader reads the first old and new line numbers off a hunk's `@@ -a,b +c,d @@` header.
var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// reviewHunk is a review comment's diff_hunk cut from the front: its `@@` header kept, then the
// last lines, which end at the commented line. It says whether it cut anything.
//
// A multi-line comment keeps the line it starts on and hunkContext before it. With a header,
// which is how GitHub sends a hunk, that line is found by walking the hunk forward, numbering old
// lines (context and `-`) from the header's -a and new ones (context and `+`) from its +c; a
// `\ No newline` marker is neither. That finds the start whatever stands between it and the end,
// and on whichever side it is, so a comment starting on LEFT and ending on RIGHT keeps its `-`
// lines too. A start the hunk does not hold keeps the last hunkLines lines, as a single line does.
//
// Without a header, or with only the current lines, which are not the header's numbers, the span
// is counted back from the end in lines of the comment's side — context and `+` for RIGHT,
// context and `-` for LEFT — which is exact for a comment on one side.
func reviewHunk(hunk string, at hunkAt) (string, bool) {
	if hunk == "" {
		return "", false
	}
	lines := strings.Split(hunk, "\n")
	var header []string
	if strings.HasPrefix(lines[0], "@@") {
		header, lines = lines[:1], lines[1:]
	}
	from := len(lines) - hunkLines
	if m := hunkHeader.FindStringSubmatch(strings.Join(header, "")); m != nil && at.start > 0 && at.original {
		if i := startIndex(lines, m, at); i >= 0 {
			from = min(from, i-hunkContext)
		}
	} else if at.span > 0 {
		other := byte('-')
		if at.side == "LEFT" {
			other = '+'
		}
		i, n := len(lines), 0
		for n < at.span && i > 0 {
			i--
			if l := lines[i]; l == "" || (l[0] != other && l[0] != '\\') {
				n++
			}
		}
		from = min(from, i-hunkContext)
	}
	if from <= 0 {
		return hunk, false
	}
	return strings.Join(append(header, lines[from:]...), "\n"), true
}

// startIndex is the index in lines, the hunk below its header m, of the line a comment starts on,
// or -1 when the hunk does not hold it.
func startIndex(lines, m []string, at hunkAt) int {
	old, _ := strconv.Atoi(m[1])
	cur, _ := strconv.Atoi(m[2])
	for i, l := range lines {
		kind := byte(' ')
		if l != "" {
			kind = l[0]
		}
		switch {
		case kind == '\\':
			continue
		case at.startSide == "LEFT" && kind != '+' && old == at.start,
			at.startSide != "LEFT" && kind != '-' && cur == at.start:
			return i
		}
		if kind != '+' {
			old++
		}
		if kind != '-' {
			cur++
		}
	}
	return -1
}

func labelNames(ls []label) []string {
	out := make([]string, 0, len(ls))
	for _, l := range ls {
		if l.Name != "" {
			out = append(out, l.Name)
		}
	}
	return sorted(out)
}

func userLogins(us []user) []string {
	out := make([]string, 0, len(us))
	for _, u := range us {
		if u.Login != "" {
			out = append(out, u.Login)
		}
	}
	return sorted(out)
}

func teamSlugs(ts []team) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		if t.Slug != "" {
			out = append(out, t.Slug)
		}
	}
	return sorted(out)
}

// text normalises a free-text field from GitHub — a body, a comment, a description — to LF line
// endings, and nothing more.
//
// IT WAS ALSO A WORKAROUND, AND NO LONGER IS. Until go-tony v0.0.119 a multi-line string
// rendered as a block scalar whose content had a line ending in whitespace — or a trailing blank
// line — emitted its next sibling key at column zero, so the document viff was handed did not
// parse and every pass failed. GitHub's web UI submits CRLF, which makes `test 2\r\n` a line
// ending in whitespace, so a single comment on a real pull request was enough to freeze the
// whole slice; markdown's hard line break is two trailing spaces, so the next one would have
// done it again. Item 21 of tony-format#f69agjyeh12ksa25cnn0, fixed in v0.0.119, which is what
// let the right-trimming and blank-collapsing this used to do come back out — they cost markdown
// its line break, and they were only ever buying a document that parsed.
//
// The LF normalisation stays on its own terms: a line ending is a convention of whatever typed
// the text rather than a fact about it, and a charter matching a body should not have to know
// which one the author's editor used.
func text(s string) string {
	if !strings.ContainsRune(s, '\r') {
		return s
	}
	return strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
}

// sorted returns the list in one order, so a re-read of the same item is not a change.
func sorted(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
