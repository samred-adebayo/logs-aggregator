package live

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
	"github.com/samred-adebayo/logs-aggregator/internal/store"
)

var (
	bg = context.Background()
	t0 = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
)

func ln(host, container string, n int, text string) logline.Line {
	return logline.Line{Time: t0.Add(time.Duration(n)), Host: host, Container: container, Stream: logstream.Stdout, Text: text}
}

func open(t testing.TB) (*Tail, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(st), st
}

func send(t testing.TB, tail *Tail, ls ...logline.Line) {
	t.Helper()
	for _, l := range ls {
		if err := tail.Send(l); err != nil {
			t.Fatal(err)
		}
	}
}

func text(ls []logline.Line) string {
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = l.Text
	}
	return strings.Join(out, " ")
}

// drain takes everything that waits, without waiting itself.
func drain(w *Watcher) (string, Position) {
	var all []logline.Line
	for {
		ls, upTo, _ := w.Take()
		all = append(all, ls...)
		if len(ls) == 0 {
			return text(all), upTo
		}
	}
}

func TestEachTabGetsItsContainer(t *testing.T) {
	tail, _ := open(t)
	one, two, other := tail.Join("a", "web"), tail.Join("a", "web"), tail.Join("a", "db")
	anyHost, otherHost := tail.Join("", "web"), tail.Join("b", "web")
	send(t, tail, ln("a", "web", 0, "x"), ln("b", "web", 1, "y"), ln("a", "web", 2, "z"))
	for _, tc := range []struct {
		name string
		w    *Watcher
		want string
	}{{"one", one, "x z"}, {"two", two, "x z"}, {"other container", other, ""}, {"any host", anyHost, "x y z"}, {"other host", otherHost, "y"}} {
		select {
		case <-tc.w.Ready():
			if tc.want == "" {
				t.Errorf("%s: ready with nothing", tc.name)
			}
		default:
			if tc.want != "" {
				t.Errorf("%s: not ready", tc.name)
			}
		}
		// The place counts the lines of every container, so a quiet tab moves on too.
		if got, upTo := drain(tc.w); got != tc.want || upTo != tail.Position() || upTo.ID != 3 {
			t.Errorf("%s: %q up to %v", tc.name, got, upTo)
		}
	}
}

func TestOnlyWhatWasStored(t *testing.T) {
	tail, st := open(t)
	w := tail.Join("", "web")
	l := ln("a", "web", 0, "once")
	l.Occurrence = 1
	send(t, tail, l, l)
	if got, _ := drain(w); got != "once" {
		t.Errorf("with a repeat: %q", got)
	}
	bad := ln("a", "web", 0, "refused")
	bad.Time = time.Time{}
	if err := tail.Send(bad); !errors.Is(err, logline.ErrRefused) {
		t.Errorf("a refused line: %v", err)
	}
	st.Close()
	if err := tail.Send(ln("a", "web", 1, "lost")); err == nil {
		t.Error("no error from a closed store")
	}
	if got, upTo := drain(w); got != "" || upTo.ID != 1 {
		t.Errorf("lines that were not stored: %q up to %v", got, upTo)
	}
}

func TestSlowTab(t *testing.T) {
	for name, tc := range map[string]struct{ lines, size int }{"many": {maxWaiting + 10, 1}, "large": {12, 1 << 20}} {
		t.Run(name, func(t *testing.T) {
			tail, _ := open(t)
			slow, quick := tail.Join("", "web"), tail.Join("", "web")
			body := strings.Repeat("x", tc.size)
			got := 0
			for i := range tc.lines {
				send(t, tail, ln("a", "web", i, body))
				ls, _, _ := quick.Take()
				got += len(ls)
			}
			if got != tc.lines {
				t.Errorf("the other tab got %d of %d", got, tc.lines)
			}
			select {
			case <-slow.Gone():
			default:
				t.Error("not dropped")
			}
			// Its place would say that the tab has the lines it was dropped for.
			if ls, upTo, ok := slow.Take(); ok || ls != nil || upTo != (Position{}) {
				t.Errorf("after being dropped: %d lines up to %v, %v", len(ls), upTo, ok)
			}
			select {
			case <-quick.Gone():
				t.Error("the other tab was dropped")
			default:
			}
			if len(tail.watchers) != 1 || slow.queue != nil {
				t.Errorf("%d watchers left, %d lines kept", len(tail.watchers), len(slow.queue))
			}
			quick.Leave()
			slow.Leave()
			if len(tail.watchers) != 0 {
				t.Error("a watcher is left")
			}
		})
	}
}

