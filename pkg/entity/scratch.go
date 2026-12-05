package entity

import (
	"errors"
	"fmt"

	"github.com/signadot/tony-format/go-tony/ir"
)

// SCRATCH is the store's second document: beside the log, with no history, no watches
// and no preconditions, reads and writes only, flushed to disk behind the write (logd's
// `scratch` operation, tony-format r482sz5r). It is for a fact that is only ever about now — when
// an out half last passed, what the pass did — which in the document would be a commit per
// pass into a history nothing reads, replayed and snapshotted for as long as the cutoff keeps
// it. Nothing can watch scratch, and viff is designed so that nothing ever waits on it: what a
// consumer must be told about goes in the document, and scratch holds what is read when
// something else says to read it.
//
// A scratch address is spelled as the record's it belongs to, so the report of
// `mirror.iods.github` stands at `mirror.iods.github.out` in scratch as its config does in the
// document; the two namespaces are separate in logd, and the one spelling names the one thing
// in both. Permission is checked at that address by the attributed view, as a write or a read
// there would be, since docd knows no viff principals.
type Scratch interface {
	// ScratchWrite merges v into the scratch document at ref, as a patch merges into the
	// document; a nil v removes what stands there. Nothing is woken by it.
	ScratchWrite(ref Ref, v Payload) error
	// ScratchRead answers what stands at ref in scratch now, nil for nothing.
	ScratchRead(ref Ref) (*ir.Node, error)
}

// ErrNoScratch says the store a scratch operation reached has no scratch face: a view that
// wraps one in a way this package does not unwrap, or a store that is not logd's.
var ErrNoScratch = errors.New("the store has no scratch")

// ScratchOf is the scratch face of a store where it has one: the logd store's, and an attributed
// view's over it.
func ScratchOf(s Store) (Scratch, bool) {
	sc, ok := s.(Scratch)
	return sc, ok
}

// ScratchWrite is Scratch.ScratchWrite on the logd session, at the ref rendered under this
// store's root exactly as a document write to it would be.
func (s *LogdStore) ScratchWrite(ref Ref, v Payload) error {
	if err := CheckPatchable(v); err != nil {
		return fmt.Errorf("scratch write %s: %w", ref, err)
	}
	node := payloadToNode(v)
	if v == nil {
		node = deleteOp()
	}
	// A REMOVAL IS OF WHAT STANDS, as it is in the document (LogdStore.Write): the patch
	// builds the path to its leaf before it applies it, so removing the report of an io that
	// never made one left its address standing in scratch as an empty object. Scratch has no
	// preconditions, so it is a read first. Something written between the two is removed, as
	// it would have been; something removed between them has its path built, as before.
	if isRemoval(node) {
		stands, err := s.ScratchRead(ref)
		if err != nil {
			return fmt.Errorf("scratch write %s: %w", ref, err)
		}
		if stands == nil {
			return nil
		}
	}
	ctx, cancel := s.writeCtx()
	defer cancel()
	if _, err := s.sess.ScratchWrite(ctx, s.refPath(ref), node); err != nil {
		return fmt.Errorf("scratch write %s: %w", ref, err)
	}
	return nil
}

// ScratchRead is Scratch.ScratchRead on the logd session, under a read's budget.
func (s *LogdStore) ScratchRead(ref Ref) (*ir.Node, error) {
	ctx, cancel := s.reqCtx()
	defer cancel()
	n, err := s.sess.ScratchRead(ctx, s.refPath(ref))
	if err != nil {
		return nil, fmt.Errorf("scratch read %s: %w", ref, err)
	}
	return n, nil
}

// ScratchWrite checks the principal may write at ref, as a document write there is checked,
// and writes the underlying store's scratch. The system's views write unchecked, as they do
// the document.
func (a *attributed) ScratchWrite(ref Ref, v Payload) error {
	sc, ok := ScratchOf(a.Store)
	if !ok {
		return fmt.Errorf("scratch write %s: %w", ref, ErrNoScratch)
	}
	if !IsSystem(a.principal) {
		if _, refused := a.check(a.principal, ReadWrite, ref, "writing its scratch"); refused != nil {
			return refused
		}
	}
	return sc.ScratchWrite(ref, v)
}

// ScratchRead checks the principal may read at ref, and reads the underlying store's scratch.
func (a *attributed) ScratchRead(ref Ref) (*ir.Node, error) {
	sc, ok := ScratchOf(a.Store)
	if !ok {
		return nil, fmt.Errorf("scratch read %s: %w", ref, ErrNoScratch)
	}
	if !IsSystem(a.principal) {
		if _, refused := a.check(a.principal, Read, ref, "reading its scratch"); refused != nil {
			return nil, refused
		}
	}
	return sc.ScratchRead(ref)
}
