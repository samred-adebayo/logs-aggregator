// Command agent follows the logs of every container, or of one, and prints
// them, or with -hub sends them to a hub. With -key-file the link is encrypted
// and the agent enrols once, with a join token from `hub token`, then keeps
// its key in that file.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/dockerlogs"
	"github.com/samred-adebayo/logs-aggregator/internal/enroll"
	"github.com/samred-adebayo/logs-aggregator/internal/follow"
	"github.com/samred-adebayo/logs-aggregator/internal/hub"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/version"
	"github.com/samred-adebayo/logs-aggregator/internal/watch"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	src, err := dockerlogs.New()
	if err != nil {
		stop()
		fmt.Fprintf(os.Stderr, "agent: %v\n", err)
		os.Exit(1)
	}
	code := run(ctx, os.Args[1:], src, os.Stdout, os.Stderr)
	src.Close()
	stop()
	os.Exit(code)
}

// source is what the agent reads from Docker: logs and container info, and
// the name of the daemon.
type source interface {
	watch.Source
	// DaemonName returns the name the Docker daemon gives itself.
	DaemonName(ctx context.Context) (string, error)
}

// hostSink sets the host on every line and forwards it.
type hostSink struct {
	host string
	next logline.Sink
}

func (h hostSink) Send(l logline.Line) error {
	l.Host = h.host
	return h.next.Send(l)
}

// hubResumer asks the hub where to resume reading a container (ADR 0053).
type hubResumer struct {
	c    *hub.Client
	host string
}

func (r hubResumer) ResumeFrom(ctx context.Context, info logline.ContainerInfo) (time.Time, error) {
	return r.c.Resume(ctx, r.host, info.Name, info.ID)
}

// tokenEnv is the environment variable that can hold a join token.
const tokenEnv = "LOGS_AGGREGATOR_TOKEN"

// readToken returns the secret and hub fingerprint of the join token given in
// -token-file or, failing that, in the environment. Its errors never quote the
// token. The second result is the exit code to use with a non-nil error.
func readToken(tokenFile, keyFile string) (secret, fingerprint string, code int, err error) {
	var text string
	switch {
	case tokenFile != "":
		if strings.HasPrefix(tokenFile, "lagg1.") {
			return "", "", 2, errors.New("-token-file takes the path of a file that holds the token, not the token itself")
		}
		b, rerr := os.ReadFile(tokenFile)
		if rerr != nil {
			return "", "", 2, fmt.Errorf("-token-file: %w", rerr)
		}
		text = string(b)
	case os.Getenv(tokenEnv) != "":
		text = os.Getenv(tokenEnv)
	default:
		return "", "", 2, fmt.Errorf("no key file at %s and no join token: make one with `hub token` and give it in -token-file or %s", keyFile, tokenEnv)
	}
	secret, fingerprint, perr := enroll.ParseToken(strings.TrimSpace(text))
	if perr != nil {
		return "", "", 2, fmt.Errorf("join token: %w", perr)
	}
	return secret, fingerprint, 0, nil
}

