// Package argocd_test holds the tests of pkg/io/argocd that need a store or a fake Argo CD.
package argocd_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	viffio "go.viff.dev/viff/pkg/io"
	"go.viff.dev/viff/pkg/io/argocd"
)

// fake is an Argo CD server: who may read what, and the applications it lists.
type fake struct {
	may, items string
	status     int
	denied     string // an object of the project the token may not read, though it may the whole
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Header.Get("Authorization") != "Bearer tok":
		http.Error(w, `{"error":"no session information"}`, http.StatusUnauthorized)
	case r.URL.Path == "/api/v1/account/can-i/applications/get/web/"+f.denied:
		fmt.Fprint(w, `{"value":"no"}`)
	case strings.HasPrefix(r.URL.Path, "/api/v1/account/can-i/applications/get/web/"):
		fmt.Fprintf(w, `{"value":%q}`, f.may)
	case f.status != 0:
		http.Error(w, "down", f.status)
	case r.URL.Path == "/api/v1/applications" && r.URL.Query().Get("projects") == "web":
		fmt.Fprintf(w, `{"items":%s}`, f.items)
	default:
		http.NotFound(w, r)
	}
}

func source(t *testing.T, f *fake) *argocd.ArgoCD {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	src, err := argocd.New(context.Background(), argocd.Config{URL: srv.URL, Token: "tok", Projects: []string{"web"}})
	if err != nil {
		t.Fatal(err)
	}
	return src
}

const checkout = `[{"metadata":{"name":"checkout","namespace":"argocd"},
 "spec":{"project":"web","source":{"repoURL":"https://github.com/acme/app","path":"deploy","targetRevision":"main"},
  "destination":{"server":"https://kubernetes.default.svc","namespace":"shop"}},
 "status":{"reconciledAt":"2026-12-23T00:00:00Z","sync":{"status":"Synced","revision":"bbb"},
  "health":{"status":"Degraded"},"operationState":{"phase":"Succeeded"},
  "summary":{"images":["app:2","app:1","app:2"]},
  "history":[{"id":3,"revision":"aaa","deployedAt":"t3"},{"id":4,"revision":"bbb","deployedAt":"t4"}]}}]`

func TestReflectsAnApplication(t *testing.T) {
	src := source(t, &fake{may: "yes", items: checkout})
	rn, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if err := rn.Check(argocd.Root); err != nil {
		t.Fatal(err)
	}
	want := entity.RefAt("argocd", "web", "app", "argocd", "checkout")
	if len(rn.Entities) != 1 || rn.Entities[0].Ref != want || !rn.Covers[0].MatchRef(want) {
		t.Fatalf("entities %v, covers %v", rn.Entities, rn.Covers)
	}
	p := entity.ToObj(rn.Entities[0].Payload)
	for k, v := range map[string]string{"health": "Degraded", "sync": "Synced", "revision": "bbb",
		"path": "deploy", "operation": "Succeeded", "destNamespace": "shop"} {
		if p[k] != v {
			t.Errorf("%s = %v, want %s", k, p[k], v)
		}
	}
	if _, ok := p["reconciledAt"]; ok {
		t.Error("reconciledAt is carried, so every reconcile is a change")
	}
	if got := entity.Strs(rn.Entities[0].Payload, "images"); strings.Join(got, " ") != "app:1 app:2" {
		t.Errorf("images = %v", got)
	}
	if d, pr := fmt.Sprint(p["deployed"]), fmt.Sprint(p["previous"]); !strings.Contains(d, "bbb") || !strings.Contains(pr, "aaa") {
		t.Errorf("deployed %s, previous %s", d, pr)
	}
}

// A token that stops seeing the project is an error, never a project with nothing in it.
func TestANarrowedTokenIsNotAnEmptyProject(t *testing.T) {
	f := &fake{may: "yes", items: "[]"}
	src := source(t, f)
	if rn, err := src.Reflect(context.Background(), entity.Ref{}); err != nil || len(rn.Covers) != 1 {
		t.Fatalf("an empty project: %v, %v", rn, err)
	}
	f.may = "no"
	if rn, err := src.Reflect(context.Background(), entity.Ref{}); err == nil || len(rn.Covers) != 0 {
		t.Fatalf("a narrowed token answered %v, %v", rn, err)
	}
	f.may, f.status = "yes", http.StatusBadGateway
	if _, err := src.Reflect(context.Background(), entity.Ref{}); err == nil {
		t.Fatal("a 502 is an answer")
	}
}

