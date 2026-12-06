// Package follow prints one container's logs until the stream ends.
package follow

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
)

// LogSource names a container and opens a followed, multiplexed,
// timestamped log stream for it (each line starts with an RFC 3339 time and a space).
// Logs starts at since; the zero time means from the beginning. The source
// may or may not include lines stamped exactly at since, so callers skip
// the ones they have already printed.
type LogSource interface {
	Name(ctx context.Context, container string) (string, error)
	Logs(ctx context.Context, container string, since time.Time) (io.ReadCloser, error)
}

// timeLayout is the time layout of printed lines: always 9 fractional digits, in UTC.
const timeLayout = "2006-01-02T15:04:05.000000000Z07:00"

// Position is how far a container's logs have been printed. Time is the
// latest Docker timestamp printed, and Seen is how many printed lines
// carried exactly that timestamp. The zero Position means nothing yet.
type Position struct {
	Time time.Time
	Seen int
}

// Follow prints each line of the container's logs as
// "<time> <name> [<stream>] <text>", with the time Docker recorded.
// It returns nil when the stream ends (after printing a stopped message) or
// when ctx is cancelled (printing nothing more).
func Follow(ctx context.Context, src LogSource, container string, out io.Writer) error {
	name, err := src.Name(ctx, container)
	if err != nil {
		return fmt.Errorf("container %q: %w", container, err)
	}
	if _, err := Stream(ctx, src, container, name, Position{}, out); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return nil
	}
	_, err = fmt.Fprintf(out, "container %q stopped\n", container)
	return err
}

// Stream prints the container's lines like Follow, starting after from:
// lines already printed (earlier than from.Time, or the first from.Seen
// lines stamped exactly from.Time) are skipped. Each line is written with
// one out.Write call. It prints no stopped message. It returns the position
// reached, and a nil error on a clean end or when ctx is cancelled.
func Stream(ctx context.Context, src LogSource, container, name string, from Position, out io.Writer) (Position, error) {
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
	err = logstream.Split(rc, func(l logstream.Line) error {
		t, text, err := logstream.CutTimestamp(l.Text)
		if err != nil {
			return err
		}
		if t.Before(from.Time) {
			return nil
		}
		if t.Equal(from.Time) && skipped < from.Seen {
			skipped++
			return nil
		}
		line := fmt.Sprintf("%s %s [%s] %s\n", t.UTC().Format(timeLayout), name, l.Stream, text)
		if _, err := io.WriteString(out, line); err != nil {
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
