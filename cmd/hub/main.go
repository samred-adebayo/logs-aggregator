// Command hub receives log lines from agents over gRPC and stores them, serves a web page to read them, also live, on a
// second address (-web; loopback only, unless -password-file puts a login in front of it), deletes lines older than -retention (30 days by default) and,
// with -max-size, the lines stored first once the store is over that size, and
// `hub query` reads them back. With -tls-file the link is encrypted and only enrolled agents may
// send: `hub token` makes a one-time join token for a new agent and `hub revoke` shuts an agent out.
// `hub password` sets the page's password.
package main

import (
	"context"
	"crypto/tls"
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

	"github.com/samred-adebayo/logs-aggregator/internal/enroll"
	"github.com/samred-adebayo/logs-aggregator/internal/hub"
	"github.com/samred-adebayo/logs-aggregator/internal/live"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/store"
	"github.com/samred-adebayo/logs-aggregator/internal/version"
	"github.com/samred-adebayo/logs-aggregator/internal/webapi"
	"github.com/samred-adebayo/logs-aggregator/internal/webauth"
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

	// minMaxSize is the smallest -max-size the hub accepts; trimEvery is how
	// often it checks the size (ADR 0043).
	minMaxSize = 64 << 20
	trimEvery  = time.Minute

	// countEvery is how often the hub fills the error counts it does not hold,
	// such as that of a new container (ADR 0082).
	countEvery = time.Minute
)

// parseMaxSize reads a size: 0 for no limit, or whole mebibytes or gibibytes
// such as "512MiB" or "5GiB". The units are case-sensitive and a size under
// 64MiB is refused, so a slip does not empty the store.
func parseMaxSize(s string) (int64, error) {
	bad := fmt.Errorf("%q is not a size: want MiB or GiB, such as 512MiB or 5GiB", s)
	if s == "0" {
		return 0, nil
	}
	var unit uint
	digits, ok := strings.CutSuffix(s, "MiB")
	unit = 20
	if !ok {
		if digits, ok = strings.CutSuffix(s, "GiB"); !ok {
			return 0, bad
		}
		unit = 30
	}
	n, err := strconv.ParseUint(digits, 10, 31)
	if err != nil {
		return 0, bad
	}
	size := int64(n) << unit
	if size != 0 && size < minMaxSize {
		return 0, fmt.Errorf("%q is smaller than 64MiB", s)
	}
	return size, nil
}

// formatSize writes n as whole GiB or MiB when it is one, else in bytes.
func formatSize(n int64) string {
	switch {
	case n > 0 && n%(1<<30) == 0:
		return fmt.Sprintf("%dGiB", n>>30)
	case n > 0 && n%(1<<20) == 0:
		return fmt.Sprintf("%dMiB", n>>20)
	}
	return fmt.Sprintf("%d bytes", n)
}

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

// The hub finds Positions on its sink by asking for it, and would do without in
// silence: every agent would then read its old lines again.
var _ hub.Positions = (*live.Tail)(nil)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// config is what the hub's flags say.
type config struct {
	addr, web, db, tlsFile, passwordFile string
	retention                            time.Duration
	maxSize                              int64
	version                              bool
}