// A policy that allows the whole project and denies one application answers yes for the whole and
// hides the one, which is not deleted. Argo CD's policy names an application of its own namespace
// without it, so what a policy says of the other form is about some other application.
func TestADeniedApplicationIsNotDeleted(t *testing.T) {
	for _, tc := range []struct {
		stands, denied string
		hidden         bool
	}{
		{"argocd", "checkout", true},
		{"argocd", "argocd/checkout", false},
		{"", "checkout", true},
		{"elsewhere", "argocd/checkout", true},
		{"elsewhere", "checkout", false},
	} {
		f := &fake{may: "yes", items: strings.Replace(checkout, `"status":{`, `"status":{"controllerNamespace":"`+tc.stands+`",`, 1)}
		if !strings.Contains(f.items, "controllerNamespace") {
			t.Fatal("the application does not say where its Argo CD stands")
		}
		src := source(t, f)
		if _, err := src.Reflect(context.Background(), entity.Ref{}); err != nil {
			t.Fatal(err)
		}
		f.items, f.denied = "[]", tc.denied
		if tc.hidden {
			for range 2 { // a pass that failed forgets nothing
				if rn, err := src.Reflect(context.Background(), entity.Ref{}); err == nil || len(rn.Covers) != 0 {
					t.Fatalf("%+v: the pass answered %v, %v", tc, rn, err)
				}
			}
			f.denied = ""
		}
		if rn, err := src.Reflect(context.Background(), entity.Ref{}); err != nil || len(rn.Covers) != 1 || len(rn.Entities) != 0 {
			t.Fatalf("%+v: deleted, and the pass answered %v, %v", tc, rn, err)
		}
	}
}

func TestAnAnswerThatDoesNotDecodeIsAnError(t *testing.T) {
	f := &fake{may: "yes", items: `[{"cut":`}
	if _, err := source(t, f).Reflect(context.Background(), entity.Ref{}); err == nil {
		t.Fatal("half an answer was taken")
	}
}

func TestNoCredentialIsReflected(t *testing.T) {
	items := strings.Replace(checkout, "https://github.com/acme/app", "https://bot:hunter2@github.com/acme/app", 1)
	items = strings.Replace(items, `{"phase":"Succeeded"}`, `{"phase":"Failed","message":"helm --set password=hunter2 failed"}`, 1)
	f := &fake{may: "yes", items: items}
	rn, err := source(t, f).Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(entity.ToObj(rn.Entities[0].Payload)); strings.Contains(got, "hunter2") {
		t.Fatalf("reflected %s", got)
	}
	if got := entity.Strs(rn.Entities[0].Payload, "repos"); len(got) != 1 || got[0] != "https://github.com/acme/app" {
		t.Fatalf("repos %v", got)
	}
}

func TestSeveralSources(t *testing.T) {
	items := strings.Replace(checkout, `"source":{"repoURL":"https://github.com/acme/app","path":"deploy","targetRevision":"main"}`,
		`"sources":[{"repoURL":"git@github.com:acme/b.git","path":"x"},{"repoURL":"https://github.com/acme/a","chart":"c"}]`, 1)
	items = strings.Replace(items, `"sync":{"status":"Synced","revision":"bbb"}`, `"sync":{"status":"Synced","revisions":["1","2"]}`, 1)
	rn, err := source(t, &fake{may: "yes", items: items}).Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	p := entity.ToObj(rn.Entities[0].Payload)
	if got := strings.Join(entity.Strs(rn.Entities[0].Payload, "repos"), " "); got != "git@github.com:acme/b.git https://github.com/acme/a" {
		t.Errorf("repos %s", got)
	}
	if p["revision"] != "1,2" || p["path"] != nil || p["chart"] != nil {
		t.Errorf("revision %v, path %v, chart %v", p["revision"], p["path"], p["chart"])
	}
}

// Argo CD reads an application that names no project as one of `default`.
func TestAnApplicationOfNoProjectIsOfTheDefault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/can-i/"):
			fmt.Fprint(w, `{"value":"yes"}`)
		case r.URL.Query().Get("projects") == "default":
			fmt.Fprintf(w, `{"items":%s}`, strings.Replace(checkout, `"project":"web"`, `"project":""`, 1))
		default:
			fmt.Fprintf(w, `{"items":%s}`, checkout)
		}
	}))
	defer srv.Close()
	src, err := argocd.New(context.Background(), argocd.Config{URL: srv.URL, Token: "tok", Projects: []string{"web", "default", "web"}, Root: "cd"})
	if err != nil {
		t.Fatal(err)
	}
	rn, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if err := rn.Check("cd"); err != nil {
		t.Fatal(err)
	}
	if len(rn.Entities) != 2 || rn.Entities[0].Ref != entity.RefAt("cd", "default", "app", "argocd", "checkout") {
		t.Fatalf("entities %v", rn.Entities)
	}
}

