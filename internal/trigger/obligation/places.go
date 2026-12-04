package obligation

import (
	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/internal/trigger/design/firing"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/entity"
)

// WHERE THE FIRING MODEL'S FACTS STAND. A firing's key is its rule revision, its subject and
// the commit it matched at, and each fact the store keeps is at an address made from them.
// This is the one place a fact and its address are tied.

// keyOf is the key of a record's firing.
func keyOf(r Record) firing.Key {
	return firing.Key{At: r.Rev.At, Rule: r.Rev.Rule, N: r.Rev.N, Subject: r.Subject.String(), Matched: r.Matched}
}

func revOf(k firing.Key) queue.Rev { return queue.Rev{At: k.At, Rule: k.Rule, N: k.N} }

// subjectOf is the key's subject; false where the key names none.
func subjectOf(k firing.Key) (entity.Ref, bool) {
	if k.Subject == "" {
		return entity.Ref{}, false
	}
	ref, err := entity.ParseAddr(k.Subject)
	return ref, err == nil
}

func init() {
	lp.At(firing.Rec, func(k firing.Key) []string {
		subject, ok := subjectOf(k)
		if !ok {
			return nil
		}
		return firingRef(firingID(revOf(k), subject, k.Matched)).Segs()
	})
	lp.At(firing.Susp, func(firing.Key) []string {
		return []string{entity.ViffRoot, charter.System, charter.SuspensionKind}
	})
	lp.At(firing.Cancelled, func(k firing.Key) []string {
		if k.Rule == "" {
			return nil
		}
		return revMark(revOf(k)).Ref.Segs()
	})
	lp.At(firing.Holding, func(k firing.Key) []string {
		subject, ok := subjectOf(k)
		if !ok {
			return nil
		}
		return holdRef(revOf(k), subject).Segs()
	})
	lp.At(firing.Acked, func(k firing.Key) []string {
		subject, ok := subjectOf(k)
		if !ok {
			return nil
		}
		r := Record{Rev: revOf(k), Subject: subject, Matched: k.Matched}
		return append(subject.Segs(), r.marks()...)
	})
}
