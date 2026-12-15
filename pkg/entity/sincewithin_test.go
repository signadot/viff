package entity_test

import (
	"testing"
	"time"

	"github.com/signadot/tony-format/go-tony/ir/kpath"
	"go.viff.dev/viff/pkg/entity"
)

// budgeted is a store that takes a replay budget and says which one it was given.
type budgeted struct {
	entity.Store
	given *time.Duration
}

func (b budgeted) Since(from int64, at ...*kpath.KPath) ([]entity.Commit, error) {
	*b.given = -1 // the store's own
	return nil, nil
}

func (b budgeted) SinceWithin(budget time.Duration, from int64, at ...*kpath.KPath) ([]entity.Commit, error) {
	*b.given = budget
	return nil, nil
}

// unbudgeted is a store with no budget to give: it answers Since and nothing else.
type unbudgeted struct {
	entity.Store
	asked *bool
}

func (u unbudgeted) Since(from int64, at ...*kpath.KPath) ([]entity.Commit, error) {
	*u.asked = true
	return nil, nil
}

// A budget reaches the store that takes one, through the attribution every caller reads by; a
// store that takes none is asked its own Since.
func TestSinceWithinReachesTheStoreThatTakesABudget(t *testing.T) {
	var given time.Duration
	for _, s := range []entity.Store{
		budgeted{given: &given},
		entity.As(budgeted{given: &given}, entity.SystemDefault),
	} {
		given = 0
		if _, err := entity.SinceWithin(s, 7*time.Minute, 3); err != nil {
			t.Fatal(err)
		}
		if given != 7*time.Minute {
			t.Errorf("%T: the replay was given %v, want 7m", s, given)
		}
	}

	var asked bool
	for _, s := range []entity.Store{
		unbudgeted{asked: &asked},
		entity.As(unbudgeted{asked: &asked}, entity.SystemDefault),
	} {
		asked = false
		if _, err := entity.SinceWithin(s, 7*time.Minute, 3); err != nil {
			t.Fatal(err)
		}
		if !asked {
			t.Errorf("%T: a store with no budget to take was not asked its Since", s)
		}
	}
}
