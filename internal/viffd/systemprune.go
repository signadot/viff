package viffd

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"time"

	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
)

// pruneSystemCharters takes down each charter package the system installed that none of the
// charters it installs at start names any more, with what the package kept at its address.
//
// THE CONFIG IS WHAT THE SYSTEM RUNS. The system installs at start the charters the deployment
// names (its charter file, SystemCharters: the repo-charters reconcilers `viff up` renders from
// `repoCharters`), and nobody else may suspend or remove a rule the system installed. So a
// package the config stopped naming would run on for good, restored from the store at every
// start with no request able to take it down. Taking it down here is what makes dropping it from
// the config turn it off.
//
// WHAT IT KEPT AT ITS ADDRESS goes with it, unlike an operator's uninstall (removePackage): the
// system wrote it for a charter the deployment no longer runs, and a config that names it again
// starts it from nothing rather than from what an older viff concluded. What it caused
// elsewhere is not its own and stays: a reconciler turned off leaves running the charters it had
// installed.
//
// THE RULE RECORDS SAY WHOSE A PACKAGE IS, not the engine: a rule the store holds and this binary
// cannot decode (a charter syntax that changed) is in no engine, and that is a reconciler's
// state exactly when turning it off matters.
//
// NOTHING, WHEN A NAMED TEXT CANNOT BE READ: its address is then unknown, and a charter the
// config still names must not be taken for one it dropped.
func (s *Server) pruneSystemCharters() {
	named, ok := s.systemChartersNamed()
	if !ok {
		return
	}
	s.pruneQueuedSystemCharters(named)
}

// systemChartersNamed is the addresses of the packages the charters the system installs at start
// name, and false when one of those texts cannot be read.
func (s *Server) systemChartersNamed() (map[string]bool, bool) {
	texts := [][]byte{baseCharter}
	if s.SystemCharter != "" {
		data, err := os.ReadFile(s.SystemCharter)
		if err != nil {
			return nil, false
		}
		texts = append(texts, data)
	}
	for _, c := range s.SystemCharters {
		texts = append(texts, c.Text)
	}
	named := map[string]bool{}
	for _, text := range texts {
		docs, err := codec.ParseNodes(text, codec.Tony)
		if err != nil {
			return nil, false
		}
		groups, err := charterFiles(docs, "")
		if err != nil {
			return nil, false
		}
		for _, g := range groups {
			if g.at == "" {
				continue
			}
			c, err := match.ParseAt(g.at)
			if err != nil {
				return nil, false
			}
			named[c.Stamp()] = true
		}
	}
	return named, true
}

// pruneQueuedSystemCharters is pruneSystemCharters where rules run as records: the system's
// charters are those the queue's heads hold a rule revision of that acts as the system's
// charters, and one the config no longer names is uninstalled by a request, as the system,
// its rules cancelled; then what it kept at its address goes.
func (s *Server) pruneQueuedSystemCharters(named map[string]bool) {
	heads, err := queue.Heads(s.firings.system)
	if err != nil {
		fmt.Fprintf(os.Stderr, "viff: system charters the config dropped: %v\n", err)
		return
	}
	var gone []string
	for at, h := range heads {
		if at == "" || named[at] {
			continue
		}
		for name, n := range h.Rules {
			_, owner, ok, err := queue.Content(s.firings.system, queue.Rev{At: at, Rule: name, N: n})
			if err != nil {
				fmt.Fprintf(os.Stderr, "viff: system charters the config dropped: %v\n", err)
				return
			}
			if ok && owner == entity.SystemCharter {
				gone = append(gone, at)
				break
			}
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(gone)))
	go func() {
		for _, at := range gone {
			if err := s.dropQueuedSystemCharter(at); err != nil {
				fmt.Fprintf(os.Stderr, "viff: system charter at %s, which the config no longer names: %v\n", at, err)
				continue
			}
			fmt.Fprintf(os.Stderr, "viff: system charter at %s: taken down, as the config no longer names it\n", at)
		}
	}()
}

// dropQueuedSystemCharter uninstalls the charter at one address by a request, as the system's
// charters, and then removes what stands at the address while no charter stands at or under
// it: one write, conditional on the queue having answered nothing since the heads were read,
// and tried again where it has.
func (s *Server) dropQueuedSystemCharter(at string) error {
	system, ctx := s.firings.system, s.ctxOrBackground()
	n, err := queue.Add(system, entity.SystemCharter, queue.Request{Kind: queue.Uninstall, At: at, Cancel: true, Only: true})
	if err != nil {
		return err
	}
	a, err := queue.Wait(ctx, system, n, 10*time.Millisecond)
	if err != nil {
		return err
	}
	if a.Outcome != queue.Applied {
		return errors.New(a.Why)
	}
	segs, err := entity.PathSegs(at)
	if err != nil {
		return err
	}
	for ctx.Err() == nil {
		done, err := queue.Processed(system)
		if err != nil {
			return err
		}
		standing, err := s.chartersStanding()
		if err != nil {
			return fmt.Errorf("taken down, and what it kept there stands: which charters stand at and under it could not be read: %w", err)
		}
		for _, other := range standing {
			if o, err := entity.PathSegs(other); err == nil && entity.Under(segs, o, entity.Literal) {
				return nil // a charter stands there, and what is at the address is its own
			}
		}
		committed, _, err := entity.As(s.Store, entity.SystemCharter).Write(entity.Write{At: entity.RefAt(segs...).At(), Value: entity.Removed(),
			When: []entity.Require{queue.ProcessedIs(done)}})
		if err != nil {
			return fmt.Errorf("taken down, and what it kept there stands: %w", err)
		}
		if committed {
			return nil
		}
	}
	return ctx.Err()
}
