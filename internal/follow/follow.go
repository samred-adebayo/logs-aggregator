// Package follow sends one container's logs to a sink until the stream ends.
package follow

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
)

// LogSource inspects a container and opens a followed, multiplexed,
// timestamped log stream for it (each line starts with an RFC 3339 time and a space).
// Logs starts at since; the zero time means from the beginning. The source
// may or may not include lines stamped exactly at since, so callers skip
// the ones they have already printed.
type LogSource interface {
	Inspect(ctx context.Context, container string) (logline.ContainerInfo, error)
	Logs(ctx context.Context, container string, since time.Time) (io.ReadCloser, error)
}

// Position is how far a container's logs have been sent. Time is the
// latest Docker timestamp sent, and Seen is how many sent lines
// carried exactly that timestamp. The zero Position means nothing yet.
type Position struct {
	Time time.Time
	Seen int
}

// Follow sends each line of the container's logs to sink, with the time
// Docker recorded, the container's name, and its ID, image and Compose project
// and service. It returns nil when the stream ends (after writing a stopped
// message to out) or when ctx is cancelled (writing nothing more).
func Follow(ctx context.Context, src LogSource, container string, sink logline.Sink, out io.Writer) error {
	return FollowFrom(ctx, src, container, nil, sink, out)
}

// Resumer says where to start reading a container (ADR 0053).
type Resumer interface {
	// ResumeFrom returns the Docker time of the newest line already stored for
	// the container, or the zero time when there is none. It may wait.
	ResumeFrom(ctx context.Context, info logline.ContainerInfo) (time.Time, error)
}

// ResumeMargin is how long before the answer a container is read from, so that
// lines stamped exactly at it, and lines slightly out of time order, are read
// again. The hub skips them as repeats (ADR 0035).
const ResumeMargin = time.Second

// ResumePosition is where to start reading a container whose newest stored
// line has the time answer: ResumeMargin before it, or the start when answer
// is the zero time.
func ResumePosition(answer time.Time) Position {
	if answer.IsZero() {
		return Position{}
	}
	return Position{Time: answer.Add(-ResumeMargin)}
}

// FollowFrom is Follow, except that after inspecting the container it asks res
// once where to resume, and reads from ResumePosition of the answer. A nil res
// reads from the start. If the question fails it returns the error without
// reading, or nil when ctx is done.
func FollowFrom(ctx context.Context, src LogSource, container string, res Resumer, sink logline.Sink, out io.Writer) error {
	info, err := src.Inspect(ctx, container)
	if err != nil {
		return fmt.Errorf("container %q: %w", container, err)
	}
	var from Position
	if res != nil {
		t, err := res.ResumeFrom(ctx, info)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("container %q: asking the hub where to resume: %w", container, err)
		}
		from = ResumePosition(t)
	}
	if _, err := Stream(ctx, src, container, info, from, sink); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return nil
	}
	_, err = fmt.Fprintf(out, "container %q stopped\n", container)
	return err
}

// occurrences numbers the identical lines of one output stream (ADR 0035). It
// keeps the last time seen and a count per text at that time, and starts
// again when the time changes.
type occurrences struct {
	t      time.Time
	counts map[string]uint32
}

// next returns how many lines with this time and text have been seen,
// including this one.
func (o *occurrences) next(t time.Time, text string) uint32 {
	if o.counts == nil || !t.Equal(o.t) {
		o.t = t
		o.counts = map[string]uint32{}
	}
	o.counts[text]++
	return o.counts[text]
}

// Stream sends the container's lines to sink like Follow, starting after from:
// lines already sent (earlier than from.Time, or the first from.Seen
// lines stamped exactly from.Time) are skipped. Each line is handed over
// with one sink.Send call, and carries its Occurrence: the number of lines of
// the same output stream with the same time and text read so far, this one
// included. It writes no stopped message. It returns the position
// reached, and a nil error on a clean end or when ctx is cancelled.
func Stream(ctx context.Context, src LogSource, container string, info logline.ContainerInfo, from Position, sink logline.Sink) (Position, error) {
	pos := from
	rc, err := src.Logs(ctx, container, from.Time)
	if err != nil {
		return pos, fmt.Errorf("container %q: %w", container, err)
	}

	finished := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-ctx.Done():
			rc.Close()
		case <-finished:
		}
	}()
	defer func() {
		close(finished)
		<-exited
		rc.Close()
	}()

	skipped := 0
	counters := map[logstream.Stream]*occurrences{}
	err = logstream.Split(rc, func(l logstream.Line) error {
		t, text, err := logstream.CutTimestamp(l.Text)
		if err != nil {
			return err
		}
		// Every line is counted, also the ones skipped below, so that a resumed
		// read numbers the lines as the first read did.
		oc := counters[l.Stream]
		if oc == nil {
			oc = &occurrences{}
			counters[l.Stream] = oc
		}
		n := oc.next(t, text)
		if t.Before(from.Time) {
			return nil
		}
		if t.Equal(from.Time) && skipped < from.Seen {
			skipped++
			return nil
		}
		if err := sink.Send(logline.Line{
			Time: t, Container: info.Name, Stream: l.Stream, Text: text,
			ContainerID: info.ID, Image: info.Image,
			ComposeProject: info.ComposeProject, ComposeService: info.ComposeService,
			Occurrence: n,
		}); err != nil {
			return err
		}
		switch {
		case t.After(pos.Time):
			pos = Position{Time: t, Seen: 1}
		case t.Equal(pos.Time):
			pos.Seen++
		}
		return nil
	})
	if ctx.Err() != nil {
		return pos, nil
	}
	if err != nil {
		return pos, fmt.Errorf("container %q: %w", container, err)
	}
	return pos, nil
}
