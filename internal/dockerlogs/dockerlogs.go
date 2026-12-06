// Package dockerlogs reads container logs from the Docker Engine API.
// It is the only package that imports the Docker SDK, and it only calls
// read endpoints.
package dockerlogs

import (
	"context"
	"io"
	"strings"

	"github.com/moby/moby/client"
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

// Name returns the container's name without the leading slash Docker adds.
// It reads only the name from the inspect result.
func (s *Source) Name(ctx context.Context, container string) (string, error) {
	res, err := s.c.ContainerInspect(ctx, container, client.ContainerInspectOptions{})
	if err != nil {
		return "", err
	}
	return containerName(res.Container.Name), nil
}

// containerName removes exactly one leading slash.
func containerName(raw string) string {
	return strings.TrimPrefix(raw, "/")
}

// Logs follows a container's stdout and stderr. The stream is multiplexed,
// and every line starts with Docker's RFC 3339 timestamp and a space.
func (s *Source) Logs(ctx context.Context, container string) (io.ReadCloser, error) {
	rc, err := s.c.ContainerLogs(ctx, container, client.ContainerLogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Follow:     true,
		Timestamps: true,
	})
	if err != nil {
		return nil, err
	}
	return rc, nil
}

// Close releases the client.
func (s *Source) Close() error {
	return s.c.Close()
}
