package measure

import (
	"fmt"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
)

// Where the cost of a condition comes from: is it what stands beside the entity written, what
// stands anywhere in the store, or the size of what the condition reads?
func TestWhereAConditionCosts(t *testing.T) {
	if testing.Short() {
		t.Skip("a measurement")
	}
	body := strings.Repeat("x", 1000)
	for _, c := range []struct {
		name  string
		where func(i int) entity.Ref // where the standing entities are
		count int
	}{
		{"nothing standing", nil, 0},
		{"5000 beside it (same kind)", func(i int) entity.Ref { return entity.RefAt("demo", "pr", fmt.Sprint("standing-", i)) }, 5000},
		{"5000 elsewhere (another system)", func(i int) entity.Ref { return entity.RefAt("other", "thing", fmt.Sprint("standing-", i)) }, 5000},
		{"20000 elsewhere (another system)", func(i int) entity.Ref { return entity.RefAt("other", "thing", fmt.Sprint("standing-", i)) }, 20000},
	} {
		s := entitytest.Store(t)
		for i := 0; i < c.count; i++ {
			must(t, s, entity.Write{At: c.where(i).At(), Value: entity.Obj{"stage": "open", "body": body}.Payload()})
		}
		const n = 200
		sub := func(i int) entity.Ref { return entity.RefAt("demo", "pr", fmt.Sprint("s", i)) }
		other := func(i int) entity.Ref { return entity.RefAt("demo", "rec", fmt.Sprint("s", i)) }
		for i := 0; i < n; i++ {
			must(t, s, entity.Write{At: sub(i).At(), Value: entity.Obj{"stage": "open", "body": body}.Payload()})
			must(t, s, entity.Write{At: other(i).At(), Value: entity.Obj{"at": "gate"}.Payload()})
		}
		pre := fmt.Sprintf("%-34s ", c.name+":")
		rate(t, pre+"no condition", n, func(i int) {
			must(t, s, entity.Write{At: sub(i).At(), Value: entity.Obj{"stage": "a"}.Payload()})
		})
		rate(t, pre+"if a field of it matches", n, func(i int) {
			must(t, s, entity.Write{At: sub(i).At(), Value: entity.Obj{"stage": "b"}.Payload(),
				When: []entity.Require{{Pattern: entity.Obj{"stage": "a"}.Payload()}}})
		})
		rate(t, pre+"if another entity matches", n, func(i int) {
			must(t, s, entity.Write{At: sub(i).At(), Value: entity.Obj{"stage": "c"}.Payload(),
				When: []entity.Require{{At: other(i).At(), Pattern: entity.Obj{"at": "gate"}.Payload()}}})
		})
	}
}
