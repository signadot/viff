package slack

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/entity"
)

// cardsRig is a card service that does not answer about a card that says "fatal", nor about any while
// down, and that fails on one that says "failing" as often as failing says; and Cards that ask it on a clock of the test's.
type cardsRig struct {
	*Cards
	t       *testing.T
	at      time.Time
	down    bool
	broken  bool // it fails on every card
	failing int
	srv     *httptest.Server
	about   map[string]int // the times it was asked, by the card
	asked   int
	logged  int
}

func newCardsRig(t *testing.T) *cardsRig {
	r := &cardsRig{t: t, at: time.Unix(1_790_000_000, 0), about: map[string]int{}}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.asked++
		raw := make([]byte, req.ContentLength)
		_, _ = io.ReadFull(req.Body, raw)
		r.about[strings.Split(string(raw), `"`)[5]]++
		if r.broken {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if strings.Contains(string(raw), "failing") && r.failing > 0 {
			r.failing--
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if r.down || strings.Contains(string(raw), "fatal") {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `{"blocks": [{"type": "divider"}]}`)
	}))
	t.Cleanup(r.srv.Close)
	r.Cards = NewCards(r.srv.URL)
	r.now = func() time.Time { return r.at }
	return r
}

// shows is whether a card that says s is drawn.
func (r *cardsRig) shows(s string) bool {
	in := ir.FromMap(map[string]*ir.Node{"ui": entity.Obj{"says": s}.Payload()})
	got, _ := r.draw(r.t.Context(), in, func(string, ...any) { r.logged++ })
	return len(got.blocks) > 0
}

// A SERVICE THAT DOES NOT ANSWER IS ASKED ONCE A PASS AT MOST, and less often each time, so that a
// message does not wait out the cards of all the others.
func TestADownServiceIsLeftAlone(t *testing.T) {
	r := newCardsRig(t)
	r.down = true
	for range 60 { // five minutes of passes
		for i := range 20 {
			r.shows(fmt.Sprint("card ", i))
		}
		r.at = r.at.Add(5 * time.Second)
	}
	if r.asked < 5 || r.asked > 8 || r.logged != r.asked {
		t.Errorf("asked %d times in five minutes, and logged %d", r.asked, r.logged)
	}
	r.down = false
	r.at = r.at.Add(longestPause)
	for i := range 10 {
		if !r.shows(fmt.Sprint("new card ", i)) {
			t.Errorf("card %d is not drawn once the service is back", i)
		}
	}
}

// CARDS THE SERVICE CANNOT LIVE THROUGH do not keep a new one from being drawn, however many they are,
// and each is asked for less and less often.
func TestFatalCardsDoNotHoldUpTheRest(t *testing.T) {
	for _, bad := range []int{1, 3, 100} {
		r := newCardsRig(t)
		pass := func(more ...string) (last bool) {
			for i := range bad {
				r.shows(fmt.Sprint("fatal ", i))
			}
			for _, m := range more { // after the others, as the last input of a pass is
				last = r.shows(m)
			}
			r.at = r.at.Add(5 * time.Second)
			return last
		}
		for range 2 * 60 * 12 { // two hours of passes, in which each has failed
			pass()
		}
		if n := r.about["fatal 0"]; n < 1 || n > 30 {
			t.Errorf("one of %d fatal cards was asked for %d times in two hours", bad, n)
		}
		for took := 0; !pass("fine"); took++ {
			if took > 13 {
				t.Errorf("beside %d fatal cards, a new one is not drawn within a minute", bad)
				break
			}
		}
	}
}

// NOR WHERE THE PASSES ARE FAR APART.
func TestFatalCardsDoNotHoldUpTheRestOfRarePasses(t *testing.T) {
	for _, every := range []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute} {
		r := newCardsRig(t)
		fine, passes := false, 0
		for ; passes < 60 && !fine; passes++ {
			for i := range 3 {
				r.shows(fmt.Sprint("fatal ", i))
			}
			fine = passes >= 20 && r.shows("fine")
			r.at = r.at.Add(every)
		}
		if passes > 23 {
			t.Errorf("every %v, beside 3 fatal cards, a new one is drawn after %d passes", every, passes-20)
		}
	}
}

// AN OUTAGE COSTS NO CARD ITS TURN: all are drawn within a minute of the service's return, however long
// it was away, and whether it was not there, answered that it is down, or failed on everything.
func TestEveryCardComesBackWithTheService(t *testing.T) {
	for name, out := range map[string]func(*cardsRig) (back func()){
		"not there": func(r *cardsRig) func() {
			there := r.url
			r.url = "http://127.0.0.1:1"
			return func() { r.url = there }
		},
		"down":    func(r *cardsRig) func() { r.down = true; return func() { r.down = false } },
		"failing": func(r *cardsRig) func() { r.broken = true; return func() { r.broken = false } },
	} {
		t.Run(name, func(t *testing.T) {
			r := newCardsRig(t)
			all := func() (n int) {
				for i := range 20 {
					if r.shows(fmt.Sprint("card ", i)) {
						n++
					}
				}
				r.at = r.at.Add(5 * time.Second)
				return n
			}
			back := out(r)
			for range 60 * 12 {
				all()
			}
			back()
			n := 0
			for range 13 {
				n = all()
			}
			if n != 20 {
				t.Errorf("%d of 20 cards are drawn a minute after the service came back", n)
			}
		})
	}
}

// A SERVICE THAT FAILS ON A CARD IS ASKED A FEW TIMES, since it may have been the service's bad moment,
// and then no more; and the others do not wait for it.
func TestACardFailedOnIsAskedForAgain(t *testing.T) {
	for fails, want := range map[int]int{1: 2, 100: failsOf} {
		r := newCardsRig(t)
		r.failing = fails
		drawn := false
		for range 60 * 12 {
			drawn = r.shows("failing")
			if !r.shows("fine") {
				t.Fatal("the other card waits")
			}
			r.at = r.at.Add(5 * time.Second)
		}
		if n := r.about["failing"]; n != want || drawn != (fails == 1) {
			t.Errorf("failing %d times: asked %d times, want %d; drawn %v", fails, n, want, drawn)
		}
	}
}

// WHAT WAS DRAWN IS KEPT WHILE IT IS ASKED FOR, however many there are, and not after.
func TestDrawnCardsAreKeptWhileTheyStand(t *testing.T) {
	r := newCardsRig(t)
	const n = 1500
	pass := func() {
		for i := range n {
			r.shows(fmt.Sprint(i))
		}
		r.at = r.at.Add(5 * time.Second)
	}
	pass()
	pass()
	if r.asked != n {
		t.Errorf("asked %d times about %d cards", r.asked, n)
	}
	r.at = r.at.Add(2 * keepDrawn)
	r.shows("another")
	if len(r.drawn) != 1 {
		t.Errorf("%d cards kept that nothing asks for", len(r.drawn)-1)
	}
}
