// Package follow prints one container's logs until the stream ends.
package follow

import (
	"context"
	"fmt"
	"io"

	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
)

// LogSource names a container and opens a followed, multiplexed,
// timestamped log stream for it (each line starts with an RFC 3339 time and a space).
type LogSource interface {
	Name(ctx context.Context, container string) (string, error)
	Logs(ctx context.Context, container string) (io.ReadCloser, error)
}

// timeLayout is the time layout of printed lines: always 9 fractional digits, in UTC.
const timeLayout = "2006-01-02T15:04:05.000000000Z07:00"

// Follow prints each line of the container's logs as
// "<time> <name> [<stream>] <text>", with the time Docker recorded.
// It returns nil when the stream ends (after printing a stopped message) or
// when ctx is cancelled (printing nothing more).
func Follow(ctx context.Context, src LogSource, container string, out io.Writer) error {
	name, err := src.Name(ctx, container)
	if err != nil {
		return fmt.Errorf("container %q: %w", container, err)
	}
	rc, err := src.Logs(ctx, container)
	if err != nil {
		return fmt.Errorf("container %q: %w", container, err)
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

	err = logstream.Split(rc, func(l logstream.Line) error {
		t, text, err := logstream.CutTimestamp(l.Text)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "%s %s [%s] %s\n", t.UTC().Format(timeLayout), name, l.Stream, text)
		return err
	})
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("container %q: %w", container, err)
	}
	_, err = fmt.Fprintf(out, "container %q stopped\n", container)
	return err
}
