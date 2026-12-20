// Package stock is the runner viff ships, built on package runnerd: it offers the agents its
// configuration names under `agents:` (viff's own, package viff; codex; claude) and, where it has a `script:`
// section, scripts. `runnerd -config` serves it.
//
// A launch's doer picks which: `agent: viff` is the viff agent, and `script` runs a script.
package stock

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/io/github"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd"
	"go.viff.dev/viff/pkg/runner/runnerd/claude"
	"go.viff.dev/viff/pkg/runner/runnerd/codex"
	"go.viff.dev/viff/pkg/runner/runnerd/delivery"
	"go.viff.dev/viff/pkg/runner/runnerd/secretstore"
	"go.viff.dev/viff/pkg/runner/runnerd/viff"
	"go.viff.dev/viff/pkg/systems"
	"go.viff.dev/viff/pkg/task"
)

// annotations is every annotation the viff agent knows, with the type of its value. A
// configuration may accept any of them. It knows none now, so a configuration naming one is
// refused.
var annotations = map[string]string{}

// The environment variables the runner reads the systems' credentials from; each agent's are its
// package's (viff.Envs, codex.EnvAPIKey, claude.EnvAPIKey). No configuration names one: a
// variable is read where the configuration offers what needs it.
const (
	// EnvGitHubToken is the runner's token for its forge: what it fetches and pushes with, and
	// what it acts at GitHub with. It stays in the runner; a task's process never has it. A
	// GitHub App named beside it (github.EnvApp, AppsFromEnv) is used in its place.
	EnvGitHubToken = "GITHUB_TOKEN"
	// EnvLinearAPIKey is the Authorization header the runner files at Linear with, verbatim: a
	// personal key bare, an OAuth token as `Bearer …`.
	EnvLinearAPIKey = "LINEAR_API_KEY"
	// EnvSlackBotToken is the bot token (`xoxb-…`) the runner posts to Slack with.
	EnvSlackBotToken = "SLACK_BOT_TOKEN"
)

// credentials is every variable the runner reads a credential from, its own (the performed
// systems', by the table) and its agents'. No `shellEnv` names one: what the runner acts with
// stays in the runner, and no task's shell, nor its process, holds it. The viff agent's are its
// keys (viff.KeyEnvs), not the base URLs or the Bedrock project beside them, which are no
// secret; and the Portkey ones it no longer reads, which an environment may still hold.
var credentials = append(append(append(append(append(performedEnvs(), viff.KeyEnvs...), retiredCredentials...),
	codex.EnvAPIKey, claude.EnvOAuthToken, claude.EnvAPIKey),
	github.AppEnvs(github.EnvApp)...), github.AppEnvs(github.EnvReviewApp)...)

// retiredCredentials are variables the viff agent once read a credential from. It reads them no
// more, but a runner's environment may still hold them (a Secret not yet emptied), so no
// `shellEnv` may name them either.
var retiredCredentials = []string{"PORTKEY_API_KEY", "PORTKEY_VIRTUAL_KEY"}

// A performed system is one the runner performs for its tasks over the channel, with a
// credential of its own. THE TABLE BELOW IS EVERY ONE OF THEM, and what the runner says of a
// system it reads here: whether this configuration performs it (performs), the variable its
// credential is in (TokensFromEnv, credentials), whether it is closed where that is not set
// (Held), and what a section naming it needs where the runner does not perform it (needsFor).
// So a system the runner comes to perform is one entry, and none of those is its to remember.
type performed struct {
	system string
	// when is whether a runner of this configuration performs the system.
	when func(Config) bool
	// atStart is a system whose `when` the file cannot say: it follows from how the runner is
	// started. A section naming it is taken by the file's check either way (checkSystems).
	atStart bool
	// needs is what the configuration needs for the runner to perform it, said to a section
	// that names it where the runner does not.
	needs string
	// env is the variable the runner reads the system's credential from, and token where it
	// keeps what it read. A system with none acts with no credential of its environment's.
	env   string
	token func(*Tokens) *string
	// own is a system whose credential is its own, and no other system's. It may name a
	// secret of the store in place of its variable (`secrets.systems`), and it is closed where
	// it has neither (Held). The forge's token is not: several systems act with it, without it
	// the runner still fetches what is public, and a push over the network is refused where it
	// reaches for one (CheckStart).
	own bool
}

// The table's conditions.
var (
	checksOut   = func(c Config) bool { return c.Repos != nil }
	atGitHub    = Config.atGitHub
	reachesViff = func(c Config) bool { return c.reachesViff }
	// ceilingNames is a system performed where a doer's ceiling names it.
	ceilingNames = func(system string) func(Config) bool {
		return func(c Config) bool { return len(c.naming(system)) > 0 }
	}
	gitToken = func(t *Tokens) *string { return &t.Git }
	// hasStore is a system performed where the runner has a secret store and a doer's ceiling
	// names the system. The sandbox it needs too is not the file's to say: Standalone closes
	// the system where the tasks run unconfined.
	hasStore = func(system string) func(Config) bool {
		return func(c Config) bool { return c.secretsDir() != "" && len(c.naming(system)) > 0 }
	}
)

const (
	needsRepos  = "a `repos` section is what checks out repos"
	needsGitHub = "a `repos` section whose forge is github.com, or `repos.api` naming the forge's GitHub API"
	needsSecret = "a secret store (`secrets.dir`) and a sandbox are what runs a command with a secret"
	needsMCP    = "an `mcp.servers` section names the servers the runner calls"
	needsPkg    = "a `pkg` section (cellar, manager, repos) and a sandbox are what installs packages"
)

// performedSystems is the table, in the order an offer lists them.
var performedSystems = []performed{
	{system: "git", when: checksOut, needs: needsRepos, env: EnvGitHubToken, token: gitToken},
	{system: "git-issue", when: checksOut, needs: needsRepos, env: EnvGitHubToken, token: gitToken},
	{system: "github", when: atGitHub, needs: needsGitHub, env: EnvGitHubToken, token: gitToken},
	{system: "github-issue", when: atGitHub, needs: needsGitHub, env: EnvGitHubToken, token: gitToken},
	{system: "linear-issue", when: ceilingNames("linear-issue"), env: EnvLinearAPIKey, own: true,
		token: func(t *Tokens) *string { return &t.Linear }},
	{system: "slack", when: ceilingNames("slack"), env: EnvSlackBotToken, own: true,
		token: func(t *Tokens) *string { return &t.Slack }},
	// The secret system acts with no credential of the runner's: each ceiling block names the
	// secret of the store it is for, and the runner reads that at the act.
	{system: "secret", when: hasStore("secret"), needs: needsSecret},
	// The mcp system acts with each server's own credential, which the server's entry names
	// (`mcp.servers.<name>.auth`), read from the store at each request.
	{system: "mcp", when: hasServers, needs: needsMCP},
	// The pkg system acts with no credential: the trust an install rides is the repositories'
	// signed index, which the `pkg:` section names.
	{system: "pkg", when: hasPkg, needs: needsPkg},
	// The viff system is carried to viff over the channel too, where the runner reaches its
	// viff with a token of its own (Standalone's toViff); `question`'s ask stays inside the run.
	{system: "viff", when: reachesViff, atStart: true},
}

// performedEnvs is the variables the performed systems' credentials are read from, each once.
func performedEnvs() []string {
	var out []string
	for _, p := range performedSystems {
		if p.env != "" && !slices.Contains(out, p.env) {
			out = append(out, p.env)
		}
	}
	return out
}

// performedNamed is the table's entry for a system, false for one the runner does not perform.
func performedNamed(system string) (performed, bool) {
	for _, p := range performedSystems {
		if p.system == system {
			return p, true
		}
	}
	return performed{}, false
}

