package match

import (
	"reflect"

	"github.com/signadot/tony-format/go-tony/ir"
)

// Detached is a copy of v that shares no document with it: every node v holds, at any depth, is
// copied, and so is every slice, map and pointer on the way to one.
//
// ENCODE A DETACHED VALUE, NOT A SHARED ONE. Building a document adopts the nodes put into it:
// each is told its new parent (ir.FromMap, ir.FromKeyVals), which is a write to that node. A
// generated ToTonyIR puts the value's own nodes into the document it builds, so encoding a value
// that others are reading writes to nodes they are reading, and copying, at that moment.
//
// It walks v's type, so a field added later that holds a document is copied without anything
// here being told.
func Detached[T any](v T) T {
	return detach(reflect.ValueOf(&v).Elem()).Interface().(T)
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
