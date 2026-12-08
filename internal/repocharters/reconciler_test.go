package repocharters_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/runner/runnerd/runnerdtest"

	"go.viff.dev/viff/internal/repocharters"
	"go.viff.dev/viff/internal/viffd"
	"go.viff.dev/viff/internal/viffd/viffdtest"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	viffio "go.viff.dev/viff/pkg/io"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/runner/runnerd/stock"
	"go.viff.dev/viff/pkg/schedule"
)

// main moves the reflected main of r to sha with the charters tree given, as the git io would.
func mainAt(t *testing.T, srv *viffd.Server, sha, tree string) {
	t.Helper()
	entitytest.Set(t, srv.Store, entity.RefAt("git", "r", "ref", "main"), entity.Obj{
		"repo": "r", "name": "main", "sha": sha, "type": "commit", "tree": entity.Obj{"charters": tree},
	}.Payload())
}

// liveAt moves the reflected record viff/live of r to its entry, holding the charters tree given
// and naming the commit of main it came from, as the git io's reflection would once it made the
// record or appended to it.
func liveAt(t *testing.T, srv *viffd.Server, entry, tree, from string) {
	t.Helper()
	entitytest.Set(t, srv.Store, entity.RefAt("git", "r", "record", "live"), entity.Obj{
		"repo": "r", "name": "live", "sha": entry, "tree": tree, "from": from,
	}.Payload())
}

// prAt reflects an open pull request #n of r onto main, its head at sha, as the github io does
// with `-tree .viff/charters`: changing the charters to the tree given, or, given none, leaving
// them as they were where it branched.
func prAt(t *testing.T, srv *viffd.Server, n int, sha, tree string) {
	t.Helper()
	pr := entity.Obj{
		"repo": "signadot/r", "number": n, "state": "open", "base": "main", "head": fmt.Sprintf("topic-%d", n), "headSha": sha,
		"updatedAt": time.Now().UTC().Format(time.RFC3339Nano),
	}
	if tree != "" {
		pr["changes"] = entity.Obj{"charters": tree}
	} else {
		pr["changes"] = entity.Removed() // a write merges; the io's reflection drops the field
	}
	entitytest.Set(t, srv.Store, entity.RefAt("github", "signadot", "r", "pr", fmt.Sprint(n)), pr.Payload())
}

// installedBy answers an install input as the git io's out half would: the status beside it
// saying which tree was installed, for which entry of viff/live, from which commit, and taking
// away a refusal standing before it in the same write (pkg/io/out.go).
func installedBy(t *testing.T, srv *viffd.Server, tree, entry, from string) {
	t.Helper()
	ioLatency()
	entitytest.Set(t, srv.Store, entity.RefAt("repo-charters", "r", "install", tree+"~status"), entity.Obj{
		"tree": tree, "sha": entry, "from": from, "address": "repos.r", "charters": 1, "to": "install.repos.r",
		"at":    time.Now().UTC().Format(time.RFC3339),
		"error": entity.Removed(), "failed": entity.Removed(), "failedAt": entity.Removed(), "failedOn": entity.Removed(),
	}.Payload())
}

// checkedBy answers a check input as the git io's out half would: the tree, and the viff instance's
// verdict on it (pkg/io/gitcheck.go).
func checkedBy(t *testing.T, srv *viffd.Server, tree, verdict, refusal string) {
	t.Helper()
	ioLatency()
	st := entity.Obj{"tree": tree, "address": "repos.r", "verdict": verdict, "to": "check.repos.r",
		"checkedAt": time.Now().UTC().Format(time.RFC3339)}
	if refusal != "" {
		st["refusal"] = refusal
	}
	entitytest.Set(t, srv.Store, entity.RefAt("repo-charters", "r", "check", tree+"~status"), st.Payload())
}

// statusUnder is the commit status a github input asks for under a context.
func statusUnder(p entity.Payload, context string) entity.Payload {
	return entity.Get(entity.Get(p, "commitStatus"), context)
}

// ioLatency is the time a real io takes between reading an input and answering it. The rule
// over the install place is woken by the input's own write, and a firing about the status that
// is still in flight when the status changes is not evaluated again for that change (the engine
// defers only a commit that did not change the subject: internal/trigger/edge.go, claimOrDefer); the io's
// answer, seconds after its input on a deployment, never lands inside that window, and a test
// writing it in the same instant would.
func ioLatency() { time.Sleep(150 * time.Millisecond) }

// refusedBy answers an install input as the out half records a refusal for good: the error, and
// the tree, entry, commit and address the io says beside it (pkg/io/gitinstall.go), and nothing else.
func refusedBy(t *testing.T, srv *viffd.Server, tree, entry, from, why string) {
	t.Helper()
	ioLatency()
	entitytest.Set(t, srv.Store, entity.RefAt("repo-charters", "r", "install", tree+"~status"), entity.Obj{
		"tree": tree, "sha": entry, "from": from, "address": "repos.r",
		"error": why, "failed": "permanent", "failedOn": "abcd", "failedAt": time.Now().UTC().Format(time.RFC3339),
	}.Payload())
}

