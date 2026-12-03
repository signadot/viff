package lp

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Premises is what is found of the model rests on and does not show, one
// line each: what it takes as given, what it supposes others do, what the
// callers of its steps owe, and the steps left out. A statement found to
// hold holds where these do, and is not shown anywhere else.
//
// Each check says its own as well: Explore how many steps a Given ruled
// out, JoinEach what its places stand for, a Driver what it supposes of the
// code it drives. Whoever reports a verdict reports these beside it.
func (m Model[S]) Premises() []string {
	out := m.givenPremises()
	out = append(out, m.assumedPremises(func(*Step[S]) bool { return true })...)
	out = append(out, m.owedPremises()...)
	return append(out, m.onlyPremises()...)
}

func (m Model[S]) givenPremises() []string {
	var out []string
	for _, g := range m.Given {
		out = append(out, m.Name+": given, and another concern's to keep true: "+g.Name)
	}
	return out
}

// assumedPremises is the assumed steps that are taken as they are, of those
// still supposed: what this concern supposes others may do, and is not
// checked against what anybody does.
func (m Model[S]) assumedPremises(supposed func(*Step[S]) bool) []string {
	by := map[string][]string{}
	for _, st := range m.Assumes {
		if !supposed(st) {
			continue
		}
		who := "others"
		if st.from != nil {
			who = st.from.What
		}
		by[who] = append(by[who], st.Name)
	}
	var out []string
	for _, who := range slices.Sorted(maps.Keys(by)) {
		out = append(out, fmt.Sprintf("%s: supposed of %s, whenever they may: %s", m.Name, who, strings.Join(by[who], ", ")))
	}
	return out
}

func (m Model[S]) owedPremises() []string {
	var out []string
	for _, step := range slices.Sorted(maps.Keys(m.Requires)) {
		out = append(out, fmt.Sprintf("%s: owed by whoever calls %s, and shown only where a run takes it (Follow): %s", m.Name, step, m.Requires[step].Name))
	}
	return out
}

func (m Model[S]) onlyPremises() []string {
	if m.Only == nil {
		return nil
	}
	all := m
	all.Only = nil
	var left []string
	for _, st := range all.AllSteps() {
		if !slices.Contains(m.Only, st.Name) {
			left = append(left, st.Name)
		}
	}
	if len(left) == 0 {
		return nil
	}
	return []string{m.Name + ": left out, as what this world cannot bring about: " + strings.Join(left, ", ")}
}

// checkRequires panics where the model says something is owed by the caller
// of a step it does not have: a misspelt name would otherwise be an
// obligation nobody is held to.
func (m Model[S]) checkRequires() {
	for name := range m.Requires {
		has := m.Creates != nil && m.Creates.Name == name
		for _, st := range append(append([]*Step[S]{}, m.Steps...), m.Assumes...) {
			has = has || st.Name == name
		}
		if !has {
			panic(fmt.Sprintf("lp: %s: Requires names %s, which is no step of it", m.Name, name))
		}
	}
}
