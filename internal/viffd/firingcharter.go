package viffd

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/advise"
	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/send"
	"go.viff.dev/viff/internal/trigger/strata"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/internal/trigger/trouble"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/schedule"
	"go.viff.dev/viff/pkg/systems"
)

// The charter commands of a server that runs rules as records (WithReconciler): each is a
// request added to the queue, waited for, and answered as the queue answered it
// (docs/platform/engine.md). A request is applied whole or rejected whole, so there is nothing to
// undo here, and nothing to wait for once it is applied.

// scopeRefused refuses a charter command about a scope where rules run as records, having
// answered it: there is one queue and one reconciler, for the tree, and a scope has no
// charter there (Scott's decision, 2026-12-03: scopes are not kept up, and are to be thought
// through again or removed). Nothing is changed, and nothing of the scope's is read.
func (s *Server) scopeRefused(w http.ResponseWriter, r *http.Request) bool {
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		return false
	}
	http.Error(w, fmt.Sprintf("scope %s: a scope has no charter on a server that runs rules as records; nothing was changed", scope),
		http.StatusBadRequest)
	return true
}

// charterOf is a charter group as an apply carries it: its rules and levels by name, each as
// its author wrote it, and its declaration.
func charterOf(g charterGroup) (queue.Charter, error) {
	c := queue.Charter{Rules: map[string]entity.Payload{}, Levels: map[string]entity.Payload{}}
	for _, def := range g.rules {
		if err := rules.CheckFields(def); err != nil {
			return c, err
		}
		var t rules.Trigger
		if err := codec.FromNode(def, &t); err != nil {
			return c, err
		}
		if t.Name == "" {
			return c, errors.New("a rule needs a name")
		}
		if _, twice := c.Rules[t.Name]; twice {
			return c, fmt.Errorf("the request gives the rule %q twice", t.Name)
		}
		c.Rules[t.Name] = def
	}
	for _, def := range g.strata {
		var st strata.Stratum
		if err := codec.FromNode(def, &st); err != nil {
			return c, err
		}
		if st.Name == "" {
			return c, errors.New("a level needs a name")
		}
		if _, twice := c.Levels[st.Name]; twice {
			return c, fmt.Errorf("the request gives the level %q twice", st.Name)
		}
		c.Levels[st.Name] = def
	}
	// A charter written with its fields, at an address, declares what it reads, and declares
	// that it reads nothing where it does not say: as today, where such an install replaces
	// the declaration that stood. Rules and levels given bare leave the declaration alone.
	for _, doc := range g.reads {
		decl := entity.Obj{}
		n := codec.Unwrap(doc)
		for i, key := range n.Fields {
			if key == nil || key.Type != ir.StringType {
				continue
			}
			switch key.String {
			case send.SendsField:
				decl[send.SendsField] = n.Values[i].DeepCopy()
			case charter.ReadsField:
				decl[charter.ReadsField] = n.Values[i].DeepCopy()
			}
		}
		if g.ttl > 0 {
			decl[charterTTLField], decl[charterExpiresField] = g.ttlText, g.expires
		}
		c.Declare = decl.Payload()
	}
	if g.ttl > 0 && c.Declare == nil {
		return c, errors.New("ttl: a charter's ttl is its declaration's, which a charter written with its fields makes")
	}
	return c, nil
}

// checkQueuedRules is what the installer is asked of each rule of a group before its request is
// added, as an install is asked today: a rule a task's tools install launches within the task
// (taskCharter.holds), and a rule whose task acts as whoever wrote its subject selects only in
// a place the installer may take (rules.Trigger.ActsAsSubjectOver).
func checkQueuedRules(store entity.Store, installer string, hold *taskCharter, g charterGroup) (int, error) {
	for _, def := range g.rules {
		var t rules.Trigger
		if err := codec.FromNode(def, &t); err != nil {
			return http.StatusBadRequest, err
		}
		if err := hold.holds(t); err != nil {
			return http.StatusForbidden, err
		}
		if place, ok := t.ActsAsSubjectOver(); ok {
			if code, err := checkPlace(store, installer, place,
				fmt.Sprintf("rule %q acting as the owner of what it selects under it", t.Name)); err != nil {
				return code, err
			}
		}
	}
	return 0, nil
}

