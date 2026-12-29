// Package argocd reflects the applications of Argo CD projects.
//
//	argocd.<project>.app.<namespace>.<name>
//
// THE PROJECT IS THE SLICE, a level of the address, so two of these over two projects are
// disjoint by comparing places. The namespace is a level too, because an application's name is
// unique only within one where Argo CD runs applications in any namespace.
//
// It reads and never acts. A sync or a rollback cannot be taken back, so it is a task's, behind
// a gate (docs/io.md).
package argocd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"go.viff.dev/viff/pkg/entity"
	viffio "go.viff.dev/viff/pkg/io"
)

// Root is the slice an Argo CD source writes unless told another.
const Root = "argocd"

// Config is what an Argo CD source is built from.
type Config struct {
	URL      string   // the Argo CD server, e.g. https://argocd.example.com
	Token    string   // an API token, sent as a bearer
	Projects []string // the AppProjects to reflect; required
	Root     string   // the slice written; empty is Root
	HTTP     *http.Client
}

// ArgoCD is the Source.
type ArgoCD struct {
	api      *api
	root     string
	projects []string

	mu   sync.Mutex                 // held over a pass, since each is compared with the one before it
	seen map[string]map[string]bool // the applications last read in each project, as object names them
}

// object is an application as Argo CD's policy names it within its project: by its name alone where
// it stands beside Argo CD, and by its namespace too where it does not. An Argo CD that does not say
// where it stands has none anywhere else.
func (it app) object() string {
	if own := it.Status.ControllerNamespace; own == "" || own == it.Metadata.Namespace {
		return it.Metadata.Name
	}
	return it.Metadata.Namespace + "/" + it.Metadata.Name
}

var (
	_ viffio.Source = (*ArgoCD)(nil)
	_ viffio.Owner  = (*ArgoCD)(nil)
)

// New builds the source and checks that the token may read every application of every project, so
// a wrong one is a program that does not start.
func New(ctx context.Context, cfg Config) (*ArgoCD, error) {
	if cfg.Token == "" {
		return nil, errors.New("argocd: an API token is required")
	}
	projects, err := named(cfg.Projects)
	if err != nil {
		return nil, err
	}
	api, err := newAPI(cfg.URL, cfg.Token, cfg.HTTP)
	if err != nil {
		return nil, err
	}
	a := &ArgoCD{api: api, root: cfg.Root, projects: projects, seen: map[string]map[string]bool{}}
	if a.root == "" {
		a.root = Root
	}
	for _, p := range a.projects {
		if err := a.mayRead(ctx, p); err != nil {
			return nil, err
		}
	}
	return a, nil
}

// Root is the owned slice.
func (a *ArgoCD) Root() string { return a.root }

// Projects is the projects reflected, sorted.
func (a *ArgoCD) Projects() []string { return slices.Clone(a.projects) }

// Owns claims each project's place.
func (a *ArgoCD) Owns() []viffio.Own {
	var out []viffio.Own
	for _, p := range a.projects {
		out = append(out, viffio.Own{At: viffio.ClaimAt(a.root, p)})
	}
	return out
}

// Reflect reads the projects ref names: all of them for a zero ref.
func (a *ArgoCD) Reflect(ctx context.Context, ref entity.Ref) (viffio.Reflection, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var rn viffio.Reflection
	for _, p := range a.targets(ref) {
		// ASKED ON EVERY PASS, AND BEFORE THE LIST. Argo CD leaves an application the token may
		// not read out of the list and says nothing, so a token somebody narrowed would answer
		// as a project whose applications were deleted.
		if err := a.mayRead(ctx, p); err != nil {
			return viffio.Reflection{}, err
		}
		var list struct {
			Items []app `json:"items"`
		}
		if err := a.api.get(ctx, "/api/v1/applications", url.Values{"projects": {p}}, &list); err != nil {
			return viffio.Reflection{}, err
		}
		have := map[string]bool{}
		for _, it := range list.Items {
			// Argo CD reads an application that names no project as one of `default`.
			if of := cmp.Or(it.Spec.Project, "default"); of != p {
				return viffio.Reflection{}, fmt.Errorf("argocd: asked for project %q and was answered application %q of %q",
					p, it.Metadata.Name, of)
			}
			have[it.object()] = true
			rn.Add(entity.RefAt(a.root, p, "app", it.Metadata.Namespace, it.Metadata.Name), a.payload(p, it))
		}
		if err := a.gone(ctx, p, have); err != nil {
			return viffio.Reflection{}, err
		}
		rn.Covers = append(rn.Covers, viffio.Cover(a.root, p, "app", "*", "*"))
	}
	return rn, nil
}

