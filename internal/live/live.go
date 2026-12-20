// Package live hands each line to the open tabs of the hub's page, right after
// the store has it (ADR 0032). Tail stands between receiving and storing: it is
// the hub's sink, and it passes every line on to the store first. A tab joins
// as a Watcher. Storing never waits for one: a watcher that falls too far
// behind is dropped, and its tab comes back for what it missed.
package live

import (
	"context"
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/logline"
)

const (
	// maxWaiting and maxWaitingBytes are how much may wait for one watcher. The
	// text is shared between watchers, so many tabs do not multiply it.
	maxWaiting      = 5000
	maxWaitingBytes = 8 << 20

	// takeLines and takeBytes bound one batch, unless its first line is longer.
	takeLines = 500
	takeBytes = 256 << 10

	// A watcher that comes back gets at most maxMissed lines, and the store looks
	// through at most maxScan lines of all containers for them, scanStep at a time.
	maxMissed = 5000
	maxScan   = 50_000
	scanStep  = 2000

	// readBytes ends one read of missed lines early, at the line that reaches it.
	// Until a tab has taken them, its lines stay in memory, and while they are
	// read, nothing can be stored.
	readBytes = 1 << 20
)

// Store is what Tail asks of the hub's store.
type Store interface {
	// Add stores a line and returns its id, or 0 for a repeat that it skipped.
	// Ids go up, and none is given twice while the store is open.
	Add(logline.Line) (int64, error)
	// LastID returns the highest id given so far.
	LastID() int64
	// After returns lines with after < id <= upTo, by id: up to n, or up to the
	// one with which their text reaches size bytes. It also returns the id up to
	// which these are all.
	After(ctx context.Context, host, container string, after, upTo int64, n, size int) ([]logline.Line, int64, error)
	// Latest says where an agent can resume. Tail only passes it on.
	Latest(ctx context.Context, host, container, containerID string) (time.Time, bool, error)
}

// Position is a place in the order in which the hub stored its lines: after
// the line with this id. Run names one run of the hub. After a restart the
// store may give the id of a deleted line to a new one, so a position of
// another run says nothing.
type Position struct {
	Run string
	ID  int64
}

func (p Position) String() string { return fmt.Sprintf("%s.%d", p.Run, p.ID) }

// ParsePosition reads what String wrote.
func ParsePosition(s string) (Position, bool) {
	run, id, ok := strings.Cut(s, ".")
	n, err := strconv.ParseInt(id, 10, 64)
	if !ok || run == "" || err != nil || n < 0 {
		return Position{}, false
	}
	return Position{Run: run, ID: n}, true
}

// Tail is a logline.Sink that stores each line and then hands it to the
// watchers of its container.
type Tail struct {
	store Store
	run   string

	// storing is held from before a line is stored until the watchers have it,
	// so that they get the lines in the order of their ids.
	storing sync.Mutex

	// mu guards what follows, and the queue of every watcher. It is held for
	// moments only, never while the store or a browser is at work.
	mu       sync.Mutex
	last     int64 // the id of the last line handed on
	watchers map[*Watcher]struct{}
}

// New returns a Tail in front of s. From then on every line must go through it.
func New(s Store) *Tail {
	return &Tail{store: s, run: rand.Text(), last: s.LastID(), watchers: map[*Watcher]struct{}{}}
}

// Send stores the line and, if it was really added, hands it to its watchers.
func (t *Tail) Send(l logline.Line) error {
	t.storing.Lock()
	defer t.storing.Unlock()
	id, err := t.store.Add(l)
	if err != nil || id == 0 {
		return err
	}
	l.ID = id
	t.mu.Lock()
	defer t.mu.Unlock()
	t.last = id
	for w := range t.watchers {
		if w.container == l.Container && (w.host == "" || w.host == l.Host) {
			w.offer(l)
		}
	}
	return nil
}

// Latest passes the question on to the store. The hub looks for this method on
// its sink, and without it agents would read every old line again.
func (t *Tail) Latest(ctx context.Context, host, container, containerID string) (time.Time, bool, error) {
	return t.store.Latest(ctx, host, container, containerID)
}

// Position returns the place after the last line handed on. Every line up to
// it can be read from the store. Ask for it before reading stored lines: those
// that are stored meanwhile then come after it, and none is missed.
func (t *Tail) Position() Position {
	t.mu.Lock()
	defer t.mu.Unlock()
	return Position{Run: t.run, ID: t.last}
}

