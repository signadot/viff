package obligation

import (
	"strconv"
	"strings"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/internal/trigger/design/firing"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/entity"
)

// WHERE THE FIRING MODEL'S FACTS STAND. A firing's key is its record's id, and each fact the
// store keeps is at an address made from it. This is the one place the two are tied.
//
// A SPIKE: the id is taken apart again here, and a rule's token does not always say its
// charter's address and its name apart (entity.SegToken). A key that is the rule, the subject
// and the commit, not a string of them, would need no taking apart.
func init() {
	lp.At(firing.Rec, func(k firing.Key) []string { return firingRef(string(k)).Segs() })
	lp.At(firing.Susp, func(firing.Key) []string {
		return []string{entity.ViffRoot, charter.System, charter.SuspensionKind}
	})
	lp.At(firing.Cancelled, func(k firing.Key) []string {
		rev, ok := revOfID(string(k))
		if !ok {
			return nil
		}
		return revMark(rev).Ref.Segs()
	})
}

// revOfID is the rule revision a firing's id names.
func revOfID(id string) (queue.Rev, bool) {
	parts := strings.Split(id, "@")
	if len(parts) != 4 {
		return queue.Rev{}, false
	}
	n, err := strconv.ParseInt(parts[1], 10, 64)
	i := strings.LastIndex(parts[0], ".")
	if err != nil || i < 0 {
		return queue.Rev{}, false
	}
	return queue.Rev{At: parts[0][:i], Rule: parts[0][i+1:], N: n}, true
}
