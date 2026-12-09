package viff

import (
	"cmp"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
)

// The providers the viff agent calls its model at, each directly, on its own wire and with its own
// key: Anthropic on Messages (anthropic.go), OpenAI on Chat Completions (llm.go). A launch picks
// one with the agent's `provider` setting; where it names none, the one provider whose key the
// runner holds.
//
// An OpenAI-compatible endpoint that is not OpenAI's (a gateway, a local server) is the openai
// provider at another base URL.
const (
	ProviderAnthropic = "anthropic"
	ProviderOpenAI    = "openai"
)

// Providers is every provider, in the order a runner says them.
var Providers = []string{ProviderAnthropic, ProviderOpenAI}

// SettingProvider is the agent setting that picks the provider.
const SettingProvider = "provider"

// The variables the runner reads the viff agent's credentials from: each provider's key and, where
// it is not the provider's own endpoint, its base URL. They are the names the providers' own tools
// read, and the ones codex (codex.EnvAPIKey) and claude (claude.EnvAPIKey) are given, so one key
// in a runner's environment serves every agent it runs on that provider.
const (
	EnvAnthropicKey     = "ANTHROPIC_API_KEY"
	EnvAnthropicBaseURL = "ANTHROPIC_BASE_URL"
	EnvOpenAIKey        = "OPENAI_API_KEY"
	EnvOpenAIBaseURL    = "OPENAI_BASE_URL"
)

// Envs is every variable Key reads.
var Envs = []string{EnvAnthropicKey, EnvAnthropicBaseURL, EnvOpenAIKey, EnvOpenAIBaseURL}

// Endpoint is one provider's credential: its key, and its base URL, "" for the provider's own
// (DefaultBaseURL).
type Endpoint struct {
	APIKey, BaseURL string
}

// Creds is what the viff agent calls its model with: an endpoint per provider, either of them
// empty.
type Creds struct {
	Anthropic, OpenAI Endpoint
}

// Key reads the agent's credentials from this process's environment: the runner's, where the
// deployment put them.
func Key() Creds { return KeyFrom(os.Getenv) }

// KeyFrom reads the agent's credentials as getenv has them.
func KeyFrom(getenv func(string) string) Creds {
	return Creds{
		Anthropic: Endpoint{APIKey: getenv(EnvAnthropicKey), BaseURL: getenv(EnvAnthropicBaseURL)},
		OpenAI:    Endpoint{APIKey: getenv(EnvOpenAIKey), BaseURL: getenv(EnvOpenAIBaseURL)},
	}
}

// Of is provider p's endpoint, empty for a name that is no provider.
func (c Creds) Of(p string) Endpoint {
	switch p {
	case ProviderAnthropic:
		return c.Anthropic
	case ProviderOpenAI:
		return c.OpenAI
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
		return "", fmt.Errorf("the viff agent has no model key on this runner (%s or %s)", EnvAnthropicKey, EnvOpenAIKey)
	case 1:
		return held[0], nil
	}
	return "", fmt.Errorf("this runner holds a key for each of %s and the launch names no %s: name one, "+
		"or give the runner's viff agent a default (settings.%s.default)", strings.Join(held, " and "), SettingProvider, SettingProvider)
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
	if p == ProviderOpenAI {
		return EnvOpenAIKey
	}
	return EnvAnthropicKey
}

// DefaultBaseURL is where provider p is called when no base URL is given: the provider's own API,
// written as the provider's own tools take it: OpenAI's with its version, Anthropic's without (the
// client adds /v1/messages).
func DefaultBaseURL(p string) string {
	if p == ProviderOpenAI {
		return "https://api.openai.com/v1"
	}
	return "https://api.anthropic.com"
}

// ModelHost is where the agent calls provider p's model, at base ("" is DefaultBaseURL): what a
// runner lets its process reach whatever the task's network. A base that names no host is refused:
// no network could let the agent reach it.
func ModelHost(p, base string) (string, error) {
	base = cmp.Or(base, DefaultBaseURL(p))
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("the %s base url %q is not a url with a host, and the agent's model is called there", p, base)
	}
	return u.Host, nil
}
