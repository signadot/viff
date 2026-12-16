package github

import (
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// What a request is authorized with: a token somebody issued (a PAT), or a GitHub App's
// installation, which mints its own (git-issue n69fce9dh12krpecqsn0).
//
// AN APP, because what the io does back to GitHub is done AS whoever the credential is. With a
// person's token, a review of a pull request that person opened is refused and a comment reads as
// theirs; with an app it is `<slug>[bot]`, which is what the review environment needs.
type credential interface {
	// authorization is the Authorization header's value for a request made now.
	authorization(ctx context.Context) (string, error)
}

// renewable is a credential that can mint its token again, which a 401 asks it to before the 401
// is believed (api.do).
type renewable interface {
	// invalidate drops the token a request was refused with, where it is still the one held: a
	// token minted since by another request is good.
	invalidate(authorization string)
}

// bearer is a token somebody issued.
type bearer string

func (b bearer) authorization(context.Context) (string, error) { return "Bearer " + string(b), nil }

// AppAuth is a GitHub App's installation: the app's id, the installation's, and the app's private
// key, PEM-encoded as GitHub hands it over.
type AppAuth struct {
	AppID          string
	InstallationID string
	PrivateKey     []byte
	// Permissions is the most a token is minted with, by GitHub's names (`contents: write`,
	// `pull_requests: write`): each token has these and no others, each at this level or the
	// installation's, whichever is less. Nil is everything the installation has, which is what
	// an app made for one program has anyway; a program that shares an app with others names
	// what it does, so the token it holds can do no more than that.
	Permissions map[string]string
	// Requires is what a token cannot do its program's work without, each at least at its
	// level: a mint whose installation grants less is refused, so a program given an app that
	// cannot do its part does not start, and one whose app loses that part later fails each
	// act with why, where it would otherwise act with a token GitHub refuses. Each is among
	// Permissions, at no more than its level there.
	Requires map[string]string
}

// The variables an app is named by, by what it is for: the app a program acts as (EnvApp), and
// the app a runner reviews pull requests as (EnvReviewApp), which is another, since GitHub
// refuses an approval from a pull request's author.
const (
	EnvApp       = "GITHUB_APP"
	EnvReviewApp = "GITHUB_REVIEW_APP"
)

// AppEnvs is the three variables that name an app under prefix: its id, its installation's id,
// and its private key, the PEM.
func AppEnvs(prefix string) []string {
	return []string{prefix + "_ID", prefix + "_INSTALLATION_ID", prefix + "_PRIVATE_KEY"}
}

// AppFromEnv is the app the environment names under prefix, nil where it names none. Partly
// named is refused: a deployment that set two of the three meant the app, and falling back to a
// token would hide that the third is missing.
func AppFromEnv(prefix string, getenv func(string) string) (*AppAuth, error) {
	envs := AppEnvs(prefix)
	a := AppAuth{AppID: getenv(envs[0]), InstallationID: getenv(envs[1]), PrivateKey: []byte(getenv(envs[2]))}
	set := 0
	for _, v := range []string{a.AppID, a.InstallationID, string(a.PrivateKey)} {
		if v != "" {
			set++
		}
	}
	switch set {
	case 0:
		return nil, nil
	case 3:
		return &a, nil
	}
	return nil, fmt.Errorf("github: %s, %s and %s name an app together, and only some are set", envs[0], envs[1], envs[2])
}

// installation mints installation tokens: a JWT signed with the app's key, exchanged at
// /app/installations/<id>/access_tokens for a token that lasts an hour. One is kept until shortly
// before it expires, so a pass costs no exchange.
type installation struct {
	appID, id string
	most      map[string]string // AppAuth.Permissions
	needs     map[string]string // AppAuth.Requires
	key       *rsa.PrivateKey
	base      string
	cl        *http.Client
	now       func() time.Time

	// mu guards what is below, and is never held across a round trip to GitHub.
	mu      sync.Mutex
	token   string
	expires time.Time
	// minting is the exchange under way, nil where there is none: whoever finds the token due
	// starts one, and everyone who finds it due meanwhile waits for that one.
	minting *minting
}

// minting is one exchange, and what it came to once done is closed.
type minting struct {
	done  chan struct{}
	token string
	err   error
}

// mintWithin bounds one exchange. It is the installation's own bound, since an exchange is under
// no request's context: the client's timeout, where it has one, may be longer or absent.
const mintWithin = 30 * time.Second

// refreshBefore is how long before its expiry a token is replaced: long enough that a request
// started with it does not reach GitHub after it lapsed.
const refreshBefore = 5 * time.Minute

// newInstallation checks the app's credentials as far as can be without GitHub, so a malformed
// key is a process that does not start rather than a first pass that fails.
func newInstallation(a AppAuth, base string, cl *http.Client) (*installation, error) {
	if a.AppID == "" || a.InstallationID == "" || len(a.PrivateKey) == 0 {
		return nil, errors.New("github: an app needs its id, its installation's id and its private key")
	}
	key, err := parseKey(a.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("github: app %s: %w", a.AppID, err)
	}
	for name, level := range a.Permissions {
		if levels[level] == 0 {
			return nil, fmt.Errorf("github: app %s: permission %s is %q, and a level is read, write or admin", a.AppID, name, level)
		}
	}
	for name, level := range a.Requires {
		if levels[level] == 0 || levels[a.Permissions[name]] < levels[level] {
			return nil, fmt.Errorf("github: app %s: permission %s is required at %q, and is not asked for at that level", a.AppID, name, level)
		}
	}
	return &installation{appID: a.AppID, id: a.InstallationID, most: a.Permissions, needs: a.Requires, key: key, base: base, cl: cl, now: time.Now}, nil
}

// parseKey reads the private key GitHub generates (PKCS#1), or the same key re-encoded as PKCS#8.
func parseKey(p []byte) (*rsa.PrivateKey, error) {
	blk, _ := pem.Decode(p)
	if blk == nil {
		return nil, errors.New("the private key is not PEM")
	}
	if k, err := x509.ParsePKCS1PrivateKey(blk.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("the private key is neither PKCS#1 nor PKCS#8: %w", err)
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("the private key is not an RSA key, which is what GitHub signs with")
	}
	return rk, nil
}

// authorization is the token held, or the one an exchange brings where the held one is due.
//
// The exchange is the installation's and not the asking request's (git-issue
// np9fce9dh12ks2q4qsn0). It runs under no lock, so a request that needs no token of it (invalidate)
// does not wait on GitHub; there is one at a time, and every request that finds the token due
// takes that one's result. And it runs under a context of its own: a request that gives up stops
// waiting, and the exchange goes on for the others and for the next to ask, where under that
// request's context it would have failed and been started again.
func (i *installation) authorization(ctx context.Context) (string, error) {
	i.mu.Lock()
	if i.token != "" && i.now().Add(refreshBefore).Before(i.expires) {
		defer i.mu.Unlock()
		return "Bearer " + i.token, nil
	}
	m := i.minting
	if m == nil {
		m = &minting{done: make(chan struct{})}
		i.minting = m
		go i.exchange(m)
	}
	i.mu.Unlock()
	select {
	case <-m.done:
		if m.err != nil {
			return "", m.err
		}
		return "Bearer " + m.token, nil
	case <-ctx.Done():
		return "", fmt.Errorf("github: waiting for a token for app %s's installation %s: %w", i.appID, i.id, context.Cause(ctx))
	}
}

// exchange runs m, keeps the token it brings, and lets its waiters go.
func (i *installation) exchange(m *minting) {
	ctx, cancel := context.WithTimeout(context.Background(), mintWithin)
	defer cancel()
	token, expires, err := i.mint(ctx)
	i.mu.Lock()
	if err == nil {
		i.token, i.expires = token, expires
	}
	m.token, m.err = token, err
	i.minting = nil
	i.mu.Unlock()
	close(m.done)
}

func (i *installation) invalidate(authorization string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.token != "" && authorization == "Bearer "+i.token {
		i.token = ""
	}
}

// mint exchanges a fresh JWT for an installation token, and says when it lapses. It touches
// nothing the lock guards.
func (i *installation) mint(ctx context.Context) (string, time.Time, error) {
	fail := func(err error) (string, time.Time, error) { return "", time.Time{}, err }
	jwt, err := i.jwt()
	if err != nil {
		return fail(err)
	}
	// A token narrower than the installation names its permissions in the exchange. What it
	// names is read from the installation at each mint, so a permission the installation is
	// given later is the next token's, and one it never had is not asked for, which GitHub
	// would refuse the whole exchange over.
	var asked io.Reader
	if i.most != nil {
		scope, err := i.scope(ctx, jwt)
		if err != nil {
			return fail(err)
		}
		b, _ := json.Marshal(map[string]any{"permissions": scope})
		asked = bytes.NewReader(b)
	}
	url := i.base + "/app/installations/" + i.id + "/access_tokens"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, asked)
	if err != nil {
		return fail(fmt.Errorf("github: %w", err))
	}
	if asked != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Authorization", "Bearer "+jwt)
	resp, err := i.cl.Do(req)
	if err != nil {
		return fail(fmt.Errorf("github: minting a token for app %s's installation %s: %w", i.appID, i.id, err))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated {
		return fail(fmt.Errorf("github: minting a token for app %s's installation %s: %s: %s",
			i.appID, i.id, resp.Status, strings.TrimSpace(string(body))))
	}
	var got struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(body, &got); err != nil || got.Token == "" {
		return fail(fmt.Errorf("github: minting a token for app %s's installation %s: no token in the answer",
			i.appID, i.id))
	}
	return got.Token, got.ExpiresAt, nil
}

// levels orders a permission's levels, least first.
var levels = map[string]int{"read": 1, "write": 2, "admin": 3}

// scope is what a token is minted with: each permission of i.most the installation has, at the
// lesser of the two levels. None in common is refused, since the token would do nothing, as is a
// scope short of what i.needs.
func (i *installation) scope(ctx context.Context, jwt string) (map[string]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, i.base+"/app/installations/"+i.id, nil)
	if err != nil {
		return nil, fmt.Errorf("github: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Authorization", "Bearer "+jwt)
	resp, err := i.cl.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github: reading app %s's installation %s: %w", i.appID, i.id, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var got struct {
		Permissions map[string]string `json:"permissions"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &got) != nil {
		return nil, fmt.Errorf("github: reading app %s's installation %s: %s: %s", i.appID, i.id, resp.Status, strings.TrimSpace(string(body)))
	}
	scope := map[string]string{}
	for name, level := range i.most {
		has := got.Permissions[name]
		switch {
		case levels[has] == 0:
		case levels[has] < levels[level]:
			scope[name] = has
		default:
			scope[name] = level
		}
	}
	if len(scope) == 0 {
		return nil, fmt.Errorf("github: app %s's installation %s has none of the permissions asked of it", i.appID, i.id)
	}
	for _, name := range slices.Sorted(maps.Keys(i.needs)) {
		if level := i.needs[name]; levels[scope[name]] < levels[level] {
			has := cmp.Or(got.Permissions[name], "none")
			return nil, fmt.Errorf("github: app %s's installation %s has %s: %s, and what it is used for needs %s: %s",
				i.appID, i.id, name, has, name, level)
		}
	}
	return scope, nil
}

// slug is the app's name on GitHub, which its bot acts as (`<slug>[bot]`): GET /app, as the app.
func (i *installation) slug(ctx context.Context) (string, error) {
	jwt, err := i.jwt()
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, i.base+"/app", nil)
	if err != nil {
		return "", fmt.Errorf("github: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Authorization", "Bearer "+jwt)
	resp, err := i.cl.Do(req)
	if err != nil {
		return "", fmt.Errorf("github: reading app %s: %w", i.appID, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var got struct {
		Slug string `json:"slug"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &got) != nil || got.Slug == "" {
		return "", fmt.Errorf("github: reading app %s: %s: %s", i.appID, resp.Status, strings.TrimSpace(string(body)))
	}
	return got.Slug, nil
}

