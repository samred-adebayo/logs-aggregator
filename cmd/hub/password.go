package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"golang.org/x/term"

	"github.com/samred-adebayo/logs-aggregator/internal/webauth"
)

// errStopped is what Ctrl-C before the file was replaced comes to.
var errStopped = errors.New("stopped; nothing was saved")

// runPassword asks twice for the page's password and writes its hash to a
// file. ask shows a prompt and reads one line unseen. No message quotes what
// was typed, or an argument: someone may put the password there by mistake.
func runPassword(ctx context.Context, args []string, stderr io.Writer, ask func(prompt string) (string, error)) int {
	var path string
	fs := flag.NewFlagSet("hub password", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, "usage: hub password -password-file path") }
	fs.StringVar(&path, "password-file", "", "the file to write the password's hash to (required)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 || path == "" {
		if path == "" {
			fmt.Fprintln(stderr, "hub password: -password-file is required")
		} else {
			fmt.Fprintln(stderr, "hub password: unexpected argument; the password is asked for, never passed on the command line")
		}
		fs.Usage()
		return 2
	}
	fail := func(err error) int {
		if errors.Is(err, context.Canceled) {
			err = errStopped
		}
		fmt.Fprintf(stderr, "hub password: %v\n", err)
		return 1
	}
	if err := webauth.CheckReplaceable(path); err != nil {
		return fail(err)
	}
	password, err := ask(fmt.Sprintf("New password (at least %d characters): ", webauth.MinPassword))
	if err != nil {
		return fail(err)
	}
	if err := webauth.CheckPassword(password); err != nil {
		return fail(err)
	}
	again, err := ask("The same password again: ")
	if err != nil {
		return fail(err)
	}
	if again != password {
		return fail(errors.New("the two passwords differ; nothing was saved"))
	}
	hash, err := webauth.HashPassword(password)
	if err != nil {
		return fail(err)
	}
	if err := webauth.Save(ctx, path, hash); err != nil {
		return fail(err)
	}
	fmt.Fprintf(stderr, "hub password: saved a hash of it in %s; start or restart the hub with -password-file %s\n", path, path)
	return 0
}

// terminal is what askHidden needs of one.
type terminal interface {
	// readHidden switches the showing of typed text off, reads one line and
	// switches it back on.
	readHidden() ([]byte, error)
	// changed reports whether the terminal's settings are other than at first.
	changed() bool
	// restore brings back the settings it had at first.
	restore() error
}

type realTerminal struct {
	fd     int
	before *term.State
}

func (t realTerminal) readHidden() ([]byte, error) { return term.ReadPassword(t.fd) }
func (t realTerminal) restore() error              { return term.Restore(t.fd, t.before) }
func (t realTerminal) changed() bool {
	now, err := term.GetState(t.fd)
	return err == nil && *now != *t.before
}

// askHidden reads one line from a terminal that does not show it. When ctx
// ends first, such as on Ctrl-C, it makes the terminal show typing again.
func askHidden(ctx context.Context, in *os.File, stderr io.Writer, prompt string) (string, error) {
	before, err := term.GetState(int(in.Fd()))
	if err != nil {
		return "", errors.New("run this in a terminal: it asks for the password, and does not take it from a pipe or a file")
	}
	return askTerminal(ctx, realTerminal{int(in.Fd()), before}, stderr, prompt)
}

// settleTime is how long askTerminal waits, after a stop, for a read that had
// only just begun to switch the showing of typed text off.
const settleTime = 2 * time.Second

func askTerminal(ctx context.Context, t terminal, stderr io.Writer, prompt string) (string, error) {
	if ctx.Err() != nil {
		return "", errStopped // before anything was changed
	}
	fmt.Fprint(stderr, prompt)
	type answer struct {
		line []byte
		err  error
	}
	got := make(chan answer, 1)
	go func() {
		line, err := t.readHidden()
		got <- answer{line, err}
	}()
	select {
	case a := <-got:
		fmt.Fprintln(stderr)
		if a.err != nil {
			return "", fmt.Errorf("the password could not be read: %w", a.err)
		}
		return string(a.line), nil
	case <-ctx.Done():
	}
	// The read may not have got to the terminal yet. Restoring before it does
	// would be undone by it, and the shell would be left not showing typing.
	for end := time.Now().Add(settleTime); !t.changed() && len(got) == 0 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	fmt.Fprintln(stderr)
	if err := t.restore(); err != nil {
		return "", fmt.Errorf("stopped; run `stty echo` if the terminal no longer shows what you type: %w", err)
	}
	return "", errStopped
}
