package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/codec"
)

// The user file patches the system file (per-key merge, not replace), and env
// overrides both.
func TestLayering(t *testing.T) {
	etc := filepath.Join(t.TempDir(), "viff.tony")
	if err := os.WriteFile(etc, []byte(`addr: "sys:1"
llm: { model: "gpt-4o", provider: "anthropic", anthropic: { apiKey: "sys-key", baseURL: "https://sys.example" } }
`), 0o644); err != nil {
		t.Fatal(err)
	}
	xdg := t.TempDir()
	if err := os.WriteFile(filepath.Join(xdg, "viff.tony"), []byte(`addr: "user:2"
llm: { anthropic: { apiKey: "user-key" } }
`), 0o644); err != nil {
		t.Fatal(err)
	}

	withLayers(t, etc, xdg)

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	// user patches: addr overridden, llm.anthropic.apiKey overridden; system model, provider and
	// base url kept.
	if c.Addr != "user:2" {
		t.Errorf("addr = %q, want user:2 (user patches system)", c.Addr)
	}
	if c.LLM.Anthropic.APIKey != "user-key" {
		t.Errorf("llm.anthropic.apiKey = %q, want user-key (patched)", c.LLM.Anthropic.APIKey)
	}
	if c.LLM.Model != "gpt-4o" || c.LLM.Provider != "anthropic" || c.LLM.Anthropic.BaseURL != "https://sys.example" {
		t.Errorf("llm = %+v, want gpt-4o, anthropic and the base url from system", c.LLM)
	}
	if !c.LLM.Available() {
		t.Error("llm should be available (a key set)")
	}

	// env overrides the merged file value.
	t.Setenv("VIFF_ADDR", "env:3")
	c, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != "env:3" {
		t.Errorf("addr = %q, want env:3 (env overrides file)", c.Addr)
	}
}

// Missing files are absent layers, not errors: with neither of them to read, Load answers
// the zero config rather than failing.
func TestNoFiles(t *testing.T) {
	withLayers(t, filepath.Join(t.TempDir(), "nope.tony"), t.TempDir())
	c, err := Load()
	if err != nil {
		t.Fatalf("load with no files: %v", err)
	}
	if c.Addr != "" || c.LLM.Available() {
		t.Errorf("expected empty config, got %+v", c)
	}
}

// A layer's format comes from its file name, and the layers need not agree: both are
// ir.Node by the time they merge, so the dialect is gone before tony.Patch sees them.
func TestLayersMayBeDifferentDialects(t *testing.T) {
	etcDir, xdg := t.TempDir(), t.TempDir()
	// system layer in JSON…
	write(t, filepath.Join(etcDir, "viff.json"), `{"addr": "sys:1",
		"llm": {"model": "gpt-4o", "openai": {"apiKey": "sys-key"}}}`)
	// …patched by a user layer in YAML.
	write(t, filepath.Join(xdg, "viff.yaml"), "addr: user:2\nllm:\n  openai:\n    apiKey: user-key\n")

	withLayers(t, filepath.Join(etcDir, "viff"), xdg)

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != "user:2" {
		t.Errorf("addr = %q, want user:2 (the YAML layer patches the JSON one)", c.Addr)
	}
	if c.LLM.Model != "gpt-4o" {
		t.Errorf("values from the JSON layer were lost: %+v", c)
	}
	if c.LLM.OpenAI.APIKey != "user-key" {
		t.Errorf("llm.openai.apiKey = %q, want user-key (patched by the YAML layer)", c.LLM.OpenAI.APIKey)
	}
}

// Two files for one layer is an error, not a precedence rule — editing the one that is
// being silently ignored is a bad afternoon.
func TestAmbiguousLayerIsAnError(t *testing.T) {
	etcDir := t.TempDir()
	write(t, filepath.Join(etcDir, "viff.tony"), "addr: a\n")
	write(t, filepath.Join(etcDir, "viff.json"), `{"addr": "b"}`)
	withLayers(t, filepath.Join(etcDir, "viff"), t.TempDir())

	_, err := Load()
	if err == nil {
		t.Fatal("two config files for one layer loaded without complaint")
	}
	if !strings.Contains(err.Error(), "ambiguous") {
		t.Errorf("error does not name the problem: %v", err)
	}
}

