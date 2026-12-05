package lp

import (
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
)

// Outcome is how one run of the code, about one thing, stood to the model.
type Outcome struct {
	// Findings are the places the run did what the model does not allow, each
	// worded so that the same thing in forty runs is one finding.
	Findings []Finding
	// Lost counts the steps and changes that could not be compared: after a
	// finding, the run stood somewhere the model cannot be at all.
	Lost int
	// Unmarked counts the steps the model had to take to explain a change the
	// code made outside any step it marks.
	Unmarked map[string]int
	// Windows is, for each step the code took, the facts in the store it wrote
	// in one taking of it, where there was more than one. A crash can fall
	// between two writes, so such a step is not one step under a crash.
	Windows map[string][]string
	// Arranged says the run began from a state a test put there by hand that
	// the model cannot reach.
	Arranged bool
	Steps    int // steps the code took
}

// Finding is one place a run left the model.
type Finding struct {
	About []string // the step, or the facts changed outside any step
	Text  string
}

// Follow sets what the markers reported of one thing beside the model.
//
// A step the code marks, from its Begin to its End, must be that step of the
// model: possible where the run stood, and changing what the code changed. A
// change made outside any step must be explained by one step of the model,
// which is then counted as a step the code does not mark.
//
// marked is the facts the code marks at all: the model has others, which a
// run says nothing about. byTest answers whether a change was made by a test
// arranging a state, as against the code under test.
func (r Result[S]) Follow(m Model[S], marked []AnyFact[S], events []Event, byTest func(by string) bool) Outcome {
	out, _ := r.follow(m, marked, events, byTest)
	return out
}

