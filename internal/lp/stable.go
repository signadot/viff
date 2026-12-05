package lp

// Unstable is one way a condition stops holding by another's hand: a step
// somebody else may take, from a state where the condition held to one where
// it does not.
type Unstable[S any] struct {
	Step     string
	From, To S
}

// Stable asks whether a condition a caller relies on after it was true can
// be made false by anybody else: by one of the steps in others, taken from
// any state the model reaches where the condition holds. It answers each
// step that can, with the first state it was seen from.
//
// A condition that is stable may be relied on from the moment it is seen
// until the caller itself changes it. One that is not is a hint: whoever
// acts on it must look again where the act is made.
func (r Result[S]) Stable(cond func(S) bool, others []*Step[S]) []Unstable[S] {
	var out []Unstable[S]
	seen := map[string]bool{}
	for _, s := range r.reach {
		if !cond(s) {
			continue
		}
		for _, st := range others {
			if seen[st.Name] {
				continue
			}
			t := s
			if st.Do(&t) && !cond(t) {
				seen[st.Name] = true
				out = append(out, Unstable[S]{Step: st.Name, From: s, To: t})
			}
		}
	}
	return out
}
