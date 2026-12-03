package match

import (
	"fmt"

	"go.viff.dev/viff/pkg/entity"
)

// ParseAt reads a charter's address — the subtree a package is installed at — from the kinded
// path an operator types or a record stamps.
//
// A PLACE OF ANY DEPTH: `demo`, `demo.pr`, `viff-dev.drift.head`. It used to be one or two
// segments, because a charter writes where it is installed and an address was three deep — so a
// third segment named an entity rather than a place. An address is as deep as the tree now, and
// so is a charter's.
//
// `viff` is still refused as the first segment: viff's own half is not somebody's to install a
// charter into.
func ParseAt(at string) (Subtree, error) {
	if at == "" {
		return Subtree{}, nil
	}
	segs, err := entity.PathSegs(at)
	if err != nil {
		return Subtree{}, fmt.Errorf("a charter's address %q: %w", at, err)
	}
	if len(segs) == 0 {
		return Subtree{}, nil
	}
	if segs[0] == entity.ViffRoot {
		return Subtree{}, fmt.Errorf("a charter may not be installed at %s: %s is viff's own "+
			"half of the tree, and a charter installed there could write the records viff "+
			"keeps about its own running", at, entity.ViffRoot)
	}
	for _, sg := range segs {
		if sg == "" {
			return Subtree{}, fmt.Errorf("a charter's address has an empty segment: %q", at)
		}
	}
	return SubtreeAt(segs...), nil // no root: a charter's address never names one
}