func parseFlags(args []string, stderr io.Writer) (config, error) {
	var c config
	fs := flag.NewFlagSet("hub", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: hub [-addr address] [-web address] [-db path] [-retention age] [-max-size size] [-tls-file path] [-password-file path]")
		fmt.Fprintln(stderr, "usage: hub query -container name [-host name] [-since time] [-n count] [-db path]")
		fmt.Fprintln(stderr, "usage: hub token -tls-file path [-db path]")
		fmt.Fprintln(stderr, "usage: hub revoke [-db path] host")
		fmt.Fprintln(stderr, "usage: hub password -password-file path")
		fmt.Fprintln(stderr, "usage: hub -version")
	}
	fs.BoolVar(&c.version, "version", false, "print the version and stop")
	fs.StringVar(&c.addr, "addr", defaultAddr, "address to listen on for agents; any address with -tls-file, otherwise loopback only")
	fs.StringVar(&c.web, "web", defaultWeb, "address of the web page; any address with -password-file, otherwise loopback only")
	fs.StringVar(&c.db, "db", defaultDB, "path of the SQLite store")
	fs.StringVar(&c.tlsFile, "tls-file", "", "encrypt the link and accept only enrolled agents; the hub's certificate and key live in this file, which it creates if missing")
	fs.Func("password-file", "ask for the password in this `path` before showing the page's data; make the file with `hub password`", func(path string) error {
		// Such as from an unset variable. Going on would mean no login at all.
		if path == "" {
			return errors.New("the path is empty")
		}
		c.passwordFile = path
		return nil
	})
	retentionStr := fmt.Sprintf("%dd", int(defaultRetention/(24*time.Hour)))
	fs.StringVar(&retentionStr, "retention", retentionStr, "delete lines older than this: days such as 30d, a duration such as 36h, or 0 to keep every line")
	maxSizeStr := "0"
	fs.StringVar(&maxSizeStr, "max-size", maxSizeStr, "delete the lines stored first when the store uses more than this: 512MiB or 5GiB; 0 for no limit")
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return config{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	var err error
	if c.retention, err = parseRetention(retentionStr); err != nil {
		err = fmt.Errorf("-retention: %w", err)
		fmt.Fprintf(stderr, "hub: %v\n", err)
		fs.Usage()
		return config{}, err
	}
	if c.maxSize, err = parseMaxSize(maxSizeStr); err != nil {
		err = fmt.Errorf("-max-size: %w", err)
		fmt.Fprintf(stderr, "hub: %v\n", err)
		fs.Usage()
		return config{}, err
	}
	return c, nil
}

// clean runs until ctx is done. At start, and on every ageTick, it deletes
// the lines older than age (never when age is 0); then it deletes the lines
// stored first until the store uses at most maxSize (never when maxSize is 0).
// On every sizeTick it does the size pass only. A nil tick never fires. Each
// pass that deletes lines or fails writes one line: how many lines went, or
// why it failed. It writes nothing when nothing was deleted or ctx ended.
func clean(ctx context.Context, st *store.Store, age time.Duration, ageTick <-chan time.Time, maxSize int64, sizeTick <-chan time.Time, now func() time.Time, errOut io.Writer) {
	byAge := func() {
		if age <= 0 {
			return
		}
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
	bySize := func() {
		if maxSize <= 0 {
			return
		}
		n, err := st.DeleteOldest(ctx, maxSize)
		switch {
		case ctx.Err() != nil:
		case err != nil:
			fmt.Fprintf(errOut, "hub: clean-up: %v\n", err)
		case n > 0:
			fmt.Fprintf(errOut, "hub: deleted %d lines to keep the store under %s\n", n, formatSize(maxSize))
		}
	}
	byAge()
	bySize()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ageTick:
			byAge()
			bySize()
		case <-sizeTick:
			bySize()
		}
	}
}

