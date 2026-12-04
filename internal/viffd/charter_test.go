package viffd

import (
	"go.viff.dev/viff/internal/trigger/match"
)

// matchAt is a match over the nodes at a kinded path, narrowed by a payload predicate when value
// is non-nil — the Go spelling of `{path: "demo.pr.*", value: {stage: open}}`.
func matchAt(path string, value map[string]any) match.Match {
	m, err := match.ParseExpr(path)
	if err != nil {
		panic(err)
	}
	if value != nil {
		m["value"] = value
	}
	return m
}