// ScriptDoer is the doer a script is, as a launch says it (runner.Launch.Who) and as the
// systems an inner system is stopped for name it.
const ScriptDoer = "script"

// Config is the viff runner's own configuration, beside runnerd.Config in the same file: the
// agents the process runs, by name, and whether it runs scripts, each doer under its own
// ceilings and its own shell environment. Presence is the switch: an agent the map does not name
// is not offered, and no `script:` offers no scripts.
type Config struct {
	// Repos is where the runner keeps its git mirrors, and the forge it fetches from. Absent,
	// the runner takes no launch that names repos.
	Repos *Repos `tony:"field=repos,omitzero"`
	// Agents is the agents this process runs, by name: viff, codex, claude. Each value is how
	// that program is run and what its tasks get.
	Agents map[string]Agent `tony:"field=agents,omitzero"`
	// Script is the runner's scripts: present, it offers them.
	Script *Script `tony:"field=script,omitzero"`
	// ReadOnly is host paths every task's sandbox has, read only, at the same path: what the
	// operator keeps for the tasks to read and none of them may change, as a module cache or a
	// package store filled ahead of time, so a task can build and test with no network to fetch
	// from. Absolute and below /; the runner refuses at start one that holds or lies in its work,
	// mirrors or control directory (runnerd.CheckReadOnly), and checks and binds each again at a
	// launch, where it is then.
	ReadOnly []string `tony:"field=readOnly,omitzero"`
	// SecretStore is the runner's secret store (`secrets:`), where it has one: a directory the
	// deployment mounts, one file to a secret. Absent, the runner has none, and reads each
	// credential from its environment.
	SecretStore *SecretStore `tony:"field=secrets,omitzero"`
	// MCP is the remote MCP servers the runner calls for its tasks (`mcp:`), where it calls any.
	MCP *MCP `tony:"field=mcp,omitzero"`
	// Pkg is the packages the runner installs into its tasks' read-only prefixes (`pkg:`), where
	// it installs any.
	Pkg *Pkg `tony:"field=pkg,omitzero"`

	// reachesViff is whether the runner carries the viff system's verbs to the viff instance it serves
	// (Standalone's toViff): not the file's to say, since it follows from the runner's `viff:`
	// block and its token.
	reachesViff bool
}

// Agent is one agent the runner runs: its program's own keys, which are the agent's (codex
// `bin`, `sandbox`, `config`, `trace`; claude `bin`; viff none), and the five keys every agent takes.
type Agent struct {
	// Bin is the program, the agent's name on PATH by default (codex, claude).
	Bin string `tony:"field=bin,omitzero"`
	// Sandbox is codex's own sandbox for approved commands (codex.Config.Sandbox).
	Sandbox string `tony:"field=sandbox,omitzero"`
	// Config is extra codex configuration, as `-c key=value` overrides; the values are TOML.
	Config map[string]string `tony:"field=config,omitzero"`
	// Trace writes every frame of codex's exchange with the runner to the task's log
	// (codex.Config.Trace).
	Trace bool `tony:"field=trace,omitzero"`
	// ShellEnv is the variables of the runner's environment the agent's task shell is given, by
	// name. Absent is task.DefaultShellEnv: enough for a shell to find its tools, and no secret.
	ShellEnv []string `tony:"field=shellEnv,omitzero"`
	// Settings is the operator's say over each setting the agent takes (Setting).
	Settings map[string]Setting `tony:"field=settings,omitzero"`
	// Annotations is the annotations a launch of the agent may set (viff only), with the type of
	// their value and the value used where a launch sets none.
	Annotations map[string]Annotation `tony:"field=annotations,omitzero"`
	// Systems is the agent's ceilings, by system (System).
	Systems map[string]System `tony:"field=systems,omitzero"`
	// ResultBudget is the most a read of the runner's composes one result to for the agent, a
	// size (`48Ki`): what the agent keeps of a tool's result whole. Absent is resultBudgets'.
	ResultBudget string `tony:"field=resultBudget,omitzero"`
}

// Script is the runner's scripts: their ceilings and their shell environment.
type Script struct {
	// ShellEnv is the variables of the runner's environment a script's shell is given, by name;
	// absent is task.DefaultShellEnv. No agent sees them.
	ShellEnv []string `tony:"field=shellEnv,omitzero"`
	// Systems is the scripts' ceilings, by system (System).
	Systems map[string]System `tony:"field=systems,omitzero"`
	// ResultBudget is Agent.ResultBudget, for a script.
	ResultBudget string `tony:"field=resultBudget,omitzero"`
}

// resultBudgets is the bytes a read composes one result to for each doer that names none
// (`resultBudget`). The viff agent keeps 256 KiB of a tool's result (viff/exec.go), and is given
// half. A script reads the whole result from viff-call-tool's output, and only the channel's frame
// bounds it. CODEX'S AND CLAUDE'S ARE CONSERVATIVE AND WAIT ON MEASUREMENT: Codex is said to keep
// about 48,000 bytes of a result, head and tail, and Claude Code to hand a result past 50,000
// characters over as a file, neither measured here yet; 32 KiB sits under both.
var resultBudgets = map[string]int{
	AgentName:    128 << 10,
	codex.Agent:  32 << 10,
	claude.Agent: 32 << 10,
	ScriptDoer:   256 << 10,
}

// resultBudgetLeast is the least a `resultBudget` may be: a read's fields, its checks and a line
// for each part it does not hold whole.
const resultBudgetLeast = 8 << 10

// resultBudget is the bytes a read composes one result to for doer: its section's
// `resultBudget`, or resultBudgets' where it names none (Check has read it).
func (c Config) resultBudget(doer string) int {
	given := ""
	if doer == ScriptDoer {
		if c.Script != nil {
			given = c.Script.ResultBudget
		}
	} else {
		given = c.Agents[doer].ResultBudget
	}
	if n, err := parseBytes(given); given != "" && err == nil {
		return int(n)
	}
	return cmp.Or(resultBudgets[doer], delivery.DefaultResultBudget)
}

// checkResultBudget checks a doer's `resultBudget`: a size, from resultBudgetLeast to
// delivery.MaxResultBudget, the most whose answer fits a frame of the task's channel once encoded.
func checkResultBudget(at, given string) error {
	if given == "" {
		return nil
	}
	n, err := parseBytes(given)
	if err != nil {
		return fmt.Errorf("%s.resultBudget: %w", at, err)
	}
	if n < resultBudgetLeast || n > delivery.MaxResultBudget {
		return fmt.Errorf("%s.resultBudget: %s is outside what a read is composed to: from 8Ki, a read's fields and a line for each part, to 512Ki, half the 1Mi the task's channel carries in one answer, since the answer crosses it encoded and the encoding grows text",
			at, given)
	}
	return nil
}

// Setting is the operator's say over one setting of an agent's.
type Setting struct {
	// Values are the values a launch may set, as patterns (`claude-sonnet-*`); absent, any of
	// the setting's form.
	Values []string `tony:"field=values,omitzero"`
	// Default is the value the runner uses where a launch sets none; absent leaves it to the
	// agent's own, where it has one.
	Default string `tony:"field=default,omitzero"`
}

// Annotation is one annotation an agent takes.
type Annotation struct {
	// Type is its value's type: `string`.
	Type string `tony:"field=type"`
	// Default is the value the runner uses where a launch sets none.
	Default string `tony:"field=default,omitzero"`
}

