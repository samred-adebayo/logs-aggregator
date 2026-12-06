package logstream

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

func frame(stream byte, payload string) []byte {
	h := make([]byte, 8)
	h[0] = stream
	binary.BigEndian.PutUint32(h[4:], uint32(len(payload)))
	return append(h, payload...)
}

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func TestSplit(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name    string
		in      []byte
		want    []Line
		wantErr error
		errText string
		emitErr error
	}{
		{
			name: "two streams",
			in:   cat(frame(1, "out-1\n"), frame(2, "err-1\n")),
			want: []Line{{Stdout, "out-1"}, {Stderr, "err-1"}},
		},
		{
			name: "two lines in one frame",
			in:   frame(1, "a\nb\n"),
			want: []Line{{Stdout, "a"}, {Stdout, "b"}},
		},
		{
			name: "line across two frames",
			in:   cat(frame(1, "hel"), frame(1, "lo\n")),
			want: []Line{{Stdout, "hello"}},
		},
		{
			name: "empty input",
			in:   nil,
		},
		{
			name:    "truncated payload",
			in:      cat(frame(1, "ok\n"), frame(1, "0123456789")[:8+4]),
			want:    []Line{{Stdout, "ok"}},
			wantErr: io.ErrUnexpectedEOF,
		},
		{
			name:    "truncated header",
			in:      []byte{1, 0, 0},
			wantErr: io.ErrUnexpectedEOF,
		},
		{
			name: "interleaved partials",
			in:   cat(frame(1, "ab"), frame(2, "x\n"), frame(1, "c\n")),
			want: []Line{{Stderr, "x"}, {Stdout, "abc"}},
		},
		{
			name: "last line without newline",
			in:   frame(1, "tail"),
			want: []Line{{Stdout, "tail"}},
		},
		{
			name: "zero-length frame",
			in:   frame(1, ""),
		},
		{
			name: "stdin byte is stdout",
			in:   frame(0, "in\n"),
			want: []Line{{Stdout, "in"}},
		},
		{
			name:    "unknown stream byte",
			in:      cat(frame(1, "before\n"), frame(7, "x\n")),
			want:    []Line{{Stdout, "before"}},
			errText: "7",
		},
		{
			name:    "emit error stops",
			in:      frame(1, "a\nb\n"),
			want:    []Line{{Stdout, "a"}},
			wantErr: boom,
			emitErr: boom,
		},
		{
			name:    "huge claimed size",
			in:      append([]byte{1, 0, 0, 0, 0xFF, 0xFF, 0xFF, 0xFF}, "abc"...),
			wantErr: io.ErrUnexpectedEOF,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got []Line
			err := Split(bytes.NewReader(tc.in), func(l Line) error {
				got = append(got, l)
				return tc.emitErr
			})
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("lines = %v, want %v", got, tc.want)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.errText != "" && (err == nil || !strings.Contains(err.Error(), tc.errText)) {
				t.Errorf("err = %v, want text %q", err, tc.errText)
			}
			if tc.wantErr == nil && tc.errText == "" && err != nil {
				t.Errorf("unexpected err %v", err)
			}
		})
	}
}

func TestSplitStreamsBeforeEOF(t *testing.T) {
	pr, pw := io.Pipe()
	lines := make(chan Line, 4)
	done := make(chan error, 1)
	go func() {
		done <- Split(pr, func(l Line) error { lines <- l; return nil })
	}()
	if _, err := pw.Write(frame(1, "first\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case l := <-lines:
		if l != (Line{Stdout, "first"}) {
			t.Fatalf("got %v", l)
		}
	case <-time.After(time.Second):
		t.Fatal("first line not emitted before more input")
	}
	if _, err := pw.Write(frame(1, "second\n")); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if l := <-lines; l != (Line{Stdout, "second"}) {
		t.Fatalf("got %v", l)
	}
}
