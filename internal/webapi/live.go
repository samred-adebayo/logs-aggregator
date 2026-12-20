package webapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/live"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
)

const (
	// beatTime is how often a stream says something even when no line arrives.
	// Proxies and tunnels cut a connection that stays quiet, often after a minute.
	beatTime = 15 * time.Second
	// sendTime is how long sendBytes, or less, may take on their way to the
	// browser. A long line goes out in many such pieces: a browser that reads
	// slowly gets all of it, and one that stopped reading holds up a piece.
	sendTime  = 30 * time.Second
	sendBytes = 64 << 10
)

// stream writes one tab's Server-Sent Events.
type stream struct {
	w  http.ResponseWriter
	rc *http.ResponseController

	mu   sync.Mutex // guards over, and setting the time limit
	over bool
}

var errOver = errors.New("the stream is over")

// limit sets how long the next piece may take, in place of the server's limit
// for a whole answer.
func (s *stream) limit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.over {
		return errOver
	}
	// The error says that w is not a network connection, as in a test.
	_ = s.rc.SetWriteDeadline(time.Now().Add(sendTime))
	return nil
}

// stop makes an event that is being sent fail at once, and every later one.
func (s *stream) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.over = true
	_ = s.rc.SetWriteDeadline(time.Now())
}

// event sends one event with v as JSON. A newline would end the event, and JSON
// has none: one in a log line is written as \n, so no line can forge an event.
func (s *stream) event(name string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	for _, part := range [][]byte{[]byte("event: " + name + "\ndata: "), data, []byte("\n\n")} {
		for piece := range slices.Chunk(part, sendBytes) {
			if err := s.limit(); err != nil {
				return err
			}
			if _, err := s.w.Write(piece); err != nil {
				return err
			}
		}
	}
	return s.rc.Flush()
}

type positionJSON struct {
	Position string `json:"position"`
}

type resetJSON struct {
	Position string `json:"position"`
	Reason   string `json:"reason"`
}

type batchJSON struct {
	Position string     `json:"position"`
	Lines    []lineJSON `json:"lines"`
}

func (s *stream) lines(lines []logline.Line, upTo live.Position) error {
	return s.event("lines", batchJSON{Position: upTo.String(), Lines: toJSON(lines)})
}

// live sends a container's new lines for as long as the tab stays (ADR 0032),
// after those it missed since the position in "after". It prints nothing,
// however the stream ends: the page notices, and asks again.
func (h *handler) live(w http.ResponseWriter, r *http.Request, q url.Values) {
	container := q.Get("container")
	if container == "" {
		h.fail(w, http.StatusBadRequest, "container is required")
		return
	}
	var after live.Position
	if s := q.Get("after"); s != "" {
		var ok bool
		if after, ok = live.ParsePosition(s); !ok {
			h.fail(w, http.StatusBadRequest, "after is not a position this API gave")
			return
		}
	}

	// Looked up again, because the login may have ended since the check at the
	// door. From here on, ending it ends the stream.
	ended := context.Background()
	session, ok := h.openSession(r)
	if h.auth != nil {
		if ok {
			ended, ok = h.auth.Open(session)
		}
		if !ok {
			h.fail(w, http.StatusUnauthorized, "log in first")
			return
		}
	}

	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream")
	hdr.Set("X-Content-Type-Options", "nosniff")
	// Both ask what stands in between not to keep the lines back: no-transform
	// means no compressing, and the other one is nginx's.
	hdr.Set("Cache-Control", "no-store, no-transform")
	hdr.Set("X-Accel-Buffering", "no")
	if r.Method == http.MethodHead {
		return
	}

	watcher := h.tail.Join(q.Get("host"), container)
	defer watcher.Leave()
	s := &stream{w: w, rc: http.NewResponseController(w)}

	// One goroutine waits for whatever ends the stream, because this one may be
	// stuck sending to a browser that no longer reads.
	ctx, cancel := context.WithCancel(r.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-ctx.Done():
		case <-ended.Done():
		case <-watcher.Gone():
		}
		cancel()
		s.stop()
	}()
	defer func() { cancel(); <-stopped }()

	if after == (live.Position{}) {
		after = watcher.Start()
	}
	if s.event("ready", positionJSON{after.String()}) != nil {
		return
	}
	reason := "restart"
	if after.Run == watcher.Start().Run {
		reason = "missed"
		all, err := watcher.Missed(ctx, after, s.lines)
		if err != nil {
			if ctx.Err() == nil {
				fmt.Fprintf(h.errOut, "hub: live: %v\n", err)
			}
			return
		}
		if all {
			reason = ""
		}
	}
	if reason != "" && s.event("reset", resetJSON{watcher.Start().String(), reason}) != nil {
		return
	}

	beat := time.NewTicker(h.beatTime)
	defer beat.Stop()
	for {
		quiet := false
		select {
		case <-ctx.Done():
			return
		case <-watcher.Ready():
		case <-beat.C:
			// Nothing else notices that the session's days are over.
			if h.auth != nil && !h.auth.Valid(session) {
				return
			}
			quiet = true
		}
		lines, upTo, ok := watcher.Take()
		if !ok {
			return
		}
		var err error
		if len(lines) > 0 {
			err = s.lines(lines, upTo)
		} else if quiet {
			err = s.event("beat", positionJSON{upTo.String()})
		}
		if err != nil {
			return
		}
	}
}
