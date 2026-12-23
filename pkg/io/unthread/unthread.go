// Package unthread reflects the conversations of Unthread projects — support tickets — into the
// `unthread:*` slice of the entity-viff: that a ticket exists, where its triage thread is, what
// state it is in and since when.
//
// It is a deployed source like Linear's: a program holding an API key, serving the two routes
// pkg/io/iod serves, with viff dialling it and converging its answers.
//
// NO TEXT OF A TICKET IS REFLECTED, and that is this package's to guarantee. A ticket holds a
// customer's words, and the store is read more widely than the support tool is. So a node holds
// references, state and times: no title, no summary, no message, no name of a customer or a
// person. Two things hold it: the request selects the fields a node is made of, and the answer is
// decoded into a struct of those fields and nothing else (conversation, message), so what Unthread
// adds unasked — a title to one, a message's content to the other — is dropped where
// it arrives. What it does trust Unthread for is that an id, a status or a source holds one: those
// are reflected as they came. No error carries an answer's body either (list).
//
// THE PROJECT IS THE SLICE, and it is a LEVEL OF THE ADDRESS under a name the operator chose:
//
//	unthread.testing.conversation."190"
//
// The name is the operator's because a project's id is a uuid, which nobody writes a rule
// against, and its title is anybody's to change in Unthread.
package unthread

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/entity"
	viffio "go.viff.dev/viff/pkg/io"
)

// Root is the entity slice an Unthread source owns and is the single writer of.
const Root = "unthread"

// Defaults for one project's read. DefaultPageSize is the most Unthread documents.
const (
	DefaultPageSize = 100
	DefaultClosed   = 50
	DefaultMaxOpen  = 2000
	DefaultReread   = time.Hour
)

// conversationKind is the level a project's conversations stand under.
const conversationKind = "conversation"

// closedStatus is the one status this source knows by name. Every other word, one Unthread adds
// later included, is a ticket that is not closed.
const closedStatus = "closed"

// Project is one Unthread project to reflect: its uuid, under the name its nodes stand at.
type Project struct {
	Name string
	ID   string
}

// plainWord is what a project's name may be: a segment of every address, spelled bare in a
// charter's path and in a reference.
var plainWord = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

// uuid is the shape of a project's id, so a flag mistyped into something else says so itself.
var uuid = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// ParseProject reads `<name>=<uuid>`.
func ParseProject(spec string) (Project, error) {
	name, id, ok := strings.Cut(spec, "=")
	name, id = strings.TrimSpace(name), strings.ToLower(strings.TrimSpace(id))
	if !ok || !uuid.MatchString(id) {
		return Project{}, fmt.Errorf("-project %q: want <name>=<uuid>", spec)
	}
	if !plainWord.MatchString(name) {
		return Project{}, fmt.Errorf("-project %q: the name %q is one plain word (a letter, then "+
			"letters, digits, - and _), since it is a segment of every address", spec, name)
	}
	return Project{Name: name, ID: id}, nil
}

// Config is what an Unthread source is built from.
type Config struct {
	// Key is the X-Api-Key header. This source only reads with it.
	Key string
	// Projects are the projects to reflect, at least one. There is no "every project the key can
	// see": a key with a wider reach must not start reflecting customers' tickets because a flag
	// was left out.
	Projects []Project
	// Closed is how many closed conversations each project keeps, the most recently closed first,
	// and MaxOpen how many that are not closed one may have before it is refused (0 → the
	// defaults). Exceeding MaxOpen is an ERROR rather than a truncation — see api.readOpen.
	Closed, MaxOpen int
	// Reread is the longest a ticket's messages are answered for from memory (0 → the default) —
	// see messageCache.
	Reread time.Duration
	// PageSize is the conversations, or messages, asked for at once (0 → the default).
	PageSize int

	// Root is the slice this source writes, empty meaning the package's Root.
	Root string

	// Base overrides the API's root (a test server). HTTPClient overrides the transport.
	Base       string
	HTTPClient *http.Client
}

// Unthread is the Source.
type Unthread struct {
	api      *api
	root     string
	projects []Project
	closed   int
	maxOpen  int
	messages *messageCache
}

var _ viffio.Source = (*Unthread)(nil)

