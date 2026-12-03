package rules

import (
	"reflect"
	"sync"
	"testing"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/codec"
)

const detachedRule = `
name: ship
condition:
  subject: {path: "demo.pr.*", value: {stage: open}}
  when: {path: "git.repo.*", value: {branch: main}}
gates:
- {name: ok, mode: ask}
action:
  patch: {stage: shipping}
  spawn:
    agent: {name: script}
    onDone:
      patch: {stage: shipped}
onDenied:
  patch: {stage: stopped}
`

func detachedFixture(t *testing.T) Trigger {
	t.Helper()
	var tr Trigger
	if err := codec.Unmarshal([]byte(detachedRule), &tr, codec.Tony); err != nil {
		t.Fatal(err)
	}
	return tr
}

// nodesOf is every node reachable from v, by address.
func nodesOf(v reflect.Value, into map[*ir.Node]bool) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return
		}
		if n, ok := v.Interface().(*ir.Node); ok {
			var walk func(n *ir.Node)
			walk = func(n *ir.Node) {
				if n == nil || into[n] {
					return
				}
				into[n] = true
				for _, c := range n.Fields {
					walk(c)
				}
				for _, c := range n.Values {
					walk(c)
				}
			}
			walk(n)
			return
		}
		nodesOf(v.Elem(), into)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			nodesOf(v.Field(i), into)
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			nodesOf(v.Index(i), into)
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			nodesOf(it.Value(), into)
		}
	case reflect.Interface:
		if !v.IsNil() {
			nodesOf(v.Elem(), into)
		}
	}
}

// A DETACHED RULE SAYS WHAT THE RULE SAYS AND SHARES NONE OF ITS NODES.
func TestADetachedRuleSharesNoNode(t *testing.T) {
	tr := detachedFixture(t)
	d := tr.Detached()
	was, err := codec.Marshal(&d, codec.Tony)
	if err != nil {
		t.Fatal(err)
	}
	again := detachedFixture(t)
	want, err := codec.Marshal(&again, codec.Tony)
	if err != nil {
		t.Fatal(err)
	}
	if string(was) != string(want) {
		t.Fatalf("the detached rule says something else:\n%s\nwant:\n%s", was, want)
	}
	mine, its := map[*ir.Node]bool{}, map[*ir.Node]bool{}
	nodesOf(reflect.ValueOf(tr), mine)
	nodesOf(reflect.ValueOf(d), its)
	if len(mine) == 0 || len(its) != len(mine) {
		t.Fatalf("the rule holds %d nodes and its detached copy %d", len(mine), len(its))
	}
	for n := range its {
		if mine[n] {
			t.Fatalf("the detached copy shares a node with the rule: %v", n)
		}
	}
}

// A RULE IS READ BY MANY FIRINGS AT ONCE. What each does with it — narrow its reads, compare it
// as a document — writes nothing to the rule: under the race detector this test is the claim.
func TestARuleIsNotWrittenByItsReaders(t *testing.T) {
	tr := detachedFixture(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				FiringWithin(tr)
				_ = tr.Action.Patch.Clone()
				d := tr.Detached()
				if _, err := d.ToTonyIR(); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
}
