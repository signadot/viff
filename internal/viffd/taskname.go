package viffd

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// A task a rule starts has an id that ends in its firing, `review@demo.pr.2@12.4480`, so two
// firings down in the same hook have two tasks. Nobody types the firing. A task is named by
// its id without it, `review@demo.pr.2`: the chain and the subject, which is what a person
// knows. The whole id is still an id, and names that task alone.

// taskNamed is the id of the task a name names in a store's view.
//
// A name that is a task's id names that task. Otherwise it names the tasks whose ids are the
// name and a firing: the one that is live; where none is live, the one of the latest firing;
// where several are live, none, and the error lists them. A name that names nothing is returned
// as it came, for whoever looks it up to say there is no such task.
func taskNamed(store entity.Store, name string) (string, error) {
	if _, found, _ := store.Get(mirror.Ref(name)); found {
		return name, nil
	}
	type run struct {
		id   string
		n, m int64
	}
	var live, ended []run
	for _, ent := range taskRows(store) {
		id := ent.Ref.Name()
		firing, ok := strings.CutPrefix(id, name+"@")
		if !ok {
			continue
		}
		n, m, ok := firingOf(firing)
		if !ok {
			continue
		}
		if task.LiveStatus(entity.Str(ent.Payload, "status")) {
			live = append(live, run{id, n, m})
		} else {
			ended = append(ended, run{id, n, m})
		}
	}
	latest := func(rs []run) string {
		sort.Slice(rs, func(i, j int) bool {
			if rs[i].n != rs[j].n {
				return rs[i].n < rs[j].n
			}
			return rs[i].m < rs[j].m
		})
		return rs[len(rs)-1].id
	}
	switch {
	case len(live) == 1:
		return live[0].id, nil
	case len(live) > 1:
		latest(live)
		ids := make([]string, len(live))
		for i, r := range live {
			ids[i] = r.id
		}
		return "", fmt.Errorf("%q names %d live tasks, one a firing: %s — name one by its whole id",
			name, len(live), strings.Join(ids, ", "))
	case len(ended) > 0:
		return latest(ended), nil
	}
	return name, nil
}

// firingOf reads the end of a task's id that names its firing: the rule's revision and the
// commit it matched at.
func firingOf(s string) (n, m int64, ok bool) {
	a, b, cut := strings.Cut(s, ".")
	if !cut {
		return 0, 0, false
	}
	n, errN := strconv.ParseInt(a, 10, 64)
	m, errM := strconv.ParseInt(b, 10, 64)
	return n, m, errN == nil && errM == nil && n >= 0 && m >= 0
}

// taskOfRequest is the id of the task a request names, in the request's view; false means
// refused, having written the response.
func (s *Server) taskOfRequest(w http.ResponseWriter, r *http.Request, name string) (string, bool) {
	id, err := taskNamed(s.scopedStore(r), name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return "", false
	}
	return id, true
}

// byTaskName is a handler of a route on one task, /tasks/{id}, taking the task by its name.
func (s *Server) byTaskName(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := s.taskOfRequest(w, r, r.PathValue("id"))
		if !ok {
			return
		}
		r.SetPathValue("id", id)
		h(w, r)
	}
}
