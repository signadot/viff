package flowview

import (
	"cmp"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/charterflow"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/pkg/charterfile"
	"go.viff.dev/viff/pkg/client"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/task"
)

// Source is where the charters and the runs come from: a viff, or a file, which has no runs.
type Source struct {
	Client *client.Client
	From   string   // what the page says it reads
	File   string   // a charter file to read instead of the viff
	Under  string   // the address whose charters are drawn, those under it included; "" is all
	Viff   []string // the words of a command that reaches the same viff: what an answer starts with

	mu      sync.Mutex
	read    time.Time
	charter time.Time
	graph   *charterflow.Flow
	runs    []run
}

// How long an answer stands, so that several open pages read viff no more often than one does. A
// charter changes when somebody installs one, and is read less often.
const (
	runsStand     = 1500 * time.Millisecond
	chartersStand = 10 * time.Second
	keptRuns      = 50 // for each charter
)

// step is what became of one node for one subject.
type step struct {
	Status  string   `json:"status"` // pending, running, done, failed, cancelled, yes, no, or an option
	At      string   `json:"at,omitempty"`
	By      string   `json:"by,omitempty"`
	Pose    string   `json:"pose,omitempty"`
	Err     string   `json:"err,omitempty"`
	End     string   `json:"end,omitempty"`
	Answers []answer `json:"answers,omitempty"` // while a question waits
}

func (s step) open() bool { return s.Status == "pending" || s.Status == "running" }

// second is a stamp to the second, which is all a question's time is kept to.
func second(at string) string { return at[:min(len(at), len("2006-01-02T15:04:05"))] }

// answer is one a question takes, and the command that gives it.
type answer struct {
	Option  string `json:"option"`
	Command string `json:"command"`
}

// run is one subject's way through the flow.
type run struct {
	Subject string          `json:"subject"`
	Last    string          `json:"last"`
	Steps   map[string]step `json:"steps"`
	Facts   [][2]string     `json:"facts,omitempty"`
}

// Check reads once, so that what cannot be read is said before a page is served.
func (s *Source) Check() error {
	_, _, err := s.now()
	return err
}

// now is the flow and the runs as they stand, or as they stood a moment ago.
func (s *Source) now() (*charterflow.Flow, []run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.read) < runsStand {
		return s.graph, s.runs, nil
	}
	if s.graph == nil || time.Since(s.charter) > chartersStand {
		f, err := s.flow()
		if err != nil {
			return nil, nil, err
		}
		s.graph, s.charter = f, time.Now()
	}
	if s.File == "" {
		runs, err := s.follow(s.graph)
		if err != nil {
			return nil, nil, err
		}
		s.runs = runs
	}
	s.read = time.Now()
	return s.graph, s.runs, nil
}

func (s *Source) flow() (*charterflow.Flow, error) {
	if s.File != "" {
		raw, err := os.ReadFile(s.File)
		if err != nil {
			return nil, err
		}
		docs, err := charterfile.CheckDocs(string(raw), codec.ForPath(s.File))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.File, err)
		}
		return charterflow.Read(docs)
	}
	tree, err := s.get("/charter", nil)
	if err != nil {
		return nil, err
	}
	var docs []*ir.Node
	for _, c := range charterfile.Charters(tree, nil) {
		if at := c.Addr(); s.Under == "" || at == s.Under || strings.HasPrefix(at, s.Under+".") {
			file, _ := charterfile.File(c.Node, at, true)
			docs = append(docs, file)
		}
	}
	if len(docs) == 0 {
		return nil, fmt.Errorf("no charter there: `viff charter --kpaths` lists what %s runs", s.From)
	}
	return charterflow.Read(docs)
}

// quote is a word as a shell reads it back.
func quote(s string) string {
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-", r)
	}) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// command is one a shell reads back as these words.
func command(words ...string) string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = quote(w)
	}
	return strings.Join(out, " ")
}

// follow reads what the tasks and the questions of these charters say, newest first.
func (s *Source) follow(f *charterflow.Flow) ([]run, error) {
	t := newTrail(f)
	tasks, err := s.records("mirror.task.instance")
	if err != nil {
		return nil, err
	}
	for id, rec := range tasks {
		st := step{Status: str(rec, "status"), At: stamp(cmp.Or(str(rec, "startedAt"), str(rec, "started"))), Err: str(rec, "err"), End: stamp(str(rec, "ended"))}
		switch st.Status {
		case "done", "failed", "cancelled":
		default:
			st.Status = "running"
		}
		t.put(str(rec, "flow"), id, ids.ChainSep, st)
	}
	asks, err := s.records("mirror.ask")
	if err != nil {
		return nil, err
	}
	for id, rec := range asks {
		st := step{Status: str(rec, "status"), At: stamp(str(rec, "posedAt")), By: str(rec, "by"), Pose: str(rec, "pose")}
		if st.Status == "pending" {
			for _, o := range optionsOf(rec) {
				st.Answers = append(st.Answers, answer{o, command(append(slices.Clone(s.Viff), "question", id, "--answer", o)...)})
			}
		}
		if v := str(rec, "verdict"); v != "" {
			st.Status = cmp.Or(map[string]string{task.Proceed: "yes", task.Deny: "no"}[v], v)
		}
		t.put(str(rec, "subject"), id, task.GateSep, st)
	}
	return t.runs(), nil
}