func waitEntity(t *testing.T, srv *viffd.Server, ref entity.Ref, want func(entity.Payload) bool) entity.Payload {
	t.Helper()
	deadline := time.After(waitLong)
	for {
		e, ok, _ := srv.Store.Get(ref)
		if ok && want(e.Payload) {
			return e.Payload
		}
		select {
		case <-deadline:
			var have any
			if ok {
				have = entity.ToObj(e.Payload)
			}
			t.Fatalf("%s never became what was waited for; have %v", ref, have)
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// waitLong is how long these tests wait for what they expect before saying it never came. The
// reconciler scenario makes over two thousand commits, and by its end a step takes the engine
// tens of seconds; a wait that is met costs nothing.
const waitLong = 150 * time.Second

// waitQuestionFor waits for the pending question the propose task about a candidate tree
// asks, and answers its id: the task's id, which says the firing, and the number of the call.
func waitQuestionFor(t *testing.T, srv *viffd.Server, repo, tree string) string {
	t.Helper()
	task := "repo-charters." + repo + ".propose@repo-charters." + repo + ".candidate." + tree + "@"
	deadline := time.After(waitLong)
	for {
		for _, e := range entity.Below(srv.Store, mirror.IsAsk, 1, entity.ViffRoot, mirror.AskSystem) {
			if strings.HasPrefix(mirror.TaskFrom(e.Payload), task) && entity.Str(e.Payload, "status") == mirror.QuestionPending {
				return e.Ref.Name()
			}
		}
		select {
		case <-deadline:
			have, _, _ := srv.Store.Get(entity.RefAt("repo-charters", repo, "candidate", tree))
			for _, e := range entity.Below(srv.Store, mirror.IsTask, 1, entity.ViffRoot, mirror.System, mirror.InstanceKind) {
				if strings.HasPrefix(e.Ref.Name(), task) {
					t.Logf("its task %s: %v", e.Ref.Name(), entity.ToObj(e.Payload))
				}
			}
			for _, e := range entity.Below(srv.Store, mirror.IsAsk, 1, entity.ViffRoot, mirror.AskSystem) {
				if strings.HasPrefix(mirror.TaskFrom(e.Payload), task) {
					t.Logf("its question %s: %v", e.Ref.Name(), entity.ToObj(e.Payload))
				}
			}
			t.Fatalf("the propose task about %s never asked; the candidate is %v", tree, entity.ToObj(have.Payload))
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// A repository whose id is `viff` installs like any other: its package is
// `repo-charters.viff`, and its outboxes are plain names inside it, not `viff.install`, which
// the outbox check reads as viff's own half (staging's first ship refused it so).
func TestTheReconcilerInstallsForARepositoryCalledViff(t *testing.T) {
	srv := viffdtest.Server(t, runnerdtest.Scripted, entitytest.Store(t))
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	for _, io := range []map[string]any{
		{"name": "git", "root": "git", "url": "http://git-iod:9801", "owns": []any{map[string]any{"at": "git.viff"}},
			"out": map[string]any{"places": []any{"git.viff.out"}, "as": "agent:git-iod"}},
		{"name": "github", "root": "github", "url": "http://github-iod:9801", "owns": []any{map[string]any{"at": "github.signadot.viff"}},
			"out": map[string]any{"places": []any{"github.signadot.viff.out"}, "as": "agent:github-iod"}},
	} {
		resp := installIO(t, ts, "user:"+tester, io)
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("installing the %s io = %s", io["name"], resp.Status)
		}
	}
	charter, err := repocharters.Render(repocharters.Params{Repo: "viff", GitHub: "signadot/viff", InstallAt: "repos.viff", Answerers: []string{"user:*"}})
	if err != nil {
		t.Fatal(err)
	}
	installCharter(t, ts, "repo-charters.viff", string(charter))
}

// A reconciler rendered for another branch follows that branch: its tree is a candidate, and so is
// what a pull request onto it proposes, while main and a pull request onto main propose nothing.
func TestTheReconcilerFollowsItsBranch(t *testing.T) {
	srv := viffdtest.Server(t, runnerdtest.Scripted, entitytest.Store(t))
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	for _, io := range []map[string]any{
		{"name": "git", "root": "git", "url": "http://git-iod:9801", "owns": []any{map[string]any{"at": "git.r"}},
			"out": map[string]any{"places": []any{"git.r.out"}, "as": "agent:git-iod"}},
		{"name": "github", "root": "github", "url": "http://github-iod:9801", "owns": []any{map[string]any{"at": "github.signadot.r"}},
			"out": map[string]any{"places": []any{"github.signadot.r.out"}, "as": "agent:github-iod"}},
	} {
		resp := installIO(t, ts, "user:"+tester, io)
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("installing the %s io = %s", io["name"], resp.Status)
		}
	}
	charter, err := repocharters.Render(repocharters.Params{Repo: "r", GitHub: "signadot/r", Branch: "master", InstallAt: "repos.r", Answerers: []string{"user:*"}})
	if err != nil {
		t.Fatal(err)
	}
	installCharter(t, ts, "repo-charters.r", string(charter))

	const onMain, onMaster, ontoMain, ontoMaster = "aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111", "bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222",
		"cccc3333cccc3333cccc3333cccc3333cccc3333", "dddd4444dddd4444dddd4444dddd4444dddd4444"
	// What does not concern it is written first, so by the time what does is seen, the rest has been.
	mainAt(t, srv, strings.Repeat("1", 40), onMain)
	prAt(t, srv, 1, strings.Repeat("3", 40), ontoMain)
	entitytest.Set(t, srv.Store, entity.RefAt("git", "r", "ref", "master"), entity.Obj{
		"repo": "r", "name": "master", "sha": strings.Repeat("2", 40), "type": "commit", "tree": entity.Obj{"charters": onMaster},
	}.Payload())
	pr := entity.Obj{
		"repo": "signadot/r", "number": 2, "state": "open", "base": "master", "head": "topic-2", "headSha": strings.Repeat("4", 40),
		"updatedAt": time.Now().UTC().Format(time.RFC3339Nano), "changes": entity.Obj{"charters": ontoMaster},
	}
	entitytest.Set(t, srv.Store, entity.RefAt("github", "signadot", "r", "pr", "2"), pr.Payload())

	waitEntity(t, srv, entity.RefAt("repo-charters", "r", "state", "main"), func(p entity.Payload) bool { return entity.Str(p, "tree") == onMaster })
	waitEntity(t, srv, entity.RefAt("repo-charters", "r", "candidate", ontoMaster), func(p entity.Payload) bool { return entity.Str(p, "tree") == ontoMaster })
	waitEntity(t, srv, entity.RefAt("repo-charters", "r", "pull", "2"), func(p entity.Payload) bool { return entity.Str(p, "tree") == ontoMaster })
	for _, ref := range []entity.Ref{
		entity.RefAt("repo-charters", "r", "candidate", onMain),
		entity.RefAt("repo-charters", "r", "candidate", ontoMain),
		entity.RefAt("repo-charters", "r", "pull", "1"),
	} {
		if _, ok, _ := srv.Store.Get(ref); ok {
			t.Errorf("%s stands: the reconciler for master read main", ref)
		}
	}
}

// The reconciler: main's charters tree is a candidate; an unanswered one is asked about; a yes on
// main's tree makes the record viff/live hold it, and the tree viff/live holds is handed to the
// git io to install; the io's answer records what runs. A candidate asked about while viff/live
// stands rides an issue with viff's statuses on main's commit, closed as superseded when main
// moves on and closed by its install; a commit to main that leaves the charters alone installs
// nothing; a rollback to a tree answered before appends to viff/live with no second ask; a no
// closes the issue with the status failed; and an install the io refuses is an issue.
func TestTheRepoChartersReconcilerInstallsWhatIsApproved(t *testing.T) {
	// The whole story takes nine minutes where rules run as records, and is asked for by
	// name. It is twenty steps over a dozen candidates, and at every commit that changes one
	// candidate each rule about candidates is taken again for every candidate it selects
	// (docs/platform/engine.md, "The cursor and the take"): a firing that writes what already stands
	// is still a record, a mark and a hold, about eight commits: 5,880 commits in the story's
	// first 200 seconds. TestARefusedInstallIsAskedAgainWhenTheCheckFindsItInstalls and the
	// two tests after this one run the same charter by default.
	if os.Getenv("VIFF_LONG_SCENARIOS") == "" {
		t.Skip("nine minutes; run with VIFF_LONG_SCENARIOS=1")
	}
	dir := t.TempDir()
	// Hosted as `viff up` hosts tasks, so a call list can ask.
	drivers := stock.New(stock.Open(), stock.Secrets{}, dir, io.Discard)
	srv := viffdtest.Server(t, drivers.Build, entitytest.Store(t))
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// The git io and the github io, as registered on a deployment.
	for _, io := range []map[string]any{
		{"name": "git", "root": "git", "url": "http://git-iod:9801", "owns": []any{map[string]any{"at": "git.r"}},
			"out": map[string]any{"places": []any{"git.r.out"}, "as": "agent:git-iod"}},
		{"name": "github", "root": "github", "url": "http://github-iod:9801", "owns": []any{map[string]any{"at": "github.signadot.r"}},
			"out": map[string]any{"places": []any{"github.signadot.r.out"}, "as": "agent:github-iod"}},
	} {
		resp := installIO(t, ts, "user:"+tester, io)
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("installing the %s io = %s", io["name"], resp.Status)
		}
	}
	// Answered by anybody viff knows, as on staging: the rendering adds the git io, whose sweep
	// settles questions nothing proposes any more.
	charter, err := repocharters.Render(repocharters.Params{Repo: "r", GitHub: "signadot/r", InstallAt: "repos.r", Answerers: []string{"user:*"}})
	if err != nil {
		t.Fatal(err)
	}
	installCharter(t, ts, "repo-charters.r", string(charter))
	// The outboxes the install holds out to the iods are the places the rules derive into: an
	// io reads what it is sent from exactly there, and a declaration that named another place
	// would leave every input unread (the trial found that one).
	for place, wants := range map[string][]string{
		"git.r.out":             {"repo-charters.r.install", "repo-charters.r.check", "repo-charters.r.out.git"},
		"github.signadot.r.out": {"repo-charters.r.out.github"},
	} {
		io := map[string]string{"git.r.out": "agent:git-iod", "github.signadot.r.out": "agent:github-iod"}[place]
		req, err := http.NewRequest(http.MethodGet, ts.URL+"/outboxes?to="+place+"&format=tony", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(api.PrincipalHeader, io)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body := readBody(t, resp)
		resp.Body.Close()
		for _, want := range wants {
			if !strings.Contains(body, "from: "+want) {
				t.Fatalf("outboxes to %s = %q, want one from %s", place, body, want)
			}
		}
	}

	const treeA, treeB = "aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111", "bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222"
	sha := func(n int) string { return strings.Repeat(fmt.Sprint(n), 40) }
	// entry is viff/live's entry for main's commit n: a commit of its own, not main's.
	entry := func(n int) string { return "e" + strings.Repeat(fmt.Sprint(n), 39) }
	gitIn := func(id string) entity.Ref { return entity.RefAt("repo-charters", "r", "out", "git", id) }
	ghIn := func(id string) entity.Ref { return entity.RefAt("repo-charters", "r", "out", "github", id) }
	installIn := func(tree string) entity.Ref { return entity.RefAt("repo-charters", "r", "install", tree) }
	running := entity.RefAt("repo-charters", "r", "running")
	answerSaying := func(qid, choice, say string) {
		t.Helper()
		body := "{choice: " + choice + "}"
		if say != "" {
			body = "{choice: " + choice + ", say: [\"" + say + "\"]}"
		}
		if resp := postAs(t, "user:"+tester, ts.URL+answerPath(qid), "application/tony", body); resp.StatusCode/100 != 2 {
			t.Fatalf("answer %s = %s: %s", choice, resp.Status, readBody(t, resp))
		}
	}
	answer := func(qid, choice string) { answerSaying(qid, choice, "") }

	// 1. A tree on main: a candidate and its question; nothing asked of the iods yet, and no
	// candidate's issue, since viff/live does not stand.
	mainAt(t, srv, sha(1), treeA)
	cand := entity.RefAt("repo-charters", "r", "candidate", treeA)
	waitEntity(t, srv, cand, func(p entity.Payload) bool { return entity.Str(p, "tree") == treeA })
	var qid string
	qid = waitQuestionFor(t, srv, "r", treeA)
	if _, ok, _ := srv.Store.Get(installIn(treeA)); ok {
		t.Fatal("an install was asked for before the question was answered")
	}
	// And checked, apart from the question: the git io is asked what an install would do.
	chk := waitEntity(t, srv, entity.RefAt("repo-charters", "r", "check", treeA), func(entity.Payload) bool { return true })
	if entity.Str(chk, "to") != "check.repos.r" || entity.Str(chk, "tree") != treeA {
		t.Fatalf("check input = %v", entity.ToObj(chk))
	}
	checkedBy(t, srv, treeA, "installs", "")
	waitEntity(t, srv, ghIn(treeA), func(p entity.Payload) bool { return entity.Str(statusUnder(p, "viff/check"), "state") == "success" })

	// 2. Yes: viff/live is made holding the tree, from the candidate's commit. Nothing is
	// installed until viff/live holds the tree.
	answer(qid, "proceed")
	waitEntity(t, srv, cand, func(p entity.Payload) bool { return strings.Contains(entity.Str(p, "answer"), "chose proceed") })
	made := waitEntity(t, srv, gitIn("live-made"), func(p entity.Payload) bool { return entity.Str(p, "from") == sha(1) })
	if entity.Str(made, "to") != "record.live" || entity.Str(made, "tree") != treeA || fmt.Sprint(entity.ToObj(made)["create"]) != "true" {
		t.Fatalf("the input making viff/live = %v", entity.ToObj(made))
	}
	if _, ok, _ := srv.Store.Get(installIn(treeA)); ok {
		t.Fatal("an install was asked for before viff/live held the tree")
	}
	// Before viff/live stands, and before main was reflected, the rules that read them wait and
	// none goes wrong: a reconciler for a repository whose charters are never installed is in
	// this state for good, and a rule whose read fails says so in the log at every firing
	// (staging's live-check did, once a minute).
	if body := status(t, ts); strings.Contains(body, "firings") {
		t.Fatalf("a rule's firing went wrong before viff/live stood: %s", body)
	}
	// 3. The io made it; the tree viff/live holds is installed, for viff/live's entry, from
	// main's commit.
	liveAt(t, srv, entry(1), treeA, sha(1))
	in := waitEntity(t, srv, installIn(treeA), func(p entity.Payload) bool { return entity.Str(p, "sha") == entry(1) })
	if entity.Str(in, "to") != "install.repos.r" || entity.Str(in, "tree") != treeA || entity.Str(in, "from") != sha(1) {
		t.Fatalf("install input = %v", entity.ToObj(in))
	}
	installedBy(t, srv, treeA, entry(1), sha(1))
	waitEntity(t, srv, running, func(p entity.Payload) bool {
		return entity.Str(p, "tree") == treeA && entity.Str(p, "sha") == entry(1) && entity.Str(p, "from") == sha(1)
	})
	// The first candidate never had an issue: what stands under its name is the statuses on
	// main's commit alone, with no `to`, which no io reads.
	ghA := waitEntity(t, srv, ghIn(treeA), func(p entity.Payload) bool { return statusUnder(p, "viff") != nil })
	if entity.Str(ghA, "to") != "" || entity.Str(statusUnder(ghA, "viff"), "state") != "success" ||
		entity.Str(statusUnder(ghA, "viff"), "sha") != sha(1) || entity.Str(statusUnder(ghA, "viff/check"), "state") != "success" {
		t.Fatalf("the first tree's github input = %v", entity.ToObj(ghA))
	}
	// Nothing for the git io under the tree's name: no tag, no branch.
	if p, ok, _ := srv.Store.Get(gitIn(treeA)); ok {
		t.Errorf("a git input stands for the tree: %v", entity.ToObj(p.Payload))
	}

	// 4. Main moves to another tree: a question, on the candidate's issue, saying how to see the
	// change against what runs, with the status pending on main's commit; nothing installed or
	// moved until it is answered.
	mainAt(t, srv, sha(2), treeB)
	var qidB string
	qidB = waitQuestionFor(t, srv, "r", treeB)
	issueB := waitEntity(t, srv, ghIn(treeB), func(p entity.Payload) bool { return entity.Str(p, "asks") != "" })
	if body := entity.Str(entity.Get(issueB, "open"), "body"); entity.Str(issueB, "to") != "issue" ||
		!strings.Contains(body, treeB) || !strings.Contains(body, "refs/viff/live") || !strings.Contains(body, sha(2)) ||
		entity.Str(issueB, "asks") != qidB || entity.Str(statusUnder(issueB, "viff"), "state") != "pending" ||
		entity.Str(statusUnder(issueB, "viff"), "sha") != sha(2) || fmt.Sprint(entity.ToObj(issueB)["closed"]) != "false" {
		t.Errorf("the candidate's issue input = %v", entity.ToObj(issueB))
	}
	if p, ok, _ := srv.Store.Get(gitIn(treeB)); ok {
		t.Errorf("a candidate was branched: %v", entity.ToObj(p.Payload))
	}
	// Its check stands beside the decision's status on the same commit.
	checkedBy(t, srv, treeB, "installs", "")
	prB0 := waitEntity(t, srv, ghIn(treeB), func(p entity.Payload) bool { return entity.Str(statusUnder(p, "viff/check"), "state") == "success" })
	if entity.Str(statusUnder(prB0, "viff"), "state") != "pending" || entity.Str(statusUnder(prB0, "viff/check"), "sha") != sha(2) {
		t.Errorf("the check overwrote the decision's status, or is on no commit: %v", entity.ToObj(prB0))
	}

	// 5. Main goes back to the first tree at a new commit, before B was answered: viff/live
	// already holds that tree, so nothing moves and nothing installs; B's issue is closed as
	// superseded, its question standing.
	mainAt(t, srv, sha(3), treeA)
	waitEntity(t, srv, ghIn(treeB), func(p entity.Payload) bool { return fmt.Sprint(entity.ToObj(p)["closed"]) == "true" })
	time.Sleep(300 * time.Millisecond)
	if p, ok, _ := srv.Store.Get(gitIn("live")); ok {
		t.Fatalf("viff/live was moved for a tree it already holds: %v", entity.ToObj(p.Payload))
	}
	if p, _, _ := srv.Store.Get(installIn(treeA)); entity.Str(p.Payload, "sha") != entry(1) {
		t.Fatalf("a commit to main reinstalled: %v", entity.ToObj(p.Payload))
	}

	// 6. Main carries B again and its standing question is answered yes: B is appended to
	// viff/live from the candidate's commit, and once viff/live holds it, B is installed, its
	// issue is closed and the status on main's commit passes.
	mainAt(t, srv, sha(4), treeB)
	answer(qidB, "proceed")
	moved := waitEntity(t, srv, gitIn("live"), func(p entity.Payload) bool { return entity.Str(p, "from") == sha(4) })
	if entity.Str(moved, "to") != "record.live" || entity.Str(moved, "tree") != treeB || entity.Get(moved, "create") != nil {
		t.Fatalf("the input appending to viff/live = %v", entity.ToObj(moved))
	}
	liveAt(t, srv, entry(4), treeB, sha(4))
	waitEntity(t, srv, installIn(treeB), func(p entity.Payload) bool { return entity.Str(p, "sha") == entry(4) })
	installedBy(t, srv, treeB, entry(4), sha(4))
	waitEntity(t, srv, running, func(p entity.Payload) bool { return entity.Str(p, "tree") == treeB })
	doneB := waitEntity(t, srv, ghIn(treeB), func(p entity.Payload) bool { return entity.Str(statusUnder(p, "viff"), "state") == "success" })
	if entity.Str(statusUnder(doneB, "viff"), "sha") != sha(4) || fmt.Sprint(entity.ToObj(doneB)["closed"]) != "true" {
		t.Errorf("the installed candidate's issue input = %v", entity.ToObj(doneB))
	}

	// 7. A rollback: main returns to A, answered before. A is appended to viff/live again with no
	// second ask, and installed again for the new entry.
	mainAt(t, srv, sha(5), treeA)
	waitEntity(t, srv, gitIn("live"), func(p entity.Payload) bool { return entity.Str(p, "from") == sha(5) && entity.Str(p, "tree") == treeA })
	liveAt(t, srv, entry(5), treeA, sha(5))
	waitEntity(t, srv, installIn(treeA), func(p entity.Payload) bool { return entity.Str(p, "sha") == entry(5) })
	installedBy(t, srv, treeA, entry(5), sha(5))
	waitEntity(t, srv, running, func(p entity.Payload) bool { return entity.Str(p, "sha") == entry(5) })
	for _, p := range srv.Reg.Pending() {
		if strings.HasPrefix(p.Question.ID, "repo-charters.r.propose@"+cand.String()) {
			t.Errorf("the rollback asked again: %v", p.Question.ID)
		}
	}

	// 8. A commit to main that leaves the charters alone moves nothing and installs nothing.
	mainAt(t, srv, sha(6), treeA)
	time.Sleep(300 * time.Millisecond)
	if p, _, _ := srv.Store.Get(installIn(treeA)); entity.Str(p.Payload, "sha") != entry(5) {
		t.Fatalf("an unrelated commit to main reinstalled: %v", entity.ToObj(p.Payload))
	}
	if p, _, _ := srv.Store.Get(gitIn("live")); entity.Str(p.Payload, "from") != sha(5) {
		t.Fatalf("an unrelated commit to main moved viff/live: %v", entity.ToObj(p.Payload))
	}

	// 9. A tree answered yes that the io refuses to install: an issue says what the viff instance said,
	// the candidate's check fails, and what runs stays.
	const treeC = "cccc3333cccc3333cccc3333cccc3333cccc3333"
	mainAt(t, srv, sha(7), treeC)
	var qidC string
	qidC = waitQuestionFor(t, srv, "r", treeC)
	// The check finds it would be refused, before anybody answers: an issue, and the check's
	// status failed.
	waitEntity(t, srv, entity.RefAt("repo-charters", "r", "check", treeC), func(entity.Payload) bool { return true })
	checkedBy(t, srv, treeC, "refused", "trigger \"x\": a derive must land strictly above the rule")
	early := waitEntity(t, srv, ghIn("check-refused"), func(p entity.Payload) bool { return entity.Str(p, "to") == "issue" })
	if !strings.Contains(entity.Str(entity.Get(early, "open"), "body"), "strictly above") ||
		!strings.Contains(entity.Str(entity.Get(early, "open"), "body"), treeC) || fmt.Sprint(entity.ToObj(early)["closed"]) != "false" {
		t.Errorf("the check's issue input = %v", entity.ToObj(early))
	}
	waitEntity(t, srv, ghIn(treeC), func(p entity.Payload) bool { return entity.Str(statusUnder(p, "viff/check"), "state") == "failure" })
	answer(qidC, "proceed")
	waitEntity(t, srv, gitIn("live"), func(p entity.Payload) bool { return entity.Str(p, "from") == sha(7) })
	liveAt(t, srv, entry(7), treeC, sha(7))
	waitEntity(t, srv, installIn(treeC), func(p entity.Payload) bool { return entity.Str(p, "sha") == entry(7) })
	refusedBy(t, srv, treeC, entry(7), sha(7), "trigger \"x\": a derive must land strictly above the rule")
	issue := waitEntity(t, srv, ghIn("install-failed"), func(p entity.Payload) bool { return entity.Str(p, "to") == "issue" })
	if !strings.Contains(entity.Str(entity.Get(issue, "open"), "body"), treeC) ||
		!strings.Contains(entity.Str(entity.Get(issue, "open"), "body"), "strictly above") || fmt.Sprint(entity.ToObj(issue)["closed"]) != "false" {
		t.Errorf("the install's issue input = %v", entity.ToObj(issue))
	}
	failedC := waitEntity(t, srv, ghIn(treeC), func(p entity.Payload) bool { return entity.Str(statusUnder(p, "viff"), "state") == "failure" })
	if entity.Str(statusUnder(failedC, "viff"), "sha") != sha(7) {
		t.Errorf("the refused install's status is not on main's commit: %v", entity.ToObj(failedC))
	}
	if p, _, _ := srv.Store.Get(running); entity.Str(p.Payload, "tree") != treeA {
		t.Errorf("running moved on a refused install: %v", entity.ToObj(p.Payload))
	}

	// 10. A tree answered no: its issue is closed and its status fails, saying so; viff/live is
	// not appended to for it.
	const treeD = "dddd4444dddd4444dddd4444dddd4444dddd4444"
	mainAt(t, srv, sha(8), treeD)
	var qidD string
	qidD = waitQuestionFor(t, srv, "r", treeD)
	answer(qidD, "deny")
	prD := waitEntity(t, srv, ghIn(treeD), func(p entity.Payload) bool { return entity.Str(statusUnder(p, "viff"), "state") == "failure" })
	if fmt.Sprint(entity.ToObj(prD)["closed"]) != "true" || !strings.Contains(entity.Str(statusUnder(prD, "viff"), "description"), "denied") {
		t.Errorf("the denied candidate's github input = %v", entity.ToObj(prD))
	}
	time.Sleep(200 * time.Millisecond)
	if p, _, _ := srv.Store.Get(gitIn("live")); entity.Str(p.Payload, "from") == sha(8) {
		t.Fatal("viff/live was appended to for a denied tree")
	}

	// 11. Answers read by the option chosen, whatever the words after it say: a yes whose words
	// mention a no is a yes, and a no whose words mention a yes is a no.
	const treeE, treeF = "eeee5555eeee5555eeee5555eeee5555eeee5555", "ffff6666ffff6666ffff6666ffff6666ffff6666"
	mainAt(t, srv, sha(9), treeE)
	var qidE string
	qidE = waitQuestionFor(t, srv, "r", treeE)
	// Main passes: E's check finds it installs, and the issue saying main would be refused is
	// closed.
	waitEntity(t, srv, entity.RefAt("repo-charters", "r", "check", treeE), func(entity.Payload) bool { return true })
	checkedBy(t, srv, treeE, "installs", "")
	waitEntity(t, srv, ghIn("check-refused"), func(p entity.Payload) bool { return fmt.Sprint(entity.ToObj(p)["closed"]) == "true" })
	answerSaying(qidE, "proceed", "last time they chose deny")
	waitEntity(t, srv, gitIn("live"), func(p entity.Payload) bool { return entity.Str(p, "from") == sha(9) })
	// And the install that succeeds closes the refused install's issue.
	liveAt(t, srv, entry(9), treeE, sha(9))
	waitEntity(t, srv, installIn(treeE), func(p entity.Payload) bool { return entity.Str(p, "sha") == entry(9) })
	installedBy(t, srv, treeE, entry(9), sha(9))
	waitEntity(t, srv, ghIn("install-failed"), func(p entity.Payload) bool { return fmt.Sprint(entity.ToObj(p)["closed"]) == "true" })
	mainAt(t, srv, strings.Repeat("a", 40), treeF)
	var qidF string
	qidF = waitQuestionFor(t, srv, "r", treeF)
	answerSaying(qidF, "deny", "they chose proceed: not this time")
	waitEntity(t, srv, ghIn(treeF), func(p entity.Payload) bool { return fmt.Sprint(entity.ToObj(p)["closed"]) == "true" })
	time.Sleep(300 * time.Millisecond)
	if p, _, _ := srv.Store.Get(gitIn("live")); entity.Str(p.Payload, "from") == strings.Repeat("a", 40) {
		t.Fatal("a no whose words mention a yes appended to viff/live")
	}

	// 12. Main fails again: the same standing issue is asked open again, saying the new tree.
	const treeG = "9999aaaa9999aaaa9999aaaa9999aaaa9999aaaa"
	mainAt(t, srv, strings.Repeat("b", 40), treeG)
	waitEntity(t, srv, entity.RefAt("repo-charters", "r", "check", treeG), func(entity.Payload) bool { return true })
	checkedBy(t, srv, treeG, "refused", "stratum \"x\": two strata at one level")
	waitEntity(t, srv, ghIn("check-refused"), func(p entity.Payload) bool {
		return fmt.Sprint(entity.ToObj(p)["closed"]) == "false" && strings.Contains(entity.Str(entity.Get(p, "open"), "body"), treeG)
	})

	// 13. A pull request to main proposing a tree: the question is asked on it, with its status
	// waiting on the head and the check's status beside it, and nothing holds the merge. No
	// candidate's issue: main does not carry the tree.
	const treeH = "1111bbbb1111bbbb1111bbbb1111bbbb1111bbbb"
	prIn := func(n int) entity.Ref {
		return entity.RefAt("repo-charters", "r", "out", "github", "pr", fmt.Sprint(n))
	}
	headH := strings.Repeat("c", 40)
	prAt(t, srv, 7, headH, treeH)
	candH := waitEntity(t, srv, entity.RefAt("repo-charters", "r", "candidate", treeH), func(p entity.Payload) bool { return entity.Str(p, "tree") == treeH })
	if entity.Str(candH, "sha") != "" {
		t.Errorf("a tree only a pull request carries has main's commit: %v", entity.ToObj(candH))
	}
	var qidH string
	qidH = waitQuestionFor(t, srv, "r", treeH)
	onPR := waitEntity(t, srv, prIn(7), func(p entity.Payload) bool { return entity.Str(p, "asks") != "" })
	if entity.Str(onPR, "to") != "pr.7" || entity.Str(onPR, "asks") != qidH || entity.Get(onPR, "review") != nil ||
		entity.Str(statusUnder(onPR, "viff"), "state") != "pending" || entity.Str(statusUnder(onPR, "viff"), "sha") != headH {
		t.Errorf("the pull request to main's input = %v", entity.ToObj(onPR))
	}
	waitEntity(t, srv, entity.RefAt("repo-charters", "r", "check", treeH), func(entity.Payload) bool { return true })
	checkedBy(t, srv, treeH, "installs", "")
	onPR = waitEntity(t, srv, prIn(7), func(p entity.Payload) bool { return entity.Str(statusUnder(p, "viff/check"), "state") == "success" })
	if entity.Str(statusUnder(onPR, "viff/check"), "sha") != headH || entity.Str(statusUnder(onPR, "viff"), "state") != "pending" {
		t.Errorf("the check on the pull request to main = %v", entity.ToObj(onPR))
	}
	// A pull request that leaves the charters alone proposes nothing, now or once main moves on.
	prAt(t, srv, 8, strings.Repeat("d", 40), "")
	// Yes: the status passes; nothing moves until the merge.
	answer(qidH, "proceed")
	onPR = waitEntity(t, srv, prIn(7), func(p entity.Payload) bool { return entity.Str(statusUnder(p, "viff"), "state") == "success" })
	if entity.Str(onPR, "to") != "pr.7" || entity.Get(onPR, "review") != nil {
		t.Errorf("the answered pull request to main's input = %v", entity.ToObj(onPR))
	}
	time.Sleep(300 * time.Millisecond)
	for _, ref := range []entity.Ref{gitIn(treeH), ghIn(treeH), installIn(treeH)} {
		if p, ok, _ := srv.Store.Get(ref); ok {
			t.Errorf("%s stands before the merge: %v", ref, entity.ToObj(p.Payload))
		}
	}
	if p, ok, _ := srv.Store.Get(prIn(8)); ok && entity.Str(p.Payload, "to") != "" {
		t.Errorf("a pull request leaving the charters alone is spoken to: %v", entity.ToObj(p.Payload))
	}
	if p, _, _ := srv.Store.Get(gitIn("live")); entity.Str(p.Payload, "from") == headH {
		t.Fatal("viff/live was appended to from a pull request's head")
	}
	// The merge: main carries the answered tree, and it installs with no second question.
	mainAt(t, srv, sha(10), treeH)
	waitEntity(t, srv, gitIn("live"), func(p entity.Payload) bool { return entity.Str(p, "from") == sha(10) })
	liveAt(t, srv, entry(10), treeH, sha(10))
	waitEntity(t, srv, installIn(treeH), func(p entity.Payload) bool { return entity.Str(p, "sha") == entry(10) })
	installedBy(t, srv, treeH, entry(10), sha(10))
	waitEntity(t, srv, running, func(p entity.Payload) bool { return entity.Str(p, "tree") == treeH })
	if p, ok, _ := srv.Store.Get(gitIn(treeH)); ok {
		t.Errorf("a git input stands for a tree answered on its pull request to main: %v", entity.ToObj(p.Payload))
	}
	if p, ok, _ := srv.Store.Get(prIn(8)); ok && entity.Str(p.Payload, "to") != "" {
		t.Errorf("after the merge, a pull request leaving the charters alone is spoken to: %v", entity.ToObj(p.Payload))
	}

	// 14. A pull request to main whose tree would be refused and is answered no: the refusal is
	// in its comment, the check fails, and the answer's status fails, saying so; nothing holds the
	// merge.
	const treeI = "2222cccc2222cccc2222cccc2222cccc2222cccc"
	headI := strings.Repeat("e", 40)
	prAt(t, srv, 9, headI, treeI)
	var qidI string
	qidI = waitQuestionFor(t, srv, "r", treeI)
	waitEntity(t, srv, entity.RefAt("repo-charters", "r", "check", treeI), func(entity.Payload) bool { return true })
	checkedBy(t, srv, treeI, "refused", "stratum \"y\": a pattern overlaps")
	onPR = waitEntity(t, srv, prIn(9), func(p entity.Payload) bool { return entity.Str(statusUnder(p, "viff/check"), "state") == "failure" })
	if entity.Str(statusUnder(onPR, "viff/check"), "sha") != headI || !strings.Contains(entity.Str(onPR, "text"), "a pattern overlaps") {
		t.Errorf("the refused check on the pull request to main = %v", entity.ToObj(onPR))
	}
	answer(qidI, "deny")
	onPR = waitEntity(t, srv, prIn(9), func(p entity.Payload) bool { return entity.Str(statusUnder(p, "viff"), "state") == "failure" })
	if entity.Get(onPR, "review") != nil || !strings.Contains(entity.Str(statusUnder(onPR, "viff"), "description"), "answered no") {
		t.Errorf("the denied pull request to main's input = %v", entity.ToObj(onPR))
	}

	// 15. A pull request that moves to another tree is asked about that one, in the same input;
	// an answer to the tree it left does not reach it; and once it leaves the charters alone, the
	// comment says so and both statuses on its head pass.
	const treeJ, treeK = "3333dddd3333dddd3333dddd3333dddd3333dddd", "4444eeee4444eeee4444eeee4444eeee4444eeee"
	prAt(t, srv, 11, strings.Repeat("1", 40), treeJ)
	var qidJ, qidK string
	qidJ = waitQuestionFor(t, srv, "r", treeJ)
	waitEntity(t, srv, prIn(11), func(p entity.Payload) bool { return entity.Str(p, "asks") == qidJ })
	headK := strings.Repeat("2", 40)
	prAt(t, srv, 11, headK, treeK)
	qidK = waitQuestionFor(t, srv, "r", treeK)
	onPR = waitEntity(t, srv, prIn(11), func(p entity.Payload) bool { return entity.Str(p, "asks") == qidK })
	if entity.Str(onPR, "tree") != treeK || entity.Get(onPR, "review") != nil ||
		entity.Str(statusUnder(onPR, "viff"), "sha") != headK || entity.Str(statusUnder(onPR, "viff"), "state") != "pending" {
		t.Errorf("the pull request moved to another tree = %v", entity.ToObj(onPR))
	}
	answer(qidJ, "proceed")
	waitEntity(t, srv, entity.RefAt("repo-charters", "r", "verdict", treeJ), func(p entity.Payload) bool {
		return entity.Str(entity.Get(p, "decision"), "state") == "success"
	})
	time.Sleep(300 * time.Millisecond)
	if p, _, _ := srv.Store.Get(prIn(11)); entity.Str(statusUnder(p.Payload, "viff"), "state") != "pending" {
		t.Errorf("an answer to a tree the pull request left reached it: %v", entity.ToObj(p.Payload))
	}
	headQ := strings.Repeat("3", 40)
	prAt(t, srv, 11, headQ, "")
	onPR = waitEntity(t, srv, prIn(11), func(p entity.Payload) bool { return entity.Str(statusUnder(p, "viff/check"), "sha") == headQ })
	if entity.Str(onPR, "to") != "pr.11" || !strings.Contains(entity.Str(onPR, "text"), "no longer changes the charters") ||
		len(entity.ToObj(onPR)["asks"].([]any)) != 0 || entity.Get(onPR, "review") != nil ||
		entity.Str(statusUnder(onPR, "viff/check"), "state") != "success" ||
		entity.Str(statusUnder(onPR, "viff"), "state") != "success" || entity.Str(statusUnder(onPR, "viff"), "sha") != headQ {
		t.Errorf("the pull request that left the charters alone = %v", entity.ToObj(onPR))
	}

	// 16. Removing the charters directory: a pull request that removes it proposes the empty
	// tree, and the question says what that means. Answered yes and merged, it is appended to
	// viff/live and installed: every charter at the address taken down.
	prAt(t, srv, 12, strings.Repeat("4", 40), viffio.EmptyTree)
	var qidE0 string
	qidE0 = waitQuestionFor(t, srv, "r", viffio.EmptyTree)
	if q, _, _ := srv.Store.Get(mirror.AskRef(qidE0)); !strings.Contains(fmt.Sprint(entity.ToObj(q.Payload)), "Remove every charter at repos.r?") {
		t.Errorf("the empty tree's question does not say it removes every charter: %v", entity.ToObj(q.Payload))
	}
	waitEntity(t, srv, prIn(12), func(p entity.Payload) bool { return entity.Str(p, "asks") == qidE0 })
	// The answer and the check are said apart, and neither waits on the other: a yes with the
	// check still out, a check that refuses, and one that passes.
	answer(qidE0, "proceed")
	says := func(answer, check string) func(entity.Payload) bool {
		return func(p entity.Payload) bool {
			return entity.Str(statusUnder(p, "viff"), "state") == answer && entity.Str(statusUnder(p, "viff/check"), "state") == check &&
				entity.Get(p, "review") == nil
		}
	}
	waitEntity(t, srv, prIn(12), says("success", "pending"))
	checkedBy(t, srv, viffio.EmptyTree, "refused", "stratum \"z\": a level is taken")
	waitEntity(t, srv, prIn(12), says("success", "failure"))
	checkedBy(t, srv, viffio.EmptyTree, "installs", "")
	waitEntity(t, srv, prIn(12), says("success", "success"))
	mainAt(t, srv, sha(11), viffio.EmptyTree)
	waitEntity(t, srv, gitIn("live"), func(p entity.Payload) bool { return entity.Str(p, "from") == sha(11) })
	liveAt(t, srv, entry(11), viffio.EmptyTree, sha(11))
	gone := waitEntity(t, srv, installIn(viffio.EmptyTree), func(p entity.Payload) bool { return entity.Str(p, "sha") == entry(11) })
	if entity.Str(gone, "to") != "install.repos.r" {
		t.Errorf("the empty tree's install input = %v", entity.ToObj(gone))
	}
	installedBy(t, srv, viffio.EmptyTree, entry(11), sha(11))
	waitEntity(t, srv, running, func(p entity.Payload) bool { return entity.Str(p, "tree") == viffio.EmptyTree })

	// 17. Every minute viff/live is checked against what is installed. In step, nothing is said;
	// differing two rounds in a row at one commit, an issue says so; back in step, it closes; and
	// a viff/live that is gone says that.
	tickAt := func(at time.Time) string {
		t.Helper()
		due := schedule.Key(at)
		body, _ := codec.Marshal(api.ScheduleTick{Due: due}, codec.Tony)
		resp := postAs(t, "user:"+tester, ts.URL+"/schedules/repo-charters.r:minute/tick", "application/tony", string(body))
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("tick: %s: %s", resp.Status, readBody(t, resp))
		}
		resp.Body.Close()
		return due
	}
	liveIn := entity.RefAt("repo-charters", "r", "livecheck", "live")
	liveStatus := func(st entity.Obj) {
		t.Helper()
		ioLatency()
		entitytest.Set(t, srv.Store, entity.RefAt("repo-charters", "r", "livecheck", "live~status"), st.Payload())
	}
	// A day back: the schedule also ticks on its own every minute while the test runs, and a
	// tick of its own at the same instant would be read in place of this one.
	due := tickAt(time.Now().UTC().Truncate(time.Minute).Add(-24 * time.Hour))
	lc := waitEntity(t, srv, liveIn, func(p entity.Payload) bool { return entity.Str(p, "round") == due })
	if entity.Str(lc, "to") != "check.repos.r" || entity.Str(lc, "record") != "live" || entity.Get(lc, "ref") != nil {
		t.Fatalf("the check of viff/live = %v", entity.ToObj(lc))
	}
	sweep := waitEntity(t, srv, gitIn("obsolete"), func(p entity.Payload) bool { return entity.Str(p, "before") == due })
	if entity.Str(sweep, "to") != "obsolete" || entity.Str(sweep, "prefix") != "repo-charters.r.propose@repo-charters.r.candidate." ||
		!strings.Contains(fmt.Sprint(entity.ToObj(sweep)["keep"]), viffio.EmptyTree) || !strings.Contains(fmt.Sprint(entity.ToObj(sweep)["keep"]), treeI) {
		t.Fatalf("the obsolete sweep = %v", entity.ToObj(sweep))
	}
	liveStatus(entity.Obj{"record": "live", "round": due, "verdict": "installs", "changes": 3, "differingFor": 1, "sha": entry(11), "tree": viffio.EmptyTree})
	time.Sleep(300 * time.Millisecond)
	if p, ok, _ := srv.Store.Get(ghIn("live-drift")); ok && entity.Str(p.Payload, "to") != "" {
		t.Fatalf("one round differing opened an issue: %v", entity.ToObj(p.Payload))
	}
	liveStatus(entity.Obj{"record": "live", "round": due, "verdict": "installs", "changes": 3, "differingFor": 2, "sha": entry(11), "tree": viffio.EmptyTree})
	drift := waitEntity(t, srv, ghIn("live-drift"), func(p entity.Payload) bool { return entity.Str(p, "to") == "issue" })
	if fmt.Sprint(entity.ToObj(drift)["closed"]) != "false" || !strings.Contains(entity.Str(entity.Get(drift, "open"), "body"), "by 3 charter(s)") {
		t.Errorf("the drift issue = %v", entity.ToObj(drift))
	}
	liveStatus(entity.Obj{"record": "live", "round": due, "verdict": "installs", "changes": 0, "differingFor": 0, "sha": entry(11), "tree": viffio.EmptyTree})
	waitEntity(t, srv, ghIn("live-drift"), func(p entity.Payload) bool { return fmt.Sprint(entity.ToObj(p)["closed"]) == "true" })
	liveStatus(entity.Obj{"record": "live", "round": due, "verdict": "missing"})
	waitEntity(t, srv, ghIn("live-drift"), func(p entity.Payload) bool {
		return fmt.Sprint(entity.ToObj(p)["closed"]) == "false" && strings.Contains(entity.Str(entity.Get(p, "open"), "body"), "gone")
	})
	liveStatus(entity.Obj{"record": "live", "round": due, "verdict": "installs", "changes": 0, "differingFor": 0, "sha": entry(11), "tree": viffio.EmptyTree})
	waitEntity(t, srv, ghIn("live-drift"), func(p entity.Payload) bool { return fmt.Sprint(entity.ToObj(p)["closed"]) == "true" })

	// 18. Main's charters answered no: an issue says so while main holds them, and closes when main
	// moves on.
	const treeM = "5555ffff5555ffff5555ffff5555ffff5555ffff"
	mainAt(t, srv, sha(12), treeM)
	var qidM string
	qidM = waitQuestionFor(t, srv, "r", treeM)
	answer(qidM, "deny")
	denied := waitEntity(t, srv, ghIn("main-denied"), func(p entity.Payload) bool {
		return strings.Contains(entity.Str(entity.Get(p, "open"), "body"), treeM)
	})
	if entity.Str(denied, "to") != "issue" || fmt.Sprint(entity.ToObj(denied)["closed"]) != "false" {
		t.Errorf("the denied main's issue = %v", entity.ToObj(denied))
	}
	mainAt(t, srv, sha(13), viffio.EmptyTree)
	waitEntity(t, srv, ghIn("main-denied"), func(p entity.Payload) bool { return fmt.Sprint(entity.ToObj(p)["closed"]) == "true" })

	// 19. A question settled obsolete, by the git io, once nothing proposed its tree, is asked again
	// when a pull request proposes the tree again.
	const treeL = "6666aaaa6666aaaa6666aaaa6666aaaa6666aaaa"
	prAt(t, srv, 13, strings.Repeat("7", 40), treeL)
	var qidL string
	qidL = waitQuestionFor(t, srv, "r", treeL)
	prAt(t, srv, 13, strings.Repeat("8", 40), "")
	time.Sleep(200 * time.Millisecond)
	if resp := postAs(t, "agent:git-iod", ts.URL+answerPath(qidL), "application/tony", "{choice: obsolete}"); resp.StatusCode/100 != 2 {
		t.Fatalf("the git io's obsolete answer = %s: %s", resp.Status, readBody(t, resp))
	}
	candL := entity.RefAt("repo-charters", "r", "candidate", treeL)
	waitEntity(t, srv, candL, func(p entity.Payload) bool { return strings.Contains(entity.Str(p, "answer"), "chose obsolete") })
	prAt(t, srv, 13, strings.Repeat("9", 40), treeL)
	// Asked again is another firing, so another task and another question: the settled one
	// stays settled, with its answer (signadot/viff#22).
	obsoleteL := qidL
	qidL = waitQuestionFor(t, srv, "r", treeL)
	if qidL == obsoleteL {
		t.Fatalf("the question asked again stands at the settled one's id %s", qidL)
	}
	answer(qidL, "proceed")
	if q, _, _ := srv.Store.Get(mirror.AskRef(obsoleteL)); entity.Str(q.Payload, "status") != mirror.QuestionAnswered ||
		entity.Str(q.Payload, "verdict") != "obsolete" {
		t.Errorf("the question settled obsolete, once asked again = %v", entity.ToObj(q.Payload))
	}
	waitEntity(t, srv, candL, func(p entity.Payload) bool { return strings.Contains(entity.Str(p, "answer"), "chose proceed") })

	// 20. A pull request merged with its question unanswered: nothing held it, and the same
	// question rides the candidate's issue once main carries the tree; answered there, it installs.
	const treeN = "7777bbbb7777bbbb7777bbbb7777bbbb7777bbbb"
	prAt(t, srv, 14, strings.Repeat("5", 40), treeN)
	var qidN string
	qidN = waitQuestionFor(t, srv, "r", treeN)
	mainAt(t, srv, sha(14), treeN)
	onIssue := waitEntity(t, srv, ghIn(treeN), func(p entity.Payload) bool { return entity.Str(p, "to") == "issue" })
	if entity.Str(onIssue, "asks") != qidN || entity.Str(statusUnder(onIssue, "viff"), "sha") != sha(14) {
		t.Errorf("the candidate's issue for a tree merged unanswered = %v", entity.ToObj(onIssue))
	}
	answer(qidN, "proceed")
	waitEntity(t, srv, gitIn("live"), func(p entity.Payload) bool { return entity.Str(p, "from") == sha(14) })

	// 21. An entry of viff/live written by hand, with no From: trailer (anybody who can push may
	// write one), holding a tree answered yes: it is what viff/live holds all the same, and it
	// installs, from no commit of main.
	liveAt(t, srv, entry(21), treeA, "")
	byHand := waitEntity(t, srv, installIn(treeA), func(p entity.Payload) bool { return entity.Str(p, "sha") == entry(21) })
	if entity.Str(byHand, "to") != "install.repos.r" || entity.Str(byHand, "from") != "" {
		t.Errorf("the install of an entry written by hand = %v", entity.ToObj(byHand))
	}
	installedBy(t, srv, treeA, entry(21), "")
	waitEntity(t, srv, running, func(p entity.Payload) bool { return entity.Str(p, "sha") == entry(21) })
}
