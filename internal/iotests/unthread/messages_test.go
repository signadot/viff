package unthread_test

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	viffio "go.viff.dev/viff/pkg/io"
	"go.viff.dev/viff/pkg/io/iod"
	"go.viff.dev/viff/pkg/io/unthread"
)

const (
	first  = "2026-12-17T18:50:52.500Z" // the message every ticket of the fake begins with
	second = "2026-12-17T19:00:00.100Z"
	third  = "2026-12-17T19:10:00.100Z"
	gone1  = "2026-12-18T09:00:00.100Z"
	gone2  = "2026-12-18T09:05:00.100Z"
)

// says asserts the three fields that come of a ticket's messages; nil is an absent one.
func says(t *testing.T, node entity.Obj, deleted, standing, external any) {
	t.Helper()
	if node == nil {
		t.Fatal("there is no node")
	}
	for field, want := range map[string]any{
		"messageDeletedAt": deleted, "standingMessageAt": standing, "standingMessageExternal": external,
	} {
		if got, ok := node[field]; ok != (want != nil) || ok && got != want {
			t.Errorf("%s = %v (there: %v), want %v", field, got, ok, want)
		}
	}
}

func TestWhatATicketsMessagesSay(t *testing.T) {
	for _, c := range []struct {
		name                        string
		make                        func(f *fakeUnthread, r row)
		deleted, standing, external any
	}{
		{"a question", func(*fakeUnthread, row) {}, nil, first, true},
		{"an answer", func(f *fakeUnthread, r row) { f.message(r, second, false) }, nil, second, false},
		{"the follow-up taken back", func(f *fakeUnthread, r row) {
			f.remove(r, f.message(r, second, true), gone1)
		}, gone1, first, true},
		{"the question taken back, and a follow-up standing", func(f *fakeUnthread, r row) {
			f.message(r, second, true)
			f.remove(r, f.messages["uuid-1"][0], gone1)
		}, gone1, second, true},
		{"an older answer deleted, which moves nothing else", func(f *fakeUnthread, r row) {
			m := f.message(r, second, false)
			f.message(r, third, true)
			f.remove(r, m, gone1)
		}, gone1, third, true},
		{"all of them, the newest deletion first in the list", func(f *fakeUnthread, r row) {
			m := f.message(r, second, true)
			f.remove(r, m, gone1)
			f.remove(r, f.messages["uuid-1"][0], gone2)
		}, gone2, nil, nil},
		{"private notes, which are neither an answer nor a withdrawal", func(f *fakeUnthread, r row) {
			f.message(r, second, false)["isPrivateNote"] = true
			m := f.message(r, third, false)
			m["isPrivateNote"] = true
			f.remove(r, m, gone1)
		}, nil, first, true},
		{"a writer Unthread does not say", func(f *fakeUnthread, r row) {
			f.message(r, second, false)["isExternal"] = nil
		}, nil, second, nil},
		{"no messages, and none in the list", func(f *fakeUnthread, r row) {
			f.messages["uuid-1"], r["latestMessage"] = nil, nil
		}, nil, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			c.make(f, f.ticket(testProject, 1, "open"))
			// Over pages of one, so that nothing leans on what the first page holds.
			got := reflectAll(t, newSource(t, f, unthread.Config{PageSize: 1}))
			says(t, got[at(1)], c.deleted, c.standing, c.external)
		})
	}
}

// The reads are what this costs: one a ticket at start, then one for a ticket that changed.
func TestMessagesAreReadWhereTheTicketChanged(t *testing.T) {
	f := newFake(t)
	one := f.ticket(testProject, 1, "open")
	f.ticket(testProject, 2, "open")
	shut := f.closedTicket(testProject, 3, 1)
	src := newSource(t, f, unthread.Config{})
	pass := func(want ...string) map[string]entity.Obj {
		t.Helper()
		got := reflectAll(t, src)
		if read := f.readsSoFar(); !slices.Equal(read, want) {
			t.Fatalf("read the messages of %v, want %v", read, want)
		}
		return got
	}
	if read := f.readsSoFar(); len(read) != 0 {
		t.Fatalf("the start read the messages of %v, and it is left to the first pass", read)
	}
	pass("uuid-1", "uuid-2")
	pass()

	m := f.message(one, second, true)
	pass("uuid-1")
	f.remove(one, m, gone1)
	says(t, pass("uuid-1")[at(1)], gone1, first, true)
	says(t, pass()[at(1)], gone1, first, true) // from memory, and the same

	// A change Unthread does not mark is not seen until the ticket is read again.
	f.messages["uuid-2"][0]["deletedAt"] = gone1
	says(t, pass()[at(2)], nil, first, true)

	// A closed ticket is never read, and one that reopens is.
	one["status"], one["closedAt"] = "closed", "2026-12-18T10:30:00.000Z"
	says(t, pass()[at(1)], nil, nil, nil)
	one["status"] = "open"
	shut["status"] = "open"
	says(t, pass("uuid-1", "uuid-3")[at(1)], gone1, first, true)
}

