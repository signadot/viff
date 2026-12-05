package viffd

import (
	"fmt"
	"net/http"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
)

// THE CHARTER CHECK: whether a tree of charters would install at an address over what runs there,
// and what would change, with nothing installed. `POST /charter/check?at=<address>` takes the
// documents an install with a prune would take (`viff c -a <address> -d <dir> --prune`), and
// answers api.CharterCheck: a verdict, `installs` or `refused` with the refusal, the rules and
// strata each package adds, changes and removes, the rules that would be held, and the packages
// the prune would take away.
//
// IT IS A QUESTION, NEVER PART OF THE INSTALL, and kept apart from it at every turn (dzxn44gw):
// its own route and file, no charter lock, no transaction, and no engine that runs anything. It
// asks the checks an install asks, each without its write: the files split into packages as an
// install splits them, the prune's targets as an install computes them, the address as the
// installer's to take, the outboxes against the iods registered, and each package's strata and
// rules in an engine of the check's own that is never started (trigger.Check), each spawn against
// what the runners offer as the install's is. A
// verdict of `installs` says the install would not be refused by any of these; what it cannot say
// is what the store answers on the day, which is the install's own.
//
// `?runners=to-come` asks for the vet a restore places a rule with: a spawn no runner offers at
// all is held, "waiting for a runner", where the install refuses it — for a charter checked
// against a viff instance whose runners are not up yet. Without it, or with `checked`, the check vets as
// the install does, whenever it is asked.
func (s *Server) checkCharter(w http.ResponseWriter, r *http.Request) {
	if s.scopeRefused(w, r) {
		return
	}
	docs, err := codec.ReadNodes(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	at := r.URL.Query().Get("at")
	if at == "" {
		http.Error(w, "a check names the address the tree would be installed at (?at=)", http.StatusBadRequest)
		return
	}
	toCome := false
	switch v := r.URL.Query().Get("runners"); v {
	case "", "checked":
	case "to-come":
		toCome = true
	default:
		http.Error(w, fmt.Sprintf("runners is checked or to-come, not %q", v), http.StatusBadRequest)
		return
	}
	// A task viff holds no launch of is answered as any refusal is: the verdict.
	hold, err := s.taskCharterOf(r)
	if err != nil {
		writeOut(w, r, http.StatusOK, api.CharterCheck{At: at, Verdict: "refused", Refusal: err.Error()})
		return
	}
	writeOut(w, r, http.StatusOK, s.checkCharterQueued(s.scopedStore(r), at, docs, hold, toCome))
}

// encoded is a definition as bytes, to tell one that changed from one that did not: the same
// definition is the same bytes, whichever way it came.
//
// CANONICAL, because the two sides come different ways. The tree's rules are parsed from the
// files, whose objects keep the order they were written in; a standing rule is the one parsed
// at install until a restart, and after one it is parsed from its stored spec, and the store
// gives an object's keys back sorted. Compared as written, every rule whose values were not
// written in sorted order changed at the restart, and the reconciler's minute check opened an
// issue saying viff/live is not what runs over a viff instance that was running exactly it. Keys are
// sorted at every depth before the bytes are taken, and comments dropped: a comment is not a
// rule's meaning, and it is not what an install changes.
func encoded(v any) []byte {
	n, err := codec.ToNode(v)
	if err != nil {
		return nil
	}
	b, err := codec.NodeBytes(match.Canonical(ir.StripComments(n)), codec.Tony)
	if err != nil {
		return nil
	}
	return b
}
