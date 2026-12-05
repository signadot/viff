package entity_test

import (
	"errors"
	"testing"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
)

// WHO COMES TO OWN A FRESH TOP-LEVEL NAME IS THE ROOT'S TO SAY. An owner record is written only
// for a writer who holds `owner` where they wrote, and at a name nothing stands under the only
// thing that can hold that out is the root's record — so "the first writer owns the name" is
// what ONE line of that record says, and the other lines say other things. These are the rows
// of the table in docs/perms.md.
func TestTheRootsGrantDecidesWhoseAFreshNameIs(t *testing.T) {
	alice, bob, carol := "user:alice@example.com", "user:bob@example.com", "user:carol@example.com"
	put := func(store entity.Store, who string, segs ...string) error {
		_, _, err := entity.As(store, who).Write(entity.Write{
			At: entity.RefAt(segs...).At(), Value: entity.Obj{"n": 1}.Payload(), Principal: who,
		})
		return err
	}
	rooted := func(t *testing.T, grants ...entity.Grant) entity.Store {
		t.Helper()
		store := entity.As(entitytest.OpenStore(t), entity.SystemDefault)
		if _, _, err := store.Write(entity.Write{At: entity.GroupRef("makers").At(),
			Value: entity.Obj{entity.MembersField: []any{alice}}.Payload()}); err != nil {
			t.Fatal(err)
		}
		grants = append(grants, entity.Grant{To: map[entity.Level][]string{entity.Read: {entity.Everyone}}})
		if err := entity.SetGrants(store, entity.RefAt(), grants); err != nil {
			t.Fatal(err)
		}
		return store
	}
	below := func(level entity.Level, to ...string) entity.Grant {
		return entity.Grant{Below: true, To: map[entity.Level][]string{level: to}}
	}
	name := entity.RefAt("fresh")

	t.Run("owner to everyone: the first writer's, and the second is refused inside it", func(t *testing.T) {
		store := rooted(t, below(entity.OwnerLevel, entity.Everyone))
		if err := put(store, bob, "fresh", "pr", "1"); err != nil {
			t.Fatal(err)
		}
		if o, _ := ownerOf(t, store, name); o != bob {
			t.Errorf("`fresh` is %q's, want the first writer's", o)
		}
		if err := put(store, carol, "fresh", "pr", "2"); !errors.Is(err, entity.ErrForbidden) {
			t.Errorf("a second writer was admitted inside the first's place: %v", err)
		}
	})

	t.Run("owner to a group: the member's who wrote, never the group's", func(t *testing.T) {
		store := rooted(t, below(entity.OwnerLevel, "group:makers"))
		if err := put(store, bob, "fresh", "pr", "1"); !errors.Is(err, entity.ErrForbidden) {
			t.Errorf("somebody outside the group made a top-level place: %v", err)
		}
		if err := put(store, alice, "fresh", "pr", "1"); err != nil {
			t.Fatal(err)
		}
		if o, _ := ownerOf(t, store, name); o != alice {
			t.Errorf("`fresh` is %q's, want the member's who wrote", o)
		}
	})

	t.Run("read-write: the root's owner's, no record, and nobody takes it by arriving first", func(t *testing.T) {
		store := rooted(t, below(entity.ReadWrite, entity.Everyone))
		if err := put(store, bob, "fresh", "pr", "1"); err != nil {
			t.Fatal(err)
		}
		for _, at := range []entity.Ref{name, entity.RefAt("fresh", "pr", "1")} {
			if o, ok := ownerOf(t, store, at); ok {
				t.Errorf("a read-write creation recorded %q as the owner of %s", o, at)
			}
		}
		if err := put(store, carol, "fresh", "pr", "2"); err != nil {
			t.Errorf("the place did not stay everybody's the root admits: %v", err)
		}
	})

	t.Run("owner to makers and read-write to everyone compose", func(t *testing.T) {
		store := rooted(t, below(entity.OwnerLevel, "group:makers"), below(entity.ReadWrite, entity.Everyone))
		if err := put(store, alice, "made", "pr", "1"); err != nil {
			t.Fatal(err)
		}
		if err := put(store, bob, "made", "pr", "2"); !errors.Is(err, entity.ErrForbidden) {
			t.Errorf("bob wrote inside the place a maker made: %v", err)
		}
		if err := put(store, bob, "commons", "pr", "1"); err != nil {
			t.Errorf("bob could not write where nothing is taken: %v", err)
		}
	})

	t.Run("nothing: nobody but the root's owner", func(t *testing.T) {
		store := rooted(t)
		if err := put(store, bob, "fresh", "pr", "1"); !errors.Is(err, entity.ErrForbidden) {
			t.Errorf("a top-level place was made with nothing held out: %v", err)
		}
	})
}