// System is one system's section under a doer's `systems:`: how far its tasks may go with it.
type System struct {
	// Ceiling is the operator's bound on the system (systems.Ceiling): blocks in the
	// environment's form, attributes as patterns, closed, so absent is nothing of the system (the
	// network apart, whose absent ceiling bounds nothing beyond what the sandbox builds). It is
	// published with the doer's offer, holds a launch's environment at install and at launch
	// (every block within it), and is read again at each act.
	Ceiling systems.Ceiling `tony:"field=ceiling,omitzero"`
	// Base is pkg's alone: packages installed into every task's root before its process starts,
	// each at the index's candidate under its own commands' names. The operator's installs, so
	// the ceiling does not bound them, and no row is asked.
	Base []string `tony:"field=base,omitzero"`
}

// SecretStore is the runner's secret store (secretstore.Store), as the file names it. The model
// keys are not in it: a task's process holds those (Secrets), and the store holds only what no
// task holds.
type SecretStore struct {
	// Dir is the directory, one file to a secret, the file's name the secret's. Absolute, and
	// where no task's sandbox binds it: under no system directory (runnerd.UnderSystem), and
	// apart from the runner's work, mirrors and control directories, which Standalone holds it
	// to, where those are known (runnerd.CheckSecretStore). It is one of the runner's own
	// directories from then on: no `readOnly` path may reach it, at the start or at a launch.
	Dir string `tony:"field=dir"`
	// Systems is the secret each system acts with, by the system's name: `slack: slack-bot`.
	// A SYSTEM THAT NAMES A SECRET ACTS WITH THE STORE, AND ITS VARIABLE IS NOT READ. One this
	// does not name reads its variable, as a runner with no store does. Only a system whose
	// credential is its own may name one (performed.own): the forge's token is not the store's.
	Systems map[string]string `tony:"field=systems,omitzero"`
}

// secretsDir is the directory of the runner's secret store, empty where it has none.
func (c Config) secretsDir() string {
	if c.SecretStore == nil {
		return ""
	}
	return c.SecretStore.Dir
}

// secretOf is the secret a system acts with, by name, empty where it names none and reads its
// variable.
func (c Config) secretOf(system string) string {
	if c.SecretStore == nil {
		return ""
	}
	return c.SecretStore.Systems[system]
}

// credential is what the runner acts with for a system whose credential is its own: the secret
// the system names, read from the store at each act, or what was read from its variable when
// the runner started (fromEnv). ONLY THE RUNNER CALLS THIS (Standalone). The task's process is
// sent the configuration too, and has no store to read: nothing it runs looks a credential up.
func (c Config) credential(system, fromEnv string) delivery.Credential {
	name := c.secretOf(system)
	if name == "" {
		return delivery.Holds(fromEnv)
	}
	store := secretstore.Open(c.secretsDir())
	return func() (string, error) { return store.Get(name) }
}

// Repos is how the runner checks out a launch's repos.
type Repos struct {
	// Mirrors is the directory the runner keeps one bare mirror per repo in, shared by its tasks.
	Mirrors string `tony:"field=mirrors"`
	// Host is the forge the runner's repos are on, as a launch's repo names it (`host/owner/name`,
	// or `owner/name` for github.com). Absent is github.com.
	Host string `tony:"field=host,omitzero"`
	// Forge is where the host's `owner/name` is fetched from: absent is https://<host>, and a
	// directory holding `owner/name` repositories serves a runner with no network.
	Forge string `tony:"field=forge,omitzero"`
	// API is where the forge's GitHub API is: absent is github.com's where the forge is
	// github.com, and a GitHub Enterprise Server's is `https://<host>/api/v3`.
	API string `tony:"field=api,omitzero"`
}

// agentOrder is the agents this runner runs, in the order it offers them.
var agentOrder = []string{AgentName, codex.Agent, claude.Agent}

// program is each agent's own keys under `agents.<name>`, beside the four every agent takes.
var program = map[string][]string{
	AgentName:    nil,
	codex.Agent:  {"bin", "sandbox", "config", "trace"},
	claude.Agent: {"bin"},
}

// agents is the agents the runner offers, in agentOrder.
func (c Config) agents() []string {
	var out []string
	for _, name := range agentOrder {
		if _, ok := c.Agents[name]; ok {
			out = append(out, name)
		}
	}
	return out
}

// doers is everything the runner offers: its agents, then scripts where it has them.
func (c Config) doers() []string {
	out := c.agents()
	if c.Script != nil {
		out = append(out, ScriptDoer)
	}
	return out
}

// systemsOf is a doer's ceilings, as its section writes them; nil for a doer not offered.
func (c Config) systemsOf(doer string) map[string]System {
	if doer == ScriptDoer {
		if c.Script == nil {
			return nil
		}
		return c.Script.Systems
	}
	return c.Agents[doer].Systems
}

// codexConfig is how this runner runs codex, nil where it runs none.
func (c Config) codexConfig() *codex.Config {
	a, ok := c.Agents[codex.Agent]
	if !ok {
		return nil
	}
	return &codex.Config{Bin: a.Bin, Sandbox: a.Sandbox, Config: a.Config, Trace: a.Trace}
}

// claudeConfig is how this runner runs claude, nil where it runs none.
func (c Config) claudeConfig() *claude.Config {
	a, ok := c.Agents[claude.Agent]
	if !ok {
		return nil
	}
	return &claude.Config{Bin: a.Bin}
}

// Tokens is what the runner holds that a task's process never has, read from its environment:
// its git token for the forge or the GitHub Apps it acts as there, its Linear credential and its
// Slack bot token.
type Tokens struct {
	Git    string
	Linear string
	Slack  string
	// GitApp is the forge's token as a GitHub App's installation mints it, read at each act
	// (AppsFromEnv); where it is set, Git is not what the runner acts with. GitHubReview is
	// another App's, which the runner reviews pull requests with (delivery.Services).
	GitApp, GitHubReview delivery.Credential
	// LinearAPI, GitHubAPI and SlackAPI move the systems' APIs, for a test; empty is each one's
	// own, or the one `repos.api` names.
	LinearAPI, GitHubAPI, SlackAPI string
}

// forge is what the runner fetches, pushes and acts at its forge with: the App's token where the
// environment names an App, and its token otherwise.
func (t Tokens) forge() delivery.Credential {
	if t.GitApp != nil {
		return t.GitApp
	}
	return delivery.Holds(t.Git)
}

// services is what the delivery channel performs the acts beyond git's with.
func (c Config) services(t Tokens) delivery.Services {
	api := delivery.GitHubAPI
	if c.Repos != nil {
		api = cmp.Or(c.Repos.API, api)
	}
	api = cmp.Or(t.GitHubAPI, api)
	// The store is the channel's too, for the secret a `secret.exec` runs a command with: one
	// over no directory where the runner has none, which has no secret.
	return delivery.Services{LinearAuth: c.credential("linear-issue", t.Linear), LinearAPI: t.LinearAPI, GitHubAPI: api,
		GitHubReview: t.GitHubReview,
		SlackToken:   c.credential("slack", t.Slack), SlackAPI: t.SlackAPI, Secrets: secretstore.Open(c.secretsDir()),
		MCP: c.mcpClientServers()}
}

// TokensFromEnv reads the runner's tokens from its environment, each where the runner performs
// what needs it, and each variable once however many systems share it (performedEnvs). A
// system that names a secret of the store acts with that, and its variable is not read.
func TokensFromEnv(c Config) Tokens {
	var t Tokens
	var read []string
	for _, p := range performedSystems {
		if p.token == nil || !p.when(c) || c.secretOf(p.system) != "" || slices.Contains(read, p.env) {
			continue
		}
		read = append(read, p.env)
		*p.token(&t) = os.Getenv(p.env)
	}
	return t
}