func TestMessagesAreReadAgainAfterAWhile(t *testing.T) {
	f := newFake(t)
	f.ticket(testProject, 1, "open")
	src := newSource(t, f, unthread.Config{Reread: time.Nanosecond})
	f.messages["uuid-1"][0]["deletedAt"] = gone1 // and updatedAt does not move
	says(t, reflectAll(t, src)[at(1)], gone1, nil, nil)
}

// The list can hold a message that the other call does not have yet. It is one that stands, and
// not "no message is left", and it is asked about again rather than remembered.
func TestAMessageOnlyTheListHas(t *testing.T) {
	f := newFake(t)
	r := f.ticket(testProject, 1, "open")
	src := newSource(t, f, unthread.Config{})
	r["latestMessage"], r["updatedAt"] = row{"timestamp": second}, second
	says(t, reflectAll(t, src)[at(1)], nil, second, nil)
	f.message(r, second, false)
	says(t, reflectAll(t, src)[at(1)], nil, second, false)

	// One that never comes is asked about twice, and then not on every pass.
	r["latestMessage"], r["updatedAt"] = row{"timestamp": third}, third
	f.readsSoFar()
	for range 5 {
		says(t, reflectAll(t, src)[at(1)], nil, third, nil)
	}
	if read := f.readsSoFar(); len(read) != 2 {
		t.Errorf("it was read %d times in five passes, want 2", len(read))
	}
}

// A ticket whose messages cannot be read holds the pass back twice. After that its node goes
// without what they say, which is told from "no message is left" by messageDeletedAt, and every
// other ticket's news comes through.
func TestMessagesThatCannotBeReadCostTheirTicketInTheEnd(t *testing.T) {
	message := func(f *fakeUnthread) row { return f.messages["uuid-1"][0] }
	for _, c := range []struct {
		name string
		off  func(*fakeUnthread)
		says string
	}{
		{"a 5xx", func(f *fakeUnthread) { f.failing(map[string]int{"uuid-1": 502}) }, "conversation 1: unthread answered 502"},
		{"a 404", func(f *fakeUnthread) { f.failing(map[string]int{"uuid-1": 404}) }, "404"},
		{"another conversation's", func(f *fakeUnthread) { message(f)["conversationId"] = "uuid-9" }, "of another conversation"},
		{"no id", func(f *fakeUnthread) { message(f)["id"] = "" }, "no id"},
		{"no timestamp", func(f *fakeUnthread) { message(f)["timestamp"] = nil }, "timestamp"},
		{"a timestamp that is none", func(f *fakeUnthread) { message(f)["timestamp"] = "ZZMESSAGE" }, "timestamp"},
		{"a deletedAt that is none", func(f *fakeUnthread) { message(f)["deletedAt"] = "ZZMESSAGE" }, "deletedAt"},
		{"twice the same", func(f *fakeUnthread) {
			f.messages["uuid-1"] = append(f.messages["uuid-1"], message(f))
		}, "answered twice"},
		{"fewer than counted", func(f *fakeUnthread) { f.messageSkew = map[string]int{"uuid-1": 1} }, "changed under the paging"},
		{"more than counted", func(f *fakeUnthread) { f.messageSkew = map[string]int{"uuid-1": -1} }, "changed under the paging"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logged strings.Builder
			log.SetOutput(&logged)
			defer log.SetOutput(os.Stderr)
			f := newFake(t)
			f.ticket(testProject, 1, "open")
			other := f.ticket(testProject, 2, "open")
			c.off(f)
			src := newSource(t, f, unthread.Config{}) // which it starts with
			refuses(t, src, c.says)
			refuses(t, src, c.says)
			f.message(other, second, false)
			got := reflectAll(t, src)
			says(t, got[at(1)], nil, nil, nil)
			says(t, got[at(2)], nil, second, false)
			if got[at(1)]["latestMessageAt"] != first {
				t.Errorf("the rest of the node went too: %v", got[at(1)])
			}
			if s := logged.String(); strings.Count(s, "conversation 1 ") != 1 || holdsWords(s) != nil {
				t.Errorf("logged %q", s)
			}
			f.readsSoFar()
			reflectAll(t, src)
			if read := f.readsSoFar(); len(read) != 0 {
				t.Errorf("%v was asked for again on the next pass", read)
			}
		})
	}
}