// VIFF_CONFIG replaces both layers, so a test or a container can be hermetic.
func TestExplicitConfigPath(t *testing.T) {
	p := filepath.Join(t.TempDir(), "custom.yaml")
	write(t, p, "addr: explicit:9\n")
	withLayers(t, filepath.Join(t.TempDir(), "viff"), t.TempDir())
	t.Setenv(EnvConfigPath, p)

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != "explicit:9" {
		t.Errorf("addr = %q, want explicit:9 (VIFF_CONFIG replaces both layers)", c.Addr)
	}
}

func TestFormatConfig(t *testing.T) {
	etcDir := t.TempDir()
	write(t, filepath.Join(etcDir, "viff.tony"), "format:\n  default: yaml\n  output: tony\n")
	withLayers(t, filepath.Join(etcDir, "viff"), t.TempDir())

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Format.ResolveDefault(); got != codec.YAML {
		t.Errorf("default = %v, want yaml", got)
	}
	if got := c.Format.ResolveOutput(); got != codec.Tony {
		t.Errorf("output = %v, want tony (explicitly set)", got)
	}
	if got := c.Format.ResolveWire(); got != codec.YAML {
		t.Errorf("wire = %v, want yaml (falls back to default)", got)
	}

	// env overrides the file, per knob.
	t.Setenv("VIFF_WIRE_FORMAT", "tony")
	c, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Format.ResolveWire(); got != codec.Tony {
		t.Errorf("wire = %v, want tony (env overrides the file)", got)
	}
}

// json names a rendering viff does not produce, and it is refused at BOTH doors — the
// env var and the config file. The file half is the one that needs saying: it decodes
// straight into go-tony's own format type, which knows nothing of viff's rules, so
// without FormatConfig.validate the setting would sit there until a response failed to
// encode with no line number attached.
func TestFormatConfigRefusesJSONOutput(t *testing.T) {
	t.Run("env", func(t *testing.T) {
		withLayers(t, filepath.Join(t.TempDir(), "viff"), t.TempDir())
		t.Setenv("VIFF_FORMAT", "json")
		_, err := Load()
		if err == nil {
			t.Fatal("VIFF_FORMAT=json was accepted")
		}
		if !strings.Contains(err.Error(), "VIFF_FORMAT") {
			t.Errorf("error does not name the variable: %v", err)
		}
	})
	t.Run("file", func(t *testing.T) {
		etcDir := t.TempDir()
		write(t, filepath.Join(etcDir, "viff.tony"), "format:\n  output: json\n")
		withLayers(t, filepath.Join(etcDir, "viff"), t.TempDir())
		_, err := Load()
		if err == nil {
			t.Fatal("format.output: json was accepted from a config file")
		}
		if !strings.Contains(err.Error(), "format.output") {
			t.Errorf("error does not name the setting: %v", err)
		}
	})
}

// An unset format falls through to the baseline, and a malformed one is reported rather
// than silently becoming the baseline.
func TestFormatFallbackAndBadValue(t *testing.T) {
	withLayers(t, filepath.Join(t.TempDir(), "viff"), t.TempDir())

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Format.ResolveDefault(); got != codec.Baseline {
		t.Errorf("unset default = %v, want the baseline %v", got, codec.Baseline)
	}

	t.Setenv("VIFF_FORMAT", "tny")
	c, err = Load()
	if err == nil {
		t.Fatal("a malformed VIFF_FORMAT was accepted")
	}
	if !strings.Contains(err.Error(), "VIFF_FORMAT") {
		t.Errorf("error does not name the variable: %v", err)
	}
	// Still usable: Load's contract is that it always returns a config.
	if got := c.Format.ResolveDefault(); got != codec.Baseline {
		t.Errorf("after a bad value, default = %v, want the baseline", got)
	}
}

// ── helpers ──────────────────────────────────────────────────────────────────

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// withLayers points both config layers at test directories and clears the environment
// viff reads, so a developer's own shell cannot change the result. It also restores
// SystemPath, which is a package variable every later test in the binary would otherwise
// inherit.
//
// The list is every variable Load consults and has to stay that way, because one missing
// from it turns a test of the loader into a question about the machine running it.
// ANTHROPIC_API_KEY and OPENAI_API_KEY are the ones that bite: anybody who uses either provider's
// tools has one exported, so every config they load has an LLM configured and `Available()` is
// true with no file anywhere saying so.
func withLayers(t *testing.T, systemBase, xdgDir string) {
	t.Helper()
	old := SystemPath
	SystemPath = systemBase
	t.Cleanup(func() { SystemPath = old })
	t.Setenv("XDG_CONFIG_HOME", xdgDir)
	for _, k := range []string{
		EnvConfigPath, "VIFF_ADDR", "VIFF_USER",
		"VIFF_FORMAT", "VIFF_OUTPUT_FORMAT", "VIFF_WIRE_FORMAT",
		"VIFF_LLM_PROVIDER", "VIFF_LLM_MODEL", "ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL", "OPENAI_API_KEY", "OPENAI_BASE_URL",
		"AWS_BEARER_TOKEN_BEDROCK", "ANTHROPIC_BEDROCK_MANTLE_BASE_URL", "ANTHROPIC_BEDROCK_MANTLE_PROJECT",
	} {
		t.Setenv(k, "")
	}
}