// What a runner does at GitHub, as the permissions its tokens are minted with: an App's key
// mints tokens with everything its installation has, on every repository in it, and a runner
// that shares an App with the iods would otherwise hold a token that can do what they do. A
// permission the installation lacks is left out, and one it has at a lower level is taken at
// that (github.AppAuth.Permissions).
var (
	// forgePermissions is fetching and pushing (contents, and workflows where a push changes
	// one), pull requests and issues, and what a read of a pull request shows of its checks.
	forgePermissions = map[string]string{
		"metadata": "read", "contents": "write", "workflows": "write", "pull_requests": "write", "issues": "write",
		"checks": "read", "statuses": "read", "actions": "read",
	}
	// reviewPermissions is a review of a pull request, and nothing else.
	reviewPermissions = map[string]string{"metadata": "read", "pull_requests": "write"}
	// forgeRequires and reviewRequires are what each App's installation cannot lack, at the
	// first mint or any after: metadata, which every installation has, says nothing of whether
	// one can push or review. The forge's App that cannot push is no forge; past that, what it
	// lacks (pull requests, issues) is refused at the act that needs it.
	forgeRequires  = map[string]string{"contents": "write"}
	reviewRequires = map[string]string{"pull_requests": "write"}
)

// mintTimeout bounds one exchange of an App's assertion for a token, which an act waits on about
// once an hour.
const mintTimeout = 30 * time.Second

// AppsFromEnv makes the runner act at GitHub as the Apps its environment names, into t: the one
// it fetches, pushes, opens pull requests and files with (github.EnvApp, the variables the iods
// read), and the one it reviews pull requests with (github.EnvReviewApp). Each is three
// variables, and one named in part is refused, as is an App where the forge is no GitHub.
//
// Each App's first token is minted here, so one that cannot mint is a runner that does not
// start; after that a token is minted again shortly before it lapses, at the act that needs it.
// A token is minted with what a runner does and no more (forgePermissions, reviewPermissions),
// whatever else the App's installation may do; and an installation that cannot do its role's
// part (forgeRequires, reviewRequires) mints nothing, at the start or any mint after it.
//
// With the forge's App, GITHUB_TOKEN is not what the runner acts with, and the log says so: a
// deployment adds the App's keys first, and drops the token once it has seen the App work.
//
// The reviewer is another App than the one the runner opens pull requests as, or it is refused:
// GitHub would refuse its first approval instead. One with no forge App beside it is taken, and
// reviews what the token's owner opened.
func AppsFromEnv(ctx context.Context, c Config, t *Tokens, getenv func(string) string, log io.Writer) error {
	app, err := github.AppFromEnv(github.EnvApp, getenv)
	if err != nil {
		return err
	}
	review, err := github.AppFromEnv(github.EnvReviewApp, getenv)
	if err != nil {
		return err
	}
	if app == nil && review == nil {
		return nil
	}
	if !c.atGitHub() {
		return errors.New("the environment names a GitHub App, and this runner's forge is no GitHub: " + needsGitHub)
	}
	if app != nil && review != nil && app.AppID == review.AppID {
		return fmt.Errorf("%s and %s name one app, %s: GitHub refuses an approval from a pull request's author, "+
			"so the reviewer is another app than the one the runner opens pull requests as",
			github.AppEnvs(github.EnvApp)[0], github.AppEnvs(github.EnvReviewApp)[0], app.AppID)
	}
	api := c.services(*t).GitHubAPI
	mint := func(a *github.AppAuth, most, requires map[string]string) (delivery.Credential, error) {
		a.Permissions, a.Requires = most, requires
		first, cancel := context.WithTimeout(ctx, mintTimeout)
		defer cancel()
		tok, err := github.NewAppToken(first, *a, api, nil)
		if err != nil {
			return nil, err
		}
		// A failure is said here as well as returned: an act carries it to the task, but a
		// fetch of a launch's mirror turns it into no auth (workspace.CredentialAuth), and
		// GitHub's "authentication required" would be all that showed of it.
		return func() (string, error) {
			ctx, cancel := context.WithTimeout(ctx, mintTimeout)
			defer cancel()
			t, err := tok.Token(ctx)
			if err != nil {
				fmt.Fprintf(log, "runnerd: no GitHub token: %v\n", err)
			}
			return t, err
		}, nil
	}
	if app != nil {
		if t.GitApp, err = mint(app, forgePermissions, forgeRequires); err != nil {
			return err
		}
		fmt.Fprintf(log, "runnerd: git and GitHub as app %s's installation %s\n", app.AppID, app.InstallationID)
		if t.Git != "" {
			fmt.Fprintf(log, "runnerd: %s is set too, and ignored: the app is used\n", EnvGitHubToken)
			t.Git = ""
		}
	}
	if review != nil {
		if t.GitHubReview, err = mint(review, reviewPermissions, reviewRequires); err != nil {
			return err
		}
		fmt.Fprintf(log, "runnerd: pull request reviews as app %s's installation %s\n", review.AppID, review.InstallationID)
	}
	return nil
}

// CredentialEnvs is every variable the runner reads a credential from.
func CredentialEnvs() []string { return slices.Clone(credentials) }

// DropCredentials takes every variable the runner reads a credential from out of this process's
// environment, once each has been read (SecretsFromEnv, TokensFromEnv, AppsFromEnv, Held and
// CheckStart): the runner holds what it read, and nothing it starts afterwards inherits one. A
// task's process is given a named few of the runner's variables and never these; the programs
// the runner runs for itself (the package installer's) are given its whole environment, and
// an App's private key is not theirs to have.
//
// It does not change what the process was started with, which the kernel keeps and shows a
// process of the same user that may look (/proc/<pid>/environ): runnerd.Undumpable is what
// refuses that on Linux.
func DropCredentials(unsetenv func(string) error) error {
	for _, name := range credentials {
		if err := unsetenv(name); err != nil {
			return fmt.Errorf("taking %s out of the environment: %w", name, err)
		}
	}
	return nil
}

// envDefaults is a, the viff agent's section, with the provider and model a launch naming none
// gets taken from the environment (viff.EnvProvider, viff.EnvModel): the deployment's one
// setting, which viffd reads too. THE TWO ARE A PAIR, since a model is one provider's: they are
// taken only where the configuration names neither setting, with values or a default, and
// together. Where it names either, both are the configuration's, and the environment's, where
// they differ, are said and not taken: never its model beside a provider the configuration chose, which may not serve
// it. A provider that is none is said, and neither is taken.
func envDefaults(a Agent, getenv func(string) string) (Agent, []string) {
	provider, model := getenv(viff.EnvProvider), getenv(viff.EnvModel)
	if provider == "" && model == "" {
		return a, nil
	}
	set := strings.Join(slices.DeleteFunc([]string{viff.EnvProvider, viff.EnvModel}, func(name string) bool { return getenv(name) == "" }), " and ")
	_, namesProvider := a.Settings[viff.SettingProvider]
	_, namesModel := a.Settings[runner.SettingModel]
	if namesProvider || namesModel {
		// Nothing to say where they agree with the configuration, as `viff up`'s local runner's
		// do: its configuration is written from the same two variables.
		if (provider == "" || provider == a.Settings[viff.SettingProvider].Default) && (model == "" || model == a.Settings[runner.SettingModel].Default) {
			return a, nil
		}
		return a, []string{fmt.Sprintf("%s: not taken, since agents.%s.settings names its own provider or model, and the two are set together: "+
			"the configuration's are used", set, AgentName)}
	}
	if provider != "" {
		if err := viff.CheckProvider(provider); err != nil {
			return a, []string{fmt.Sprintf("%s: %v; %s is not taken, and agents.%s has no default provider or model", viff.EnvProvider, err, set, AgentName)}
		}
	}
	settings := map[string]Setting{}
	if provider != "" {
		settings[viff.SettingProvider] = Setting{Default: provider}
	}
	if model != "" {
		settings[runner.SettingModel] = Setting{Default: model}
	}
	a.Settings = settings
	return a, nil
}

