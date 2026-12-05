package viffd

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/send"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
)

// THE CHARTER IS ONE THING AT ONE ADDRESS, and this is the one route that serves it.
//
// It replaces `/triggers` and `/strata`, which were two surfaces over one idea: a rule and a
// level are both parts of a charter, they are installed from one file, they are confined by one
// address, and they come and go together. Two endpoints meant every question had to be asked
// twice and assembled by whoever asked — and it meant `viff charter` and `viff charter` each
// answered a slice of a charter with no way to see the charter.
//
// So: one document, addressed like the viff instance itself, with the same shape at every node.
//
//	writes: anywhere               # baseline: no address, so it may write anywhere
//	rules: [ … ]
//	strata: [ … ]
//	children:
//	  viff-dev:                   # a PLACE: nothing is installed here, so it carries
//	    children:                  # nothing a charter would — only what is under it
//	      drift:
//	        writes: viff-dev.drift.*
//	        reads: [git]
//	        rules: [ … ]
//	        strata: [ … ]
//
// A NODE IS A PLACE, not a package: `viff-dev` above holds no charter of its own and is there
// because two charters live under it. That is what makes the tree navigable — `viff c
// viff-dev` is a real question with a real answer, and so is every prefix of an address. What
// it answers WITH is its children alone, since every other key here is a fact about a charter.

// charterTree builds the charter at an address: what stands there, and what stands under it.
//
// depth < 0 is everything below; 0 is that address alone. Answers nil when nothing is installed
// at the address or under it, which the handler reports as a 404 — a question about a place, and
// "nothing is there" is worth saying rather than answering with an empty document.
func (s *Server) charterTree(at string, depth int) (*ir.Node, error) {
	want, err := match.ParseAt(at)
	if err != nil {
		return nil, err
	}
	segs := want.Path()
	root := &charterNode{}
	found := at == ""
	// The schedules are read ONCE for the tree and handed to each charter by its address: read
	// per charter, a listing of every installed charter cost one read of every schedule record
	// per charter, in a row.
	schedules := map[string][]api.ScheduleRow{}
	rows, err := s.scheduleRows(s.Store, func(api.ScheduleRow) bool { return true })
	if err != nil {
		return nil, fmt.Errorf("schedules: %w", err)
	}
	for _, row := range rows {
		schedules[row.At] = append(schedules[row.At], row)
	}
	addrs := []string{""}
	// Where rules run as records, the charters that stand are the queue's heads, and the
	// listing is read from them: the root and each head that stands, and each address a
	// schedule is declared at, which a charter of schedules alone leaves nothing else at.
	queued, err := s.queuedCharters()
	if err != nil {
		return nil, err
	}
	for _, addr := range sortedKeys(queued) {
		if !slices.Contains(addrs, addr) {
			addrs = append(addrs, addr)
		}
	}
	for addr := range schedules {
		if !slices.Contains(addrs, addr) {
			addrs = append(addrs, addr)
		}
	}
	sort.Strings(addrs)
	for _, addr := range addrs {
		rest, under := belowAddr(addr, segs)
		if !under {
			continue
		}
		found = true
		if depth >= 0 && len(rest) > depth {
			continue
		}
		node := root
		for _, seg := range rest {
			node = node.child(seg)
		}
		if err := queued[addr].fill(node, addr, s.susp, schedules[addr], s.firings.troublesOf); err != nil {
			return nil, err
		}
	}
	if !found {
		return nil, nil
	}
	return root.node(), nil
}

// belowAddr reports whether a charter's address is at or under the address asked for, and what
// is left of it once the asked-for part is taken off — which is where it hangs in the answer.
//
// SEGMENT BY SEGMENT, over the kinded path each address is: a package at `viff-dev.drift` is
// two segments, and the one segment `viff-dev.drift` — a place whose name holds a dot — is a
// different address that reaches it not at all.
func belowAddr(at string, want []string) ([]string, bool) {
	addr, err := entity.PathSegs(at)
	if err != nil {
		return nil, false
	}
	if len(addr) < len(want) {
		return nil, false
	}
	for i, seg := range want {
		if addr[i] != seg {
			return nil, false
		}
	}
	return addr[len(want):], true
}

