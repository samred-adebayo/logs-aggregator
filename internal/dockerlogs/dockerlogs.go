// Package dockerlogs reads container logs from the Docker Engine API.
// It is the only package that imports the Docker SDK, and it only calls
// read endpoints.
package dockerlogs

import (
	"context"
	"io"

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

// Logs follows a container's stdout and stderr. The stream is multiplexed.
func (s *Source) Logs(ctx context.Context, container string) (io.ReadCloser, error) {
	rc, err := s.c.ContainerLogs(ctx, container, client.ContainerLogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Follow:     true,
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
