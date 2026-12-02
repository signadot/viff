//go:build !proof

package lp

// On reports whether marking is compiled in.
const On = false

func BeginTest(name string)     {}
func EndTest()                  {}
func Tap(f func(Event)) func()  { return func() {} }
func Seq() int                  { return 0 }
func Place() int                { return 0 }
func Wrote(w Written)           {}
func OnWrite(f func(w Written)) {}

func emit(place int, kind, name, key string, v any) {}
func emitIn(of, test, kind, name string, v any)     {}
func emitOf(of, kind, name, key string, v any)      {}