// jwt is the app's own assertion, RS256 over {iat, exp, iss}. Issued a minute in the past, as
// GitHub advises against clock drift, and good for nine of the ten minutes GitHub allows.
func (i *installation) jwt() (string, error) {
	now := i.now()
	enc := base64.RawURLEncoding
	head, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{
		"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": i.appID,
	})
	signed := enc.EncodeToString(head) + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, i.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", fmt.Errorf("github: signing app %s's assertion: %w", i.appID, err)
	}
	return signed + "." + enc.EncodeToString(sig), nil
}

// AppToken mints the installation tokens of an app for a program that is not this io, the git io
// pushing as the app: the same installation, kept until shortly before it expires.
type AppToken struct{ i *installation }

// NewAppToken checks the app's credentials as far as can be without GitHub and mints the first
// token, so an app that cannot mint is a program that does not start. base is the API's root
// (APIBase), and cl the client to mint with (nil is the default).
func NewAppToken(ctx context.Context, a AppAuth, base string, cl *http.Client) (*AppToken, error) {
	if base == "" {
		base = APIBase
	}
	if cl == nil {
		cl = http.DefaultClient
	}
	i, err := newInstallation(a, base, cl)
	if err != nil {
		return nil, err
	}
	t := &AppToken{i: i}
	if _, err := t.Token(ctx); err != nil {
		return nil, err
	}
	return t, nil
}

// Token is a token good for at least a few more minutes, minted again where the last is not.
func (t *AppToken) Token(ctx context.Context) (string, error) {
	h, err := t.i.authorization(ctx)
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(h, "Bearer "), nil
}