func TestOneLargeLine(t *testing.T) {
	tail, _ := open(t)
	w := tail.Join("", "web")
	send(t, tail, ln("a", "web", 0, strings.Repeat("x", maxWaitingBytes+1)))
	if ls, _, _ := w.Take(); len(ls) != 1 {
		t.Error("a line over the limit must still get through alone")
	}
}

func TestTakeInBatches(t *testing.T) {
	tail, _ := open(t)
	w := tail.Join("", "web")
	for i := range takeLines + 1 {
		send(t, tail, ln("a", "web", i, "x"))
	}
	<-w.Ready()
	if ls, upTo, _ := w.Take(); len(ls) != takeLines || upTo.ID != takeLines {
		t.Errorf("first batch: %d lines up to %v", len(ls), upTo)
	}
	select {
	case <-w.Ready():
	default:
		t.Fatal("not ready for the rest")
	}
	if ls, upTo, _ := w.Take(); len(ls) != 1 || upTo.ID != takeLines+1 {
		t.Errorf("the rest: %d lines up to %v", len(ls), upTo)
	}
}

func TestPositions(t *testing.T) {
	tail, st := open(t)
	send(t, tail, ln("a", "web", 0, "x"))
	p := tail.Position()
	if got, ok := ParsePosition(p.String()); !ok || got != p || p.ID != 1 {
		t.Errorf("%v became %v, %t", p, got, ok)
	}
	for _, s := range []string{"", ".", "x", "x.", ".1", "x.-1", "x.1.2", "x.y"} {
		if got, ok := ParsePosition(s); ok {
			t.Errorf("%q is %v", s, got)
		}
	}
	if again := New(st).Position(); again.Run == p.Run || again.ID != p.ID {
		t.Errorf("after a restart: %v, before: %v", again, p)
	}
}

func missed(w *Watcher, after int64) (string, bool, error) {
	var all []logline.Line
	at := after
	ok, err := w.Missed(bg, Position{w.t.run, after}, func(ls []logline.Line, p Position) error {
		all = append(all, ls...)
		if p.ID <= at {
			return fmt.Errorf("went from %d to %d", at, p.ID)
		}
		at = p.ID
		return nil
	})
	return text(all), ok, err
}

func TestMissed(t *testing.T) {
	tail, _ := open(t)
	send(t, tail, ln("a", "web", 0, "1"), ln("a", "db", 1, "2"), ln("b", "web", 2, "3"), ln("a", "web", 3, "4"))
	w := tail.Join("a", "web")
	send(t, tail, ln("a", "web", 4, "5"))
	for after, want := range map[int64]string{0: "1 4", 1: "4", 4: ""} {
		if got, ok, err := missed(w, after); got != want || !ok || err != nil {
			t.Errorf("after %d: %q, %t, %v", after, got, ok, err)
		}
	}
	if _, ok, _ := missed(w, 5); ok {
		t.Error("a place after the join is not one this tab can have")
	}
	if got, _ := drain(w); got != "5" {
		t.Errorf("after joining: %q", got)
	}
	// Large lines go in batches of their own.
	big := strings.Repeat("x", takeBytes/2+1)
	send(t, tail, ln("a", "web", 5, big), ln("a", "web", 6, big))
	late := tail.Join("a", "web")
	var places []int64
	if ok, err := late.Missed(bg, Position{tail.run, 5}, func(_ []logline.Line, p Position) error {
		places = append(places, p.ID)
		return nil
	}); !ok || err != nil || !slices.Equal(places, []int64{6, 7}) {
		// A first batch that named the place of the second would lose its line, if
		// the tab went away between them.
		t.Errorf("large lines: batches up to %v, %t, %v", places, ok, err)
	}
	tail.store = failing{tail.store}
	if _, ok, err := missed(w, 0); ok || err == nil {
		t.Errorf("a store error: %t, %v", ok, err)
	}
}