// New builds an Unthread source and reads the conversations of each project once.
//
// That read is the startup check: a revoked key, a mistyped uuid or a project past MaxOpen is a
// program that does not start, in front of whoever just deployed it, rather than a source that
// installs clean and fails once a minute. The messages are left to the first pass: that is a call
// for each open ticket, and one of many that fails is no reason not to start.
func New(ctx context.Context, cfg Config) (*Unthread, error) {
	key := strings.TrimSpace(cfg.Key)
	if key == "" {
		return nil, errors.New("unthread: an API key is required")
	}
	if cfg.Closed < 0 || cfg.MaxOpen < 0 || cfg.PageSize < 0 || cfg.Reread < 0 {
		return nil, errors.New("unthread: the closed window, the open cap, the page size and the reread are not negative")
	}
	u := &Unthread{root: cfg.Root, closed: cfg.Closed, maxOpen: cfg.MaxOpen}
	if u.root == "" {
		u.root = Root
	}
	if strings.ContainsAny(u.root, ":/.") {
		return nil, fmt.Errorf("unthread: root %q may not contain : / or . — it is the first "+
			"segment of every address this source writes", u.root)
	}
	if u.closed == 0 {
		u.closed = DefaultClosed
	}
	if u.maxOpen == 0 {
		u.maxOpen = DefaultMaxOpen
	}
	reread := cfg.Reread
	if reread == 0 {
		reread = DefaultReread
	}
	u.messages = newMessageCache(reread)
	pageSize := cfg.PageSize
	if pageSize == 0 {
		pageSize = DefaultPageSize
	}
	if len(cfg.Projects) == 0 {
		return nil, errors.New("unthread: name at least one project to reflect")
	}
	names, ids := map[string]bool{}, map[string]string{}
	for _, p := range cfg.Projects {
		// Read again here, so a Config built by hand is held to what the flag is.
		p, err := ParseProject(p.Name + "=" + p.ID)
		if err != nil {
			return nil, fmt.Errorf("unthread: %w", err)
		}
		if names[p.Name] {
			return nil, fmt.Errorf("unthread: two projects are named %q: their tickets would "+
				"stand at one place", p.Name)
		}
		if other, ok := ids[p.ID]; ok {
			return nil, fmt.Errorf("unthread: %q and %q are the same project", other, p.Name)
		}
		names[p.Name], ids[p.ID] = true, p.Name
		u.projects = append(u.projects, p)
	}
	u.api = newAPI(key, cfg.Base, cfg.HTTPClient, pageSize)
	for _, p := range u.projects {
		if _, _, err := u.readLists(ctx, p); err != nil {
			return nil, fmt.Errorf("unthread: project %s: %w", p.Name, err)
		}
	}
	return u, nil
}

// Root is the owned slice.
func (u *Unthread) Root() string { return u.root }

// Projects is the names of the projects this source reflects, in the order they were given.
func (u *Unthread) Projects() []string {
	out := make([]string, len(u.projects))
	for i, p := range u.projects {
		out[i] = p.Name
	}
	return out
}

// Owns is the ownership claim an install proves disjointness with: one place per project.
func (u *Unthread) Owns() []viffio.Own {
	out := make([]viffio.Own, 0, len(u.projects))
	for _, p := range u.projects {
		out = append(out, viffio.Own{At: viffio.ClaimAt(u.root, p.Name)})
	}
	return out
}

// ConversationRef is the ref of one conversation, under its project and keyed by the number
// people say ("#190").
func (u *Unthread) ConversationRef(project string, number int) entity.Ref {
	return entity.RefAt(u.root, project, conversationKind, strconv.Itoa(number))
}

// Reflect reads the projects and returns what `unthread:*` should hold. A zero ref reads every
// project (the full pass); a ref under one project reads that project.
func (u *Unthread) Reflect(ctx context.Context, ref entity.Ref) (viffio.Reflection, error) {
	var out viffio.Reflection
	for _, p := range u.targets(ref) {
		cs, err := u.readProject(ctx, p)
		if err != nil {
			return viffio.Reflection{}, fmt.Errorf("unthread reflect %s: %w", p.Name, err)
		}
		out.Covers = append(out.Covers, u.covers(p)...)
		for _, c := range cs {
			out.Add(u.ConversationRef(p.Name, c.Number), payload(p.Name, c))
		}
	}
	return out, nil
}

// targets reads a ref as "which projects": all of them for a ref that names none, else the one
// it is under, and none at all for a project this source does not reflect — an empty reflection
// with no covers, which claims nothing and so tombstones nothing.
func (u *Unthread) targets(ref entity.Ref) []Project {
	segs := ref.Segs()
	if len(segs) < 2 || segs[0] != u.root {
		return u.projects
	}
	for _, p := range u.projects {
		if p.Name == segs[1] {
			return []Project{p}
		}
	}
	return nil
}

