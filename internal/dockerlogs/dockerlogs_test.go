package dockerlogs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

func TestDockerSourceNotFound(t *testing.T) {
	s, err := New()
	if err != nil {
		t.Skipf("no Docker daemon reachable: %v", err)
	}
	defer s.Close()

	pctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := s.c.Ping(pctx, client.PingOptions{}); err != nil {
		t.Skipf("no Docker daemon reachable: %v", err)
	}

	name := fmt.Sprintf("grd-test-does-not-exist-%d", time.Now().UnixNano())
	rc, err := s.Logs(context.Background(), name)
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