// `user:` is who the CLI acts as, and VIFF_USER overrides the file the way the other env
// knobs do.
func TestUserFromFileAndEnv(t *testing.T) {
	p := filepath.Join(t.TempDir(), "viff.tony")
	write(t, p, "user: walter@example.com\n")
	withLayers(t, filepath.Join(t.TempDir(), "viff"), t.TempDir())
	t.Setenv(EnvConfigPath, p)

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.User != "walter@example.com" {
		t.Errorf("user = %q, want the file's", c.User)
	}
	t.Setenv("VIFF_USER", "viff-runner-bot")
	c, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.User != "viff-runner-bot" {
		t.Errorf("user = %q, want VIFF_USER over the file", c.User)
	}
}

// The repositories whose charters viff reconciles are read from the file, and an entry that
// names no address is refused at load, where the refusal is a line in a file.
func TestRepoChartersFromFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "viff.tony")
	write(t, p, "repoCharters:\n- repo: viff\n  github: signadot/viff\n  at: repos.viff\n  answerers: [\"user:*\"]\n")
	withLayers(t, filepath.Join(t.TempDir(), "viff"), t.TempDir())
	t.Setenv(EnvConfigPath, p)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.RepoCharters) != 1 || c.RepoCharters[0].Repo != "viff" || c.RepoCharters[0].GitHub != "signadot/viff" ||
		c.RepoCharters[0].At != "repos.viff" || len(c.RepoCharters[0].Answerers) != 1 || c.RepoCharters[0].Answerers[0] != "user:*" {
		t.Fatalf("repoCharters = %+v", c.RepoCharters)
	}
	write(t, p, "repoCharters:\n- repo: viff\n  github: signadot/viff\n")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "repoCharters viff") {
		t.Fatalf("an entry with no address loaded: %v", err)
	}
}

// The environment names each provider's key and base URL as the providers' own tools do, and the
// provider and model as viff's own, and wins over the file.
func TestTheModelFromTheEnvironment(t *testing.T) {
	p := filepath.Join(t.TempDir(), "viff.tony")
	write(t, p, `llm: { provider: openai, openai: { apiKey: file-key } }`+"\n")
	withLayers(t, filepath.Join(t.TempDir(), "viff"), t.TempDir())
	t.Setenv(EnvConfigPath, p)
	t.Setenv("VIFF_LLM_PROVIDER", "anthropic")
	t.Setenv("VIFF_LLM_MODEL", "claude-x")
	t.Setenv("ANTHROPIC_API_KEY", "ak")
	t.Setenv("ANTHROPIC_BASE_URL", "https://a.example")
	t.Setenv("OPENAI_API_KEY", "ok")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := LLMConfig{Provider: "anthropic", Model: "claude-x",
		Anthropic: LLMEndpoint{APIKey: "ak", BaseURL: "https://a.example"}, OpenAI: LLMEndpoint{APIKey: "ok"}}
	if c.LLM != want {
		t.Errorf("llm = %+v, want %+v", c.LLM, want)
	}
	st := c.LLM.Status()
	if !st.Available || st.Provider != "anthropic" || st.Anthropic == nil || st.Anthropic.APIKey != "set" ||
		st.OpenAI == nil || st.OpenAI.APIKey != "set" {
		t.Errorf("status = %+v", st)
	}
}