// It is asked about again after a while, and does not hold a pass back again unless it was read
// in between.
func TestATicketThatCanBeReadAgain(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	f := newFake(t)
	f.ticket(testProject, 1, "open")
	f.ticket(testProject, 2, "open")
	f.failing(map[string]int{"uuid-1": 500})
	src := newSource(t, f, unthread.Config{Reread: time.Nanosecond})
	refuses(t, src, "500")
	refuses(t, src, "500")
	says(t, reflectAll(t, src)[at(1)], nil, nil, nil)
	says(t, reflectAll(t, src)[at(1)], nil, nil, nil)
	if read := f.readsSoFar(); len(read) != 8 {
		t.Errorf("%d reads, want both tickets on each of four passes", len(read))
	}
	f.failing(nil)
	says(t, reflectAll(t, src)[at(1)], nil, first, true)
	f.failing(map[string]int{"uuid-1": 500})
	refuses(t, src, "500")
}

// A ticket that was read once and is never answered for again holds back two passes, wherever it
// stands in the list: what tells it from an outage is another ticket, and never itself.
func TestATicketThatStopsAnsweringIsToldFromAnOutage(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	for bad := 1; bad <= 3; bad++ {
		t.Run(fmt.Sprintf("#%d of 3", bad), func(t *testing.T) {
			f := newFake(t)
			var rows []row
			for n := 1; n <= 3; n++ {
				rows = append(rows, f.ticket(testProject, n, "open"))
			}
			src := newSource(t, f, unthread.Config{})
			reflectAll(t, src)
			f.readsSoFar()
			id := fmt.Sprintf("uuid-%d", bad)
			f.failing(map[string]int{id: 502})
			f.message(rows[bad-1], second, true)
			for range 2 {
				refuses(t, src, "502")
				if read := f.readsSoFar(); len(read) != 2 || read[0] == read[1] || !slices.Contains(read, id) {
					t.Errorf("read %v, want %s and one other", read, id)
				}
			}
			got := reflectAll(t, src)
			for n := 1; n <= 3; n++ {
				if n == bad {
					says(t, got[at(n)], nil, nil, nil)
				} else {
					says(t, got[at(n)], nil, first, true)
				}
			}
		})
	}
}

// Where nobody's messages are answered it is Unthread that is down, and no ticket's node is the
// poorer for it: however many tickets there are, however long it lasts, and whether they had been
// read before.
func TestAnOutageCostsNoTicketItsFields(t *testing.T) {
	for _, n := range []int{1, 2, 4, 5, 50} {
		for _, warm := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d open, read before: %v", n, warm), func(t *testing.T) {
				f := newFake(t)
				var rows []row
				for i := 1; i <= n; i++ {
					rows = append(rows, f.ticket(testProject, i, "open"))
				}
				src := newSource(t, f, unthread.Config{})
				if warm {
					reflectAll(t, src)
				}
				down := map[string]int{}
				for i := range rows {
					down[fmt.Sprintf("uuid-%d", i+1)] = 502
				}
				f.failing(down)
				f.message(rows[0], second, false) // one has news, the rest are remembered
				for range 6 {
					refuses(t, src, "502")
				}
				f.readsSoFar()
				f.failing(nil)
				got := reflectAll(t, src)
				says(t, got[at(1)], nil, second, false)
				for i := 2; i <= n; i++ {
					says(t, got[at(i)], nil, first, true)
				}
			})
		}
	}
}

// Tickets whose messages are wrong in themselves do not add up to an outage, however many.
func TestManyBadTicketsDoNotHoldTheRest(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	f := newFake(t)
	for i := 1; i <= 12; i++ {
		f.ticket(testProject, i, "open")
		if i <= 10 {
			f.messages[fmt.Sprintf("uuid-%d", i)][0]["timestamp"] = nil
		}
	}
	src := newSource(t, f, unthread.Config{})
	refuses(t, src, "timestamp")
	refuses(t, src, "timestamp")
	got := reflectAll(t, src)
	says(t, got[at(1)], nil, nil, nil)
	says(t, got[at(12)], nil, first, true)
}