// charterNode is one place in the address tree: the charter installed there (or none, for a
// segment that only leads somewhere) and whatever is installed below it.
type charterNode struct {
	here   bool // a charter is installed AT this address, rather than only under it
	writes string
	reads  []string
	sends  []send.Send // `from` relative to the package's address, as the charter wrote it
	// ttl is how long the charter stands, as its file wrote it, and expires the instant it goes
	// at; both empty for one with no ttl (charterttl.go).
	ttl, expires string
	triggers     *ir.Node
	strata       *ir.Node
	schedules    *ir.Node // the schedules declared here, as `viff schedule` lists them; nil for none
	kids         map[string]*charterNode
	kidOrder     []string
}

func (n *charterNode) child(seg string) *charterNode {
	if n.kids == nil {
		n.kids = map[string]*charterNode{}
	}
	if c, ok := n.kids[seg]; ok {
		return c
	}
	c := &charterNode{}
	n.kids[seg] = c
	n.kidOrder = append(n.kidOrder, seg)
	return c
}

// node renders the subtree in a DELIBERATE field order — what it may write, what it reads, what
// it holds, then what is under it. Alphabetical (which is what a map gives) would put `children`
// first and `writes` last, so the shallowest fact about a charter would be the one furthest down
// every entry.
func (n *charterNode) node() *ir.Node {
	var fields, values []*ir.Node
	add := func(key string, v *ir.Node) {
		fields = append(fields, ir.FromString(key))
		values = append(values, v)
	}
	// EVERY KEY HERE IS A FACT ABOUT A CHARTER, so a node with no charter carries none of them.
	// A place — `viff-dev`, which exists because `viff-dev.drift` is under it — answers with
	// its `children` and nothing else.
	//
	// This used to add `rules: []` and `strata: []` at every node, empty included, on the
	// argument that a reader who learns the shape at one level has learned it at all of them.
	// What that reader learned was false: `rules: []` at a place reads as a charter with no
	// rules, which is a state a package really can be in (its levels installed and its rules
	// refused), and the only thing telling the two apart was the ABSENCE of `writes`. A fact
	// distinguished from its opposite by a missing key is not a shape worth being uniform
	// about.
	if !n.here {
		if len(n.kidOrder) > 0 {
			sort.Strings(n.kidOrder)
			var kf, kv []*ir.Node
			for _, seg := range n.kidOrder {
				kf = append(kf, ir.FromString(seg))
				kv = append(kv, n.kids[seg].node())
			}
			add("children", &ir.Node{Type: ir.ObjectType, Fields: kf, Values: kv})
		}
		return &ir.Node{Type: ir.ObjectType, Fields: fields, Values: values}
	}
	add("writes", ir.FromString(n.writes))
	if n.reads != nil {
		add("reads", strNodes(n.reads))
	}
	if len(n.sends) > 0 {
		add(send.SendsField, sendNodes(n.sends))
	}
	if n.ttl != "" {
		add(charterTTLField, ir.FromString(n.ttl))
		add(charterExpiresField, ir.FromString(n.expires))
	}
	add("rules", orEmptyList(n.triggers))
	add("strata", orEmptyList(n.strata))
	// Only where one is declared: a charter with no schedules is the ordinary case, and a key
	// saying so at every node would be the `rules: []` mistake again.
	if n.schedules != nil {
		add("schedules", n.schedules)
	}
	if len(n.kidOrder) > 0 {
		sort.Strings(n.kidOrder)
		var kf, kv []*ir.Node
		for _, seg := range n.kidOrder {
			kf = append(kf, ir.FromString(seg))
			kv = append(kv, n.kids[seg].node())
		}
		add("children", &ir.Node{Type: ir.ObjectType, Fields: kf, Values: kv})
	}
	return &ir.Node{Type: ir.ObjectType, Fields: fields, Values: values}
}

