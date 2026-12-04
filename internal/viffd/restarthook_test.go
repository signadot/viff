package viffd

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"go.viff.dev/viff/internal/trigger/charter"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
)

const reviewAtDemo = `{
	name: review,
	condition: {subject: {path: "demo.pr.*", value: {stage: open}}},
	action: {
		patch: {stage: reviewing},
		spawn: {agent: {name: fake}, prompt: "review it", autonomy: [{then: allow}]},
		onDone: {patch: {stage: reviewed}},
		onFailed: {patch: {stage: broke}},
		onCancelled: {patch: {stage: dropped}},
	},
}`

// recordStatus is the status on a task's record, "" where it has none.
func recordStatus(srv *Server, id string) string {
	e, _, _ := srv.Store.Get(mirror.Ref(id))
	return entity.Str(e.Payload, "status")
}

// pruneAt posts a pruning install of doc at root, as the tester: the status and the body, and 0
// where ctx ended before it answered.
func pruneAt(ctx context.Context, t *testing.T, url, root, doc string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/charter?prune="+root, strings.NewReader(doc))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "text/tony")
	resp, err := sendAsTester(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, err.Error()
		}
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(body))
}

// reviewAt is reviewAtDemo for a package at another address.
func reviewAt(at string) string {
	return strings.Replace(reviewAtDemo, `"demo.pr.*"`, `"`+at+`.pr.*"`, 1)
}

// failCharterListing is a store whose listing of the charter's records fails while on is set.
type failCharterListing struct {
	entity.Store
	on atomic.Bool
}

func (f *failCharterListing) ListAtErr(at []string, depth int, pred func(entity.Ref) bool) ([]entity.Entity, error) {
	if f.on.Load() && slices.Equal(at, []string{entity.ViffRoot, charter.System}) {
		return nil, errFor("context deadline exceeded")
	}
	return entity.ListAtErr(f.Store, at, depth, pred)
}