func TestAnotherProjectIsNotAnswered(t *testing.T) {
	src := source(t, &fake{may: "yes", items: strings.Replace(checkout, `"project":"web"`, `"project":"ops"`, 1)})
	if _, err := src.Reflect(context.Background(), entity.Ref{}); err == nil {
		t.Fatal("an application of another project was taken")
	}
	if rn, err := src.Reflect(context.Background(), entity.RefAt("argocd", "ops")); err != nil || len(rn.Covers) != 0 {
		t.Fatalf("a hint about a project this has not: %v, %v", rn, err)
	}
}

func TestStartRefuses(t *testing.T) {
	srv := httptest.NewServer(&fake{may: "no"})
	defer srv.Close()
	for name, cfg := range map[string]argocd.Config{
		"no token":     {URL: srv.URL, Projects: []string{"web"}},
		"no project":   {URL: srv.URL, Token: "tok"},
		"a wildcard":   {URL: srv.URL, Token: "tok", Projects: []string{"*"}},
		"no url":       {Token: "tok", Projects: []string{"web"}},
		"a user in it": {URL: strings.Replace(srv.URL, "://", "://u:p@", 1), Token: "tok", Projects: []string{"web"}},
		"a bad token":  {URL: srv.URL, Token: "other", Projects: []string{"web"}},
		"a narrow one": {URL: srv.URL, Token: "tok", Projects: []string{"web"}},
	} {
		if _, err := argocd.New(context.Background(), cfg); err == nil {
			t.Errorf("%s: it started", name)
		}
	}
}

func TestWebhook(t *testing.T) {
	src := source(t, &fake{may: "yes", items: "[]"})
	hints := make(chan []entity.Ref, 1)
	hint := func(_ context.Context, refs ...entity.Ref) { hints <- refs }
	post := func(secret, auth, body string) int {
		r := httptest.NewRequest(http.MethodPost, "/argocd/webhook", strings.NewReader(body))
		r.Header.Set("Authorization", auth)
		w := httptest.NewRecorder()
		src.Webhook(secret, hint).ServeHTTP(w, r)
		return w.Code
	}
	if c := post("s", "Bearer no", `{"project":"web"}`); c != http.StatusUnauthorized {
		t.Fatalf("a wrong bearer: %d", c)
	}
	if c := post("", "Bearer ", `{"project":"web"}`); c != http.StatusServiceUnavailable {
		t.Fatalf("no secret: %d", c)
	}
	for body, want := range map[string]int{`{"project":"web"}`: 1, `{"project":"ops"}`: 0} {
		if c := post("s", "Bearer s", body); c != http.StatusOK {
			t.Fatalf("%s: %d", body, c)
		}
		select {
		case refs := <-hints:
			if len(refs) != want || (want == 1 && refs[0] != entity.RefAt("argocd", "web")) {
				t.Fatalf("%s hinted %v", body, refs)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s hinted nothing", body)
		}
	}
	if len(hints) != 0 {
		t.Fatal("a refused delivery hinted")
	}
}

// Against a real store: an application that is gone leaves it, and one that did not change is not
// written again.
func TestConverges(t *testing.T) {
	two := strings.TrimSuffix(checkout, "]") + "," + strings.TrimPrefix(strings.Replace(checkout, `"name":"checkout"`, `"name":"cart.v2"`, 1), "[")
	f := &fake{may: "yes", items: two}
	src, store := source(t, f), entitytest.Store(t)
	var wrote int
	rf := viffio.NewReflector(src, store, 0).OnPass(func(p viffio.Pass) { wrote = p.Wrote })
	for i, step := range []struct {
		items string
		wrote int
	}{{two, 2}, {two, 0}, {checkout, 1}, {"[]", 1}} {
		f.items = step.items
		if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
			t.Fatal(err)
		}
		if wrote != step.wrote {
			t.Fatalf("pass %d wrote %d, want %d", i, wrote, step.wrote)
		}
	}
}
