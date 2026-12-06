// Package follow prints one container's logs until the stream ends.
package follow

import (
	"context"
	"fmt"
	"io"

	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
)

// LogSource opens a followed, multiplexed log stream for a container.
type LogSource interface {
	Logs(ctx context.Context, container string) (io.ReadCloser, error)
}

// Follow prints each line of the container's logs, marked with its stream.
// It returns nil when the stream ends (after printing a stopped message) or
// when ctx is cancelled (printing nothing more).
func Follow(ctx context.Context, src LogSource, container string, out io.Writer) error {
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
		_, err := fmt.Fprintf(out, "[%s] %s\n", l.Stream, l.Text)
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