// gone checks each application the last pass read and this one did not. mayRead asks about the
// whole project, and a policy that allows the whole and denies one application answers yes to that
// and hides the one, so it is asked about by its name before it is let go.
//
// What it cannot see is an application hidden while no iod ran: the first pass has no last one.
func (a *ArgoCD) gone(ctx context.Context, project string, have map[string]bool) error {
	last, passed := a.seen[project]
	for object := range last {
		if have[object] {
			continue
		}
		ok, err := a.can(ctx, project, object)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("argocd: this token may no longer read application %q of project %q: it is "+
				"hidden, and would read as deleted", object, project)
		}
		delete(last, object) // so that a pass cut short by many deletions is not begun again
	}
	if !passed {
		log.Printf("argocd: project %q has %d applications", project, len(have))
	}
	a.seen[project] = have
	return nil
}

// mayRead is nil where the token may read the applications of project as a whole.
func (a *ArgoCD) mayRead(ctx context.Context, project string) error {
	ok, err := a.can(ctx, project, "*")
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("argocd: this token may not read every application of project %q: grant it "+
			"`applications, get, %s/*, allow`. Argo CD hides the rest without saying so, and they "+
			"would read as deleted", project, project)
	}
	return nil
}

// can asks Argo CD whether the token may read an application of project.
func (a *ArgoCD) can(ctx context.Context, project, object string) (bool, error) {
	var can struct {
		Value string `json:"value"`
	}
	path := "/api/v1/account/can-i/applications/get/" + url.PathEscape(project) + "/" + object
	err := a.api.get(ctx, path, nil, &can)
	return can.Value == "yes", err
}