// Held is the configuration the runner runs with in the environment it starts in (getenv): c,
// with each system whose credential is not there (performed.own) left out of every doer's section, and the
// viff agent left out where its model key is not set, or where a launch naming no provider would
// have none to run on (keys for several and no default, or a default with no key). The runner then does not perform the
// system, or run the agent, and no offer holds it, so a spawn that needs it is refused at
// install, where it is written, rather than the runner not starting or the act failing at the
// service. It says what it closed. Codex and claude are not closed: without a key, a login may
// still authenticate them (CheckStart).
func (c Config) Held(getenv func(string) string) (Config, []string) {
	var warnings []string
	if a, ok := c.Agents[AgentName]; ok {
		var said []string
		a, said = envDefaults(a, getenv)
		warnings = append(warnings, said...)
		agents := maps.Clone(c.Agents)
		agents[AgentName] = a
		c.Agents = agents
		// What the agent may call: the providers a key is held for, among those the configuration
		// takes (settings.provider.values). It is offered only where a launch naming no provider
		// has one to run on, the default named, or the one usable: a runner that offered it
		// otherwise would take launches it can only fail.
		held := viff.KeyFrom(getenv).Held()
		named := a.Settings[viff.SettingProvider]
		usable := slices.DeleteFunc(slices.Clone(held), func(p string) bool {
			return (runner.Setting{Values: named.Values}).Takes(p) != nil
		})
		var closed string
		switch {
		case len(held) == 0:
			closed = fmt.Sprintf("none of %s, %s and %s is set: agents.%s is closed, since the viff agent calls its model with one",
				viff.EnvAnthropicKey, viff.EnvOpenAIKey, viff.EnvBedrockKey, AgentName)
		case len(usable) == 0:
			closed = fmt.Sprintf("a key is held for %s, and agents.%s.settings.%s.values takes no such provider: agents.%s is closed",
				strings.Join(held, " and "), AgentName, viff.SettingProvider, AgentName)
		case named.Default != "" && !slices.Contains(usable, named.Default):
			closed = fmt.Sprintf("%s is not set, and the viff agent's default provider is %s: agents.%s is closed",
				viff.KeyEnv(named.Default), named.Default, AgentName)
		case named.Default == "" && len(usable) > 1:
			closed = fmt.Sprintf("agents.%s is closed: %s", AgentName, viff.NoDefaultProvider(usable))
		}
		agents = maps.Clone(c.Agents)
		if closed != "" {
			delete(agents, AgentName)
			warnings = append(warnings, closed+"; a spawn that prompts it is refused at install")
		} else {
			// The offer names the providers it can call and no other, and the one usable is the
			// default where none is named: whose the configured model is, too (withDefaults).
			named.Values = usable
			if named.Default == "" {
				named.Default = usable[0]
			}
			settings := maps.Clone(a.Settings)
			if settings == nil {
				settings = map[string]Setting{}
			}
			settings[viff.SettingProvider] = named
			a.Settings = settings
			agents[AgentName] = a
		}
		c.Agents = agents
	}
	for _, s := range performedSystems {
		naming := c.naming(s.system)
		if !s.own || len(naming) == 0 {
			continue
		}
		// A system that names a secret is held by the store, and its variable is not read. The
		// secret is there where it reads and is not empty (secretstore.Store.Get), and what is
		// closed here stays closed until a restart, though a value that changes is the next
		// act's: what is offered is fixed at the start.
		if name := c.secretOf(s.system); name != "" {
			if _, err := secretstore.Open(c.secretsDir()).Get(name); err != nil {
				c = c.without(s.system)
				warnings = append(warnings, fmt.Sprintf("%v, in %s: %s is closed to every doer, though %s names it; a spawn that needs it is refused at install",
					err, c.secretsDir(), s.system, strings.Join(naming, ", ")))
			} else if getenv(s.env) != "" {
				warnings = append(warnings, fmt.Sprintf("%s is set and is not read: %s acts with the secret %s (secrets.systems)",
					s.env, s.system, name))
			}
			continue
		}
		if getenv(s.env) != "" {
			continue
		}
		c = c.without(s.system)
		warnings = append(warnings, fmt.Sprintf("%s is not set: %s is closed to every doer, though %s names it; a spawn that needs it is refused at install",
			s.env, s.system, strings.Join(naming, ", ")))
	}
	// A `secret` ceiling block names one secret of the store. One whose secret is not there at
	// the start is left out of the ceiling, as a system is closed without its credential, and a
	// doer whose blocks are all left out has the system closed. Here too what is closed stays
	// closed until a restart.
	if dir := c.secretsDir(); dir != "" {
		store := secretstore.Open(dir)
		for _, doer := range c.doers() {
			sys, ok := c.systemsOf(doer)["secret"]
			if !ok {
				continue
			}
			at := sectionOf(doer) + ".systems.secret"
			var kept systems.Ceiling
			for i, b := range sys.Ceiling {
				name, _ := secretNamed(b)
				if _, err := store.Get(name); err != nil {
					warnings = append(warnings, fmt.Sprintf("%v, in %s: %s.ceiling%s is left out; a spawn that names it is refused at install",
						err, dir, at, blockAt(sys.Ceiling, i)))
					continue
				}
				kept = append(kept, b)
			}
			switch {
			case len(kept) == len(sys.Ceiling):
			case len(kept) == 0:
				c = c.withSection(doer, "secret", nil)
				warnings = append(warnings, fmt.Sprintf("secret is closed to %s: no secret %s names is in the store", doer, at))
			default:
				c = c.withSection(doer, "secret", &System{Ceiling: kept})
			}
		}
	}
	// An MCP server's credential is a secret of the store too, named with the server: one whose
	// secret is not there is left out, with every ceiling block naming it.
	c, held := c.heldMCP()
	return c, append(warnings, held...)
}

// withSection is c with doer's section for system set to s, or left out where s is nil. c's maps
// are not changed.
func (c Config) withSection(doer, system string, s *System) Config {
	put := func(m map[string]System) map[string]System {
		m = maps.Clone(m)
		if m == nil {
			m = map[string]System{}
		}
		if s == nil {
			delete(m, system)
		} else {
			m[system] = *s
		}
		return m
	}
	if doer == ScriptDoer {
		if c.Script == nil {
			return c
		}
		script := *c.Script
		script.Systems = put(script.Systems)
		c.Script = &script
		return c
	}
	a, ok := c.Agents[doer]
	if !ok {
		return c
	}
	agents := maps.Clone(c.Agents)
	a.Systems = put(a.Systems)
	agents[doer] = a
	c.Agents = agents
	return c
}

// without is c with no doer's section naming system. c's maps are not changed.
func (c Config) without(system string) Config {
	if c.Agents != nil {
		agents := make(map[string]Agent, len(c.Agents))
		for name, a := range c.Agents {
			a.Systems = maps.Clone(a.Systems)
			delete(a.Systems, system)
			agents[name] = a
		}
		c.Agents = agents
	}
	if c.Script != nil {
		script := *c.Script
		script.Systems = maps.Clone(script.Systems)
		delete(script.Systems, system)
		c.Script = &script
	}
	return c
}

// agentPrograms is where lookPath finds the program of each agent the runner runs that has one of
// its own (codex, claude): the paths a task's sandbox binds, so the program it runs is there.
func (c Config) agentPrograms(lookPath func(string) (string, error)) []string {
	var progs []string
	for _, prog := range []string{c.codexProgram(), c.claudeProgram()} {
		if prog == "" {
			continue
		}
		if p, err := lookPath(prog); err == nil {
			progs = append(progs, p)
		}
	}
	return progs
}

func (c Config) codexProgram() string {
	if cc := c.codexConfig(); cc != nil {
		return cc.Program()
	}
	return ""
}

