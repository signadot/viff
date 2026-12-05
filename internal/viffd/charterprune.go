package viffd

import (
	"github.com/signadot/tony-format/go-tony/ir"
)

// A PRUNE IS `viff c -R` OF WHAT THE DIRECTORY LEAVES OUT, THEN `viff c -a -d <dir>`: what
// stands at and under the root afterwards is what the request holds, and nothing else.
//
// A PACKAGE THE REQUEST DOES NOT HOLD IS UNINSTALLED, FIRST, as `-R` uninstalls it (uninstall.go):
// locked, its tasks cancelled and their hooks run (those that start nothing: trigger.Engine.Close),
// then removed. Each is asked about before any
// is touched (mayUninstall), all are locked at once, under the charter lock, and uninstalled
// together, and the install begins once every one is gone: nothing of the request is installed
// beside what it replaces, and nothing is installed meanwhile where it is taking down. An
// uninstall is not undone: an install refused after it leaves those packages removed, which is
// where the request was taking them, and says so. The request waits for as long as their tasks
// take to end.
//
// A PACKAGE THE REQUEST HOLDS IS NOT TAKEN DOWN AND PUT BACK. It is installed over, its rules
// replaced by name as any install does, and then loses what its file leaves out, so a rule the
// directory keeps goes on running through the request. Those removals go on the request's undo
// beside the installs, so a refusal puts back both.

// NOTHING, WITH A PRUNE ROOT, IS THE ROOT EMPTIED: a directory with no charter left in it is a
// state a repository's charters can be in (internal/repocharters: the empty tree), and installing
// it takes down every package at and under the root. Without a root, a request with nothing in
// it is refused, since it says nothing to do.
func charterFilesPruning(docs []*ir.Node, at, prune string) ([]charterGroup, error) {
	if prune != "" && len(docs) == 0 {
		return nil, nil
	}
	return charterFiles(docs, at)
}
