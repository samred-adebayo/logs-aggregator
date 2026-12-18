// Package hub is the agent-to-hub link: the gRPC server the hub runs, the
// client the agent uses, and the conversion between the two line types.
package hub

import (
	"errors"
	"fmt"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
	"github.com/samred-adebayo/logs-aggregator/proto/logsv1"
)

// ToProto converts a line to its wire form. The text is sent as bytes, so
// it need not be valid UTF-8.
func ToProto(l logline.Line) *logsv1.Line {
	st := logsv1.Stream_STREAM_UNSPECIFIED
	switch l.Stream {
	case logstream.Stdout:
		st = logsv1.Stream_STREAM_STDOUT
	case logstream.Stderr:
		st = logsv1.Stream_STREAM_STDERR
	}
	return &logsv1.Line{
		Time:      timestamppb.New(l.Time),
		Container: l.Container,
		Stream:    st,
		Text:      []byte(l.Text),

		Host:           l.Host,
		ContainerId:    l.ContainerID,
		Image:          l.Image,
		ComposeProject: l.ComposeProject,
		ComposeService: l.ComposeService,
		Occurrence:     l.Occurrence,
	}
}

// FromProto converts a wire line back. It rejects a missing or invalid time
// and a stream that is neither stdout nor stderr.
func FromProto(p *logsv1.Line) (logline.Line, error) {
	if p.GetTime() == nil {
		return logline.Line{}, errors.New("line has no time")
	}
	if err := p.Time.CheckValid(); err != nil {
		return logline.Line{}, fmt.Errorf("line has an invalid time: %w", err)
	}
	var st logstream.Stream
	switch p.GetStream() {
	case logsv1.Stream_STREAM_STDOUT:
		st = logstream.Stdout
	case logsv1.Stream_STREAM_STDERR:
		st = logstream.Stderr
	default:
		return logline.Line{}, fmt.Errorf("line has an unknown stream %d", int32(p.GetStream()))
	}
	return logline.Line{
		Time:      p.Time.AsTime(),
		Container: p.GetContainer(),
		Stream:    st,
		Text:      string(p.GetText()),

		Host:           p.GetHost(),
		ContainerID:    p.GetContainerId(),
		Image:          p.GetImage(),
		ComposeProject: p.GetComposeProject(),
		ComposeService: p.GetComposeService(),
		Occurrence:     p.GetOccurrence(),
	}, nil
}