// Watcher is one open tab. One goroutine at a time may use it.
type Watcher struct {
	t               *Tail
	host, container string
	start           int64

	// Guarded by t.mu.
	queue []logline.Line
	bytes int
	ready chan struct{} // holds one value while the queue is not empty
	gone  chan struct{} // closed when the watcher was dropped
}

// Join adds a watcher for one container. An empty host means every host. It
// gets every line handed on after Start. Call Leave when done.
func (t *Tail) Join(host, container string) *Watcher {
	w := &Watcher{t: t, host: host, container: container, ready: make(chan struct{}, 1), gone: make(chan struct{})}
	t.mu.Lock()
	defer t.mu.Unlock()
	// In one step with joining, so each line is either up to start, and in the
	// store, or after it, and in the queue.
	w.start = t.last
	t.watchers[w] = struct{}{}
	return w
}

// Leave removes the watcher. Leaving twice, or after being dropped, is fine.
func (w *Watcher) Leave() {
	w.t.mu.Lock()
	defer w.t.mu.Unlock()
	delete(w.t.watchers, w)
	w.queue, w.bytes = nil, 0
}

// offer adds a line to the queue, or drops the watcher when too much waits.
// The caller holds t.mu.
func (w *Watcher) offer(l logline.Line) {
	if len(w.queue) >= maxWaiting || (len(w.queue) > 0 && w.bytes+len(l.Text) > maxWaitingBytes) {
		delete(w.t.watchers, w)
		w.queue, w.bytes = nil, 0
		close(w.gone)
		return
	}
	w.queue = append(w.queue, l)
	w.bytes += len(l.Text)
	w.wake()
}

func (w *Watcher) wake() {
	select {
	case w.ready <- struct{}{}:
	default:
	}
}

// Start is the place at which the watcher joined.
func (w *Watcher) Start() Position { return Position{Run: w.t.run, ID: w.start} }

// Ready receives a value when Take has lines to give.
func (w *Watcher) Ready() <-chan struct{} { return w.ready }

// Gone is closed when the watcher was dropped for falling behind.
func (w *Watcher) Gone() <-chan struct{} { return w.gone }

// batch says how many lines from the front make one batch, and their size. A
// batch stays small, so that a slow browser gets each one in time.
func batch(lines []logline.Line) (n, size int) {
	for n < len(lines) && n < takeLines && (n == 0 || size+len(lines[n].Text) <= takeBytes) {
		size += len(lines[n].Text)
		n++
	}
	return n, size
}

// Take returns the lines that wait, at most one batch of them, and the place up
// to which the watcher then has everything. If more wait, Ready says so again.
// It reports false when the watcher was dropped: its lines are gone, and a place
// would skip them.
func (w *Watcher) Take() ([]logline.Line, Position, bool) {
	w.t.mu.Lock()
	defer w.t.mu.Unlock()
	select {
	case <-w.gone:
		return nil, Position{}, false
	default:
	}
	n, size := batch(w.queue)
	lines := w.queue[:n:n]
	w.queue, w.bytes = w.queue[n:], w.bytes-size
	if len(w.queue) > 0 {
		w.wake()
		return lines, Position{Run: w.t.run, ID: lines[n-1].ID}, true
	}
	w.queue = nil // give the memory back
	return lines, Position{Run: w.t.run, ID: w.t.last}, true
}

// Missed reads from the store what a tab missed between after, which it has
// seen, and Start. It hands the lines to send in batches, each with the place
// it reaches, and holds nothing of the store meanwhile. It reports false when
// that is too much; some batches may have been sent by then. The caller has
// checked that after is of this run.
func (w *Watcher) Missed(ctx context.Context, after Position, send func([]logline.Line, Position) error) (bool, error) {
	if after.ID > w.start || w.start-after.ID > maxScan {
		return false, nil
	}
	count := 0
	for from := after.ID; from < w.start; {
		lines, to, err := w.t.store.After(ctx, w.host, w.container, from, min(from+scanStep, w.start), takeLines, readBytes)
		if err != nil {
			return false, err
		}
		if count += len(lines); count > maxMissed {
			return false, nil
		}
		from = to
		for len(lines) > 0 {
			n, _ := batch(lines)
			at := lines[n-1].ID
			if n == len(lines) {
				at = to
			}
			if err := send(lines[:n], Position{Run: w.t.run, ID: at}); err != nil {
				return false, err
			}
			lines = lines[n:]
		}
	}
	return true, nil
}

var _ logline.Sink = (*Tail)(nil)
