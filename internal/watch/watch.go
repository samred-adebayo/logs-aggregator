// Package watch follows every container: the ones running now, the ones
// that start later, and the ones that restart. It also reads each stopped
// container once at start.
package watch

import (
	"context"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/follow"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
)

// Source reads logs and also says which containers are running, which have
// stopped, and when containers start.
type Source interface {
	follow.LogSource
	// Running returns the IDs of the running containers.
	Running(ctx context.Context) ([]string, error)
	// Stopped returns the IDs of the containers that have exited or are dead.
	Stopped(ctx context.Context) ([]string, error)
	// Starts sends the ID of each container that starts. It sends a failure
	// of the underlying stream on the error channel, and closes the ID
	// channel when it ends.
	Starts(ctx context.Context) (<-chan string, <-chan error)
}

// lockedWriter makes every Write atomic with respect to the other writers
// that share its mutex.
type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

type state struct {
	active  bool
	restart bool
	pos     follow.Position
	// failures counts the failed tries in a row that sent nothing.
	failures int
	// waiting is true while a retry is pending.
	waiting bool
	timer   *time.Timer
}

// retryWait is the wait before the try that follows failed tries in a row:
// 250 ms, doubling, never more than 15 s. The numbers are those of the hub
// link (ADR 0035).
func retryWait(failed int) time.Duration {
	const minWait, maxWait = 250 * time.Millisecond, 15 * time.Second
	d := minWait
	for i := 0; i < failed && d < maxWait; i++ {
		d *= 2
	}
	return min(d, maxWait)
}

type finished struct {
	id   string
	name string
	pos  follow.Position
	err  error
	// gone is set when a retry found the container no longer running.
	gone bool
}

// Run follows each running container and each container that starts
// later, and reads each stopped container once at start (a read error on one
// is not retried, because it is not running), sending log lines to sink and writing stopped messages to out and
// per-container errors to errOut.
// A container that restarts is reopened from the last line sent, so no
// line is handed to the sink twice. Run returns nil when ctx is cancelled, after every
// follower has returned, and an error if listing running or stopped containers or the event
// stream fails.
// A follower that ends with an error is opened again from its saved
// position while the container is still running.
func Run(ctx context.Context, src Source, sink logline.Sink, out, errOut io.Writer) error {
	return run(ctx, src, sink, out, errOut, retryWait)
}

// Resumer says where to start reading a container that this run has not read
// yet (ADR 0046).
type Resumer interface {
	// ResumeFrom returns the Docker time of the newest line already stored for
	// the container, or the zero time when there is none. It may wait. An error
	// goes through the same retry as a failed Inspect.
	ResumeFrom(ctx context.Context, info logline.ContainerInfo) (time.Time, error)
}

// resumeMargin is how long before the answer a container is read from, so that
// lines stamped exactly at it, and lines slightly out of time order, are read
// again. The hub skips them as repeats (ADR 0035).
const resumeMargin = time.Second

// RunFrom is Run, except that a container this run has not read yet is opened
// at the time res answers minus one second, and from the start when it answers
// the zero time. Reopens use the saved position and do not ask again. A start
// event that arrives while res is answering is honoured when the follower ends.
func RunFrom(ctx context.Context, src Source, sink logline.Sink, res Resumer, out, errOut io.Writer) error {
	return runFrom(ctx, src, sink, res, out, errOut, retryWait)
}

func run(ctx context.Context, src Source, sink logline.Sink, out, errOut io.Writer, wait func(failed int) time.Duration) error {
	return runFrom(ctx, src, sink, nil, out, errOut, wait)
}