// requestOf is the apply a charter install is: its groups as charters by address, at the
// address the install names, or at the root a prune names.
func requestOf(groups []charterGroup, at, prune string, now time.Time) (queue.Request, error) {
	req := queue.Request{Kind: queue.Apply, At: at, Charters: map[string]queue.Charter{}}
	if prune != "" {
		req.At, req.Prune, req.Cancel = prune, true, true
	}
	for i := range groups {
		// A ttl is stood from when the request is made, and the declaration says when it is
		// over: the instant is in the request, so the commit that applies it writes it.
		if groups[i].ttl > 0 {
			groups[i].expires = now.Add(groups[i].ttl).UTC().Format(time.RFC3339)
		}
		g := groups[i]
		c, err := charterOf(g)
		if err != nil {
			return req, err
		}
		for _, def := range g.schedules {
			var decl schedule.Schedule
			if err := codec.FromNode(def, &decl); err != nil {
				return req, err
			}
			if err := decl.Validate(); err != nil {
				return req, err
			}
			if _, twice := c.Schedules[decl.Name]; twice {
				return req, fmt.Errorf("the request gives the schedule %q twice", decl.Name)
			}
			if c.Schedules == nil {
				c.Schedules = map[string]entity.Payload{}
			}
			c.Schedules[decl.Name] = def
		}
		req.Charters[g.at] = c
	}
	return req, nil
}

// stampedBy marks a request a task's tools make as that task's, with what the task could hand
// on now: the queue keeps it beside the rule revisions the request creates, and each spawn of
// theirs is held within it when it is bound (bind.Rules.Trigger, Server.heldByItsTask).
func stampedBy(req *queue.Request, hold *taskCharter) (err error) {
	if hold == nil {
		return nil
	}
	req.Task = hold.task
	req.Within, err = codec.ToNode(systems.Environment{Systems: hold.environment.Systems})
	return err
}

