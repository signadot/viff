package stock

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/io/github"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd/viff"
	"go.viff.dev/viff/pkg/systems"
	"go.viff.dev/viff/pkg/task"
)

// appsAPI is a GitHub that mints installation tokens, each named for its installation and how
// many that installation has been given: `ghs_<installation>_<n>`. A token it mints has
// already lapsed, so every read of a credential mints the next, as an hour would.
type appsAPI struct {
	mu     sync.Mutex
	minted map[string]int
	refuse bool
	// has is what every installation here may do, and asked what each was last asked to mint
	// a token with.
	has   map[string]string
	asked map[string]map[string]string
}

func (a *appsAPI) serve(t *testing.T) string {
	t.Helper()
	a.minted, a.asked = map[string]int{}, map[string]map[string]string{}
	if a.has == nil {
		a.has = map[string]string{"metadata": "read", "contents": "write", "pull_requests": "write", "issues": "write",
			"statuses": "write", "checks": "read", "administration": "write"}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		inst := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/access_tokens")
		if a.refuse || inst == r.URL.Path {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"permissions": a.has})
			return
		}
		var body struct {
			Permissions map[string]string `json:"permissions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		a.asked[inst] = body.Permissions
		a.minted[inst]++
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token": fmt.Sprintf("ghs_%s_%d", inst, a.minted[inst]), "expires_at": time.Now().Format(time.RFC3339),
		})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func appKey(t *testing.T) string {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
}

// env is an environment naming apps: prefix, id and installation per app, all with one key.
func appsEnv(key string, apps ...[3]string) func(string) string {
	m := map[string]string{}
	for _, a := range apps {
		envs := github.AppEnvs(a[0])
		m[envs[0]], m[envs[1]], m[envs[2]] = a[1], a[2], key
	}
	return func(name string) string { return m[name] }
}

// A runner whose environment names GitHub Apps acts as them: the forge's token is the one
// App's installation's, minted again as it lapses, and a review's is the other's. A token in
// the environment beside the forge's App is not what the runner acts with.
func TestARunnerActsAsTheAppsItsEnvironmentNames(t *testing.T) {
	var api appsAPI
	key := appKey(t)
	cfg := Config{Repos: &Repos{Mirrors: "/m"}}
	tokens := Tokens{Git: "a-persons-token", GitHubAPI: api.serve(t)}
	var log bytes.Buffer
	err := AppsFromEnv(context.Background(), cfg, &tokens,
		appsEnv(key, [3]string{github.EnvApp, "11", "101"}, [3]string{github.EnvReviewApp, "22", "202"}), &log)
	if err != nil {
		t.Fatal(err)
	}
	read := func(c func() (string, error)) string {
		t.Helper()
		got, err := c()
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	// The first of each was minted at the start; these are the acts after it lapsed.
	if got := read(tokens.forge()); got != "ghs_101_2" {
		t.Errorf("the forge's token is %q, want the app's installation's second", got)
	}
	if got := read(tokens.forge()); got != "ghs_101_3" {
		t.Errorf("the forge's token after it turned over is %q", got)
	}
	if got := read(cfg.services(tokens).GitHubReview); got != "ghs_202_2" {
		t.Errorf("a review's token is %q, want the review app's installation's", got)
	}
	if tokens.Git != "" {
		t.Errorf("the token beside the app is kept: %q", tokens.Git)
	}
	// Each token is minted with what a runner does there and no more: what the installation
	// has beyond it (administration), and at a higher level (statuses), is not the token's;
	// and what it lacks (workflows, actions) is not asked for.
	api.mu.Lock()
	defer api.mu.Unlock()
	wantForge := map[string]string{"metadata": "read", "contents": "write", "pull_requests": "write", "issues": "write",
		"statuses": "read", "checks": "read"}
	if !maps.Equal(api.asked["101"], wantForge) {
		t.Errorf("the forge's token is minted with %v, want %v", api.asked["101"], wantForge)
	}
	if want := map[string]string{"metadata": "read", "pull_requests": "write"}; !maps.Equal(api.asked["202"], want) {
		t.Errorf("a review's token is minted with %v, want %v", api.asked["202"], want)
	}
	for _, want := range []string{"app 11's installation 101", "reviews as app 22's installation 202", EnvGitHubToken + " is set too, and ignored"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the log does not say %q:\n%s", want, log.String())
		}
	}
}

// With no App the runner acts with its token, as it did; a reviewer alone is taken beside it,
// and reviews what the token's owner opened.
func TestARunnerWithNoAppActsWithItsToken(t *testing.T) {
	var api appsAPI
	cfg := Config{Repos: &Repos{Mirrors: "/m"}}
	tokens := Tokens{Git: "a-persons-token", GitHubAPI: api.serve(t)}
	if err := AppsFromEnv(context.Background(), cfg, &tokens, appsEnv(""), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got, err := tokens.forge()(); err != nil || got != "a-persons-token" || cfg.services(tokens).GitHubReview != nil {
		t.Errorf("with no app: the forge's token %q (%v), a reviewer %v", got, err, cfg.services(tokens).GitHubReview != nil)
	}
	if (Tokens{}).forge() != nil {
		t.Error("a runner with neither a token nor an app holds a credential for its forge")
	}
	err := AppsFromEnv(context.Background(), cfg, &tokens, appsEnv(appKey(t), [3]string{github.EnvReviewApp, "22", "202"}), &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := tokens.forge()(); got != "a-persons-token" || cfg.services(tokens).GitHubReview == nil {
		t.Errorf("a reviewer alone: the forge's token %q, a reviewer %v", got, cfg.services(tokens).GitHubReview != nil)
	}
}

// What a runner does not start with: an App named in part, one where the forge is no GitHub, a
// reviewer that is the App the runner opens pull requests as, an App GitHub mints nothing for,
// and one whose installation cannot do its role's part: metadata, which every installation has,
// is not enough.
func TestAnAppTheRunnerCannotActAsStopsItsStart(t *testing.T) {
	var api appsAPI
	url := api.serve(t)
	every := api.has
	key := appKey(t)
	github11 := [3]string{github.EnvApp, "11", "101"}
	for _, c := range []struct {
		name   string
		cfg    Config
		getenv func(string) string
		refuse bool
		want   string
		has    map[string]string
	}{
		{"an app with no key", Config{Repos: &Repos{Mirrors: "/m"}},
			func(n string) string {
				return map[string]string{"GITHUB_APP_ID": "11", "GITHUB_APP_INSTALLATION_ID": "101"}[n]
			},
			false, "only some are set", nil},
		{"a reviewer with only an id", Config{Repos: &Repos{Mirrors: "/m"}},
			func(n string) string { return map[string]string{"GITHUB_REVIEW_APP_ID": "22"}[n] },
			false, "GITHUB_REVIEW_APP_INSTALLATION_ID", nil},
		{"a forge on this filesystem", Config{Repos: &Repos{Mirrors: "/m", Forge: "/srv/forge"}}, appsEnv(key, github11), false, "no GitHub", nil},
		{"no repos", Config{}, appsEnv(key, github11), false, "no GitHub", nil},
		{"one app for both", Config{Repos: &Repos{Mirrors: "/m"}},
			appsEnv(key, github11, [3]string{github.EnvReviewApp, "11", "303"}), false, "name one app", nil},
		{"a key that is no key", Config{Repos: &Repos{Mirrors: "/m"}}, appsEnv("not a key", github11), false, "not PEM", nil},
		{"an app GitHub refuses", Config{Repos: &Repos{Mirrors: "/m"}}, appsEnv(key, github11), true, "Bad credentials", nil},
		{"an author that cannot push", Config{Repos: &Repos{Mirrors: "/m"}}, appsEnv(key, github11), false,
			"has contents: read, and what it is used for needs contents: write",
			map[string]string{"metadata": "read", "contents": "read", "pull_requests": "write", "issues": "write"}},
		{"an author with no contents", Config{Repos: &Repos{Mirrors: "/m"}}, appsEnv(key, github11), false,
			"has contents: none", map[string]string{"metadata": "read", "pull_requests": "write"}},
		{"a reviewer that cannot review", Config{Repos: &Repos{Mirrors: "/m"}},
			appsEnv(key, [3]string{github.EnvReviewApp, "22", "202"}), false,
			"has pull_requests: none", map[string]string{"metadata": "read", "issues": "write"}},
	} {
		api.mu.Lock()
		api.refuse, api.has = c.refuse, c.has
		if c.has == nil {
			api.has = every
		}
		api.mu.Unlock()
		tokens := Tokens{GitHubAPI: url}
		err := AppsFromEnv(context.Background(), c.cfg, &tokens, c.getenv, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want it refused with %q", c.name, err, c.want)
		}
		if tokens.GitApp != nil || tokens.GitHubReview != nil {
			t.Errorf("%s: refused, and the runner holds an app's credential", c.name)
		}
	}
}

// No shell is given an App's key, as none is given the token; and a runner with an App is not
// warned that it has no token.
func TestAnAppsVariablesStayInTheRunner(t *testing.T) {
	for _, prefix := range []string{github.EnvApp, github.EnvReviewApp} {
		for _, name := range github.AppEnvs(prefix) {
			if !slices.Contains(credentials, name) {
				t.Errorf("%s is not among the credentials no shellEnv may name", name)
			}
		}
	}
	cfg := Config{Repos: &Repos{Mirrors: "/m"}, Script: &Script{}}
	none := func(string) (string, error) { return "", fmt.Errorf("not found") }
	warned := func(getenv func(string) string) bool {
		t.Helper()
		ws, err := cfg.CheckStart(getenv, none)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(ws, func(w string) bool { return strings.Contains(w, EnvGitHubToken) })
	}
	if !warned(func(string) string { return "" }) {
		t.Error("a runner with neither a token nor an app is not warned")
	}
	if warned(appsEnv("k", [3]string{github.EnvApp, "11", "101"})) {
		t.Error("a runner with an app is warned that it has no token")
	}
}

// Once read, no credential stays in the runner's environment for a program it starts to
// inherit: every variable the runner reads one from is taken out, and nothing else is.
func TestCredentialsLeaveTheEnvironmentOnceRead(t *testing.T) {
	env := map[string]string{"PATH": "/bin", "ANTHROPIC_BASE_URL": "https://example.test"}
	for _, name := range CredentialEnvs() {
		env[name] = "secret"
	}
	if err := DropCredentials(func(name string) error { delete(env, name); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(env) != 2 || env["PATH"] == "" || env["ANTHROPIC_BASE_URL"] == "" {
		t.Errorf("after the credentials are dropped the environment is %v", env)
	}
	for _, name := range append(github.AppEnvs(github.EnvApp), append(github.AppEnvs(github.EnvReviewApp), EnvGitHubToken)...) {
		if !slices.Contains(CredentialEnvs(), name) {
			t.Errorf("%s is not dropped", name)
		}
	}
}

// The runner's start, in the order runnerd takes it: the credentials are read from the real
// environment and then taken out of it, and the runner still acts with what it read. A script
// posts to Slack with the runner's token after the variable is gone, and neither the script
// nor the runner's own environment holds it.
func TestTheRunnerActsWithWhatItReadAfterTheEnvironmentIsEmptied(t *testing.T) {
	withCallTool(t)
	api := &slackAPI{}
	deploys := map[string][]systems.Shape{"post": {{"channel": ir.FromString("deploys")}}}
	cfg := every(Config{}, map[string]System{"slack": {Ceiling: systems.Ceiling{{Verbs: deploys}}}})
	t.Setenv(EnvSlackBotToken, "xoxb-runners-own")
	t.Setenv(EnvGitHubToken, "a-persons-token")
	t.Setenv(viff.EnvAnthropicKey, "a-model-key")
	sec, tokens := SecretsFromEnv(cfg), TokensFromEnv(cfg)
	tokens.SlackAPI = api.serve(t)
	if err := DropCredentials(os.Unsetenv); err != nil {
		t.Fatal(err)
	}
	for _, name := range CredentialEnvs() {
		if v, ok := os.LookupEnv(name); ok {
			t.Errorf("%s is still in the runner's environment: %q", name, v)
		}
	}
	rt := serveConfigured(t, cfg, sec, tokens)
	env := envOf(netOpen, nil, nil)
	env.Systems["slack"] = []systems.Block{{Verbs: deploys}}
	rt.Launch(runner.Launch{ID: "s1", Environment: env, Autonomy: task.Autonomy{{Then: task.Then{Mode: task.ThenAllow}}},
		Script: "#!/bin/sh\nviff-call-tool slack-post -channel deploys -text 'after the drop'\necho \"exit=$?\"\nenv | grep -c -e xoxb -e a-persons-token -e a-model-key || true"})
	snap := ended(t, rt, "s1")
	if snap.Status != task.Done || !strings.Contains(snap.Result, "posted in #deploys") || !strings.Contains(snap.Result, "exit=0\n0") {
		t.Fatalf("the task after the drop: %+v", snap)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.posted) != 1 || api.posted[0]["auth"] != "Bearer xoxb-runners-own" {
		t.Errorf("the post was made with %v, want the token the runner read before it emptied its environment", api.posted)
	}
}

// A token the runner cannot mint after its start is said in its log, and not only to the act
// that asked: a launch's fetch makes no auth of it, and GitHub's refusal of that would not say
// why. An installation that lost what its role needs is one such.
func TestATokenNotMintedIsLogged(t *testing.T) {
	var api appsAPI
	cfg := Config{Repos: &Repos{Mirrors: "/m"}}
	tokens := Tokens{GitHubAPI: api.serve(t)}
	var log bytes.Buffer
	if err := AppsFromEnv(context.Background(), cfg, &tokens, appsEnv(appKey(t), [3]string{github.EnvApp, "11", "101"}), &log); err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	api.has = map[string]string{"metadata": "read", "contents": "read"}
	api.mu.Unlock()
	if _, err := tokens.forge()(); err == nil || !strings.Contains(err.Error(), "needs contents: write") {
		t.Fatalf("a mint after the installation lost contents write: %v", err)
	}
	if !strings.Contains(log.String(), "runnerd: no GitHub token:") || !strings.Contains(log.String(), "needs contents: write") {
		t.Errorf("the log does not say why there is no token:\n%s", log.String())
	}
}