// A CREATION IS RECORDED ONLY AT NODES ITS WRITER HOLDS `owner` AT. Holding it at the row says
// nothing about the node above: a grant of what is BENEATH `sandbox` is not a grant of `sandbox`,
// and recording the first writer beneath it as its owner gave them a space they were only
// invited into — and shut everybody else out, since a grant does not reach through a record.
func TestACreationIsNotRecordedAboveWhereItsWriterHoldsOwner(t *testing.T) {
	store := entity.As(entitytest.OpenStore(t), entity.SystemDefault)
	bob, carol := "user:bob@example.com", "user:carol@example.com"
	sandbox := entity.RefAt("sandbox")
	if err := entity.SetGrants(store, entity.RefAt(), []entity.Grant{
		{At: sandbox.Segs(), Below: true, To: map[entity.Level][]string{entity.OwnerLevel: {entity.Everyone}}},
		{To: map[entity.Level][]string{entity.Read: {entity.Everyone}}},
	}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := entity.MayCreate(store, bob, sandbox); ok {
		t.Fatal("the fixture is wrong: bob holds owner at sandbox itself")
	}
	put := func(who string, segs ...string) error {
		_, _, err := entity.As(store, who).Write(entity.Write{
			At: entity.RefAt(segs...).At(), Value: entity.Obj{"n": 1}.Payload(), Principal: who,
		})
		return err
	}
	if err := put(bob, "sandbox", "x", "1"); err != nil {
		t.Fatal(err)
	}
	if o, ok := ownerOf(t, store, sandbox); ok {
		t.Errorf("bob's write recorded %q as the owner of sandbox, which he was never held out", o)
	}
	// His own begins where his authority does: `sandbox.x`, which his write made.
	if o, _ := ownerOf(t, store, entity.RefAt("sandbox", "x")); o != bob {
		t.Errorf("sandbox.x is %q's, want bob's", o)
	}
	if err := put(carol, "sandbox", "y", "1"); err != nil {
		t.Errorf("carol is shut out of a space held out to everyone: %v", err)
	}
}

// TWO PEOPLE MAKING THE SAME PLACE AT ONCE both mean to record at it, and one wins. The other's
// record goes at the next node down that they made — never nowhere, which left them holding
// `read` on a row they had just created, inside somebody else's place.
func TestTheLoserOfARaceForAPlaceStillOwnsWhatTheyMade(t *testing.T) {
	raw := entitytest.OpenStore(t)
	store := entity.As(raw, entity.SystemDefault)
	bob, carol := "user:bob@example.com", "user:carol@example.com"
	// Carol's record lands at `probe` between bob's decision and bob's record: the race, made
	// to happen from inside bob's write. It is the record her own write of `probe.b.1` leaves
	// when both decided on `probe` while nothing stood there — written here as that write's
	// record is, since by the time this runs `probe` stands and is nobody's to take.
	racing := &raceAt{Store: raw, on: entity.RefAt("probe", "a", "1"), then: func() {
		if err := entity.Establish(entity.As(raw, entity.SystemDefault), entity.RefAt("probe"), carol, entity.Ref{}, nil); err != nil {
			t.Errorf("carol's record did not land at probe: %v", err)
		}
	}}
	view := entity.As(entity.As(racing, entity.SystemDefault), bob)
	row := entity.RefAt("probe", "a", "1")
	if _, _, err := view.Write(entity.Write{At: row.At(), Value: entity.Obj{"n": 1}.Payload(), Principal: bob}); err != nil {
		t.Fatal(err)
	}
	if o, _ := ownerOf(t, store, entity.RefAt("probe")); o != carol {
		t.Fatalf("the fixture is wrong: probe is %q's, want carol's", o)
	}
	if o, _ := ownerOf(t, store, entity.RefAt("probe", "a")); o != bob {
		t.Errorf("probe.a is %q's, want bob's: he made it", o)
	}
	fresh := entity.As(raw, entity.SystemDefault)
	if ok, err := entity.Holds(fresh, bob, entity.OwnerLevel, row); err != nil || !ok {
		t.Errorf("bob does not own the row he created: %v %v", ok, err)
	}
}

// raceAt runs `then` once, after the write at `on` has landed and before its writer records it.
type raceAt struct {
	entity.Store
	on   entity.Ref
	then func()
	done bool
}

func (r *raceAt) Write(w entity.Write) (bool, int64, error) {
	ok, rev, err := r.Store.Write(w)
	if !r.done && w.At.Ref == r.on {
		r.done = true
		r.then()
	}
	return ok, rev, err
}