func orEmptyList(n *ir.Node) *ir.Node {
	if n == nil {
		return ir.FromSlice(nil)
	}
	return n
}

func strNodes(in []string) *ir.Node {
	out := make([]*ir.Node, 0, len(in))
	for _, s := range in {
		out = append(out, ir.FromString(s))
	}
	return ir.FromSlice(out)
}

// ── the routes ───────────────────────────────────────────────────────────────

// getCharter answers the charter at an address — the tree above.
func (s *Server) getCharter(w http.ResponseWriter, r *http.Request) {
	if s.scopeRefused(w, r) {
		return
	}
	at := r.URL.Query().Get("at")
	depth := -1
	if d := r.URL.Query().Get("depth"); d != "" {
		if _, err := fmt.Sscanf(d, "%d", &depth); err != nil {
			http.Error(w, "depth: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	// `?path=` is the address AND the reach into the node at it, split here (charterpath.go).
	// An explicit `?at=` keeps its meaning and settles the split, which is what a package whose
	// address ends in a document key needs.
	rest := []string{}
	if p := r.URL.Query().Get("path"); p != "" {
		// THROUGH THE KPATH PARSER, not strings.Split: a segment may contain a dot
		// (`viff-dev.drift.rules."v1.2-check"`), so the only correct split is the one that
		// knows the quoting — which is the same reason entity.PathSegs exists and the same
		// reason `viff data` writes an address as steps when an id holds a delimiter.
		segs, err := entity.PathSegs(p)
		if err != nil {
			http.Error(w, "path: "+err.Error(), http.StatusBadRequest)
			return
		}
		if at != "" {
			rest = segs
		} else {
			at, rest = s.splitCharterPath(segs)
		}
		// A reach INTO one node does not need the tree under it built — and building it is a
		// read per package. `children` is the exception, being the tree under it.
		if len(rest) > 0 && rest[0] != "children" && r.URL.Query().Get("depth") == "" {
			depth = 0
		}
	}

	tree, err := s.charterTree(at, depth)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// THE STORE'S FLAG, not a read's own, and this is the one caller for which that is the
	// right question: a charter tree is assembled from the ENGINES' state, not from a listing
	// made here, so there is no read of this request's to report. What it is guarding against
	// is the same thing either way — a charter that renders as no rules because the store could
	// not be read. See unreadable, and entity.ReadFailed for the distinction.
	if unreadable(w, r, storeUnreadable(s.Store)) {
		return
	}
	if tree == nil {
		http.Error(w, s.charterPathNotFound(at, rest), http.StatusNotFound)
		return
	}
	if len(rest) > 0 {
		node := charterReach(tree, rest)
		if node == nil {
			http.Error(w, s.charterPathNotFound(at, rest), http.StatusNotFound)
			return
		}
		writeNode(w, r, node)
		return
	}
	writeNode(w, r, tree)
}

// getCharterItem answers one rule or one level by name, at an address.
//
// ONE NAME SPACE from here, because a charter is one thing: a rule and a level cannot share a
// name within a charter without this being ambiguous, and that is a fair thing to forbid — they
// are both named parts of the same program, and a reader seeing `stratum: reflected` beside a
// rule called `reflected` learns nothing good either.
func (s *Server) getCharterItem(w http.ResponseWriter, r *http.Request) {
	if s.scopeRefused(w, r) {
		return
	}
	// Rules run as records: the rule as its author wrote it, or the level, read from the
	// head of the charter at the address.
	queued, err := s.queuedCharters()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	q, name := queued[r.URL.Query().Get("at")], r.PathValue("name")
	for _, t := range q.rules {
		if t.Name == name {
			writeOut(w, r, http.StatusOK, t)
			return
		}
	}
	for _, st := range q.levels {
		if st.Name == name {
			writeOut(w, r, http.StatusOK, st)
			return
		}
	}
	http.NotFound(w, r)
}

// deleteCharterItem removes one rule or one level by name, at an address.
func (s *Server) deleteCharterItem(w http.ResponseWriter, r *http.Request) {
	if s.scopeRefused(w, r) {
		return
	}
	release, ok := s.lockCharterHTTP(w, r)
	if !ok {
		return
	}
	defer release()
	r = holding(r, release)
	// Rules run as records: a rule or a level is removed by a request on the queue. A name
	// that is neither may be a schedule's, which is removed as it is today.
	if s.removeQueued(w, r, r.URL.Query().Get("at"), "", r.PathValue("name")) {
		return
	}
	removed, err := s.removeScheduleNamed(s.scopedStore(r), r.URL.Query().Get("at"), r.PathValue("name"))
	switch {
	case errors.Is(err, entity.ErrForbidden):
		http.Error(w, err.Error(), http.StatusForbidden)
	case err != nil:
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
	case removed:
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

// addCharter installs charters: one fielded charter, several of them (a directory's worth), or
// the shorthand — a bare definition or a list of them, installed at the query's address. The
// classification is the SERVER's, so a client posting a charter does not have to know which kind
// each definition is, nor which order the kinds have to be installed in.
//
// A REQUEST IS ONE STEP — every charter in it, or none. The client posts a whole file, or a whole
// directory (cmd/viff/charter.go), and the split happens here, so a refusal anywhere puts back
// what stood before it wherever it stood. Applied one document at a time, a request whose first
// document installed and whose second was refused left the first standing — a charter nobody
// wrote down, and (once the levels were in and the rules were not) a package an operator could
// not remove by correcting the file.
func (s *Server) addCharter(w http.ResponseWriter, r *http.Request) {
	if s.scopeRefused(w, r) {
		return
	}
	release, ok := s.lockCharterHTTP(w, r)
	if !ok {
		return
	}
	// RELEASED BEFORE THE WAIT (queued): the lock is one charter operation at a time, and the
	// wait for a request's answer is the engine's pace, not an operation; held through it, an
	// install waiting would refuse every other install, removal and sweep for as long as it
	// waited.
	defer release()
	r = holding(r, release)
	docs, err := codec.ReadNodes(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	hold, err := s.taskCharterOf(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	s.addCharterQueued(w, r, docs, hold)
}

// maxInstallWait is the longest an install's answer is held for its rules to arm: a caller
// gone meanwhile ends the wait through its request's context, and this bounds one that stays.
const maxInstallWait = time.Hour

// checkPackageAddress refuses an install at an address the installer does not hold `owner` at.
// Baseline's charter has no address.
func checkPackageAddress(store entity.Store, installer, at string) (int, error) {
	if at == "" {
		return 0, nil
	}
	ref, err := entity.ParseAddr(at)
	if err != nil {
		return http.StatusBadRequest, err
	}
	return checkPlace(store, installer, ref, "installing a charter at it")
}

// takePackageAddresses gives each package's address an owner record naming its installer, once
// the whole file has installed.
//
// ONE RECORD FOR THE PACKAGE, NOT ONE PER ROW. A rule acts as its record, which resolves to the
// installer, and a record is written only where ownership changes down the tree: with nothing
// recorded at the address, the owner above a derived row was the system, so every row a package
// derived got a record of its own naming the installer — the triage drive's thirty rows, the
// drift ledger's findings, each one a record saying what the address could say once. Taken
// here, every row beneath is owned through the address and needs none.
//
// AFTER the install rather than before it, so a file refused part-way leaves no place taken that
// nothing was installed at.
func takePackageAddresses(store entity.Store, installer string, groups []charterGroup) {
	for _, g := range groups {
		if g.at == "" {
			continue
		}
		ref, err := entity.ParseAddr(g.at)
		if err != nil {
			continue // refused before anything installed; unreachable here
		}
		takePlace(store, installer, ref, "charter package "+g.at)
	}
}

// installedReport is what a successful install answers with: one entry per package the file
// held, in file order.
//
// IT IS THE SERVER'S TO SAY, because the grouping is. The CLI used to split the file itself to
// know what to print, which meant two graders of one question — and the one that printed was
// not the one that installed.
//
// AND WHAT THE INSTALL HAS TO SAY, which is the author's to read and nobody else's to act on:
// `held`, the rules written down and not armed, each with what it waits for — its watches,
// which the store opens at its own pace, or a stratum or a runner that is not there yet;
// `notes`, the advisories, each with its rule. `rules` counts the rules accepted to fire, the
// ones still arming among them, so a file whose one rule is held for a stratum answers 0 and
// says why, and the count does not turn on the store's pace.
func installedReport(groups []charterGroup) []api.InstalledPackage {
	out := make([]api.InstalledPackage, 0, len(groups))
	for _, g := range groups {
		e := api.InstalledPackage{Strata: len(g.strata), At: g.at, Expires: g.expires}
		held := 0
		for _, n := range g.said {
			if n.Waits != "" {
				e.Held = append(e.Held, api.HeldRule{Rule: n.rule, Waits: n.Waits, Arming: n.Arming})
				if !n.Arming {
					held++
				}
			}
			for _, a := range n.Advice {
				e.Notes = append(e.Notes, api.RuleNote{Rule: n.rule, Note: a})
			}
		}
		e.Rules = len(g.rules) - held
		out = append(out, e)
	}
	return out
}

// charterGroup is one package's worth of a file: where it goes, and what it installs there.
type charterGroup struct {
	at        string
	reads     []*ir.Node
	strata    []*ir.Node
	schedules []*ir.Node
	rules     []*ir.Node
	// ttl is how long a fielded charter stands, as its file wrote it (ttlText), or zero for as
	// long as it is not removed; expires is the instant its install gave it (charterttl.go).
	ttl              time.Duration
	ttlText, expires string
	// said is what installing the rules had to say, filled once the file is in.
	said []ruleNotes
}

func (g charterGroup) empty() bool {
	return len(g.reads) == 0 && len(g.strata) == 0 && len(g.schedules) == 0 && len(g.rules) == 0
}

// fileKeys are the keys of a fielded charter, and the only ones it may carry. The file is the
// node `viff c` prints for one address, so what the install reads is what the listing wrote.
var fileKeys = []string{"at", charter.ReadsField, send.SendsField, charterTTLField, "rules", "schedules", "strata"}

// charterFiles splits a request into the charters it installs, in request order.
//
// A DOCUMENT IS ONE OF TWO THINGS. A FIELDED CHARTER — an object whose keys are fileKeys — is a
// whole charter: its `at:` says where (or the query's, when it says nothing), and it is a
// package's declaration as well, so an `at:` with no `reads:` declares a package that reads
// nothing outside itself. Anything else is the SHORTHAND: a rule, a level, a schedule, or a list
// of them, installed at the query's address alongside what stands there. The shorthand declares
// nothing; saying what a package reads is what the fielded form is for.
//
// ONE CHARTER PER ADDRESS PER REQUEST: two with no order between them have nothing to settle
// which one stands.
func charterFiles(docs []*ir.Node, at string) ([]charterGroup, error) {
	var out []charterGroup
	seen := map[string]bool{}
	claim := func(addr string) error {
		if seen[addr] {
			where := "baseline"
			if addr != "" {
				where = strconv.Quote(addr)
			}
			return fmt.Errorf("the request installs two charters at %s: one charter per address, "+
				"since two have no order that would settle which one stands", where)
		}
		seen[addr] = true
		return nil
	}
	bare := -1 // the shorthand's group, once one is open
	some := false
	for _, doc := range docs {
		inner := codec.Unwrap(doc)
		if inner == nil || inner.Type == ir.NullType {
			continue // an empty document
		}
		some = true
		if charterKind(doc) == "charter" {
			g, err := fieldedCharter(doc, at)
			if err != nil {
				return nil, err
			}
			if err := claim(g.at); err != nil {
				return nil, err
			}
			out = append(out, g)
			continue
		}
		defs := []*ir.Node{doc}
		if inner.Type == ir.ArrayType {
			defs = defs[:0]
			for _, v := range inner.Values {
				if el := codec.Unwrap(v); el != nil && el.Type != ir.NullType {
					defs = append(defs, v)
				}
			}
		}
		if bare < 0 {
			if err := claim(at); err != nil {
				return nil, err
			}
			out = append(out, charterGroup{at: at})
			bare = len(out) - 1
		}
		g := &out[bare]
		for _, def := range defs {
			switch charterKind(def) {
			case "stratum":
				g.strata = append(g.strata, def)
			case "schedule":
				g.schedules = append(g.schedules, def)
			case "charter":
				return nil, errors.New("a charter inside a list: a list installs rules, levels " +
					"and schedules at the path, and a charter — `at:`, `reads:`, `rules:` … — " +
					"is a document of its own (one file, or one file per charter in a directory)")
			default:
				g.rules = append(g.rules, def)
			}
		}
	}
	if !some {
		return nil, errors.New("there is no charter in the request: a charter (`at:`, `reads:`, " +
			"`strata:`, `schedules:`, `rules:`), or a rule, a level, or a list of them")
	}
	// NOT BOTH IN ONE REQUEST. A charter beside bare definitions is how a file used to open a
	// package — `at:` and `reads:`, then its rules in documents of their own — and read now it
	// would put those rules at the path rather than in the package: unconfined, at baseline,
	// when the path is empty. Which of the two its author meant is not the server's to guess.
	if bare >= 0 && len(out) > 1 {
		return nil, errors.New("a charter beside bare rules or levels: a charter holds its own, " +
			"under `rules:`, `strata:` and `schedules:` — move them there, or install the bare " +
			"ones on their own at the path they belong to")
	}
	return out, nil
}

// fieldedCharter reads one fielded charter: where it goes, and what it installs there.
func fieldedCharter(doc *ir.Node, at string) (charterGroup, error) {
	n := codec.Unwrap(doc)
	lists := map[string][]*ir.Node{}
	declared, hasReads, hasSends := "", false, false
	var ttl *ir.Node
	for i, key := range n.Fields {
		if key == nil || key.Type != ir.StringType {
			continue
		}
		v := codec.Unwrap(n.Values[i])
		switch key.String {
		case "at":
			if v == nil || v.Type != ir.StringType || v.String == "" {
				return charterGroup{}, errors.New("a charter's `at:` is an address (`drift`, `demo.pr`)")
			}
			declared = v.String
		case charter.ReadsField:
			hasReads = true
		case send.SendsField:
			hasSends = true
		case charterTTLField:
			ttl = v
		case "rules", "schedules", "strata":
			if v == nil || v.Type == ir.NullType {
				continue
			}
			if v.Type != ir.ArrayType {
				return charterGroup{}, fmt.Errorf("a charter's `%s:` is a list", key.String)
			}
			for _, el := range v.Values {
				if e := codec.Unwrap(el); e != nil && e.Type != ir.NullType {
					lists[key.String] = append(lists[key.String], el)
				}
			}
			if defs := lists[key.String]; len(defs) > 0 {
				defs[0] = headOnFirst(n.Values[i], defs[0])
			}
		default:
			return charterGroup{}, fmt.Errorf("a charter's keys are %s; %q is none of them",
				strings.Join(fileKeys, ", "), key.String)
		}
	}
	switch {
	case declared == "":
		declared = at
	case at != "" && declared != at:
		return charterGroup{}, fmt.Errorf("the file installs a charter at %q and the path says %q: "+
			"the `at:` is the one that travels with the charter, so drop the path", declared, at)
	}
	g := charterGroup{at: declared}
	if declared == "" {
		// A `reads:` belongs to a package; baseline may write anywhere and has no graph to be
		// an edge in.
		if hasReads {
			return charterGroup{}, errors.New("reads: a charter with no address has nothing to " +
				"read INTO — `reads:` belongs to a package: give it `at: <address>`, or install " +
				"the file at a path (`viff c -a <address> -f …`)")
		}
		if hasSends {
			return charterGroup{}, errors.New("sends: a charter with no address has nothing to " +
				"send FROM — `sends:` belongs to a package: give it `at: <address>`, or install " +
				"the file at a path (`viff c -a <address> -f …`)")
		}
		// Nor a ttl: baseline is not removed whole (removePackage), so there is nothing for
		// one to end.
		if ttl != nil {
			return charterGroup{}, errors.New("ttl: a charter with no address is baseline's, " +
				"which is not removed whole — `ttl:` belongs to a package: give it `at: <address>`, " +
				"or install the file at a path (`viff c -a <address> -f …`)")
		}
	} else {
		// THE DOCUMENT IS THE DECLARATION: trigger.ReadsFromNode reads its `reads:`, and one
		// that has none declares a package that reads nothing outside itself.
		g.reads = []*ir.Node{doc}
	}
	for _, kw := range [][2]string{{"strata", "stratum"}, {"schedules", "schedule"}, {"rules", "trigger"}} {
		kind, want := kw[0], kw[1]
		for _, def := range lists[kind] {
			if got := charterKind(def); got != want {
				return charterGroup{}, fmt.Errorf("a charter's `%s:` holds %s, and this one is %s",
					kind, kindNoun(want), kindNoun(got))
			}
		}
	}
	if ttl != nil {
		d, err := charterTTL(ttl)
		if err != nil {
			return charterGroup{}, err
		}
		g.ttl, g.ttlText = d, ttl.String
	}
	g.strata, g.schedules, g.rules = lists["strata"], lists["schedules"], lists["rules"]
	return g, nil
}

// headOnFirst gives a list's first entry the comment written above it.
//
// A BLOCK LIST BEGINS AT ITS FIRST ELEMENT, so the parser hangs the lines above `- name: first`
// on the list rather than on the entry — the same lines as a comment above `rules:` itself. In a
// charter those lines are the first rule's reason, and the record is meant to be the rule as its
// author left it (trigger.Trigger's Doc), so they go onto the entry, ahead of any it has.
func headOnFirst(list, first *ir.Node) *ir.Node {
	var lines []string
	for n := list; n != nil && n.Type == ir.CommentType && len(n.Values) > 0; n = n.Values[0] {
		lines = append(lines, n.Lines...)
	}
	if len(lines) == 0 {
		return first
	}
	if first.Type == ir.CommentType {
		first.Lines = append(lines, first.Lines...)
		return first
	}
	return &ir.Node{Type: ir.CommentType, Lines: lines, Values: []*ir.Node{first}}
}

// kindNoun is a definition's kind as the refusal names it.
func kindNoun(kind string) string {
	switch kind {
	case "stratum":
		return "levels"
	case "schedule":
		return "schedules"
	case "charter":
		return "a charter"
	}
	return "rules"
}

// ruleNotes is what one rule's install has to say: what the rule waits for, where it is held
// or still arming, and what it says that its author may not have meant.
type ruleNotes struct {
	rule   string
	Waits  string
	Arming bool
	Advice []string
}

// deleteCharter uninstalls the charter package at an address — see Server.removePackage.
func (s *Server) deleteCharter(w http.ResponseWriter, r *http.Request) {
	if s.scopeRefused(w, r) {
		return
	}
	release, ok := s.lockCharterHTTP(w, r)
	if !ok {
		return
	}
	defer release()
	r = holding(r, release)
	at := r.URL.Query().Get("at")
	// ONE PATH FOR REMOVING TOO, resolved the way a read resolves it (charterpath.go): the
	// address, then what to take out of what stands there. A path that ends at an address takes
	// the PACKAGE down; one that goes on to name a rule or a level takes that out. Both were
	// verbs of their own — `uninstall <address>` and `remove <name>` — which is two commands
	// differing in what they remove rather than in the word, over two coordinate systems.
	if p := r.URL.Query().Get("path"); p != "" {
		segs, err := entity.PathSegs(p)
		if err != nil {
			http.Error(w, "path: "+err.Error(), http.StatusBadRequest)
			return
		}
		var rest []string
		if at != "" {
			rest = segs
		} else {
			at, rest = s.splitCharterPath(segs)
		}
		if len(rest) > 0 {
			s.deleteCharterAt(w, r, at, rest)
			return
		}
	}
	if at == "" {
		http.Error(w, "uninstall: a path is required — it names the charter to remove",
			http.StatusBadRequest)
		return
	}
	if s.ctx == nil {
		http.Error(w, "engine not started", http.StatusServiceUnavailable)
		return
	}
	s.uninstallQueued(w, r, at, r.URL.Query().Get("recurse") == "true")
}

// deleteCharterAt takes one rule or one level out of the charter at an address.
//
// The path has to END at a name: `rules watcher` and `strata base` are the two shapes, and
// anything else is a reach INTO something — `rules watcher action` reads fine and removing it
// would mean editing a rule through a URL, which is what re-installing the file is for.
func (s *Server) deleteCharterAt(w http.ResponseWriter, r *http.Request, at string, rest []string) {
	// A FIRST SEGMENT THAT IS NOT A KEY means no address resolved, so this is a question about
	// a PLACE — `viff c -r nosuchpkg` — and answering "nosuchpkg is neither a rule nor a
	// level" describes something nobody asked. Same split the read makes (charterPathNotFound).
	if !charterKeys[rest[0]] {
		http.Error(w, s.charterPathNotFound(at, rest), http.StatusNotFound)
		return
	}
	if len(rest) != 2 || (rest[0] != "rules" && rest[0] != "strata" && rest[0] != "schedules") {
		http.Error(w, "a removal names one rule or one level or one schedule — `<address> rules "+
			"<name>`, `<address> strata <name>` or `<address> schedules <name>` — and a path to "+
			"an address alone takes the whole package down. "+strings.Join(rest, ".")+" is none of "+
			"those", http.StatusBadRequest)
		return
	}
	kind, name := rest[0], rest[1]
	if kind == "schedules" {
		// The daemon's record rather than the engine's, and not a scope's.
		if r.URL.Query().Get("scope") != "" {
			http.Error(w, "a schedule is not a scope's: it ticks for the viff instance", http.StatusBadRequest)
			return
		}
		removed, err := s.removeScheduleNamed(s.scopedStore(r), at, name)
		switch {
		case errors.Is(err, entity.ErrForbidden):
			http.Error(w, err.Error(), http.StatusForbidden)
		case err != nil:
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		case !removed:
			http.Error(w, s.charterPathNotFound(at, rest), http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}
	if !s.removeQueued(w, r, at, kind, name) {
		http.Error(w, s.charterPathNotFound(at, rest), http.StatusNotFound)
	}
}

// charterKind tells the three definitions a charter file holds apart, by the fields they carry:
// a rule has a `condition`, a level has a `level` and a `match`, a package declaration has
// `imports` or `at`. The CLI classified these; the server does now, so any client posting a
// charter says what it has by writing it rather than by choosing a route.
func charterKind(node *ir.Node) string {
	n := codec.Unwrap(node)
	if n == nil || n.Type != ir.ObjectType {
		return "trigger"
	}
	has := map[string]bool{}
	for _, key := range n.Fields {
		if key != nil && key.Type == ir.StringType {
			has[key.String] = true
		}
	}
	switch {
	case has["condition"]:
		return "trigger"
	case has["level"] && has["match"]:
		return "stratum"
	case has["every"]:
		return "schedule"
	}
	for _, k := range fileKeys {
		if has[k] {
			return "charter"
		}
	}
	return "trigger"
}

// writeNode answers a document this server BUILT, in the format the request asked for.
func writeNode(w http.ResponseWriter, r *http.Request, node *ir.Node) {
	out := codec.RequestFormat(r)
	b, err := codec.NodeBytes(node, out)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", codec.MediaType(out))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}
