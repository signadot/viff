package main

import (
	"path/filepath"
	"testing"

	"go.viff.dev/viff/pkg/codec"
)

// The page's own reads are in tony whatever a command prints in, and end where viff does not answer.
func TestViewReadsInItsOwnFormat(t *testing.T) {
	defer func(f string) { g.OFmt = f }(g.OFmt)
	g.OFmt = "yaml"
	if c := viewClient(); c.Accept != codec.Tony || c.HTTP.Timeout == 0 {
		t.Errorf("asks for %v, for %v at most", c.Accept, c.HTTP.Timeout)
	}
}

// A command pasted in another directory runs the same viff.
func TestAnAnswerRunsTheSameViff(t *testing.T) {
	if got := viffWords("viff")[0]; got != "viff" {
		t.Errorf("the viff on the path is %s", got)
	}
	if got := viffWords("./viff")[0]; !filepath.IsAbs(got) {
		t.Errorf("a viff in this directory is %s", got)
	}
}