// follow is Follow, and also answers where the run may stand at its end:
// every state of the model that what was reported leaves possible, with
// whatever the model may suppose done unreported. It is empty where the run
// had left the model.
func (r Result[S]) follow(m Model[S], marked []AnyFact[S], events []Event, byTest func(by string) bool) (Outcome, map[S]bool) {
	steps := m.AllSteps()
	stepNamed := map[string]int{}
	for i, st := range steps {
		stepNamed[st.Name] = i
	}
	factNamed := map[string]AnyFact[S]{}
	for _, f := range m.Facts {
		factNamed[f.Name()] = f
	}
	said := map[int]bool{}
	for i, st := range steps {
		said[i] = slices.Contains(m.Said, st.Name)
	}
	others := map[int]bool{} // the steps the model supposes others take
	for _, st := range m.Assumes {
		if i, ok := stepNamed[st.Name]; ok {
			others[i] = true
		}
	}
	out := Outcome{Unmarked: map[string]int{}, Windows: map[string][]string{}}
	windows := map[string]map[string]bool{}

	obs := m.Init
	looksLike := func(s S) bool {
		for _, f := range marked {
			if !f.Same(&s, &obs) {
				return false
			}
		}
		return true
	}
	quiet := func(a, b S) bool { // a step from a to b that no marker would see
		for _, f := range marked {
			if !f.Same(&a, &b) {
				return false
			}
		}
		return true
	}
	closure := func(c map[S]bool) map[S]bool {
		all := map[S]bool{}
		var queue []S
		for s := range c {
			all[s] = true
			queue = append(queue, s)
		}
		for len(queue) > 0 {
			s := queue[0]
			queue = queue[1:]
			for _, e := range r.next[s] {
				if said[e.step] {
					continue // taken only when marked
				}
				if !all[e.to] && quiet(s, e.to) {
					all[e.to] = true
					queue = append(queue, e.to)
				}
			}
		}
		return all
	}
	resync := func() map[S]bool {
		c := map[S]bool{}
		for _, s := range r.reach {
			if looksLike(s) {
				c[s] = true
			}
		}
		return c
	}
	show := func(e Event) string {
		v := "?"
		if f := factNamed[e.Name]; f != nil {
			var s S
			f.put(&s, e.Value)
			v = fmt.Sprint(f.Value(&s))
		}
		return fmt.Sprintf("%s=%s by %s", e.Name, v, e.By[strings.LastIndex(e.By, "/")+1:])
	}

	type span struct {
		step    string
		changed map[string]bool
	}
	open := map[int64][]*span{}
	opens := 0
	at := map[S]bool{m.Init: true}
	var base map[S]bool // where the run stood before changes held unexplained
	var held []Event
	giveUp := func() {
		if len(held) == 0 {
			return
		}
		var what []string
		for _, e := range held {
			what = append(what, show(e))
		}
		var about []string
		for _, e := range held {
			if !slices.Contains(about, e.Name) {
				about = append(about, e.Name)
			}
		}
		out.Findings = append(out.Findings, Finding{about, "changed outside any step, and no step of the model explains it: " + strings.Join(what, "; ")})
		held, base = nil, nil
		at = resync()
	}

	// A step of another model's, about the same thing: a task's launch, to
	// the firing that asked for it. It is not a step here. What it changed of
	// this model's facts was changed outside any step of this model's, and
	// must be something this model supposes somebody does.
	mine := reflect.TypeFor[S]().String()
	own := make([]Event, 0, len(events))
	for _, e := range events {
		if (e.Kind == "begin" || e.Kind == "end" || e.Kind == "cancel") && e.Of != "" && e.Of != mine {
			continue
		}
		own = append(own, e)
	}
	for _, e := range inOrder(own) {
		switch e.Kind {
		case "begin":
			giveUp()
			open[e.G] = append(open[e.G], &span{step: e.Name, changed: map[string]bool{}})
			opens++
		case "set":
			f := factNamed[e.Name]
			if f == nil {
				continue
			}
			if byTest(e.By) {
				// Put there by hand. Carry on from anywhere the model can be that looks like it.
				held, base = nil, nil
				f.put(&obs, e.Value)
				if at = resync(); len(at) == 0 {
					out.Arranged = true
				}
				continue
			}
			if stack := open[e.G]; len(stack) > 0 {
				sp := stack[len(stack)-1]
				f.put(&obs, e.Value)
				sp.changed[f.Name()] = true
				continue
			}
			// Outside any step. Found as it was last said to be (Fact.Found),
			// nothing changed and there is nothing to explain. Otherwise one
			// step of the model must explain it, or several of the steps the
			// model supposes others take, perhaps together with the changes
			// held before it.
			if was := obs; func() bool { f.put(&was, e.Value); return f.Same(&was, &obs) }() {
				continue
			}
			if len(at) == 0 && base == nil {
				f.put(&obs, e.Value)
				at = resync()
				out.Lost++
				continue
			}
			if base == nil {
				base = closure(at)
			}
			f.put(&obs, e.Value)
			held = append(held, e)
			to, by := map[S]bool{}, map[string]bool{}
			for s := range base {
				if looksLike(s) {
					to[s] = true // back where it was
				}
				for _, ed := range r.next[s] {
					if looksLike(ed.to) {
						to[ed.to] = true
						by[steps[ed.step].Name] = true
					}
				}
			}
			if len(to) == 0 {
				// What others do between two looks of the code is any number
				// of their steps: a task taken in hand and then ended.
				seen := map[S]bool{}
				var queue []S
				for s := range base {
					seen[s] = true
					queue = append(queue, s)
				}
				for len(queue) > 0 {
					s := queue[0]
					queue = queue[1:]
					for _, ed := range r.next[s] {
						if !others[ed.step] || seen[ed.to] {
							continue
						}
						seen[ed.to] = true
						queue = append(queue, ed.to)
						if looksLike(ed.to) {
							to[ed.to] = true
						}
					}
				}
				if len(to) > 0 {
					by["several of others' steps"] = true
				}
			}
			if len(to) > 0 {
				names := make([]string, 0, len(by))
				for n := range by {
					names = append(names, n)
				}
				sort.Strings(names)
				if len(names) > 0 {
					out.Unmarked[strings.Join(names, " or ")]++
				}
				at, held, base = to, nil, nil
			}
		case "gone", "new":
			// A process's memory is lost, or a new one comes to be. Nobody
			// writes those steps; they are the model's Crash and New of it.
			giveUp()
			var alive AnyFact[S]
			for _, f := range m.Facts {
				if f.Kind() == KindAlive && f.Process() != nil && f.Process().Name == e.Name {
					alive = f
				}
			}
			take := func(name string) {
				i, known := stepNamed[name]
				if !known {
					return
				}
				next := map[S]bool{}
				for s := range closure(at) {
					t := s
					steps[i].Do(&t)
					next[t] = true
				}
				at = next
			}
			if e.Kind == "gone" || (alive != nil && !alive.IsZero(&obs)) {
				for _, f := range m.Facts {
					if f.Kind().InMemory() && f.Process().named(e.Name) {
						f.Zero(&obs)
					}
				}
				take("Crash(" + e.Name + ")")
			}
			if e.Kind == "new" {
				if alive != nil {
					alive.assign(&obs, true)
				}
				take("New(" + e.Name + ")")
			}
			for s := range at {
				if !looksLike(s) {
					delete(at, s)
				}
			}
			if len(at) == 0 {
				at = resync()
				out.Lost++
			}
		case "cancel":
			if stack := open[e.G]; len(stack) > 0 {
				open[e.G] = stack[:len(stack)-1]
				opens--
			}
		case "end":
			stack := open[e.G]
			if len(stack) == 0 {
				continue
			}
			sp := stack[len(stack)-1]
			open[e.G] = stack[:len(stack)-1]
			opens--
			out.Steps++
			var stored []string
			for name := range sp.changed {
				if factNamed[name].Kind() == KindStore {
					stored = append(stored, name)
				}
			}
			if len(stored) > 1 {
				if windows[sp.step] == nil {
					windows[sp.step] = map[string]bool{}
				}
				for _, n := range stored {
					windows[sp.step][n] = true
				}
			}
			if len(at) == 0 {
				at = resync()
				out.Lost++
				continue
			}
			i, known := stepNamed[sp.step]
			if !known {
				out.Findings = append(out.Findings, Finding{[]string{sp.step}, sp.step + ": the code takes a step the model does not have"})
				at = resync()
				continue
			}
			// Where the run may have stood when it took the step. What the
			// step's caller owes (Model.Requires) must hold in one of them,
			// and the step is compared only from those where it does: the
			// code of the step is not asked to take it from the others.
			pre := closure(at)
			if req, owed := m.Requires[sp.step]; owed {
				kept := map[S]bool{}
				for s := range pre {
					if req.Holds(s) {
						kept[s] = true
					}
				}
				if len(kept) == 0 {
					out.Findings = append(out.Findings, Finding{[]string{sp.step}, fmt.Sprintf("%s: taken where what its caller owes does not hold: %s", sp.step, req.Name)})
				} else {
					pre = kept
				}
			}
			var could, did []S
			for s := range pre {
				t := s
				if !steps[i].Do(&t) {
					continue
				}
				could = append(could, t)
				same := true
				for _, f := range marked {
					if (sp.changed[f.Name()] || opens == 0) && !f.Same(&t, &obs) {
						same = false
					}
				}
				if same {
					did = append(did, t)
				}
			}
			switch {
			case len(could) == 0:
				out.Findings = append(out.Findings, Finding{[]string{sp.step}, sp.step + ": taken where the model says it cannot be"})
				// Carry on as if it had been taken, where that looks like what the code did.
				taken := map[S]bool{}
				for s := range pre {
					t := s
					steps[i].Do(&t)
					if looksLike(t) {
						taken[t] = true
					}
				}
				if at = taken; len(at) == 0 {
					at = resync()
				}
			case len(did) == 0:
				// Say what differs, against one way the model could have taken it.
				// What the code made of each fact it changed in the step, and
				// what the model's step makes of the facts it changes, from one
				// place the run may have stood.
				var code, model []string
				for _, f := range marked {
					if sp.changed[f.Name()] {
						code = append(code, fmt.Sprintf("%s=%v", f.Name(), f.Value(&obs)))
					}
				}
				for s := range pre {
					t := s
					if steps[i].Do(&t) {
						for _, f := range marked {
							if !f.Same(&s, &t) {
								model = append(model, fmt.Sprintf("%s=%v", f.Name(), f.Value(&t)))
							}
						}
						break
					}
				}
				sort.Strings(code)
				sort.Strings(model)
				out.Findings = append(out.Findings, Finding{[]string{sp.step}, fmt.Sprintf("%s: the code made {%s}; the model's step makes {%s}",
					sp.step, strings.Join(code, ", "), strings.Join(model, ", "))})
				at = resync()
			default:
				at = map[S]bool{}
				for _, t := range did {
					at[t] = true
				}
			}
		}
	}
	giveUp()
	for step, fs := range windows {
		for f := range fs {
			out.Windows[step] = append(out.Windows[step], f)
		}
		sort.Strings(out.Windows[step])
	}
	return out, closure(at)
}