func (c Config) claudeProgram() string {
	if cc := c.claudeConfig(); cc != nil {
		return cc.Program()
	}
	return ""
}

// CheckStart refuses what the runner cannot start with, from the environment it starts in
// (getenv) and the programs it finds (lookPath), given the configuration Held left it: nothing
// left to offer, an agent whose program is not there. It returns what it lets start and is worth
// saying: a forge token missing with no GitHub App in its place, which a forge on this filesystem does without and a fetch over
// the network finds, an agent left to its own login, and claude's API key shadowed by an OAuth
// token. A system whose credential is not set, or the viff agent with no model key, is not
// refused here; the runner runs with it closed (Held).
func (c Config) CheckStart(getenv func(string) string, lookPath func(string) (string, error)) (warnings []string, err error) {
	if c.Repos != nil && getenv(EnvGitHubToken) == "" && getenv(github.AppEnvs(github.EnvApp)[0]) == "" {
		warnings = append(warnings, EnvGitHubToken+" is not set, and no GitHub App: a fetch or a push over the network is refused where it reaches for it")
	}
	// A provider's base URL is no secret, so a shell may be given it (credentials), unless the
	// URL itself carries a credential: a user or a password. That one stays in the runner.
	for _, doer := range c.doers() {
		for _, name := range c.shellEnv(doer) {
			if !slices.Contains(viff.BaseURLEnvs, name) || getenv(name) == "" {
				continue
			}
			if u, err := url.Parse(getenv(name)); err != nil || u.User != nil {
				return nil, fmt.Errorf("%s.shellEnv: %s holds a URL with a user or password in it (or none that parses), "+
					"a credential the runner acts with, and no task's shell holds one: take it out of shellEnv, or the credential out of the URL",
					sectionOf(doer), name)
			}
		}
	}
	if len(c.Agents) == 0 && c.Script == nil {
		return nil, fmt.Errorf("the runner offers nothing it can run: agents.%s is closed, neither %s nor %s being set, and nothing else is offered",
			AgentName, viff.EnvAnthropicKey, viff.EnvOpenAIKey)
	}
	if cc := c.codexConfig(); cc != nil {
		if _, err := lookPath(cc.Program()); err != nil {
			return nil, fmt.Errorf("agents.%s.bin: %s is not here: %w", codex.Agent, cc.Program(), err)
		}
		if why := codex.MissingKey(getenv); why != "" {
			warnings = append(warnings, why+". Codex will have to be logged in under the HOME its environment passes through, or its turns will fail")
		}
	}
	if cc := c.claudeConfig(); cc != nil {
		if _, err := lookPath(cc.Program()); err != nil {
			return nil, fmt.Errorf("agents.%s.bin: %s is not here: %w", claude.Agent, cc.Program(), err)
		}
		if why := claude.MissingKey(getenv); why != "" {
			warnings = append(warnings, why+". Claude will have to be logged in under the HOME its environment passes through, or its turns will fail")
		}
		if why := claude.Shadowed(getenv); why != "" {
			warnings = append(warnings, why)
		}
	}
	return warnings, nil
}

// naming is the sections whose ceilings name system, as a message says where.
func (c Config) naming(system string) []string {
	var out []string
	for _, doer := range c.doers() {
		if _, ok := c.systemsOf(doer)[system]; ok {
			out = append(out, sectionOf(doer)+".systems."+system)
		}
	}
	return out
}

// sectionOf is where a doer's section is in the file.
func sectionOf(doer string) string {
	if doer == ScriptDoer {
		return "script"
	}
	return "agents." + doer
}

// forge is the forge the runner's repos are on, its host, and where it fetches them from (url).
func (r *Repos) forge() (host, url string) {
	host = strings.ToLower(cmp.Or(r.Host, runner.DefaultHost)) // a host name is case-insensitive
	url = cmp.Or(r.Forge, "https://"+host)
	return host, url
}

// atGitHub reports whether the runner's forge is a GitHub: github.com itself, or one whose API the
// configuration names (`repos.api`). A directory standing in for a forge is neither: it has no
// pull requests and no issues.
func (c Config) atGitHub() bool {
	if c.Repos == nil {
		return false
	}
	if c.Repos.API != "" {
		return true
	}
	host, url := c.Repos.forge()
	return host == runner.DefaultHost && url == "https://"+runner.DefaultHost
}

// performs is the systems the runner performs for its tasks: `git` and `git-issue` where it
// checks out repos, `github` and `github-issue` where its forge is a GitHub, and `linear-issue`
// and `slack` where a doer's ceiling names them (and their credential is set: Held). Every doer's
// offer lists them, each under that doer's ceiling.
func (c Config) performs() []string {
	var out []string
	for _, p := range performedSystems {
		if p.when(c) {
			out = append(out, p.system)
		}
	}
	return out
}

// inner is the systems the runner stops inside a run rather than performs over the channel,
// and which doers it stops them for: the viff agent all four, codex and claude what each
// proposes, a script its questions alone, since its commands and files are one action and no
// step.
var inner = map[string][]string{
	"files":    {AgentName, codex.Agent, claude.Agent},
	"commands": {AgentName, codex.Agent, claude.Agent},
	"agent":    {AgentName},
	"question": {AgentName, codex.Agent, claude.Agent, ScriptDoer},
}

// OpenInside is the systems the runner stops inside a run for doer, each under an open ceiling
// (systems.Open): the ceilings of a runner whose operator is the author of its tasks, `viff
// up`'s, which says so rather than leaving them closed.
func OpenInside(doer string) map[string]System {
	out := map[string]System{}
	for name, doers := range inner {
		if slices.Contains(doers, doer) {
			out[name] = System{Ceiling: systems.Open()}
		}
	}
	return out
}

// Open is the configuration of a runner whose operator is the author of its tasks: scripts, and
// each agent named, each with what it is stopped on inside a run open (OpenInside).
func Open(agents ...string) Config {
	c := Config{Script: &Script{Systems: OpenInside(ScriptDoer)}}
	for _, name := range agents {
		if c.Agents == nil {
			c.Agents = map[string]Agent{}
		}
		c.Agents[name] = Agent{Systems: OpenInside(name)}
	}
	return c
}

// ceilings is each performed system's ceiling for doer, as the channel reads it at each act, as
// written: a `git` ceiling keeps to the runner's forge (Check). A performed system the doer's
// section does not name is there, closed.
func (c Config) ceilings(doer string) map[string]systems.Ceiling {
	out := map[string]systems.Ceiling{}
	for _, name := range c.performs() {
		out[name] = c.systemsOf(doer)[name].Ceiling
	}
	return out
}

// taskCeilings is every system's ceiling for doer, inner and performed, for the supervisor
// inside a run: a step beyond one is refused there, before anyone is asked about it.
func (c Config) taskCeilings(doer string) map[string]systems.Ceiling {
	out := c.ceilings(doer)
	for name := range inner {
		out[name] = c.systemsOf(doer)[name].Ceiling
	}
	return out
}

// intercepted is the systems an offer intercepts for a doer, as the offer publishes them: the
// performed systems, and the inner systems the doer is stopped on, each under the doer's ceiling.
func (c Config) intercepted(doer string) map[string]runner.System {
	out := map[string]runner.System{}
	for name, ceiling := range c.ceilings(doer) {
		out[name] = runner.System{Ceiling: ceiling}
	}
	for name, doers := range inner {
		if slices.Contains(doers, doer) {
			out[name] = runner.System{Ceiling: c.systemsOf(doer)[name].Ceiling}
		}
	}
	return out
}

// networks is the networks sb builds a task, as the offers say them under `with.network`.
func networks(sb runnerd.Sandbox) []string {
	var out []string
	for _, mode := range runnerd.NetworkModes {
		if sb.Provides(runnerd.Network{Mode: mode}) == nil {
			out = append(out, mode)
		}
	}
	return out
}

