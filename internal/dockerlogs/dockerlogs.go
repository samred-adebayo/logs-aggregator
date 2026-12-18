// Package dockerlogs reads container logs from the Docker Engine API.
// It is the only package that imports the Docker SDK, and it only calls
// read endpoints.
package dockerlogs

import (
	"context"
	"io"
	"strings"
	"time"

	"github.com/moby/moby/client"

	"github.com/samred-adebayo/logs-aggregator/internal/logline"
)

// Source reads logs from the daemon named by the environment (DOCKER_HOST and friends).
type Source struct {
	c *client.Client
}

// New builds a client from the environment. The SDK negotiates the API
// version by default.
func New() (*Source, error) {
	c, err := client.New(client.FromEnv)
	if err != nil {
		return nil, err
	}
	return &Source{c: c}, nil
}

// Inspect returns what the agent keeps of the container: its name without
// the leading slash Docker adds, its full ID, the image as the operator named
// it, and its Compose project and service. It reads nothing else from the
// inspect result.
func (s *Source) Inspect(ctx context.Context, container string) (logline.ContainerInfo, error) {
	res, err := s.c.ContainerInspect(ctx, container, client.ContainerInspectOptions{})
	if err != nil {
		return logline.ContainerInfo{}, err
	}
	var image string
	var labels map[string]string
	if cfg := res.Container.Config; cfg != nil {
		image = cfg.Image
		labels = cfg.Labels
	}
	return containerInfo(res.Container.Name, res.Container.ID, image, labels), nil
}

// DaemonName returns the name the Docker daemon gives itself. It reads only
// the name from the system info.
func (s *Source) DaemonName(ctx context.Context) (string, error) {
	res, err := s.c.Info(ctx, client.InfoOptions{})
	if err != nil {
		return "", err
	}
	return res.Info.Name, nil
}

// containerInfo builds the container info from plain values. Of the labels it
// reads only the two Compose keys, because labels can hold secrets.
func containerInfo(name, id, image string, labels map[string]string) logline.ContainerInfo {
	return logline.ContainerInfo{
		Name:           containerName(name),
		ID:             id,
		Image:          image,
		ComposeProject: labels["com.docker.compose.project"],
		ComposeService: labels["com.docker.compose.service"],
	}
}

// containerName removes exactly one leading slash.
func containerName(raw string) string {
	return strings.TrimPrefix(raw, "/")
}

// Logs follows a container's stdout and stderr. The stream is multiplexed,
// and every line starts with Docker's RFC 3339 timestamp and a space.
// A non-zero since starts the stream at that time.
func (s *Source) Logs(ctx context.Context, container string, since time.Time) (io.ReadCloser, error) {
	opts := client.ContainerLogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Follow:     true,
		Timestamps: true,
	}
	if !since.IsZero() {
		opts.Since = since.UTC().Format(time.RFC3339Nano)
	}
	rc, err := s.c.ContainerLogs(ctx, container, opts)
	if err != nil {
		return nil, err
	}
	return rc, nil
}

// Running returns the full IDs of the running containers.
func (s *Source) Running(ctx context.Context) ([]string, error) {
	res, err := s.c.ContainerList(ctx, client.ContainerListOptions{})
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(res.Items))
	for _, it := range res.Items {
		ids = append(ids, it.ID)
	}
	return ids, nil
}

// stoppedOptions lists every container, whatever its state, narrowed to the
// ones that have exited or are dead.
func stoppedOptions() client.ContainerListOptions {
	return client.ContainerListOptions{
		All:     true,
		Filters: make(client.Filters).Add("status", "exited", "dead"),
	}
}

// Stopped returns the full IDs of the containers that have exited or are dead.
func (s *Source) Stopped(ctx context.Context) ([]string, error) {
	res, err := s.c.ContainerList(ctx, stoppedOptions())
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(res.Items))
	for _, it := range res.Items {
		ids = append(ids, it.ID)
	}
	return ids, nil
}

// Starts sends the ID of every container that starts, until ctx is done or
// the event stream fails. The stream's error is sent on the second channel
// and then the ID channel is closed. Only the container ID is read from each
// event, never its attributes.
func (s *Source) Starts(ctx context.Context) (<-chan string, <-chan error) {
	ids := make(chan string)
	errs := make(chan error, 1)
	res := s.c.Events(ctx, client.EventsListOptions{
		Filters: make(client.Filters).Add("type", "container").Add("event", "start"),
	})
	go func() {
		defer close(ids)
		for {
			select {
			case m := <-res.Messages:
				if m.Type == "container" && m.Action == "start" {
					select {
					case ids <- m.Actor.ID:
					case <-ctx.Done():
						return
					}
				}
			case err := <-res.Err:
				errs <- err
				return
			case <-ctx.Done():
				return
			}
		}
	}()
	return ids, errs
}

// Close releases the client.
func (s *Source) Close() error {
	return s.c.Close()
}
