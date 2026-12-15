package logline

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
)

func TestFormat(t *testing.T) {
	plus2 := time.FixedZone("x", 2*3600)
	tests := []struct {
		name string
		l    Line
		want string
	}{
		{"nanos", Line{Time: time.Date(2001, 2, 3, 4, 5, 6, 7, time.UTC), Container: "web", Stream: logstream.Stderr, Text: "boom"},
			"2001-02-03T04:05:06.000000007Z web [stderr] boom\n"},
		{"offset", Line{Time: time.Date(2001, 2, 3, 6, 5, 6, 0, plus2), Container: "web", Stream: logstream.Stdout, Text: "hi"},
			"2001-02-03T04:05:06.000000000Z web [stdout] hi\n"},
		{"empty", Line{Time: time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC), Container: "web", Stream: logstream.Stdout, Text: ""},
			"2001-02-03T04:05:06.000000000Z web [stdout] \n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(Format(tt.l)); got != tt.want {
				t.Errorf("Format = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFormatIgnoresAttributes(t *testing.T) {
	base := Line{Time: time.Date(2001, 2, 3, 4, 5, 6, 7, time.UTC), Container: "web", Stream: logstream.Stdout, Text: "hi"}
	full := base
	full.Host = "vps1"
	full.ContainerID = strings.Repeat("ab", 32)
	full.Image = "myapp:1.4"
	full.ComposeProject = "proj"
	full.ComposeService = "svc"
	if got, want := string(Format(full)), string(Format(base)); got != want {
		t.Errorf("Format with attributes = %q, want %q", got, want)
	}
}

type recWriter struct {
	mu     sync.Mutex
	writes []string
}

func (r *recWriter) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writes = append(r.writes, string(p))
	return len(p), nil
}

func TestPrinterOneWritePerLine(t *testing.T) {
	var rw recWriter
	p := NewPrinter(&rw)
	if err := p.Send(Line{Time: time.Unix(0, 1).UTC(), Container: "a", Stream: logstream.Stdout, Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if len(rw.writes) != 1 {
		t.Fatalf("writes = %d", len(rw.writes))
	}

	rw = recWriter{}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				p.Send(Line{Time: time.Unix(0, 1).UTC(), Container: "a", Stream: logstream.Stdout, Text: strings.Repeat("y", 50)})
			}
		}()
	}
	wg.Wait()
	if len(rw.writes) != 800 {
		t.Fatalf("writes = %d", len(rw.writes))
	}
	want := string(Format(Line{Time: time.Unix(0, 1).UTC(), Container: "a", Stream: logstream.Stdout, Text: strings.Repeat("y", 50)}))
	for _, w := range rw.writes {
		if w != want {
			t.Fatalf("write = %q", w)
		}
	}
}