// checkCharterQueued is the charter check where rules run as records: the request an install
// of the tree at the address with a prune would add, made as the install makes it and tried
// in the queue without being added (queue.Queue.Try). So the verdict is the queue's own, in
// its words, and what would change is read off the heads as the request would leave them: a
// rule is added or changed where it would be given a new revision, which is what the install
// would do, and removed where the prune would take it.
//
// With runners to come, a rule whose spawn no runner offers is let by and listed as held;
// without, it is refused, as the install refuses it. Nothing else is ever held here: a rule
// that would wait for anything is rejected (docs/platform/engine.md, "The queue").
func (s *Server) checkCharterQueued(store entity.Store, at string, docs []*ir.Node, hold *taskCharter, runnersToCome bool) api.CharterCheck {
	out := api.CharterCheck{At: at, Verdict: "installs"}
	refuse := func(err error) api.CharterCheck {
		out.Verdict, out.Refusal, out.Packages, out.Pruned = "refused", err.Error(), nil, nil
		return out
	}
	installer := entity.PrincipalOf(store)
	if installer == "" {
		return refuse(errors.New("a charter names who installs it, and this check names nobody"))
	}
	groups, err := charterFilesPruning(docs, "", at)
	if err != nil {
		return refuse(err)
	}
	req, err := requestOf(groups, "", at, s.now())
	if err != nil {
		return refuse(err)
	}
	for _, g := range groups {
		if _, err := checkPackageAddress(store, installer, g.at); err != nil {
			return refuse(err)
		}
		if _, err := checkQueuedRules(store, installer, hold, g); err != nil {
			return refuse(err)
		}
	}
	if err := stampedBy(&req, hold); err != nil {
		return refuse(err)
	}
	waits := map[string][]string{}
	var check func(queue.Checking) error
	if runnersToCome {
		check = s.firings.checkRunnersToCome(waits)
	}
	tried, err := s.firings.queue.Try(installer, req, check)
	if err != nil {
		return refuse(err)
	}
	if tried.Answer.Outcome != queue.Applied {
		return refuse(errors.New(tried.Answer.Why))
	}
	for _, g := range groups {
		pkg := api.CharterCheckPackage{At: g.at}
		before, after := tried.Heads[g.at], tried.After[g.at]
		for name, n := range after.Rules {
			switch was, stood := before.Rules[name]; {
			case !stood:
				pkg.Added = append(pkg.Added, "rules."+name)
			case was != n:
				pkg.Changed = append(pkg.Changed, "rules."+name)
			}
		}
		for name := range before.Rules {
			if _, stays := after.Rules[name]; !stays {
				pkg.Removed = append(pkg.Removed, "rules."+name)
			}
		}
		for name, l := range after.Levels {
			switch was, stood := before.Levels[name]; {
			case !stood:
				pkg.Added = append(pkg.Added, "strata."+name)
			case !bytes.Equal(encoded(was), encoded(l)):
				pkg.Changed = append(pkg.Changed, "strata."+name)
			}
		}
		for name := range before.Levels {
			if _, stays := after.Levels[name]; !stays {
				pkg.Removed = append(pkg.Removed, "strata."+name)
			}
		}
		if confine, err := match.ParseAt(g.at); err == nil {
			pkg.Held = waits[confine.Stamp()]
		}
		sort.Strings(pkg.Added)
		sort.Strings(pkg.Changed)
		sort.Strings(pkg.Removed)
		sort.Strings(pkg.Held)
		out.Packages = append(out.Packages, pkg)
	}
	// What the prune would take: every charter that stands and the request would leave with
	// nothing, deepest first. One the tree names is never among them: a charter written with
	// its fields is left with its declaration at the least (charterOf).
	for where, h := range tried.Heads {
		if headStands(h) && !headStands(tried.After[where]) {
			out.Pruned = append(out.Pruned, where)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out.Pruned)))
	return out
}

