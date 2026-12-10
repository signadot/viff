package viff

import (
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
)

// The providers the viff agent calls its model at, each directly, on its own wire and with its own
// key: Anthropic on Messages (anthropic.go), OpenAI on Chat Completions (llm.go), and Claude on
// Amazon Bedrock, on Messages again, at Bedrock's Messages endpoint with a Bedrock API key
// (bedrock.go). A launch picks one with the agent's `provider` setting; where it names none, the
// one provider whose key the runner holds.
//
// An OpenAI-compatible endpoint that is not OpenAI's (a gateway, a local server) is the openai
// provider at another base URL.
const (
	ProviderAnthropic = "anthropic"
	ProviderOpenAI    = "openai"
	ProviderBedrock   = "bedrock"
)

// Providers is every provider, in the order a runner says them.
var Providers = []string{ProviderAnthropic, ProviderOpenAI, ProviderBedrock}

// SettingProvider is the agent setting that picks the provider.
const SettingProvider = "provider"

// The variables the runner reads the viff agent's credentials from: each provider's key and, where
// it is not the provider's own endpoint, its base URL. They are the names the providers' own tools
// read, and the ones codex (codex.EnvAPIKey) and claude (claude.EnvAPIKey) are given, so one key
// in a runner's environment serves every agent it runs on that provider. Bedrock's are the names
// the AWS SDKs and Anthropic's SDK read: a Bedrock API key, and Bedrock's Messages endpoint; and,
// beside them, the Bedrock project its calls run in (EnvBedrockProject).
const (
	EnvAnthropicKey     = "ANTHROPIC_API_KEY"
	EnvAnthropicBaseURL = "ANTHROPIC_BASE_URL"
	EnvOpenAIKey        = "OPENAI_API_KEY"
	EnvOpenAIBaseURL    = "OPENAI_BASE_URL"
	EnvBedrockKey       = "AWS_BEARER_TOKEN_BEDROCK"
	EnvBedrockBaseURL   = "ANTHROPIC_BEDROCK_MANTLE_BASE_URL"
	// EnvBedrockProject is the Bedrock project the agent's calls on Bedrock run in, its id
	// (proj_…), in the base URL's region; unset, the region's default project.
	EnvBedrockProject = "ANTHROPIC_BEDROCK_MANTLE_PROJECT"
)

// Envs is every variable Key reads.
var Envs = []string{EnvAnthropicKey, EnvAnthropicBaseURL, EnvOpenAIKey, EnvOpenAIBaseURL, EnvBedrockKey, EnvBedrockBaseURL, EnvBedrockProject}

// EnvProvider and EnvModel are the provider and model a launch naming none gets, where the
// runner's configuration names none (stock.Config.Held): the names viffd reads for its own
// runner (`llm.provider`, `llm.model`), so one deployment setting serves both.
const (
	EnvProvider = "VIFF_LLM_PROVIDER"
	EnvModel    = "VIFF_LLM_MODEL"
)

// NoDefaultProvider is what is said of a runner holding keys for several providers (held) and
// naming no default among them: no launch that names none could run, and how to name one.
func NoDefaultProvider(held []string) string {
	return fmt.Sprintf("keys are held for each of %s and no default provider is named, so a launch that names none has none to run on: "+
		"set %s (`llm.provider` in viff's config for `viff up`; settings.%s.default in a runner's configuration)",
		strings.Join(held, " and "), EnvProvider, SettingProvider)
}

// RedactURL is a base URL as it may be shown: without the user or password it may carry. One
// that does not parse, or that holds an `@` no user was read before (a URL written wrong may
// still hold a credential), is not shown at all.
func RedactURL(base string) string {
	u, err := url.Parse(base)
	switch {
	case err != nil:
		return "(not shown: it does not parse)"
	case u.User != nil:
		u.User = url.User("redacted")
	case strings.Contains(base, "@"):
		return "(not shown: it may carry a credential)"
	}
	return u.String()
}

// BaseURLEnvs are the variables of Envs that hold a provider's base URL: no secret, unless the
// URL carries one.
var BaseURLEnvs = []string{EnvAnthropicBaseURL, EnvOpenAIBaseURL, EnvBedrockBaseURL}

// KeyEnvs are the variables of Envs that hold a secret: each provider's key.
var KeyEnvs = []string{EnvAnthropicKey, EnvOpenAIKey, EnvBedrockKey}