type failing struct{ Store }

func (failing) After(context.Context, string, string, int64, int64, int, int) ([]logline.Line, int64, error) {
	return nil, 0, errors.New("no")
}

// sized keeps the size of the largest read.
type sized struct {
	Store
	largest int
}

func (s *sized) After(ctx context.Context, host, container string, after, upTo int64, n, size int) ([]logline.Line, int64, error) {
	ls, reached, err := s.Store.After(ctx, host, container, after, upTo, n, size)
	read := 0
	for _, l := range ls {
		read += len(l.Text)
	}
	s.largest = max(s.largest, read)
	return ls, reached, err
}

// However long the lines are, little of them is in memory at once. A tab that
// goes away after any batch can come back with its place and gets the rest.
func TestMissedLongLines(t *testing.T) {
	tail, _ := open(t)
	store := &sized{Store: tail.store}
	tail.store = store
	const long = 400 << 10
	var want []int64
	for i := range 24 {
		container, body := "web", "x"
		if i%5 == 4 {
			container = "db"
		} else {
			want = append(want, int64(i+1))
		}
		if i%3 != 0 {
			body = strings.Repeat("x", long)
		}
		send(t, tail, ln("a", container, i, body))
	}
	w := tail.Join("", "web")
	// from catches up after a place, and returns the lines and where each batch ended.
	from := func(after int64) (ids, places []int64) {
		ok, err := w.Missed(bg, Position{tail.run, after}, func(ls []logline.Line, p Position) error {
			for _, l := range ls {
				ids = append(ids, l.ID)
			}
			places = append(places, p.ID)
			return nil
		})
		if !ok || err != nil {
			t.Fatalf("after %d: %t, %v", after, ok, err)
		}
		return ids, places
	}
	ids, places := from(0)
	if !slices.Equal(ids, want) || places[len(places)-1] != w.start {
		t.Errorf("lines %v up to %v, want %v up to %d", ids, places, want, w.start)
	}
	if store.largest >= readBytes+long {
		t.Errorf("%d bytes in one read", store.largest)
	}
	for _, at := range places {
		rest := slices.DeleteFunc(slices.Clone(want), func(id int64) bool { return id <= at })
		if ids, _ := from(at); !slices.Equal(ids, rest) {
			t.Errorf("coming back at %d: %v, want %v", at, ids, rest)
		}
	}
}

// many is a store with one line of "web" at each id.
type many struct {
	Store
	reads int
}

func (m *many) After(_ context.Context, _, _ string, after, upTo int64, n, _ int) ([]logline.Line, int64, error) {
	m.reads++
	var out []logline.Line
	for id := after + 1; id <= upTo && len(out) < n; id++ {
		out = append(out, logline.Line{ID: id, Text: "x"})
		after = id
	}
	return out, after, nil
}

func TestTooMuchMissed(t *testing.T) {
	tail, _ := open(t)
	m := &many{Store: tail.store}
	tail.store, tail.last = m, 1_000_000
	w := tail.Join("", "web")
	if got, ok, err := missed(w, w.start-maxMissed); !ok || err != nil || strings.Count(got, "x") != maxMissed {
		t.Errorf("at the limit: %t, %v", ok, err)
	}
	if _, ok, err := missed(w, w.start-maxMissed-1); ok || err != nil {
		t.Errorf("over the limit: %t, %v", ok, err)
	}
	m.reads = 0
	if _, ok, _ := missed(w, w.start-maxScan-1); ok || m.reads != 0 {
		t.Errorf("too many lines of all containers: %t after %d reads", ok, m.reads)
	}
}

// overtaking is a store in which the first line is slow: it has its id, and
// before Add returns, another agent sends the second line.
type overtaking struct {
	Store
	tail   *Tail
	second chan error
	ids    int64
}

