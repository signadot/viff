//go:build !proof

package lp

func Read(segs []string)                                   {}
func beginReads(step string)                               {}
func wroteReads(w Written)                                 {}
func endReads(taken bool)                                  {}
func Unconditioned() (map[string][]string, map[string]int) { return nil, nil }