// Claude on Bedrock is configured by its key, from the file or the environment, as the other
// providers are.
func TestBedrockIsConfiguredByItsKey(t *testing.T) {
	p := filepath.Join(t.TempDir(), "viff.tony")
	write(t, p, `llm: { provider: bedrock, bedrock: { apiKey: bk, baseURL: "https://bedrock-mantle.us-west-2.api.aws/anthropic", project: proj_file } }`+"\n")
	withLayers(t, filepath.Join(t.TempDir(), "viff"), t.TempDir())
	t.Setenv(EnvConfigPath, p)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if want := (LLMConfig{Provider: "bedrock", Bedrock: LLMEndpoint{APIKey: "bk", BaseURL: "https://bedrock-mantle.us-west-2.api.aws/anthropic", Project: "proj_file"}}); c.LLM != want {
		t.Errorf("llm = %+v, want %+v", c.LLM, want)
	}
	if st := c.LLM.Status(); !st.Available || st.Bedrock == nil || st.Bedrock.APIKey != "set" || st.Bedrock.Project != "proj_file" {
		t.Errorf("status = %+v", st)
	}
	// The project's variable overrides the file's; the file's key and region stay, since the
	// environment names neither.
	t.Setenv("ANTHROPIC_BEDROCK_MANTLE_PROJECT", "proj_env")
	if c, err = Load(); err != nil || c.LLM.Bedrock != (LLMEndpoint{APIKey: "bk", BaseURL: "https://bedrock-mantle.us-west-2.api.aws/anthropic", Project: "proj_env"}) {
		t.Errorf("bedrock = %+v (%v), want the file's key and region, the variable's project", c.LLM.Bedrock, err)
	}
}

// A PROVIDER'S KEY AND BASE URL ARE A PAIR: the environment, setting either, replaces both. A key
// in the shell (one Claude Code reads too) is never sent to a gateway a file names, nor a file's
// key to a host the shell names.
func TestTheEnvironmentSetsAKeyAndItsBaseURLTogether(t *testing.T) {
	p := filepath.Join(t.TempDir(), "viff.tony")
	write(t, p, `llm: { anthropic: { apiKey: gw-key, baseURL: "https://gateway.internal" }, openai: { apiKey: file-key } }`+"\n")
	withLayers(t, filepath.Join(t.TempDir(), "viff"), t.TempDir())
	t.Setenv(EnvConfigPath, p)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if want := (LLMEndpoint{APIKey: "gw-key", BaseURL: "https://gateway.internal"}); c.LLM.Anthropic != want {
		t.Errorf("no variables: %+v, want the file's", c.LLM.Anthropic)
	}
	t.Setenv("ANTHROPIC_API_KEY", "sk-shell")
	t.Setenv("OPENAI_BASE_URL", "https://elsewhere.example")
	if c, err = Load(); err != nil {
		t.Fatal(err)
	}
	if want := (LLMEndpoint{APIKey: "sk-shell"}); c.LLM.Anthropic != want {
		t.Errorf("the shell's key: %+v, want it at the provider's own API, not the file's gateway", c.LLM.Anthropic)
	}
	if want := (LLMEndpoint{BaseURL: "https://elsewhere.example"}); c.LLM.OpenAI != want {
		t.Errorf("the shell's base URL: %+v, want it with no key of the file's", c.LLM.OpenAI)
	}
}

// A BEDROCK PROJECT GOES WITH ITS KEY AND REGION: the environment replacing the key or the base
// URL drops the file's project, and its own project, where set, is the one taken.
func TestTheEnvironmentsBedrockKeyDropsTheFilesProject(t *testing.T) {
	p := filepath.Join(t.TempDir(), "viff.tony")
	write(t, p, `llm: { bedrock: { apiKey: file-key, baseURL: "https://bedrock-mantle.us-west-2.api.aws/anthropic", project: proj_west } }`+"\n")
	withLayers(t, filepath.Join(t.TempDir(), "viff"), t.TempDir())
	t.Setenv(EnvConfigPath, p)
	t.Setenv("AWS_BEARER_TOKEN_BEDROCK", "shell-key")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if want := (LLMEndpoint{APIKey: "shell-key"}); c.LLM.Bedrock != want {
		t.Errorf("the shell's key: %+v, want it with no project or region of the file's", c.LLM.Bedrock)
	}
	t.Setenv("ANTHROPIC_BEDROCK_MANTLE_PROJECT", "proj_east")
	if c, err = Load(); err != nil || c.LLM.Bedrock != (LLMEndpoint{APIKey: "shell-key", Project: "proj_east"}) {
		t.Errorf("the shell's key and project: %+v (%v)", c.LLM.Bedrock, err)
	}
}

