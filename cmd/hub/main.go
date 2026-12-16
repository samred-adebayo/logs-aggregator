// Command hub receives log lines from agents over gRPC and stores them, serves them as a JSON API on a
// second loopback address (-web), deletes lines older than -retention (30 days by default), and
// `hub query` reads them back.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/hub"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/store"
	"github.com/samred-adebayo/logs-aggregator/internal/webapi"
)

const (
	defaultAddr = "127.0.0.1:7070"
	defaultWeb  = "127.0.0.1:7071"
	defaultDB   = "logs.db"

	// defaultRetention is how old a line gets before the hub deletes it.
	defaultRetention = 30 * 24 * time.Hour
	minRetention     = time.Hour
	maxRetentionDays = 36500
	cleanEvery       = time.Hour
)

// parseRetention reads an age: "<n>d" for days, a Go duration such as "36h",
// or 0 (also "0d") for never. Ages under an hour, negative ages and ages over
// 36500 days are refused, so a slip such as 14m for 14d does not empty the store.
func parseRetention(s string) (time.Duration, error) {
	var d time.Duration
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.ParseUint(days, 10, 31)
		if err != nil {
			return 0, fmt.Errorf("%q is not an age: want days such as 30d, or a duration such as 36h", s)
		}
		if n > maxRetentionDays {
			return 0, fmt.Errorf("%q is more than %d days", s, maxRetentionDays)
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(s); err != nil {
			return 0, fmt.Errorf("%q is not an age: want days such as 30d, or a duration such as 36h", s)
		}
		if d < 0 {
			return 0, fmt.Errorf("%q is negative", s)
		}
		if d > maxRetentionDays*24*time.Hour {
			return 0, fmt.Errorf("%q is more than %d days", s, maxRetentionDays)
		}
	}
	if d != 0 && d < minRetention {
		return 0, fmt.Errorf("%q is shorter than 1h", s)
	}
	return d, nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func parseFlags(args []string, stderr io.Writer) (addr, web, db string, retention time.Duration, err error) {
	fs := flag.NewFlagSet("hub", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: hub [-addr address] [-web address] [-db path] [-retention age]")
		fmt.Fprintln(stderr, "usage: hub query -container name [-host name] [-since time] [-n count] [-db path]")
	}
	fs.StringVar(&addr, "addr", defaultAddr, "loopback address to listen on")
	fs.StringVar(&web, "web", defaultWeb, "loopback address of the JSON API")
	fs.StringVar(&db, "db", defaultDB, "path of the SQLite store")
	retentionStr := fmt.Sprintf("%dd", int(defaultRetention/(24*time.Hour)))
	fs.StringVar(&retentionStr, "retention", retentionStr, "delete lines older than this: days such as 30d, a duration such as 36h, or 0 to keep every line")
	if err := fs.Parse(args); err != nil {
		return "", "", "", 0, err
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return "", "", "", 0, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if retention, err = parseRetention(retentionStr); err != nil {
		err = fmt.Errorf("-retention: %w", err)
		fmt.Fprintf(stderr, "hub: %v\n", err)
		fs.Usage()
		return "", "", "", 0, err
	}
	return addr, web, db, retention, nil
}

// clean deletes the lines older than age at once, then on every tick, until
// ctx is done. It writes at most one line per clean-up: how many lines went,
// or why it failed. It writes nothing when nothing was deleted or ctx ended.
func clean(ctx context.Context, st *store.Store, age time.Duration, tick <-chan time.Time, now func() time.Time, errOut io.Writer) {
	once := func() {
		cutoff := now().Add(-age).UTC()
		n, err := st.DeleteBefore(ctx, cutoff)
		switch {
		case ctx.Err() != nil:
		case err != nil:
			fmt.Fprintf(errOut, "hub: clean-up: %v\n", err)
		case n > 0:
			fmt.Fprintf(errOut, "hub: deleted %d lines from before %s\n", n, cutoff.Format(time.RFC3339))
		}
	}
	once()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			once()
		}
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "query" {
		return runQuery(ctx, args[1:], stdout, stderr)
	}
	addr, web, db, retention, err := parseFlags(args, stderr)
	if err != nil {
		return 2
	}
	if !hub.IsLoopback(addr) {
		fmt.Fprintf(stderr, "hub: -addr %s is not a loopback address; the link is not encrypted yet\n", addr)
		return 2
	}
	if !hub.IsLoopback(web) {
		fmt.Fprintf(stderr, "hub: -web %s is not a loopback address; the page has no login yet\n", web)
		return 2
	}
	st, err := store.Open(db)
	if err != nil {
		fmt.Fprintf(stderr, "hub: %v\n", err)
		return 1
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintf(stderr, "hub: %v\n", err)
		st.Close()
		return 1
	}
	webLis, err := net.Listen("tcp", web)
	if err != nil {
		fmt.Fprintf(stderr, "hub: %v\n", err)
		lis.Close()
		st.Close()
		return 1
	}
	fmt.Fprintf(stderr, "hub: listening on %s\nhub: web API on http://%s\n", lis.Addr(), webLis.Addr())

	// Both servers run until ctx is done; if one fails, stop the other.
	sctx, stopServers := context.WithCancel(ctx)
	defer stopServers()
	var wg sync.WaitGroup
	var mu sync.Mutex
	code := 0
	finish := func(err error) {
		if err != nil {
			mu.Lock()
			fmt.Fprintf(stderr, "hub: %v\n", err)
			code = 1
			mu.Unlock()
		}
		stopServers()
	}
	wg.Add(2)
	go func() { defer wg.Done(); finish(hub.Serve(sctx, lis, st, stderr)) }()
	go func() { defer wg.Done(); finish(webapi.Serve(sctx, webLis, st, stderr)) }()
	if retention > 0 {
		// One goroutine does every clean-up, so two never overlap. It stops with
		// the servers and is waited for before the store closes.
		ticker := time.NewTicker(cleanEvery)
		defer ticker.Stop()
		wg.Add(1)
		go func() { defer wg.Done(); clean(sctx, st, retention, ticker.C, time.Now, stderr) }()
	}
	wg.Wait()
	if err := st.Close(); err != nil {
		fmt.Fprintf(stderr, "hub: %v\n", err)
		code = 1
	}
	return code
}

func runQuery(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var container, host, sinceStr, db string
	var n int
	fs := flag.NewFlagSet("hub query", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: hub query -container name [-host name] [-since time] [-n count] [-db path]")
	}
	fs.StringVar(&container, "container", "", "container name (required)")
	fs.StringVar(&host, "host", "", "only lines from this host (default: every host)")
	fs.StringVar(&sinceStr, "since", "", "only lines at or after this RFC 3339 time (default: no bound)")
	fs.IntVar(&n, "n", 100, "number of lines, at least 1")
	fs.StringVar(&db, "db", defaultDB, "path of the SQLite store")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	bad := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "hub query: "+format+"\n", a...)
		fs.Usage()
		return 2
	}
	if fs.NArg() > 0 {
		return bad("unexpected argument %q", fs.Arg(0))
	}
	if container == "" {
		return bad("-container is required")
	}
	var since time.Time
	if sinceStr != "" {
		var err error
		if since, err = time.Parse(time.RFC3339Nano, sinceStr); err != nil {
			return bad("-since: %v", err)
		}
	}
	if n < 1 {
		return bad("-n must be at least 1, got %d", n)
	}
	if _, err := os.Stat(db); errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stderr, "hub query: no store at %s\n", db)
		return 1
	}
	st, err := store.Open(db)
	if err != nil {
		fmt.Fprintf(stderr, "hub query: %v\n", err)
		return 1
	}
	lines, err := st.Last(ctx, host, container, since, n)
	if err == nil {
		for _, l := range lines {
			if _, err = stdout.Write(logline.Format(l)); err != nil {
				break
			}
		}
	}
	if cerr := st.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		fmt.Fprintf(stderr, "hub query: %v\n", err)
		return 1
	}
	return 0
}
