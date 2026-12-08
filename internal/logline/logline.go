// Package logline is the one shape of a log line, how it is printed, and the
// Sink that receives lines.
package logline

import (
	"io"
	"sync"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
)

// timeLayout is the time layout of printed lines: always 9 fractional digits, in UTC.
const timeLayout = "2006-01-02T15:04:05.000000000Z07:00"

// Line is one log line of one container.
type Line struct {
	Time      time.Time
	Container string
	Stream    logstream.Stream
	Text      string
}

// Sink receives lines. Send may be called from several goroutines.
type Sink interface {
	Send(Line) error
}

// Format returns the line as "<time> <container> [<stream>] <text>\n", with
// the time in UTC and 9 fractional digits.
func Format(l Line) []byte {
	b := make([]byte, 0, 64+len(l.Container)+len(l.Text))
	b = l.Time.UTC().AppendFormat(b, timeLayout)
	b = append(b, ' ')
	b = append(b, l.Container...)
	b = append(b, " ["...)
	b = append(b, l.Stream.String()...)
	b = append(b, "] "...)
	b = append(b, l.Text...)
	return append(b, '\n')
}

// Printer is a Sink that writes each formatted line to a writer.
type Printer struct {
	mu sync.Mutex
	w  io.Writer
}

// NewPrinter returns a Printer that writes to w.
func NewPrinter(w io.Writer) *Printer { return &Printer{w: w} }

// Send writes the line with one Write call.
func (p *Printer) Send(l Line) error {
	b := Format(l)
	p.mu.Lock()
	defer p.mu.Unlock()
	_, err := p.w.Write(b)
	return err
}