// shellEnv is the variables a doer's task shell is given, and the proxy's: a task whose network
// allows hosts reaches them through the proxy its process serves (runnerd.UseEgress), which the
// runner names in that process's environment (runnerd.EgressEnv).
func (c Config) shellEnv(doer string) []string {
	var names []string
	if doer == ScriptDoer {
		if c.Script != nil {
			names = c.Script.ShellEnv
		}
	} else {
		names = c.Agents[doer].ShellEnv
	}
	if len(names) == 0 {
		names = task.DefaultShellEnv
	}
	return append(slices.Clone(names), runnerd.ProxyEnv...)
}

// envOf is the variables l's doer's shell is given (shellEnv): what its task's process holds of
// the runner's environment, and what its `with.env` may not name.
func (c Config) envOf(l *runner.Launch) []string { return c.shellEnv(c.doer(l)) }

// Load reads the viff runner's configuration file.
func Load(path string) (runnerd.Config, Config, error) {
	var c Config
	rc, err := runnerd.Load(path, &c)
	if err != nil {
		return rc, c, err
	}
	if err := c.Check(); err != nil {
		return rc, c, fmt.Errorf("%s: %w", path, err)
	}
	return rc, c, nil
}

// checkForge refuses a `git` ceiling block reaching past the runner's forge: it fetches from
// nowhere else, so each block names its repositories, each within the forge's
// (`!regexp "^github\\.com/"`).
func (c *Config) checkForge(at string, sections map[string]System) error {
	ceiling := sections["git"].Ceiling
	if len(ceiling) == 0 || c.Repos == nil {
		return nil
	}
	host, _ := c.Repos.forge()
	forge := ir.FromString("^" + regexp.QuoteMeta(strings.ToLower(host)) + "/").WithTag("!regexp")
	for i, b := range ceiling {
		repos := b.Attributes["repo"]
		if repos == nil {
			return fmt.Errorf("%s.git.ceiling[%d]: names no repo; a git ceiling names the repositories it is for, on the forge (%s)",
				at, i, systems.Words(forge))
		}
		if !systems.FieldContains(systems.FormRepo, forge, repos) {
			return fmt.Errorf("%s.git.ceiling[%d].repo: %s is beyond the runner's forge (%s): it fetches from nowhere else",
				at, i, systems.Words(repos), systems.Words(forge))
		}
	}
	return nil
}

// checkBuilds refuses a network ceiling naming a mode the sandbox can't build: the runner would
// publish a ceiling no launch could meet, and every spawn would be refused for it. Said at start.
func (c Config) checkBuilds(networks []string) error {
	for _, doer := range c.doers() {
		for i, b := range c.systemsOf(doer)["network"].Ceiling {
			mode, ok := b.Attributes["mode"]
			if !ok {
				continue
			}
			if systems.FieldContains("", systems.OneOf(networks...), mode) {
				continue
			}
			what := systems.Words(mode) + " names a network that is not one"
			if named, literal := systems.Literals(mode); literal {
				for _, v := range named {
					if !slices.Contains(networks, v) {
						what = v + " is no network"
						break
					}
				}
			}
			return fmt.Errorf("%s.systems.network.ceiling[%d].mode: %s this runner's sandbox builds (it builds: %s)",
				sectionOf(doer), i, what, strings.Join(networks, ", "))
		}
	}
	return nil
}

// Check validates the configuration.
func (c *Config) Check() error {
	if c.Repos != nil && c.Repos.Mirrors == "" {
		return fmt.Errorf("repos: `mirrors` names the directory the runner keeps its mirrors in")
	}
	if len(c.Agents) == 0 && c.Script == nil {
		return fmt.Errorf("the runner offers nothing: `agents:` names the agents it runs, `script:` says it runs scripts (`script: {}` for scripts with their questions and the network alone)")
	}
	for _, name := range slices.Sorted(maps.Keys(c.Agents)) {
		if err := c.checkAgent(name, c.Agents[name]); err != nil {
			return err
		}
	}
	for _, p := range c.ReadOnly {
		if !filepath.IsAbs(p) || filepath.Clean(p) == "/" {
			return fmt.Errorf("readOnly: %q is not an absolute path below /", p)
		}
	}
	if s := c.SecretStore; s != nil {
		switch {
		case s.Dir == "":
			return fmt.Errorf("secrets: `dir` names the directory the runner's secrets are in, one file to a secret")
		case !filepath.IsAbs(s.Dir) || filepath.Clean(s.Dir) == "/":
			return fmt.Errorf("secrets.dir: %q is not an absolute path below /", s.Dir)
		}
		// Where the runner's own directories are is not the file's to say, so the rest of the
		// check is Standalone's; this much of it needs only the path.
		if err := runnerd.CheckSecretStore(s.Dir, nil); err != nil {
			return err
		}
		var may []string
		for _, p := range performedSystems {
			if p.own {
				may = append(may, p.system)
			}
		}
		for _, system := range slices.Sorted(maps.Keys(s.Systems)) {
			at := "secrets.systems." + system
			switch p, ok := performedNamed(system); {
			case !ok:
				return fmt.Errorf("%s: the runner performs no system called that (those that may name a secret: %s)", at, strings.Join(may, ", "))
			case system == "secret":
				return fmt.Errorf("%s: secret names its secret in each block of a doer's ceiling (`name`), not here (those that may name a secret: %s)",
					at, strings.Join(may, ", "))
			case system == "mcp":
				return fmt.Errorf("%s: mcp names each server's secret with the server (`mcp.servers.<name>.auth.secret`), not here (those that may name a secret: %s)",
					at, strings.Join(may, ", "))
			case !p.own && p.env != "":
				return fmt.Errorf("%s: %s acts with the forge's token (%s), which is not the store's (those that may name a secret: %s)",
					at, system, p.env, strings.Join(may, ", "))
			case !p.own:
				return fmt.Errorf("%s: %s acts with no credential of its own to name (those that may name a secret: %s)", at, system, strings.Join(may, ", "))
			}
			if err := secretstore.CheckName(s.Systems[system]); err != nil {
				return fmt.Errorf("%s: %w", at, err)
			}
		}
	}
	if err := c.checkMCP(); err != nil {
		return err
	}
	if err := c.checkPkg(); err != nil {
		return err
	}
	if c.Script != nil {
		if err := checkShellEnv("script", c.Script.ShellEnv); err != nil {
			return err
		}
		if err := checkResultBudget("script", c.Script.ResultBudget); err != nil {
			return err
		}
		if err := c.checkSystems(ScriptDoer, c.Script.Systems); err != nil {
			return err
		}
	}
	return nil
}

// checkShellEnv checks a doer's `shellEnv`: a list that names something, and no credential.
func checkShellEnv(at string, names []string) error {
	if names != nil && len(names) == 0 {
		return fmt.Errorf("%s.shellEnv: an empty list gives the shell nothing; leave it out for the default (%s)",
			at, strings.Join(task.DefaultShellEnv, ", "))
	}
	for _, name := range names {
		if slices.Contains(credentials, name) {
			return fmt.Errorf("%s.shellEnv: %s is a credential the runner acts with, and no task's shell holds one", at, name)
		}
	}
	return nil
}