func run(ctx context.Context, args []string, src source, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("agent", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: agent [-hub address [-key-file path [-token-file path]]] [-host name] [container-name-or-id]")
		fmt.Fprintln(stderr, "usage: agent -version")
	}
	hubAddr := fs.String("hub", "", "send lines to the hub at this address instead of printing them; without -key-file it must be a loopback address")
	keyFile := fs.String("key-file", "", "encrypt the link and keep this agent's key in this file; the first run enrols with a join token")
	tokenFile := fs.String("token-file", "", "file holding the join token for the first run (or set "+tokenEnv+")")
	hostName := fs.String("host", "", "name of this Docker host, sent on every line (default: the Docker daemon's name)")
	showVersion := fs.Bool("version", false, "print the version and stop")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *showVersion {
		fmt.Fprintln(stdout, version.String())
		return 0
	}
	if fs.NArg() > 1 {
		fs.Usage()
		return 2
	}

	secure := *keyFile != ""
	if secure && *hubAddr == "" {
		fmt.Fprintln(stderr, "agent: -key-file needs -hub")
		return 2
	}
	if *hubAddr != "" && !secure {
		if *tokenFile != "" || os.Getenv(tokenEnv) != "" {
			fmt.Fprintln(stderr, "agent: a join token needs -key-file, to keep the key it is swapped for")
			return 2
		}
		if !hub.IsLoopback(*hubAddr) {
			fmt.Fprintf(stderr, "agent: -hub %s is not a loopback address; pass -key-file to encrypt the link\n", *hubAddr)
			return 2
		}
	}

	// With a key file that exists, the agent is enrolled: its host is the one
	// saved there and any token is ignored.
	var cred enroll.Credential
	enrolled := false
	var tokenSecret, tokenFP string
	if secure {
		c, err := enroll.LoadCredential(*keyFile)
		switch {
		case err == nil:
			cred, enrolled = c, true
			if *hostName != "" && *hostName != c.Host {
				fmt.Fprintf(stderr, "agent: -host %q is not the host this agent enrolled as (%q); delete %s and enrol again to change it\n", *hostName, c.Host, *keyFile)
				return 2
			}
		case os.IsNotExist(err):
			var code int
			if tokenSecret, tokenFP, code, err = readToken(*tokenFile, *keyFile); err != nil {
				fmt.Fprintf(stderr, "agent: %v\n", err)
				return code
			}
		default:
			fmt.Fprintf(stderr, "agent: %v\n", err)
			return 1
		}
	}

	// The host is asked of the daemon once, and only when it is neither given
	// nor saved.
	host := *hostName
	if enrolled {
		host = cred.Host
	} else if host == "" {
		n, err := src.DaemonName(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "agent: docker system info: %v\n", err)
			return 1
		}
		host = n
	}

	if secure && !enrolled {
		// Check the folder first, so a bad path does not waste the token.
		if err := enroll.CheckWritable(*keyFile); err != nil {
			fmt.Fprintf(stderr, "agent: %v\n", err)
			return 1
		}
		key, err := hub.Enroll(ctx, *hubAddr, tokenFP, tokenSecret, host)
		if err != nil {
			if ctx.Err() != nil {
				return 0
			}
			fmt.Fprintf(stderr, "agent: %v\n", err)
			return 1
		}
		cred = enroll.Credential{Key: key, Fingerprint: tokenFP, Host: host}
		if err := enroll.SaveCredential(*keyFile, cred); err != nil {
			fmt.Fprintf(stderr, "agent: enrolled, but the key could not be saved, so the token is spent; revoke the host with `hub revoke` and enrol again: %v\n", err)
			return 1
		}
	}

	var sink logline.Sink
	runCtx := ctx
	var client *hub.Client
	if *hubAddr != "" {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithCancel(ctx)
		defer cancel()
		// The client connects in the background and keeps lines while the
		// hub is away (ADR 0035). Only a refusal ends the agent: cancel stops
		// the followers, and the reason is printed below.
		if secure {
			client = hub.DialTLS(ctx, *hubAddr, cred.Fingerprint, cred.Key, stderr, cancel)
		} else {
			client = hub.Dial(ctx, *hubAddr, stderr)
		}
		sink = client
	} else {
		sink = logline.NewPrinter(stdout)
	}
	sink = hostSink{host: host, next: sink}

	var err error
	if fs.NArg() == 0 && client != nil {
		err = watch.RunFrom(runCtx, src, sink, hubResumer{client, host}, stdout, stderr)
	} else if fs.NArg() == 0 {
		err = watch.Run(runCtx, src, sink, stdout, stderr)
	} else {
		// An untyped nil without a hub: a nil hubResumer inside the interface
		// would not compare equal to nil.
		var res follow.Resumer
		if client != nil {
			res = hubResumer{client, host}
		}
		err = follow.FollowFrom(runCtx, src, fs.Arg(0), res, sink, stdout)
	}

	if client != nil {
		switch {
		case ctx.Err() != nil:
			client.Close()
			return 0
		case runCtx.Err() != nil:
			// onRefused cancelled the run. Close waits for the client to
			// publish the reason.
			client.Close()
			if rerr := client.Err(); rerr != nil {
				fmt.Fprintf(stderr, "agent: %v\n", rerr)
				return 1
			}
		case err == nil:
			// A normal end: wait until the hub has confirmed every line.
			if derr := client.Drain(ctx); derr != nil {
				client.Close()
				if ctx.Err() != nil {
					return 0
				}
				fmt.Fprintf(stderr, "agent: %v\n", derr)
				return 1
			}
		}
		client.Close()
	}
	if err != nil {
		fmt.Fprintf(stderr, "agent: %v\n", err)
		return 1
	}
	return 0
}
