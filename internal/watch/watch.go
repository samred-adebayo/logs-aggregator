// Package watch follows every container: the ones running now, the ones
// that start later, and the ones that restart.
package watch

import (
	"context"
	"fmt"
	"io"
	"sync"

	"github.com/samred-adebayo/logs-aggregator/internal/follow"
)

// Source reads logs and also says which containers are running and when
// containers start.
type Source interface {
	follow.LogSource
	// Running returns the IDs of the running containers.
	Running(ctx context.Context) ([]string, error)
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
}

type finished struct {
	id   string
	name string
	pos  follow.Position
	err  error
}

// Run follows every running container and every container that starts
// later, printing to out (log lines) and errOut (per-container errors).
// A container that restarts is reopened from the last line printed, so no
// line is printed twice. Run returns nil when ctx is cancelled, after every
// follower has returned, and an error if listing containers or the event
// stream fails.
func Run(ctx context.Context, src Source, out, errOut io.Writer) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	mu := &sync.Mutex{}
	lout := lockedWriter{mu, out}
	lerr := lockedWriter{mu, errOut}

	// Subscribe before listing, so a container that starts in between is not missed.
	starts, errs := src.Starts(runCtx)
	ids, err := src.Running(runCtx)
	if err != nil {
		return fmt.Errorf("listing containers: %w", err)
	}

	states := map[string]*state{}
	fin := make(chan finished)
	active := 0

	launch := func(id string) {
		st := states[id]
		if st == nil {
			st = &state{}
			states[id] = st
		}
		st.active = true
		active++
		pos := st.pos
		go func() {
			f := finished{id: id, pos: pos}
			name, err := src.Name(runCtx, id)
			if err != nil {
				f.err = fmt.Errorf("container %q: %w", id, err)
			} else {
				f.name = name
				f.pos, f.err = follow.Stream(runCtx, src, id, name, pos, lout)
			}
			fin <- f
		}()
	}

	for _, id := range ids {
		if st := states[id]; st == nil || !st.active {
			launch(id)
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
				launch(id)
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
			st.pos = f.pos
			if runCtx.Err() == nil {
				if f.err != nil {
					fmt.Fprintf(lerr, "agent: %v\n", f.err)
				} else {
					fmt.Fprintf(lout, "container %q stopped\n", f.name)
				}
			}
			if st.restart {
				st.restart = false
				launch(f.id)
			}
		}
	}

	cancel()
	for active > 0 {
		<-fin
		active--
	}
	return result
}