// inOrder puts each step the code took at one place among the events.
//
// A step is one thing in the model and a stretch of code in the program, and
// other goroutines act while the stretch runs: a watcher of the store acts on
// a write before the writer has returned from it. So a step is placed where it
// made its last change, which is when all it does can be seen; one that
// changes nothing marked is placed at its end. A step that was cancelled is
// left out, and what it changed is left as changed outside any step.
func inOrder(events []Event) []Event {
	type span struct{ begin, last, end int }
	at := make([]int, len(events)) // where each event is placed: an index into events
	drop := make([]bool, len(events))
	open := map[int64][]*span{}
	inside := map[int]*span{}
	for i, e := range events {
		at[i] = i
		switch e.Kind {
		case "begin":
			sp := &span{begin: i, last: -1}
			open[e.G] = append(open[e.G], sp)
			inside[i] = sp
		case "set":
			if st := open[e.G]; len(st) > 0 {
				st[len(st)-1].last = i
				inside[i] = st[len(st)-1]
			}
		case "end", "cancel":
			st := open[e.G]
			if len(st) == 0 {
				drop[i] = true
				continue
			}
			sp := st[len(st)-1]
			open[e.G] = st[:len(st)-1]
			sp.end = i
			inside[i] = sp
			if e.Kind == "cancel" {
				sp.end = -1
			}
		}
	}
	// A step that never ended, with nothing after it that is not inside
	// such a step too: the recording stopped there (EndTest), and what was
	// seen of the step is part of a step and compared with nothing. One that
	// never ended and was followed by something is a step cut short, by a
	// crash say, and what it had changed by then stands.
	cut := len(events)
	for cut > 0 {
		sp, in := inside[cut-1]
		if !in || sp.end != 0 {
			break
		}
		cut--
	}
	for i, sp := range inside {
		switch {
		case sp.end < 0: // cancelled: its changes stand loose, its begin and cancel go
			drop[i] = events[i].Kind != "set"
		case sp.end == 0 && sp.begin >= cut: // the recording stopped inside it
			drop[i] = true
		case sp.end == 0: // never ended: the run was cut short inside it
			drop[i] = events[i].Kind != "set"
		case sp.last >= 0:
			at[i] = sp.last
		default:
			at[i] = sp.end
		}
	}
	idx := make([]int, 0, len(events))
	for i := range events {
		if !drop[i] {
			idx = append(idx, i)
		}
	}
	sort.SliceStable(idx, func(a, b int) bool { return at[idx[a]] < at[idx[b]] })
	out := make([]Event, len(idx))
	for i, j := range idx {
		out[i] = events[j]
		if _, in := inside[j]; in && events[j].Kind == "set" && !drop[j] {
			if sp := inside[j]; sp.end > 0 {
				out[i].G = -int64(sp.begin) - 1 // its step's own, now that the step stands alone
			}
		}
		if sp, in := inside[j]; in && events[j].Kind != "set" && sp.end > 0 {
			out[i].G = -int64(sp.begin) - 1
		}
	}
	return out
}
