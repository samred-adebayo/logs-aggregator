package dockerlogs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/samred-adebayo/logs-aggregator/internal/logline"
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

func TestContainerInfo(t *testing.T) {
	id := strings.Repeat("3f", 32)
	tests := []struct {
		name   string
		cname  string
		labels map[string]string
		want   logline.ContainerInfo
	}{
		{"full", "/web", map[string]string{
			"com.docker.compose.project": "shop", "com.docker.compose.service": "web", "secret": "x"},
			logline.ContainerInfo{Name: "web", ID: id, Image: "myapp:1.4", ComposeProject: "shop", ComposeService: "web"}},
		{"nil labels", "/web", nil, logline.ContainerInfo{Name: "web", ID: id, Image: "myapp:1.4"}},
		{"project only", "/web", map[string]string{"com.docker.compose.project": "shop"},
			logline.ContainerInfo{Name: "web", ID: id, Image: "myapp:1.4", ComposeProject: "shop"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := containerInfo(tt.cname, id, "myapp:1.4", tt.labels)
			if got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
			if tt.name == "full" && strings.Contains(fmt.Sprintf("%+v", got), "secret") {
				t.Error("a label other than the compose ones leaked")
			}
		})
	}
	if got := containerInfo("", "", "", nil); got != (logline.ContainerInfo{}) {
		t.Errorf("empty = %+v", got)
	}
}

func TestDockerDaemonName(t *testing.T) {
	s := daemon(t)
	if _, err := s.DaemonName(context.Background()); err != nil {
		t.Fatal(err)
	}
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

func TestStoppedOptions(t *testing.T) {
	o := stoppedOptions()
	if !o.All {
		t.Error("All is not set")
	}
	if o.Size || o.Limit != 0 {
		t.Errorf("Size = %v, Limit = %d", o.Size, o.Limit)
	}
	if len(o.Filters) != 1 {
		t.Fatalf("filters = %v, want only status", o.Filters)
	}
	st := o.Filters["status"]
	if len(st) != 2 || !st["exited"] || !st["dead"] {
		t.Errorf("status filter = %v, want exited and dead", st)
	}
}

func TestDockerStopped(t *testing.T) {
	s := daemon(t)
	if _, err := s.Stopped(context.Background()); err != nil {
		t.Fatal(err)
	}
}