func optionsOf(ask *ir.Node) []string {
	var out []string
	if opts := field(ask, "options"); opts != nil {
		for _, o := range opts.Values {
			out = append(out, str(codec.Unwrap(o), "id"))
		}
	}
	if len(out) == 0 {
		return []string{task.Proceed, task.Deny}
	}
	return out
}

// stamp is a time as the page compares it: as text, so every one is as long as the others.
func stamp(at string) string {
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// trail puts the records of tasks and questions on the nodes they are of.
type trail struct {
	charter map[string]string   // by node
	next    map[string][]string // by node
	by      map[string]*run
	again   map[string]map[string]string // by subject and node: when a step taken before was taken again
}

func newTrail(f *charterflow.Flow) *trail {
	t := &trail{charter: map[string]string{}, next: map[string][]string{}, by: map[string]*run{}, again: map[string]map[string]string{}}
	for _, n := range f.Nodes {
		t.charter[n.ID] = n.Charter
	}
	for _, e := range f.Edges {
		t.next[e.From] = append(t.next[e.From], e.To)
	}
	return t
}

// put puts a step on the node id is of: the part of the id ahead of a sep, whichever names one.
func (t *trail) put(subject, id, sep string, st step) {
	node := ""
	for i := 0; i < len(id); i++ {
		if strings.HasPrefix(id[i:], sep) {
			if _, ok := t.charter[id[:i]]; ok {
				node = id[:i]
				break
			}
		}
	}
	if subject == "" || node == "" {
		return
	}
	r := t.by[subject]
	if r == nil {
		r = &run{Subject: subject, Steps: map[string]step{}}
		t.by[subject], t.again[subject] = r, map[string]string{}
	}
	if was, ok := r.Steps[node]; ok {
		if was.At > st.At {
			st, was = was, st
		}
		t.again[subject][node] = st.At
	}
	r.Steps[node] = st
	r.Last = max(r.Last, st.At)
}

// runs is each subject's way, the newest first. Where a step was taken again, what came after it
// the time before is left out, but for a circle's steps, since there one is always older, and for one
// that still runs or waits.
func (t *trail) runs() []run {
	out := make([]run, 0, len(t.by))
	for subject, r := range t.by {
		for node, at := range t.again[subject] {
			after := t.reach(node)
			for other, st := range r.Steps {
				if after[other] && !st.open() && second(st.At) < second(at) && !t.reach(other)[node] {
					delete(r.Steps, other)
				}
			}
		}
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b run) int {
		return cmp.Or(strings.Compare(b.Last, a.Last), strings.Compare(a.Subject, b.Subject))
	})
	kept := map[string]int{}
	return slices.DeleteFunc(out, func(r run) bool {
		in := map[string]bool{}
		for node := range r.Steps {
			in[t.charter[node]] = true
		}
		keep := false
		for charter := range in {
			keep = keep || kept[charter] < keptRuns
			kept[charter]++
		}
		return !keep
	})
}

// reach is every node that can follow one.
func (t *trail) reach(node string) map[string]bool {
	seen := map[string]bool{}
	for todo := slices.Clone(t.next[node]); len(todo) > 0; {
		at := todo[0]
		if todo = todo[1:]; !seen[at] {
			seen[at] = true
			todo = append(todo, t.next[at]...)
		}
	}
	return seen
}

// record is what stands at a subject, nil where nothing does.
func (s *Source) record(subject string) *ir.Node {
	at, err := entity.ParseAt(subject)
	if err != nil {
		return nil
	}
	n, err := s.get("/state", url.Values{"at": {at.String()}})
	if err != nil {
		return nil
	}
	return n
}

// facts is the plain values a record holds, at its top.
func facts(n *ir.Node) [][2]string {
	if n == nil {
		return nil
	}
	var out [][2]string
	for i, k := range n.Fields {
		if k.String == "@sys" {
			continue
		}
		if v := codec.Unwrap(n.Values[i]); v != nil && v.Type != ir.ObjectType && v.Type != ir.ArrayType {
			out = append(out, [2]string{k.String, scalar(v)})
		}
	}
	return out
}

func (s *Source) get(path string, q url.Values) (*ir.Node, error) {
	resp, err := s.Client.Get(path, q)
	if err != nil {
		return nil, err
	}
	format := client.ResponseFormat(resp)
	body, err := client.OKBody(resp)
	if err != nil {
		return nil, err
	}
	n, err := codec.ParseNode(body, format)
	return codec.Unwrap(n), err
}

// records is the records at a place, by name; a place with nothing in it has none.
func (s *Source) records(at string) (map[string]*ir.Node, error) {
	n, err := s.get("/state", url.Values{"at": {at}})
	if client.NotInView(err) {
		return nil, nil
	}
	if err != nil || n == nil {
		return nil, err
	}
	out := map[string]*ir.Node{}
	for i, k := range n.Fields {
		out[k.String] = codec.Unwrap(n.Values[i])
	}
	return out, nil
}

// field is a value a record holds, nil when it has none by that name.
func field(n *ir.Node, name string) *ir.Node {
	if n == nil {
		return nil
	}
	for i, k := range n.Fields {
		if k.String == name {
			return codec.Unwrap(n.Values[i])
		}
	}
	return nil
}

func str(n *ir.Node, name string) string { return scalar(field(n, name)) }

func scalar(n *ir.Node) string {
	switch {
	case n == nil, n.Type == ir.NullType:
		return ""
	case n.Type == ir.StringType:
		return n.String
	}
	b, err := codec.NodeBytes(n, codec.Tony)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