// A refusal of the key or of its rate says nothing of the ticket, so no ticket ever loses its
// fields for one, however long it lasts.
func TestARefusalOfTheKeyIsNoTickets(t *testing.T) {
	for _, status := range []int{401, 403, 429} {
		f := newFake(t)
		f.ticket(testProject, 1, "open")
		f.failing(map[string]int{"uuid-1": status})
		src := newSource(t, f, unthread.Config{})
		for range 5 {
			refuses(t, src, fmt.Sprint(status))
		}
	}
}

// The others are read in the pass that fails, so the next one asks for the one that did.
func TestAFailedPassKeepsWhatItRead(t *testing.T) {
	f := newFake(t)
	for n := 1; n <= 20; n++ {
		f.ticket(testProject, n, "open")
	}
	src := newSource(t, f, unthread.Config{})
	f.failing(map[string]int{"uuid-1": 502})
	refuses(t, src, "conversation 1:")
	if read := f.readsSoFar(); len(read) != 20 {
		t.Fatalf("%d tickets were read, want all 20", len(read))
	}
	f.failing(nil)
	if got := reflectAll(t, src); len(got) != 20 {
		t.Fatalf("%d nodes", len(got))
	}
	if read := f.readsSoFar(); !slices.Equal(read, []string{"uuid-1"}) {
		t.Errorf("%v were read again", read)
	}
}

// Where Unthread is down for everybody, a pass does not go on to ask about each ticket.
func TestAPassGivesUpWhereManyFail(t *testing.T) {
	f := newFake(t)
	down := map[string]int{}
	for n := 1; n <= 50; n++ {
		f.ticket(testProject, n, "open")
		down[fmt.Sprintf("uuid-%d", n)] = 502
	}
	f.failing(down)
	refuses(t, newSource(t, f, unthread.Config{}), "502")
	if read := f.readsSoFar(); len(read) < 5 || len(read) > 9 {
		t.Errorf("%d tickets were asked about, want the five that end it and those in flight", len(read))
	}
}

func TestMessagesAreReadAFewAtATime(t *testing.T) {
	f := newFake(t)
	f.slow = true
	for n := 1; n <= 20; n++ {
		f.ticket(testProject, n, "open")
	}
	reflectAll(t, newSource(t, f, unthread.Config{}))
	if top := f.top.Load(); top < 2 || top > 4 {
		t.Errorf("%d at once, want a few and no more than 4", top)
	}
}

// Through the store: a deletion is one change of the node, a restart of the iod is none, and the
// fields leave in the change that says the ticket closed.
func TestConvergingADeletion(t *testing.T) {
	ctx := context.Background()
	store := entitytest.Store(t)
	f := newFake(t)
	r := f.ticket(testProject, 1, "open")
	m := f.message(r, second, true)
	start := func() func() int {
		d := httptest.NewServer(iod.New(newSource(t, f, unthread.Config{})).Handler())
		t.Cleanup(d.Close)
		rf := viffio.NewReflector(viffio.HTTP(unthread.Root, d.URL, nil), store, 0)
		wrote := 0
		rf.OnPass(func(p viffio.Pass) { wrote = p.Wrote })
		return func() int {
			t.Helper()
			if err := rf.Reconcile(ctx, entity.Ref{}); err != nil {
				t.Fatal(err)
			}
			return wrote
		}
	}
	node := func() entity.Obj {
		t.Helper()
		e, ok, err := store.Get(entity.RefAt("unthread", "testing", "conversation", fmt.Sprint(1)))
		if err != nil || !ok {
			t.Fatalf("no node: %v", err)
		}
		return entity.ToObj(e.Payload)
	}
	wrote := func(pass func() int, want int) {
		t.Helper()
		if n := pass(); n != want {
			t.Fatalf("the pass wrote %d, want %d", n, want)
		}
	}
	pass := start()
	wrote(pass, 1)
	f.remove(r, m, gone1)
	wrote(pass, 1)
	says(t, node(), gone1, first, true)
	wrote(pass, 0)
	wrote(start(), 0)

	r["status"], r["closedAt"] = "closed", "2026-12-18T10:30:00.000Z"
	wrote(pass, 1)
	says(t, node(), nil, nil, nil)
	if node()["status"] != "closed" {
		t.Fatalf("got %v", node())
	}
}
