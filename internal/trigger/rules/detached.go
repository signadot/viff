package rules

import (
	"reflect"

	"github.com/signadot/tony-format/go-tony/ir"
)

// Detached is the rule with every document it holds copied: its patches, its predicates, what
// its spawns carry. Nothing reachable from the copy is reachable from the rule.
//
// ENCODE A DETACHED RULE, NOT AN INSTALLED ONE. Building a document adopts the nodes put into it:
// each is told its new parent (ir.FromMap, ir.FromKeyVals), which is a write to that node. A
// rule's ToTonyIR puts the rule's own nodes into the document it builds, so encoding an installed
// rule writes to nodes that every firing of the rule is reading, and copying, at that moment.
// The engine's rules are read by many firings at once and are never written; whoever needs one
// as a document takes a detached copy and encodes that.
//
// It walks the rule's type, so a field added later that holds a document is copied without
// anything here being told.
func (t Trigger) Detached() Trigger {
	return detach(reflect.ValueOf(t)).Interface().(Trigger)
}

var nodeType = reflect.TypeOf((*ir.Node)(nil))

// detach is a copy of v sharing no node, slice, map or pointer with it.
func detach(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return v
		}
		if v.Type() == nodeType {
			return reflect.ValueOf(v.Interface().(*ir.Node).Clone())
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(detach(v.Elem()))
		return out
	case reflect.Struct:
		out := reflect.New(v.Type()).Elem()
		out.Set(v)
		for i := 0; i < v.NumField(); i++ {
			if f := out.Field(i); f.CanSet() {
				f.Set(detach(v.Field(i)))
			}
		}
		return out
	case reflect.Slice:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := 0; i < v.Len(); i++ {
			out.Index(i).Set(detach(v.Index(i)))
		}
		return out
	case reflect.Map:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		for it := v.MapRange(); it.Next(); {
			out.SetMapIndex(it.Key(), detach(it.Value()))
		}
		return out
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type()).Elem()
		out.Set(detach(v.Elem()))
		return out
	}
	return v
}
