// Package rule is the rules instrumented code keeps so that it can be read
// without running it, and the report of a place where one is not kept.
//
// The rules exist so that every call into lp can be tied to a declared fact
// or step by looking at the call alone. Where one is broken the reading does
// not guess: the stage that meets the breach reports it, and what it could
// not read is left out of what follows.
package rule

import (
	"fmt"
	"go/token"
)

// Rule is one of the rules, numbered as in STATIC.md section 3.
type Rule int

const (
	// DeclaredOnce: a fact, step, process or places is a package-level
	// variable set once by one lp constructor and never copied.
	DeclaredOnce Rule = 1
	// CalledDirectly: a marker is called on the declared variable itself,
	// not on a copy, a parameter or a field.
	CalledDirectly Rule = 2
	// OneField: a fact's accessor returns the address of one field of the
	// model's state.
	OneField Rule = 3
	// SpanLocal: a span is ended or cancelled in the function that began
	// it, and can be traced there to its Begin.
	SpanLocal Rule = 4
	// SpanEnds: every path from a Begin reaches an End or a Cancel of it.
	SpanEnds Rule = 5
	// BindNamed: lp.Bind names a declared fact and a named function.
	BindNamed Rule = 7
)

func (r Rule) String() string {
	switch r {
	case DeclaredOnce:
		return "a declaration is one package-level variable set by one lp constructor"
	case CalledDirectly:
		return "a marker is called on the declared variable itself"
	case OneField:
		return "a fact's accessor is the address of one field"
	case SpanLocal:
		return "a span is ended where it was begun"
	case SpanEnds:
		return "every path from a Begin reaches its End or Cancel"
	case BindNamed:
		return "lp.Bind names a declared fact and a named function"
	}
	return fmt.Sprintf("rule %d", int(r))
}

// Breach is one place a rule is not kept.
type Breach struct {
	Rule Rule
	Pos  token.Position
	What string // what was found there, for a person
}

func (b Breach) String() string {
	return fmt.Sprintf("%s:%d: %s (rule %d: %s)", b.Pos.Filename, b.Pos.Line, b.What, int(b.Rule), b.Rule)
}