// covers is the GitHub source's two halves: what is not closed, covered complete, and what is
// closed, covered as a window. A ticket that closes moves from the first to the second in one
// pass, so a rule sees `status: closed` and not a tombstone.
//
// THE OPEN HALF IS `!not closed`, not a list of the statuses there are, so a ticket in one
// Unthread adds later is under it rather than under neither and standing forever.
func (u *Unthread) covers(p Project) []entity.Pattern {
	half := func(status *ir.Node) entity.Pattern {
		c := viffio.Cover(u.root, p.Name, conversationKind, "*")
		c.Predicate = entity.Obj{"status": status}.Payload()
		return c
	}
	return []entity.Pattern{
		half(ir.FromString(closedStatus).WithTag("!not")),
		half(ir.FromString(closedStatus)),
	}
}

// readProject reads a project's conversations, and for those that are open what their messages
// say. The messages are read last, and of the open half alone, so what they say goes from the node
// in the change that says it closed.
func (u *Unthread) readProject(ctx context.Context, p Project) ([]conversation, error) {
	open, closed, err := u.readLists(ctx, p)
	if err != nil {
		return nil, err
	}
	if err := u.addFacts(ctx, p.ID, open); err != nil {
		return nil, err
	}
	return append(open, closed...), nil
}

// readLists reads one project's two halves, one row per conversation.
//
// The open half is read FIRST and the closed one wins, so a ticket that closes between the two
// reads, and is in both, is answered as closed. One that reopens between them is in neither and
// is tombstoned for one pass, as the GitHub source's is.
//
// A PROJECT WITH NO CONVERSATION OF ANY STATUS IS AN ERROR. Unthread answers a uuid it does not
// know with 200 and an empty list, so an empty project is what a wrong uuid looks like, and an
// empty answer under a complete cover tombstones every node.
func (u *Unthread) readLists(ctx context.Context, p Project) (open, closed []conversation, err error) {
	all, err := u.api.readOpen(ctx, p.ID, u.maxOpen)
	if err != nil {
		return nil, nil, fmt.Errorf("the open conversations: %w", err)
	}
	closed, err = u.api.readClosed(ctx, p.ID, u.closed)
	if err != nil {
		return nil, nil, fmt.Errorf("the closed conversations: %w", err)
	}
	if len(all)+len(closed) == 0 {
		return nil, nil, fmt.Errorf("unthread has no conversation in project %s, which is also what "+
			"it answers for a project it does not know", p.ID)
	}
	settled := make(map[int]bool, len(closed))
	for _, c := range closed {
		settled[c.Number] = true
	}
	for _, c := range all {
		if !settled[c.Number] {
			open = append(open, c)
		}
	}
	return open, closed, nil
}

// payload is what a charter reads a conversation as. A field Unthread has no value for is absent.
//
// `status` with `statusAt` is what says who wrote last: a staff answer moves a ticket to
// `in_progress`, a customer's message moves it back to `open`. `respondedAt` is the FIRST staff
// answer and never moves after it, and `closedAt` stays on a ticket that was reopened, so a rule
// reads `status` for either question.
//
// `latestMessageAt` is the message Unthread calls the latest, which can be a deleted one.
// `standingMessageAt` is the newest that is not, and `standingMessageExternal` is of that same
// message, so the two are read together. It is Unthread's own mark and not a word for who wrote,
// since what makes a message external is Unthread's to say.
//
// `lastActivityAt` and `updatedAt` are left out on purpose: the first moves when viff's own bot
// posts in the triage thread, so with it every question viff asks would change the node and wake
// the rules that watch it.
func payload(project string, c conversation) entity.Obj {
	p := entity.Obj{
		"project": project,
		"id":      c.ID,
		"number":  c.Number,
		"status":  c.Status,
	}
	if c.Priority != nil {
		p["priority"] = *c.Priority
	}
	for k, v := range map[string]string{
		"assignee": c.AssignedToUserID, "customer": c.CustomerID, "source": c.SourceType,
		"createdAt": c.CreatedAt, "closedAt": c.ClosedAt, "respondedAt": c.RespondedAt,
		"statusAt": c.StatusUpdatedAt, "latestMessageAt": c.LatestMessage.Timestamp,
		"messageDeletedAt": c.facts.DeletedAt, "standingMessageAt": c.facts.StandingAt,
	} {
		if v != "" {
			p[k] = v
		}
	}
	if x := c.facts.StandingExternal; x != nil {
		p["standingMessageExternal"] = *x
	}
	if t := c.triage(); t != nil {
		p["triage"] = entity.Obj{"channel": t.ChannelID, "ts": t.TS}.Payload()
	}
	return p
}