// The auth block names the identity providers people arrive from, and is refused at load where it
// names one that could not be used.
func TestAuthPrincipalIsReadAndChecked(t *testing.T) {
	load := func(body string) (*Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "viff.tony")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv(EnvConfigPath, path)
		return Load()
	}
	c, err := load(`auth:
  principal:
    mode: optional
    providers:
      google:
        issuer: https://accounts.google.com
        clientId: 1234.apps.googleusercontent.com
        domains: [example.com]
      okta:
        issuer: https://example.okta.com
        clientId: "0oa1"
      github:
        iods: [gh]
`)
	if err != nil {
		t.Fatal(err)
	}
	p := c.Auth.Principal
	if gh := p.Providers[GitHubProvider]; len(gh.IOs) != 1 || gh.IOs[0] != "gh" {
		t.Errorf("github = %+v, want the io it trusts", gh)
	}
	if p.Mode != AuthOptional || len(p.Providers) != 3 {
		t.Fatalf("auth.principal = %+v", p)
	}
	if g := p.Providers["google"]; g.Issuer != "https://accounts.google.com" ||
		g.ClientID != "1234.apps.googleusercontent.com" || len(g.Domains) != 1 || g.Domains[0] != "example.com" {
		t.Errorf("google = %+v", g)
	}

	// A viff instance with no auth block is one that verifies nobody.
	if c, err := load("addr: \"x:1\"\n"); err != nil || c.Auth.Principal.Mode != "" || len(c.Auth.Principal.Providers) != 0 {
		t.Errorf("no auth block = %+v, %v", c.Auth, err)
	}

	// The issuer is a url and a key file, both or neither.
	if c, err := load("auth: {issuer: {url: \"https://viff.example.com\", key: /etc/viff/issuer.pem}}\n"); err != nil ||
		c.Auth.Issuer.URL != "https://viff.example.com" || c.Auth.Issuer.Key != "/etc/viff/issuer.pem" {
		t.Errorf("auth.issuer = %+v, %v", c.Auth.Issuer, err)
	}

	// Viff's own issuer is no provider's and not the workload tokens': a token it signs toward a
	// runner opens nothing at its own door.
	if _, err := load("auth: {issuer: {url: \"https://login.example.com\", key: /k.pem}, principal: {providers: " +
		"{corp: {issuer: \"https://login.example.com\", clientId: viff-cli}}}}\n"); err == nil || !strings.Contains(err.Error(), "auth.issuer.url") {
		t.Errorf("an issuer url that is a provider's = %v", err)
	}
	if _, err := load("auth: {issuer: {url: \"https://oidc.example/id/1/\", key: /k.pem}, iod: {issuer: \"https://oidc.example/id/1\"}}\n"); err == nil ||
		!strings.Contains(err.Error(), "auth.iod.issuer") {
		t.Errorf("an issuer url that is the workload issuer = %v", err)
	}

	// Iods: an issuer-less provider trusting an io, with what it may do, and the iods' own block.
	if c, err := load("auth: {principal: {providers: {slack: {iods: [workspace], domains: [example.com], acts: any}, " +
		"corp: {issuer: \"https://login.example.com\", clientId: viff-cli}, github: {iods: [gh]}}}, " +
		"iod: {issuer: \"https://oidc.eks.us-west-2.amazonaws.com/id/1\", audience: viff, " +
		"accounts: {\"system:serviceaccount:viff:slack-iod\": {principal: \"agent:slack-iod\", iod: workspace}}, " +
		"static: [{file: /run/viff/git-iod.token, principal: \"agent:git-iod\"}]}}\n"); err != nil {
		t.Errorf("iods block: %v", err)
	} else {
		if sl := c.Auth.Principal.Providers["slack"]; sl.Acts != ActsAny || len(sl.IOs) != 1 || sl.IOs[0] != "workspace" {
			t.Errorf("slack = %+v", sl)
		}
		iod := c.Auth.Iod
		if iod.Audience != "viff" || iod.Accounts["system:serviceaccount:viff:slack-iod"].IO != "workspace" ||
			len(iod.Static) != 1 || iod.Static[0].Principal != "agent:git-iod" {
			t.Errorf("iod = %+v", iod)
		}
	}

	for _, bad := range []struct{ what, body, want string }{
		{"an issuer with no key", "auth: {issuer: {url: \"https://viff.example.com\"}}", "both a url and a key"},
		{"an issuer whose url is none", "auth: {issuer: {url: viff, key: /k.pem}}", "relying party"},
		{"an unknown mode", "auth: {principal: {mode: sometimes}}", "not a mode"},
		{"a provider with no client", "auth: {principal: {providers: {google: {issuer: \"https://accounts.google.com\"}}}}", "clientId is required"},
		{"a provider with no issuer", "auth: {principal: {providers: {google: {clientId: a}}}}", "not an issuer's URL"},
		{"an issuer that is no URL", "auth: {principal: {providers: {google: {issuer: accounts, clientId: a}}}}", "not an issuer's URL"},
		{"an issuer named github", "auth: {principal: {providers: {github: {issuer: \"https://github.com\", clientId: a}}}}", "its entry takes `iods`"},
		{"iods on an issuer", "auth: {principal: {providers: {google: {issuer: \"https://accounts.google.com\", clientId: a, iods: [gh]}}}}", "not both"},
		{"a provider with neither", "auth: {principal: {providers: {slack: {domains: [example.com]}}}}", "or names the iods"},
		{"a provider named iod", "auth: {principal: {providers: {iod: {iods: [x]}}}}", "iods' own"},
		{"acts that are neither word", "auth: {principal: {providers: {slack: {iods: [workspace], acts: some}}}}", "not control or any"},
		{"acts on an issuer", "auth: {principal: {providers: {google: {issuer: \"https://accounts.google.com\", clientId: a, acts: any}}}}", "goes with `iods`"},
		{"iod accounts with no issuer", "auth: {iod: {accounts: {\"system:serviceaccount:viff:slack-iod\": {principal: \"agent:slack-iod\"}}}}", "no issuer of those tokens"},
		{"an iod account that is no agent", "auth: {iod: {issuer: \"https://oidc.example.com/id/1\", accounts: {\"system:serviceaccount:viff:slack-iod\": {principal: \"user:ana@example.com\"}}}}", "not an io's principal"},
		{"a static io with no file", "auth: {iod: {static: [{principal: \"agent:slack-iod\"}]}}", "path of the token"},
		{"a bundle with no issuer", "auth: {iod: {ca: /var/run/secrets/kubernetes.io/serviceaccount/ca.crt}}", "no issuer is named"},
		{"an iod issuer that is a provider's", "auth: {principal: {providers: {a: {issuer: \"https://a.example.com\", clientId: a}}}, iod: {issuer: \"https://a.example.com\"}}", "names one party"},
		{"a name that is not one segment", "auth: {principal: {providers: {\"a.b\": {issuer: \"https://a.example.com\", clientId: a}}}}", "one plain address segment"},
		{"two providers of one issuer", "auth: {principal: {providers: {a: {issuer: \"https://a.example.com\", clientId: a}, b: {issuer: \"https://a.example.com\", clientId: b}}}}", "names one"},
	} {
		if _, err := load(bad.body); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%s: err = %v, want one saying %q", bad.what, err, bad.want)
		}
	}
}

