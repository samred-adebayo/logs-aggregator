// Package logline is the one shape of a log line, how it is printed, the Sink
// that receives lines, and which lines report an error.
package logline

import (
	"errors"
	"io"
	"sync"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
)

// timeLayout is the time layout of printed lines: always 9 fractional digits, in UTC.
const timeLayout = "2006-01-02T15:04:05.000000000Z07:00"

// ErrRefused marks an error that says a line can never be stored, however
// often it is sent again: its time or its stream is invalid.
var ErrRefused = errors.New("line refused")

// Line is one log line of one container.
type Line struct {
	Time      time.Time
	Container string
	Stream    logstream.Stream
	Text      string

	// Host is a label (ADR 0018): the machine the container runs on. Empty means unknown.
	Host string
	// ContainerID is an attribute (ADR 0018): the container's full ID. Empty means unknown.
	ContainerID string
	// Image is an attribute (ADR 0018): the container's image. Empty means unknown.
	Image string
	// ComposeProject is an attribute (ADR 0018): the Compose project. Empty means unknown.
	ComposeProject string
	// ComposeService is an attribute (ADR 0018): the Compose service. Empty means unknown.
	ComposeService string
	// Occurrence says which of several identical lines this is (ADR 0035): 1
	// for the first line of its stream with this time and text in the
	// container's log, 2 for the second, and so on. 0 means unknown; the store
	// then keeps the line without looking for a repeat. It is not stored.
	Occurrence uint32
	// ID is the line's number in the hub's store (Store.Add), on lines read
	// from it or just added to it. 0 means not stored. It does not travel on
	// the wire, and the store ignores it on a line it is given.
	ID int64
}

// ContainerInfo is what the agent knows about one container: its name and
// the attributes that travel on each of its lines (ADR 0018). An empty field
// means unknown.
type ContainerInfo struct {
	Name           string
	ID             string
	Image          string
	ComposeProject string
	ComposeService string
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
