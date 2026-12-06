package dockerlogs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

func daemon(t *testing.T) *Source {
	t.Helper()
	s, err := New()
	if err != nil {
		t.Skipf("no Docker daemon reachable: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	pctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := s.c.Ping(pctx, client.PingOptions{}); err != nil {
		t.Skipf("no Docker daemon reachable: %v", err)
	}
	return s
}

func TestDockerRunning(t *testing.T) {
	s := daemon(t)
	if _, err := s.Running(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestDockerStartsCancel(t *testing.T) {
	s := daemon(t)
	ctx, cancel := context.WithCancel(context.Background())
	ids, _ := s.Starts(ctx)
	cancel()
	deadline := time.After(time.Second)
	for {
		select {
		case _, ok := <-ids:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("ID channel not closed within 1s of cancel")
		}
	}
}

func TestDockerSourceNotFound(t *testing.T) {
	s := daemon(t)

	name := fmt.Sprintf("grd-test-does-not-exist-%d", time.Now().UnixNano())
	rc, err := s.Logs(context.Background(), name, time.Time{})
	if err == nil {
		rc.Close()
		t.Fatal("expected an error for a missing container")
	}
}

func TestContainerName(t *testing.T) {
	for in, want := range map[string]string{"/web": "web", "web": "web", "//odd": "/odd", "": ""} {
		if got := containerName(in); got != want {
			t.Errorf("containerName(%q) = %q, want %q", in, got, want)
		}
	}
}
