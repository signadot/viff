package lp

import (
	"slices"
	"strings"
	"testing"
)

type door struct{ Key, Open bool }

func (s *door) GetKey() bool { was := s.Key; s.Key = true; return !was }
func (s *door) Enter() bool  { was := s.Open; s.Open = true; return !was }

var (
	doors   = About[door, string]("a door")
	hasKey  = Store(doors, func(s *door) *bool { return &s.Key })
	isOpen  = Store(doors, func(s *door) *bool { return &s.Open })
	getKey  = NewStep(doors, World, (*door).GetKey)
	enter   = NewStep(doors, World, (*door).Enter)
	keyHeld = Statement[door]{Name: "the key is held", Holds: func(s door) bool { return s.Key }}
)

func doorModel() Model[door] {
	return Model[door]{
		Name:     "a door",
		Facts:    []AnyFact[door]{hasKey, isOpen},
		Steps:    Steps(getKey, enter),
		Requires: map[string]Statement[door]{"Enter": keyHeld},
	}
}

func notByTest(string) bool { return false }

func set(name string) Event {
	return Event{G: 1, Kind: "set", Name: name, Value: []byte("true"), By: "code"}
}

// Entering is taken where the key may be held: the obligation is met. It is
// taken where it cannot be: the caller did not make true what it owes.
func TestFollowFindsWhatACallerOwes(t *testing.T) {
	m := doorModel()
	r := Explore(m)
	marked := []AnyFact[door]{hasKey, isOpen}
	entering := []Event{{G: 1, Kind: "begin", Name: "Enter"}, set("Open"), {G: 1, Kind: "end", Name: "Enter"}}

	if o := r.Follow(m, marked, append([]Event{set("Key")}, entering...), notByTest); len(o.Findings) != 0 {
		t.Errorf("with the key got first: %v", o.Findings)
	}
	o := r.Follow(m, marked, entering, notByTest)
	if len(o.Findings) != 1 || !strings.Contains(o.Findings[0].Text, "what its caller owes does not hold: the key is held") ||
		!slices.Equal(o.Findings[0].About, []string{"Enter"}) {
		t.Errorf("without the key: %v", o.Findings)
	}

	// Where the code does not mark the key, the model may suppose it got
	// unseen: the run cannot show the caller did not, and nothing is found.
	if o := r.Follow(m, []AnyFact[door]{isOpen}, entering, notByTest); len(o.Findings) != 0 {
		t.Errorf("with the key unmarked: %v", o.Findings)
	}
}

func TestRequiresNamesAStep(t *testing.T) {
	m := doorModel()
	m.Requires = map[string]Statement[door]{"Entre": keyHeld}
	defer func() {
		if recover() == nil {
			t.Error("an obligation owed by the caller of no step went by")
		}
	}()
	Explore(m)
}

func TestPremises(t *testing.T) {
	m := doorModel()
	m.Given = []Statement[door]{{Name: "the door is not forced", Holds: func(s door) bool { return !s.Open || s.Key }}}
	m.Assumes = Steps(Assumed(doors, (*door).GetKey))
	m.Steps = Steps(enter)
	m.Only = []string{"Enter", "GetKey"}
	r := Explore(m)
	want := []string{
		"a door: given, and another concern's to keep true: the door is not forced",
		"a door: supposed of others, whenever they may: GetKey",
		"a door: owed by whoever calls Enter, and shown only where a run takes it (Follow): the key is held",
		"a door: 1 steps not taken, because a Given would not hold after them",
	}
	if !slices.Equal(r.Premises, want) {
		t.Errorf("premises:\n%s\nwant:\n%s", strings.Join(r.Premises, "\n"), strings.Join(want, "\n"))
	}
	m.Only = []string{"Enter"}
	if got := m.Premises(); !strings.HasSuffix(got[len(got)-1], "left out, as what this world cannot bring about: GetKey") {
		t.Errorf("with GetKey left out: %v", got)
	}
}