// A PROVIDER THAT IS NONE IS REFUSED AT LOAD, naming the setting: the local runner would refuse
// it only later, where nothing says which setting named it.
func TestAProviderThatIsNoneIsRefusedAtLoad(t *testing.T) {
	withLayers(t, filepath.Join(t.TempDir(), "viff"), t.TempDir())
	t.Setenv("VIFF_LLM_PROVIDER", "Anthropic")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "llm.provider") || !strings.Contains(err.Error(), "VIFF_LLM_PROVIDER") {
		t.Errorf("VIFF_LLM_PROVIDER=Anthropic: %v, want it refused, naming the setting", err)
	}
	t.Setenv("VIFF_LLM_PROVIDER", "anthropic")
	if _, err := Load(); err != nil {
		t.Errorf("VIFF_LLM_PROVIDER=anthropic: %v", err)
	}
}

// /status shows a provider's base URL without the user or password it may carry.
func TestStatusShowsNoCredentialInABaseURL(t *testing.T) {
	st := LLMConfig{OpenAI: LLMEndpoint{APIKey: "sk-0123456789", BaseURL: "https://user:tok@gateway.example/v1"},
		Anthropic: LLMEndpoint{APIKey: "sk-0123456789"}}.Status()
	if st.OpenAI.BaseURL != "https://redacted@gateway.example/v1" || st.Anthropic.BaseURL != "" {
		t.Errorf("base urls %q and %q", st.OpenAI.BaseURL, st.Anthropic.BaseURL)
	}
}