func runFrom(ctx context.Context, src Source, sink logline.Sink, res Resumer, out, errOut io.Writer, wait func(failed int) time.Duration) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// The mutex covers the two message writers only. The sink is not under it:
	// a Send that blocks (a hub client at its limit) must not stop this loop
	// from writing messages and handling start events. A sink is safe for
	// concurrent use, and sends one line per call.
	mu := &sync.Mutex{}
	lout := lockedWriter{mu, out}
	lerr := lockedWriter{mu, errOut}

	// Subscribe before listing, so a container that starts in between is not missed.
	starts, errs := src.Starts(runCtx)
	ids, err := src.Running(runCtx)
	if err != nil {
		return fmt.Errorf("listing containers: %w", err)
	}

	stopped, err := src.Stopped(runCtx)
	if err != nil {
		return fmt.Errorf("listing stopped containers: %w", err)
	}

	states := map[string]*state{}
	fin := make(chan finished)
	retry := make(chan string)
	active := 0

	// launch opens a container. A retry first asks Docker whether the
	// container is still running.
	launch := func(id string, isRetry bool) {
		st := states[id]
		if st == nil {
			st = &state{}
			states[id] = st
		}
		st.active = true
		st.waiting = false
		active++
		pos := st.pos
		go func() {
			f := finished{id: id, pos: pos}
			if isRetry {
				ids, err := src.Running(runCtx)
				if err != nil {
					f.err = fmt.Errorf("listing containers: %w", err)
					fin <- f
					return
				}
				if !slices.Contains(ids, id) {
					f.gone = true
					fin <- f
					return
				}
			}
			info, err := src.Inspect(runCtx, id)
			if err != nil {
				f.err = fmt.Errorf("container %q: %w", id, err)
			} else {
				f.name = info.Name
				if res != nil && pos.Time.IsZero() && pos.Seen == 0 {
					t, err := res.ResumeFrom(runCtx, info)
					if err != nil {
						f.err = fmt.Errorf("container %q: asking the hub where to resume: %w", id, err)
						fin <- f
						return
					}
					if !t.IsZero() {
						pos = follow.Position{Time: t.Add(-resumeMargin)}
					}
				}
				f.pos, f.err = follow.Stream(runCtx, src, id, info, pos, sink)
			}
			fin <- f
		}()
	}

	for _, id := range ids {
		if st := states[id]; st == nil || !st.active {
			launch(id, false)
		}
	}

	// A container in both lists, or listed twice, is opened once.
	for _, id := range stopped {
		if st := states[id]; st == nil || !st.active {
			launch(id, false)
		}
	}

	var result error
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case id, ok := <-starts:
			if !ok {
				starts = nil
				continue
			}
			if st := states[id]; st != nil && st.active {
				st.restart = true
			} else {
				launch(id, false)
			}
		case id := <-retry:
			// A timer can fire after a start event has already reopened the
			// container: only a container still waiting is opened.
			if st := states[id]; st != nil && st.waiting && !st.active {
				launch(id, true)
			}
		case err, ok := <-errs:
			if !ok {
				errs = nil
				continue
			}
			if runCtx.Err() == nil {
				result = fmt.Errorf("docker events: %w", err)
			}
			break loop
		case f := <-fin:
			active--
			st := states[f.id]
			st.active = false
			started := st.pos
			st.pos = f.pos
			if f.gone {
				st.failures = 0
				// A start event that arrived during the "still running" check
				// is honoured, not lost.
				if st.restart {
					st.restart = false
					launch(f.id, false)
				}
				continue
			}
			if runCtx.Err() == nil {
				if f.err == nil {
					fmt.Fprintf(lout, "container %q stopped\n", f.name)
					st.failures = 0
				} else {
					if !f.pos.Time.Equal(started.Time) || f.pos.Seen != started.Seen {
						st.failures = 0
					}
					st.failures++
					if st.failures == 1 {
						fmt.Fprintf(lerr, "agent: %v (trying again)\n", f.err)
					}
					if st.restart {
						st.restart = false
						launch(f.id, false)
						continue
					}
					st.waiting = true
					id := f.id
					st.timer = time.AfterFunc(wait(st.failures-1), func() {
						select {
						case retry <- id:
						case <-runCtx.Done():
						}
					})
					continue
				}
			}
			if st.restart {
				st.restart = false
				launch(f.id, false)
			}
		}
	}

	for _, st := range states {
		if st.timer != nil {
			st.timer.Stop()
		}
	}
	cancel()
	for active > 0 {
		<-fin
		active--
	}
	return result
}