func (o *overtaking) Add(l logline.Line) (int64, error) {
	o.ids++
	id := o.ids
	if id == 1 {
		send := func() { o.second <- o.tail.Send(ln("a", "web", 2, "2")) }
		if o.tail.storing.TryLock() {
			// Nothing holds the second line back, so it goes all the way now.
			o.tail.storing.Unlock()
			send()
		} else {
			go send()
		}
	}
	return id, nil
}

// The tabs get lines in the order of their ids, also when two agents send at
// once. Otherwise a tab would be told that it has line 1 while it is on its way.
func TestNoLineOvertakes(t *testing.T) {
	st := &overtaking{second: make(chan error, 1)}
	tail := &Tail{store: st, run: "run", watchers: map[*Watcher]struct{}{}}
	st.tail = tail
	w := tail.Join("", "web")
	send(t, tail, ln("a", "web", 1, "1"))
	if err := <-st.second; err != nil {
		t.Fatal(err)
	}
	if got, upTo := drain(w); got != "1 2" || upTo.ID != 2 {
		t.Errorf("%q up to %v", got, upTo)
	}
}

// Tabs come and go while two agents send. Each must see every line after the
// place it names exactly once, in the order of the ids, whatever the timing.
func TestJoinWhileLinesArrive(t *testing.T) {
	tail, _ := open(t)
	const total = 1500
	var agents, tabs sync.WaitGroup
	for a := range 2 {
		agents.Go(func() {
			for i := range total / 2 {
				if err := tail.Send(ln("a", "web", a*total+i, "x")); err != nil {
					t.Error(err)
				}
			}
		})
	}
	for range 8 {
		tabs.Go(func() {
			var at int64
			for at < total {
				w := tail.Join("", "web")
				got := func(ls []logline.Line, p Position) error {
					for _, l := range ls {
						if l.ID != at+1 {
							t.Errorf("line %d after %d", l.ID, at)
						}
						at = l.ID
					}
					if p.ID != at {
						t.Errorf("at %d, said to be at %v", at, p)
					}
					return nil
				}
				if ok, err := w.Missed(bg, Position{tail.run, at}, got); !ok || err != nil {
					t.Errorf("missed: %t, %v", ok, err)
				}
				// Follow for a moment, then leave with lines still waiting.
				for range 3 {
					select {
					case <-w.Ready():
						ls, upTo, _ := w.Take()
						got(ls, upTo)
					case <-time.After(5 * time.Millisecond):
					}
				}
				w.Leave()
				if t.Failed() {
					return
				}
			}
		})
	}
	agents.Wait()
	tabs.Wait()
	if len(tail.watchers) != 0 {
		t.Errorf("%d watchers left", len(tail.watchers))
	}
}

// recognising is a store that asks of each line whether it reports an error.
type recognising struct{ Store }

// recognised keeps the last answer, so that the call is not compiled away.
var recognised bool

func (r recognising) Add(l logline.Line) (int64, error) {
	recognised = logline.IsError(l.Text)
	return r.Store.Add(l)
}

// BenchmarkSend measures storing a line with no tab, with ten that keep up, and
// with ten that never read, and with no tab but errors recognised on the way.
func BenchmarkSend(b *testing.B) {
	for _, tc := range []struct {
		name  string
		tabs  int
		reads bool
	}{{"no tab", 0, false}, {"10 tabs", 10, true}, {"10 stuck tabs", 10, false}, {"no tab, errors recognised", 0, false}} {
		b.Run(tc.name, func(b *testing.B) {
			tail, _ := open(b)
			if tc.name == "no tab, errors recognised" {
				tail.store = recognising{tail.store}
			}
			ctx, cancel := context.WithCancel(bg)
			defer cancel()
			for range tc.tabs {
				w := tail.Join("", "web")
				if !tc.reads {
					continue
				}
				go func() {
					for {
						select {
						case <-w.Ready():
							w.Take()
						case <-ctx.Done():
							return
						}
					}
				}()
			}
			i := 0
			for b.Loop() {
				i++
				if err := tail.Send(ln("a", "web", i, "GET /products 200 14ms")); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