// Endpoint is one provider's credential: its key, and its base URL, "" for the provider's own
// (BaseURL). Project is bedrock's alone: the Bedrock project its calls run in, "" for the
// region's default.
type Endpoint struct {
	APIKey, BaseURL, Project string
}

// Creds is what the viff agent calls its model with: an endpoint per provider, any of them
// empty.
type Creds struct {
	Anthropic, OpenAI, Bedrock Endpoint
}

// Key reads the agent's credentials from this process's environment: the runner's, where the
// deployment put them.
func Key() Creds { return KeyFrom(os.Getenv) }

// KeyFrom reads the agent's credentials as getenv has them.
func KeyFrom(getenv func(string) string) Creds {
	return Creds{
		Anthropic: Endpoint{APIKey: getenv(EnvAnthropicKey), BaseURL: getenv(EnvAnthropicBaseURL)},
		OpenAI:    Endpoint{APIKey: getenv(EnvOpenAIKey), BaseURL: getenv(EnvOpenAIBaseURL)},
		Bedrock:   Endpoint{APIKey: getenv(EnvBedrockKey), BaseURL: getenv(EnvBedrockBaseURL), Project: getenv(EnvBedrockProject)},
	}
}

// Of is provider p's endpoint, empty for a name that is no provider.
func (c Creds) Of(p string) Endpoint {
	switch p {
	case ProviderAnthropic:
		return c.Anthropic
	case ProviderOpenAI:
		return c.OpenAI
	case ProviderBedrock:
		return c.Bedrock
	}
	return Endpoint{}
}

// Held is the providers there is a key for, in Providers' order.
func (c Creds) Held() []string {
	var out []string
	for _, p := range Providers {
		if c.Of(p).APIKey != "" {
			out = append(out, p)
		}
	}
	return out
}

// Provider is the provider a run calls: the one named, which must be held, or, where none is
// named, the one provider held. Two held and none named is refused rather than guessed: which
// provider a run spends at is the operator's or the launch's to say, not this package's.
func (c Creds) Provider(named string) (string, error) {
	held := c.Held()
	if named != "" {
		if err := CheckProvider(named); err != nil {
			return "", err
		}
		if !slices.Contains(held, named) {
			return "", fmt.Errorf("the viff agent has no %s key on this runner (%s)", named, KeyEnv(named))
		}
		return named, nil
	}
	switch len(held) {
	case 0:
		return "", fmt.Errorf("the viff agent has no model key on this runner (%s, %s or %s)", EnvAnthropicKey, EnvOpenAIKey, EnvBedrockKey)
	case 1:
		return held[0], nil
	}
	return "", fmt.Errorf("the launch names no %s and this runner holds a key for each of %s: name one, or give the viff agent a default: "+
		"%s (`llm.provider` in viff's config for `viff up`; settings.%s.default in a runner's configuration)",
		SettingProvider, strings.Join(held, " and "), EnvProvider, SettingProvider)
}

// CheckProvider refuses a name that is no provider.
func CheckProvider(p string) error {
	if !slices.Contains(Providers, p) {
		return fmt.Errorf("%s %q is not one (have %s)", SettingProvider, p, strings.Join(Providers, ", "))
	}
	return nil
}

// KeyEnv is the variable provider p's key is read from.
func KeyEnv(p string) string {
	switch p {
	case ProviderOpenAI:
		return EnvOpenAIKey
	case ProviderBedrock:
		return EnvBedrockKey
	}
	return EnvAnthropicKey
}

// BaseURL is where provider p is called at e: e's base URL, or, where it gives none, the
// provider's own API, written as the provider's own tools take it: OpenAI's with its version,
// Anthropic's and Bedrock's without (the client adds /v1/messages). Bedrock's is its Messages
// endpoint in us-east-1 (DefaultBedrockBaseURL).
func BaseURL(p string, e Endpoint) string {
	if e.BaseURL != "" {
		return strings.TrimRight(e.BaseURL, "/")
	}
	switch p {
	case ProviderOpenAI:
		return "https://api.openai.com/v1"
	case ProviderBedrock:
		return DefaultBedrockBaseURL
	}
	return "https://api.anthropic.com"
}

// ModelHost is where the agent calls provider p's model at e (BaseURL): what a runner lets its
// process reach whatever the task's network. A base that names no host is refused: no network
// could let the agent reach it.
func ModelHost(p string, e Endpoint) (string, error) {
	base := BaseURL(p, e)
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("the %s base url %q is not a url with a host, and the agent's model is called there", p, RedactURL(base))
	}
	return u.Host, nil
}