// checkAgent checks one agent's section.
func (c *Config) checkAgent(name string, a Agent) error {
	at := "agents." + name
	takes, ok := takes[name]
	if !ok {
		return fmt.Errorf("%s: this runner runs no agent %q (it runs: %s)", at, name, strings.Join(agentOrder, ", "))
	}
	for key, set := range map[string]bool{"bin": a.Bin != "", "sandbox": a.Sandbox != "", "config": a.Config != nil, "trace": a.Trace} {
		if set && !slices.Contains(program[name], key) {
			own := cmp.Or(strings.Join(program[name], ", "), "none")
			return fmt.Errorf("%s.%s: %s takes no %s (its program's keys: %s; every agent's: shellEnv, settings, annotations, systems, resultBudget)",
				at, key, name, key, own)
		}
	}
	if err := checkShellEnv(at, a.ShellEnv); err != nil {
		return err
	}
	if err := checkResultBudget(at, a.ResultBudget); err != nil {
		return err
	}
	if name == codex.Agent {
		if err := c.codexConfig().Validate(); err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
	}
	for _, setting := range slices.Sorted(maps.Keys(a.Settings)) {
		own, ok := takes[setting]
		if !ok {
			return fmt.Errorf("%s.settings.%s: %s takes no setting %q (it takes: %s)", at, setting, name, setting,
				strings.Join(slices.Sorted(maps.Keys(takes)), ", "))
		}
		s := a.Settings[setting]
		if s.Values != nil && len(s.Values) == 0 {
			return fmt.Errorf("%s.settings.%s.values: an empty list takes nothing; leave it out for any", at, setting)
		}
		// A narrowing narrows: where the agent lists the values it takes (Claude's efforts), the
		// operator's are among them, or the offer would take a value the agent refuses when the
		// task runs.
		if len(own.Values) > 0 {
			for _, v := range s.Values {
				if err := own.Takes(v); err != nil {
					return fmt.Errorf("%s.settings.%s.values: %s does not take it: %w", at, setting, name, err)
				}
			}
		}
		// A default is held to the operator's own narrowing, and to the agent's: the offer would
		// refuse it named and run it unnamed.
		if s.Default != "" {
			for _, values := range [][]string{s.Values, own.Values} {
				if err := (runner.Setting{Values: values}).Takes(s.Default); err != nil {
					return fmt.Errorf("%s.settings.%s.default: outside the values taken: %w", at, setting, err)
				}
			}
		}
	}
	for _, ann := range slices.Sorted(maps.Keys(a.Annotations)) {
		want, ok := annotations[ann]
		if name != AgentName || !ok {
			return fmt.Errorf("%s.annotations.%s: %s takes no annotation %q (the viff agent takes: %s)", at, ann, name, ann,
				cmp.Or(strings.Join(slices.Sorted(maps.Keys(annotations)), ", "), "none"))
		}
		if typ := a.Annotations[ann].Type; typ != want {
			return fmt.Errorf("%s.annotations.%s.type: %s takes a %s, not %q", at, ann, ann, want, typ)
		}
	}
	if err := c.checkSystems(name, a.Systems); err != nil {
		return err
	}
	// What an offered agent can't run without, its ceilings give: else no spawn of it could
	// ever be written here, and each would be refused for its environment when the runner is
	// at fault.
	for _, step := range requires[name] {
		system, verb, _ := systems.Split(step)
		if !a.Systems[system].Ceiling.Gives(step) {
			return fmt.Errorf("%s.systems.%s.ceiling: %s can't run without %s, which the ceiling does not give: write `%s: {ceiling: {}}` or `%s: {ceiling: {%s: {}}}`",
				at, system, name, step, system, system, verb)
		}
	}
	return nil
}

// checkSystems checks one doer's ceilings.
func (c *Config) checkSystems(doer string, sections map[string]System) error {
	at := sectionOf(doer) + ".systems"
	if err := c.checkForge(at, sections); err != nil {
		return err
	}
	performs := c.performs()
	for _, name := range slices.Sorted(maps.Keys(sections)) {
		sys := sections[name]
		if _, ok := systems.Get(name); !ok {
			return fmt.Errorf("%s.%s: no system is called that", at, name)
		}
		if doers, isInner := inner[name]; isInner {
			if !slices.Contains(doers, doer) {
				return fmt.Errorf("%s.%s: the runner does not stop %s on %s inside its run; of those, its section may name %s",
					at, name, doer, name, strings.Join(innerFor(doer), ", "))
			}
		} else if p, _ := performedNamed(name); name != "network" && !p.atStart && !slices.Contains(performs, name) {
			// viff's section is taken whether or not the runner reaches a viff instance, which the file
			// is checked before knowing (performed.atStart): the runner offers the system only
			// where it does, with its own token.
			return fmt.Errorf("%s.%s: this runner does not perform %s (it performs: %s); %s", at, name, name,
				cmp.Or(strings.Join(performs, ", "), "nothing"), needsFor(name))
		}
		// A section saying nothing is the system closed, as no section is; refused, so that
		// `name: {}` is never read beside `name: {ceiling: {}}`, which opens it.
		if len(sys.Ceiling) == 0 {
			return fmt.Errorf("%s.%s: a section names a ceiling; with none it closes %s, as leaving it out does (`ceiling: {}` opens it)",
				at, name, name)
		}
		if err := sys.Ceiling.Check(name); err != nil {
			return fmt.Errorf("%s.%s.ceiling%w", at, name, err)
		}
		if name == "secret" {
			if err := checkSecretCeiling(at, sys.Ceiling); err != nil {
				return err
			}
		}
		if name == "mcp" {
			if err := c.checkMCPCeiling(at, sys.Ceiling); err != nil {
				return err
			}
		}
		if len(sys.Base) > 0 && name != "pkg" {
			return fmt.Errorf("%s.%s: `base` is pkg's alone, the packages installed into every task's root at start", at, name)
		}
		if name == "pkg" {
			for i, b := range sys.Base {
				if _, why := delivery.ReadInstall(b, "", ""); why != "" {
					return fmt.Errorf("%s.pkg.base[%d]: %s", at, i, why)
				}
			}
		}
	}
	return nil
}

// checkSecretCeiling refuses a `secret` ceiling block that does not name one secret of the store
// as a literal: a name is what a doer is trusted with, and the empty block would be every secret
// the store comes to hold. The variable (`as`) may be a pattern or left out; its document's form
// refuses what is no variable's name (Ceiling.Check).
func checkSecretCeiling(at string, ceiling systems.Ceiling) error {
	for i, b := range ceiling {
		at := at + ".secret.ceiling" + blockAt(ceiling, i)
		name, ok := secretNamed(b)
		switch {
		case b.Attributes["name"] == nil:
			return fmt.Errorf("%s: names no secret; a secret ceiling block names the one secret of the store it is for (`name`)", at)
		case !ok:
			return fmt.Errorf("%s.name: %s is a pattern, and a secret's name is a literal, one to a block: a name is what a doer is trusted with",
				at, systems.Words(b.Attributes["name"]))
		}
		if err := secretstore.CheckName(name); err != nil {
			return fmt.Errorf("%s.name: %w", at, err)
		}
	}
	return nil
}

// blockAt is how a message places block i of a ceiling, as Ceiling.Check places it: by its index
// where there are several, bare where the ceiling is one block.
func blockAt(ceiling systems.Ceiling, i int) string {
	if len(ceiling) > 1 {
		return fmt.Sprintf("[%d]", i)
	}
	return ""
}

// secretNamed is the one secret a `secret` ceiling block names, false where it names none, a
// pattern, or several.
func secretNamed(b systems.CeilingBlock) (string, bool) {
	names, ok := systems.Literals(b.Attributes["name"])
	if !ok || len(names) != 1 {
		return "", false
	}
	return names[0], true
}

// innerFor is the inner systems doer is stopped on, by name.
func innerFor(doer string) []string {
	var out []string
	for name, doers := range inner {
		if slices.Contains(doers, doer) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// needsFor says what a system's section needs of the configuration to be performed.
func needsFor(system string) string {
	if p, ok := performedNamed(system); ok && p.needs != "" {
		return p.needs
	}
	return "the runner performs none of its verbs"
}
