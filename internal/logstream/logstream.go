// Package logstream splits Docker's multiplexed log stream into lines and
// cuts the timestamp Docker puts in front of each line.
package logstream

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"strings"
	"time"
)

// Stream says which output a line came from.
type Stream uint8

const (
	Stdout Stream = 1
	Stderr Stream = 2
)

func (s Stream) String() string {
	if s == Stderr {
		return "stderr"
	}
	return "stdout"
}

// Line is one line of output, without its newline.
type Line struct {
	Stream Stream
	Text   string
}

const chunkSize = 32 * 1024

// Split reads frames from r and calls emit for each complete line as soon as
// it is complete. At a clean EOF it emits any partial line left on each stream.
func Split(r io.Reader, emit func(Line) error) error {
	var pending [3][]byte // indexed by Stream
	header := make([]byte, 8)
	buf := make([]byte, chunkSize)

	for {
		if _, err := io.ReadFull(r, header); err != nil {
			if err == io.EOF {
				for _, s := range []Stream{Stdout, Stderr} {
					if len(pending[s]) > 0 {
						if err := emit(Line{s, string(pending[s])}); err != nil {
							return err
						}
					}
				}
				return nil
			}
			return fmt.Errorf("reading frame header: %w", err)
		}
		b := header[0]
		if b > 2 {
			return fmt.Errorf("unknown stream byte %d in frame header", b)
		}
		s := Stream(b)
		if s == 0 {
			s = Stdout
		}
		remaining := int64(binary.BigEndian.Uint32(header[4:]))
		for remaining > 0 {
			n := int64(len(buf))
			if remaining < n {
				n = remaining
			}
			got, err := io.ReadFull(r, buf[:n])
			if got > 0 {
				pending[s] = append(pending[s], buf[:got]...)
				for {
					i := bytes.IndexByte(pending[s], '\n')
					if i < 0 {
						break
					}
					text := string(pending[s][:i])
					pending[s] = pending[s][i+1:]
					if err := emit(Line{s, text}); err != nil {
						return err
					}
				}
			}
			if err != nil {
				if err == io.EOF {
					err = io.ErrUnexpectedEOF
				}
				return fmt.Errorf("reading frame payload: %w", err)
			}
			remaining -= int64(got)
		}
	}
}

// CutTimestamp cuts the RFC 3339 timestamp Docker puts in front of a line
// (when timestamps are requested) at the first space only. It returns the
// time and the rest of the line, unchanged.
func CutTimestamp(text string) (time.Time, string, error) {
	head, rest, ok := strings.Cut(text, " ")
	if !ok {
		return time.Time{}, "", fmt.Errorf("line has no timestamp: %q", shortHead(text))
	}
	t, err := time.Parse(time.RFC3339Nano, head)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("line has no timestamp: %q", shortHead(text))
	}
	return t, rest, nil
}

func shortHead(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}
