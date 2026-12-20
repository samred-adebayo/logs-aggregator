package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"golang.org/x/term"

	"github.com/samred-adebayo/logs-aggregator/internal/webauth"
)

// runPassword asks twice for the page's password and writes its hash to a
// file. ask shows a prompt and reads one line unseen. No message quotes what
// was typed, or an argument: someone may put the password there by mistake.
func runPassword(args []string, stderr io.Writer, ask func(prompt string) (string, error)) int {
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
	if err := webauth.Save(path, hash); err != nil {
		return fail(err)
	}
	fmt.Fprintf(stderr, "hub password: saved a hash of it in %s; start or restart the hub with -password-file %s\n", path, path)
	return 0
}

// askHidden reads one line from a terminal that does not show it. When ctx
// ends first, such as on Ctrl-C, it makes the terminal show typing again.
func askHidden(ctx context.Context, in *os.File, stderr io.Writer, prompt string) (string, error) {
	fd := int(in.Fd())
	before, err := term.GetState(fd)
	if err != nil {
		return "", errors.New("run this in a terminal: it asks for the password, and does not take it from a pipe or a file")
	}
	fmt.Fprint(stderr, prompt)
	type answer struct {
		line []byte
		err  error
	}
	got := make(chan answer, 1)
	go func() {
		line, err := term.ReadPassword(fd)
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
		fmt.Fprintln(stderr)
		if err := term.Restore(fd, before); err != nil {
			return "", fmt.Errorf("stopped; run `stty echo` if the terminal no longer shows what you type: %w", err)
		}
		return "", errors.New("stopped; nothing was saved")
	}
}
