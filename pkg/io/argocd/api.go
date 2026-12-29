package argocd

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// maxBody bounds one answer. An answer cut at it does not decode, so it is an error.
const maxBody = 64 << 20

// maxDelivery bounds a webhook's body, which names a project.
const maxDelivery = 64 << 10

// api is Argo CD's REST API.
//
// EVERY FAILURE IS AN ERROR, as viffio.Client.Reflect says of its own: a source's empty answer
// tombstones everything it covers, so a status this did not read, or a body it could not decode,
// must never reach a source as the zero value.
//
// No error quotes what Argo CD answered: it may hold the arguments of a command that failed, and
// an error reaches the store.
type api struct {
	base  string // no trailing slash
	token string
	http  *http.Client
}

func newAPI(base, token string, cl *http.Client) (*api, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("argocd: the server's address is not an http or https url")
	}
	if u.User != nil {
		return nil, errors.New("argocd: the server's address holds a user; the credential is the API token")
	}
	if cl == nil {
		cl = &http.Client{Timeout: 60 * time.Second}
	}
	return &api{base: strings.TrimRight(base, "/"), token: token, http: cl}, nil
}

// get reads path, whose segments the caller has escaped, into out.
func (a *api) get(ctx context.Context, path string, q url.Values, out any) error {
	target := a.base + path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("argocd: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	resp, err := a.http.Do(req)
	if err != nil {
		return fmt.Errorf("argocd: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("argocd: %s: %s", path, resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return fmt.Errorf("argocd: %s: %w", path, err)
	}
	if json.Unmarshal(raw, out) != nil {
		return fmt.Errorf("argocd: %s: an answer that does not decode", path)
	}
	return nil
}

// deliveries is the handler of a webhook whose sender holds secret as a bearer. It answers 200, and
// hands the project a delivery names to hint afterwards: a hint to a viff that is rolling out may
// wait seconds, and what it posts is bounded by viffio.PostHint's own timeout.
//
// An empty secret refuses every delivery, as the Slack and Linear endpoints do.
func deliveries(secret string, hint func(ctx context.Context, project string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if secret == "" {
			http.Error(w, "no webhook secret configured", http.StatusServiceUnavailable)
			return
		}
		if !hmac.Equal([]byte(r.Header.Get("Authorization")), []byte("Bearer "+secret)) {
			http.Error(w, "bad or missing bearer", http.StatusUnauthorized)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDelivery))
		if err != nil {
			http.Error(w, "unreadable body", http.StatusBadRequest)
			return
		}
		var d struct {
			Project string `json:"project"`
		}
		if err := json.Unmarshal(body, &d); err != nil {
			http.Error(w, "undecodable body", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		go hint(context.WithoutCancel(r.Context()), d.Project)
	})
}