// countErrors runs until ctx is done. At start, and on every tick, it fills the
// error counts the store does not hold yet (ADR 0082). A pass that fails writes
// one line, unless ctx ended.
func countErrors(ctx context.Context, st *store.Store, tick <-chan time.Time, errOut io.Writer) {
	for {
		if err := st.CountErrors(ctx); err != nil && ctx.Err() == nil {
			fmt.Fprintf(errOut, "hub: counting errors: %v\n", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick:
		}
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "query" {
		return runQuery(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "token" {
		return runToken(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "revoke" {
		return runRevoke(ctx, args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "password" {
		return runPassword(ctx, args[1:], stderr, func(prompt string) (string, error) {
			return askHidden(ctx, os.Stdin, stderr, prompt)
		})
	}
	cfg, err := parseFlags(args, stderr)
	if err != nil {
		return 2
	}
	if cfg.version {
		fmt.Fprintln(stdout, version.String())
		return 0
	}
	addr, web, db, retention, maxSize := cfg.addr, cfg.web, cfg.db, cfg.retention, cfg.maxSize
	if cfg.tlsFile == "" && !hub.IsLoopback(addr) {
		fmt.Fprintf(stderr, "hub: -addr %s is not a loopback address; pass -tls-file to encrypt the link first\n", addr)
		return 2
	}
	if cfg.passwordFile == "" && !hub.IsLoopback(web) {
		fmt.Fprintf(stderr, "hub: -web %s is not a loopback address; pass -password-file to put a login in front of the page first\n", web)
		return 2
	}
	var auth *webauth.Auth // nil: no login
	if cfg.passwordFile != "" {
		hash, err := webauth.Load(cfg.passwordFile)
		if err != nil {
			fmt.Fprintf(stderr, "hub: %v\n", err)
			return 1
		}
		auth = webauth.New(hash, time.Now)
	}
	var cert tls.Certificate
	if cfg.tlsFile != "" {
		var err error
		if cert, _, err = enroll.LoadOrCreateCert(cfg.tlsFile); err != nil {
			fmt.Fprintf(stderr, "hub: %v\n", err)
			return 1
		}
	}
	st, err := store.Open(db)
	if err != nil {
		fmt.Fprintf(stderr, "hub: %v\n", err)
		return 1
	}
	// Every line goes through tail, which stores it and hands it to the open tabs.
	tail := live.New(st)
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
	login := "off: the page answers only on this machine, without a password"
	if auth != nil {
		login = "on: the page asks for the password in " + cfg.passwordFile
	}
	fmt.Fprintf(stderr, "hub: listening on %s\nhub: web page on http://%s\nhub: login is %s\n", lis.Addr(), webLis.Addr(), login)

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
	go func() {
		defer wg.Done()
		if cfg.tlsFile != "" {
			finish(hub.ServeTLS(sctx, lis, cert, st, tail, stderr))
		} else {
			finish(hub.Serve(sctx, lis, tail, stderr))
		}
	}()
	go func() { defer wg.Done(); finish(webapi.Serve(sctx, webLis, st, tail, auth, stderr)) }()
	if retention > 0 || maxSize > 0 {
		// One goroutine does every clean-up, so two never overlap. It stops with
		// the servers and is waited for before the store closes. A limit that is
		// off gets a nil channel, which never fires.
		var ageTick, sizeTick <-chan time.Time
		if retention > 0 {
			ticker := time.NewTicker(cleanEvery)
			defer ticker.Stop()
			ageTick = ticker.C
		}
		if maxSize > 0 {
			ticker := time.NewTicker(trimEvery)
			defer ticker.Stop()
			sizeTick = ticker.C
		}
		wg.Add(1)
		go func() { defer wg.Done(); clean(sctx, st, retention, ageTick, maxSize, sizeTick, time.Now, stderr) }()
	}
	// It stops with the servers too, and is waited for before the store closes.
	countTicker := time.NewTicker(countEvery)
	defer countTicker.Stop()
	wg.Add(1)
	go func() { defer wg.Done(); countErrors(sctx, st, countTicker.C, stderr) }()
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

// tokenLife is how long a join token works.
const tokenLife = time.Hour

// runToken makes a one-time join token for a new agent. It needs the hub's
// store and TLS file to exist already, so it never creates either: a token
// made against a file the hub would later replace would never work.
func runToken(args []string, stdout, stderr io.Writer) int {
	var db, tlsFile string
	fs := flag.NewFlagSet("hub token", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, "usage: hub token -tls-file path [-db path]") }
	fs.StringVar(&tlsFile, "tls-file", "", "the hub's TLS file (required)")
	fs.StringVar(&db, "db", defaultDB, "path of the SQLite store")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 || tlsFile == "" {
		if tlsFile == "" {
			fmt.Fprintln(stderr, "hub token: -tls-file is required")
		} else {
			fmt.Fprintf(stderr, "hub token: unexpected argument %q\n", fs.Arg(0))
		}
		fs.Usage()
		return 2
	}
	for _, f := range []string{db, tlsFile} {
		if _, err := os.Stat(f); errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(stderr, "hub token: %s does not exist; start the hub first\n", f)
			return 1
		}
	}
	_, fp, err := enroll.LoadCert(tlsFile)
	if err != nil {
		fmt.Fprintf(stderr, "hub token: %v\n", err)
		return 1
	}
	token, secret, err := enroll.NewToken(fp)
	if err != nil {
		fmt.Fprintf(stderr, "hub token: %v\n", err)
		return 1
	}
	st, err := store.Open(db)
	if err != nil {
		fmt.Fprintf(stderr, "hub token: %v\n", err)
		return 1
	}
	now := time.Now()
	err = st.AddToken(context.Background(), enroll.Hash(secret), now, now.Add(tokenLife))
	if cerr := st.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		fmt.Fprintf(stderr, "hub token: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, token)
	fmt.Fprintf(stderr, "hub token: works once and expires at %s\n", now.Add(tokenLife).Format(time.RFC3339))
	return 0
}

// runRevoke shuts the agent of a host out.
func runRevoke(ctx context.Context, args []string, stderr io.Writer) int {
	var db string
	fs := flag.NewFlagSet("hub revoke", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, "usage: hub revoke [-db path] host") }
	fs.StringVar(&db, "db", defaultDB, "path of the SQLite store")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "hub revoke: want exactly one host name")
		fs.Usage()
		return 2
	}
	if _, err := os.Stat(db); errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stderr, "hub revoke: no store at %s\n", db)
		return 1
	}
	st, err := store.Open(db)
	if err != nil {
		fmt.Fprintf(stderr, "hub revoke: %v\n", err)
		return 1
	}
	err = st.RevokeAgent(ctx, fs.Arg(0), time.Now())
	if cerr := st.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		fmt.Fprintf(stderr, "hub revoke: %v\n", err)
		return 1
	}
	fmt.Fprintf(stderr, "hub revoke: agent of %q revoked; a connection that is open lasts until it ends, restart the hub to end it now\n", fs.Arg(0))
	return 0
}