// named reads the projects a source was configured with: trimmed, sorted, each once. None is
// refused: a source that reflects nothing would install, claim nothing and never write.
func named(projects []string) ([]string, error) {
	var out []string
	for _, p := range projects {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		if p == "*" {
			return nil, errors.New("argocd: name each project; `*` is not one")
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, errors.New("argocd: name at least one project to reflect")
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// targets reads ref as "which projects": all of them where it names no place of this source's, the
// one it stands under, and none for a project this source does not reflect. None makes a
// reflection with no covers, which tombstones nothing.
func (a *ArgoCD) targets(ref entity.Ref) []string {
	segs := ref.Segs()
	if len(segs) < 2 || segs[0] != a.root {
		return a.projects
	}
	if slices.Contains(a.projects, segs[1]) {
		return segs[1:2]
	}
	return nil
}

type source struct {
	RepoURL        string `json:"repoURL"`
	Path           string `json:"path"`
	Chart          string `json:"chart"`
	TargetRevision string `json:"targetRevision"`
}

type deploy struct {
	ID         int64    `json:"id"`
	Revision   string   `json:"revision"`
	Revisions  []string `json:"revisions"`
	DeployedAt string   `json:"deployedAt"`
}

// app is the part of an Application a rule reads.
type app struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		Project     string   `json:"project"`
		Source      *source  `json:"source"`
		Sources     []source `json:"sources"`
		Destination struct {
			Server    string `json:"server"`
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"destination"`
	} `json:"spec"`
	Status struct {
		ControllerNamespace string `json:"controllerNamespace"`
		Sync                struct {
			Status    string   `json:"status"`
			Revision  string   `json:"revision"`
			Revisions []string `json:"revisions"`
		} `json:"sync"`
		Health struct {
			Status string `json:"status"`
		} `json:"health"`
		OperationState *struct {
			Phase      string `json:"phase"`
			StartedAt  string `json:"startedAt"`
			FinishedAt string `json:"finishedAt"`
		} `json:"operationState"`
		Conditions []struct {
			Type string `json:"type"`
		} `json:"conditions"`
		History []deploy `json:"history"`
		Summary struct {
			Images []string `json:"images"`
		} `json:"summary"`
	} `json:"status"`
}

// payload is an application as a charter reads it: references, states and times.
//
// The message of an operation is left out: it quotes the error of a command, which may hold what
// the command was given, and whoever reads the store may have no access to Argo CD. `reconciledAt`
// is left out too: Argo CD moves it every few minutes on an application nothing happened to, and
// each move would be a change every rule over the application is asked about.
func (a *ArgoCD) payload(project string, it app) entity.Obj {
	st := it.Status
	p := entity.Obj{
		"project": project, "name": it.Metadata.Name, "namespace": it.Metadata.Namespace,
		"url": a.api.base + "/applications/" + url.PathEscape(it.Metadata.Namespace) + "/" + url.PathEscape(it.Metadata.Name),
	}
	put(p, "sync", st.Sync.Status)
	put(p, "health", st.Health.Status)
	put(p, "revision", revision(st.Sync.Revision, st.Sync.Revisions))
	put(p, "destServer", it.Spec.Destination.Server)
	put(p, "destName", it.Spec.Destination.Name)
	put(p, "destNamespace", it.Spec.Destination.Namespace)
	srcs := it.Spec.Sources
	if len(srcs) == 0 && it.Spec.Source != nil {
		srcs = []source{*it.Spec.Source}
	}
	var repos []string
	for _, s := range srcs {
		repos = append(repos, bare(s.RepoURL))
	}
	putSet(p, "repos", repos)
	if len(srcs) == 1 { // with several, which one a path belongs to is not a field's to say
		put(p, "path", srcs[0].Path)
		put(p, "chart", srcs[0].Chart)
		put(p, "targetRevision", srcs[0].TargetRevision)
	}
	if op := st.OperationState; op != nil {
		put(p, "operation", op.Phase)
		put(p, "operationStartedAt", op.StartedAt)
		put(p, "operationFinishedAt", op.FinishedAt)
	}
	var conds []string
	for _, c := range st.Conditions {
		conds = append(conds, c.Type)
	}
	putSet(p, "conditions", conds)
	putSet(p, "images", st.Summary.Images)

	// The last deploy and the one before it, by the history id a rollback names.
	h := slices.Clone(st.History)
	slices.SortFunc(h, func(x, y deploy) int { return cmp.Compare(y.ID, x.ID) })
	for i, field := range []string{"deployed", "previous"} {
		if i < len(h) {
			d := map[string]any{"id": h[i].ID, "at": h[i].DeployedAt}
			if r := revision(h[i].Revision, h[i].Revisions); r != "" {
				d["revision"] = r
			}
			p[field] = d
		}
	}
	return p
}

// revision is what stands: one source's revision, or several sources' in their order.
func revision(one string, many []string) string {
	if one != "" {
		return one
	}
	return strings.Join(many, ",")
}

// bare is a repository's address without a credential somebody wrote into it.
func bare(repo string) string {
	u, err := url.Parse(repo)
	if err != nil {
		if strings.Contains(repo, "://") {
			return "" // not to be read, so what it holds is not to be said
		}
		return repo // git@host:path
	}
	if u.User == nil || u.Scheme == "ssh" && !strings.Contains(u.User.String(), ":") {
		return repo
	}
	u.User = nil
	return u.String()
}

// Webhook receives what Argo CD's notifications post (docs/reference/iod.md, argocd).
//
// Argo CD cannot sign a body, so what is checked is a bearer: a fixed header its notification
// service is configured with. That is enough for a hint, which chooses nothing but when to look.
func (a *ArgoCD) Webhook(secret string, hint viffio.Hinter) http.Handler {
	return deliveries(secret, func(ctx context.Context, project string) {
		if hint == nil {
			return
		}
		// A hint that names too much costs a pass, and one that names nothing costs a missed change.
		if slices.Contains(a.projects, project) {
			hint(ctx, entity.RefAt(a.root, project))
			return
		}
		hint(ctx)
	})
}

// put sets a field that has a value. An absent one is left out, so a rule can match on it being
// there.
func put(p entity.Obj, field, value string) {
	if value != "" {
		p[field] = value
	}
}

// putSet sets a field holding a set of names: sorted, each once, so that the same set read again
// in another order is not a change.
func putSet(p entity.Obj, field string, values []string) {
	s := slices.Clone(values)
	slices.Sort(s)
	if s = slices.Compact(s); len(s) > 0 && s[0] == "" {
		s = s[1:]
	}
	if len(s) > 0 {
		p[field] = s
	}
}