// addCharterQueued is addCharter where rules run as records.
func (s *Server) addCharterQueued(w http.ResponseWriter, r *http.Request, docs []*ir.Node, hold *taskCharter) {
	q := r.URL.Query()
	store, at, prune := s.scopedStore(r), q.Get("at"), q.Get("prune")
	installer := entity.PrincipalOf(store)
	switch {
	case installer == "":
		http.Error(w, "a charter names who installs it: its rules act as their installer", http.StatusBadRequest)
		return
	}
	groups, err := charterFilesPruning(docs, at, prune)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req, err := requestOf(groups, at, prune, s.now())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	for _, g := range groups {
		if code, err := checkPackageAddress(store, installer, g.at); err != nil {
			charterError(w, err.Error(), code)
			return
		}
		if code, err := checkQueuedRules(store, installer, hold, g); err != nil {
			charterError(w, err.Error(), code)
			return
		}
	}
	if err := stampedBy(&req, hold); err != nil {
		charterError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	n, err := queue.Add(s.firings.system, installer, req)
	if err != nil {
		charterError(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	queued(r)
	answer, err := queue.Wait(r.Context(), s.firings.system, n, 10*time.Millisecond)
	if err != nil {
		charterError(w, fmt.Sprintf("request %d was added and is not answered yet: %v", n, err), http.StatusServiceUnavailable)
		return
	}
	if answer.Outcome != queue.Applied {
		http.Error(w, answer.Why+"\nnothing was installed: a charter request is applied as one step", http.StatusBadRequest)
		return
	}
	takePackageAddresses(store, installer, groups)
	// What the install has to say of each rule, read from the charters as they now stand.
	queued, err := s.queuedCharters()
	if err != nil {
		slog.Warn("a charter was installed, and what its rules have to be told could not be read", "err", err)
	}
	for i, g := range groups {
		groups[i].said = advised(g, queued[g.at].rules)
	}
	out := api.Installed{Installed: installedReport(groups)}
	// What the request pruned, as its answer says: written in the commit that applied it.
	pruned, err := queue.PrunedBy(s.firings.system, n)
	if err != nil {
		slog.Warn("a charter was installed, and what its prune took out could not be read", "err", err)
	}
	for _, pr := range pruned {
		out.Pruned = append(out.Pruned, api.Pruned{At: pr.At, Removed: pr.Removed, Uninstalled: pr.Uninstalled})
	}
	writeOut(w, r, http.StatusCreated, out)
}

// advised is what the rules a request installed at one address say that their author may not
// have meant, in the order the request held them: each rule's own advice (advise.On), and
// where a derive of one rule standing at the address writes a field another's patch writes,
// that, whichever of the two the request brought. A request is applied whole, so no rule is
// held and none waits.
func advised(g charterGroup, standing []rules.Trigger) []ruleNotes {
	var out []ruleNotes
	for _, node := range g.rules {
		name := entity.Str(node, "name")
		i := slices.IndexFunc(standing, func(t rules.Trigger) bool { return t.Name == name })
		if i < 0 {
			continue
		}
		t := standing[i]
		advice := append(advise.On(t), advise.Clobber(t, standing)...)
		for _, other := range standing { // a rule is not compared with itself (advise.Clobber)
			advice = append(advice, advise.Clobber(other, []rules.Trigger{t})...)
		}
		if len(advice) > 0 {
			out = append(out, ruleNotes{rule: name, Advice: advice})
		}
	}
	return out
}

// answered writes how the queue answered a request that changes what stands: nothing on
// applied, and on rejected the reason, as a refusal where it was one (the queue's check says
// who may change what stands: bind.Checks).
func answered(w http.ResponseWriter, a queue.Answer) {
	switch {
	case a.Outcome == queue.Applied:
		w.WriteHeader(http.StatusNoContent)
	case strings.Contains(a.Why, entity.ErrForbidden.Error()+": "):
		http.Error(w, a.Why, http.StatusForbidden)
	default:
		http.Error(w, a.Why, http.StatusBadRequest)
	}
}

// ask adds a request as whoever r is made as, and waits for its answer.
func (s *Server) ask(r *http.Request, req queue.Request) (queue.Answer, error) {
	n, err := queue.Add(s.firings.system, entity.PrincipalOf(s.scopedStore(r)), req)
	if err != nil {
		return queue.Answer{}, err
	}
	queued(r)
	a, err := queue.Wait(r.Context(), s.firings.system, n, 10*time.Millisecond)
	if err != nil {
		return a, fmt.Errorf("request %d was added and is not answered yet: %w", n, err)
	}
	return a, nil
}

// removeQueued removes one rule or one level of the charter at an address, where rules run as
// records: a remove request. kind is "rules", "strata", or "" for whichever the name is, a
// rule before a level. It reports false where the charter has neither, and nothing was asked.
func (s *Server) removeQueued(w http.ResponseWriter, r *http.Request, at, kind, name string) (found bool) {
	heads, err := queue.Heads(s.firings.system)
	if err != nil {
		charterError(w, err.Error(), http.StatusServiceUnavailable)
		return true
	}
	req := queue.Request{Kind: queue.Remove, At: at}
	head := heads[at]
	_, rule := head.Rules[name]
	_, level := head.Levels[name]
	switch {
	case rule && kind != "strata":
		req.Rule = name
	case level && kind != "rules":
		req.Level = name
	default:
		return false
	}
	a, err := s.ask(r, req)
	if err != nil {
		charterError(w, err.Error(), http.StatusServiceUnavailable)
		return true
	}
	answered(w, a)
	return true
}

// uninstallQueued takes down the charter at an address and every charter under it, where
// rules run as records: an uninstall request, which cancels every rule revision that stood
// there. Their firings are cancelled by the reconciler after the request is answered; the
// answer does not wait for their tasks to end.
func (s *Server) uninstallQueued(w http.ResponseWriter, r *http.Request, at string, recurse bool) {
	standing, err := s.chartersStanding()
	if err != nil {
		charterError(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	here, under := slices.Contains(standing, at), []string{}
	for _, other := range standing {
		if strings.HasPrefix(other, at+".") {
			under = append(under, other)
		}
	}
	switch {
	case !here && len(under) == 0:
		http.NotFound(w, r)
		return
	case len(under) > 0 && !recurse:
		http.Error(w, fmt.Sprintf("uninstall %s: charters stand under it (%s); say recurse to take them down with it. Nothing was changed",
			at, strings.Join(under, ", ")), http.StatusBadRequest)
		return
	}
	a, err := s.ask(r, queue.Request{Kind: queue.Uninstall, At: at, Cancel: true})
	if err != nil {
		charterError(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	answered(w, a)
}

// chartersStanding is the addresses of the charters that stand where rules run as records:
// the heads with a rule, a level or a declaration, and the addresses a schedule is declared at,
// which a charter of schedules alone leaves nothing else at; in order.
func (s *Server) chartersStanding() ([]string, error) {
	heads, err := queue.Heads(s.firings.system)
	if err != nil {
		return nil, err
	}
	var out []string
	for at, h := range heads {
		if headStands(h) {
			out = append(out, at)
		}
	}
	rows, err := s.scheduleRows(s.Store, func(api.ScheduleRow) bool { return true })
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if !slices.Contains(out, row.At) {
			out = append(out, row.At)
		}
	}
	sort.Strings(out)
	return out, nil
}

// headStands reports whether a head is a charter that stands: it has a rule, a level or a
// declaration. A charter uninstalled leaves a head with none.
func headStands(h queue.Head) bool {
	return len(h.Rules) > 0 || len(h.Levels) > 0 || h.Declare != nil
}

// queuedCharter is a charter as the queue's head has it: its rules as their authors wrote
// them, by name; its levels; and what it declares it reads.
type queuedCharter struct {
	rules        []rules.Trigger
	revs         []queue.Rev // the revision each rule stands at, in the rules' order
	levels       []strata.Stratum
	reads        []match.Subtree
	sends        []send.Send // as resolved: `from` under the charter's address
	ttl, expires string      // as the declaration says them, both empty for none
}

// queuedCharters is the charters that stand where rules run as records, by address; nothing
// on a server that does not.
func (s *Server) queuedCharters() (map[string]queuedCharter, error) {
	heads, err := queue.Heads(s.firings.system)
	if err != nil {
		return nil, err
	}
	out := map[string]queuedCharter{}
	for at, h := range heads {
		if len(h.Rules) == 0 && len(h.Levels) == 0 && h.Declare == nil {
			continue
		}
		var q queuedCharter
		for _, name := range sortedKeys(h.Rules) {
			rev := queue.Rev{At: at, Rule: name, N: h.Rules[name]}
			def, _, ok, err := queue.Content(s.firings.system, rev)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, fmt.Errorf("rule %s has no content on record", rev)
			}
			var t rules.Trigger
			if err := codec.FromNode(def, &t); err != nil {
				return nil, fmt.Errorf("rule %s: %w", rev, err)
			}
			if t.Task, _, err = queue.InstalledBy(s.firings.system, rev); err != nil {
				return nil, err
			}
			q.rules, q.revs = append(q.rules, t), append(q.revs, rev)
		}
		for _, name := range sortedKeys(h.Levels) {
			var st strata.Stratum
			if err := codec.FromNode(h.Levels[name], &st); err != nil {
				return nil, fmt.Errorf("level %s at %q: %w", name, at, err)
			}
			q.levels = append(q.levels, st)
		}
		if h.Declare != nil {
			if q.reads, err = match.ReadsFromNode(h.Declare); err != nil {
				return nil, fmt.Errorf("the declaration at %q: %w", at, err)
			}
			if q.sends, err = send.FromNode(h.Declare, at); err != nil {
				return nil, fmt.Errorf("the declaration at %q: %w", at, err)
			}
			q.ttl, q.expires = entity.Str(h.Declare, charterTTLField), entity.Str(h.Declare, charterExpiresField)
		}
		out[at] = q
	}
	return out, nil
}

// fill adds the charter to its node of the listing, with the schedules declared at its
// address. A rule that suspensions hold whole is marked `suspended` with them, and one whose
// firings have gone wrong is marked `trouble` with what went wrong, the latest of each kind
// (troubles answers it for a revision), both as today. `held` is not made: it is a rule
// written down and not armed, which a request applied or rejected whole does not leave.
func (q queuedCharter) fill(node *charterNode, at string, susp *suspend.Table, rows []api.ScheduleRow, troubles func(queue.Rev) []trouble.Record) error {
	if !node.here {
		node.here, node.writes = true, "anywhere"
		if at != "" {
			node.writes = at + ".*"
		}
	}
	if at != "" {
		node.reads = append(node.reads, match.StampReads(q.reads)...)
		if node.reads == nil {
			node.reads = []string{}
		}
	}
	node.sends = append(node.sends, relativeSends(q.sends, at)...)
	if q.ttl != "" {
		node.ttl, node.expires = q.ttl, q.expires
	}
	// Added to the lists as they stand, so that the marks on what the old engine listed stay.
	var err error
	before := 0
	if node.triggers != nil && node.triggers.Type == ir.ArrayType {
		before = len(node.triggers.Values)
	}
	if node.triggers, err = listedAfter(node.triggers, q.rules); err != nil {
		return fmt.Errorf("charter at %q: %w", at, err)
	}
	if node.triggers != nil && node.triggers.Type == ir.ArrayType {
		markTaskRules(q.rules, &ir.Node{Type: ir.ArrayType, Values: node.triggers.Values[before:]})
	}
	if susp != nil && node.triggers != nil && node.triggers.Type == ir.ArrayType {
		for _, rule := range node.triggers.Values[before:] {
			var held []string
			for _, sus := range susp.List() {
				if sus.EverySubject() && sus.Lists(at, entity.Str(rule, "name")) {
					held = append(held, sus.ID())
				}
			}
			if len(held) == 0 || rule.Type != ir.ObjectType {
				continue
			}
			sort.Strings(held)
			rule.Fields = append(rule.Fields, ir.FromString("suspended"))
			rule.Values = append(rule.Values, strNodes(held))
		}
	}
	if node.triggers != nil && node.triggers.Type == ir.ArrayType {
		for i, rule := range node.triggers.Values[before:] {
			if rule.Type != ir.ObjectType || i >= len(q.revs) {
				continue
			}
			went := troubles(q.revs[i])
			if len(went) == 0 {
				continue
			}
			said, err := codec.ToNode(went)
			if err != nil {
				return fmt.Errorf("charter at %q: %w", at, err)
			}
			for _, t := range said.Values {
				dropField(t, "rule") // the entry is on the rule
			}
			rule.Fields = append(rule.Fields, ir.FromString("trouble"))
			rule.Values = append(rule.Values, said)
		}
	}
	if node.strata, err = listedAfter(node.strata, q.levels); err != nil {
		return fmt.Errorf("charter at %q: %w", at, err)
	}
	// The schedules are the server's records, declared at this address.
	if len(rows) > 0 {
		if node.schedules, err = codec.ToNode(rows); err != nil {
			return err
		}
	}
	return nil
}

// listedAfter is a list of the listing with more put after what it holds.
func listedAfter[T any](list *ir.Node, more []T) (*ir.Node, error) {
	n, err := codec.ToNode(more)
	if err != nil || list == nil || list.Type != ir.ArrayType {
		return n, err
	}
	if n != nil && n.Type == ir.ArrayType {
		for _, v := range n.Values {
			v.Parent, v.ParentIndex = list, len(list.Values)
			list.Values = append(list.Values, v)
		}
	}
	return list, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
