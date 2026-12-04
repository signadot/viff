//go:build !proof

package lp

func Read(segs []string)                                                 {}
func beginReads(step string, key any)                                    {}
func At[S any, K, T comparable](f *Fact[S, K, T], addr func(K) []string) {}
func wroteReads(w Written)                                               {}
func endReads(taken bool)                                                {}
func Unconditioned() (map[string][]string, map[string]int)               { return nil, nil }
func Look()                                                              {}
func StandsAt[S any, K, T comparable](f *Fact[S, K, T], segs []string)   {}
func sawFact(name string)                                                {}
func Judge(step string, key any)                                         {}
