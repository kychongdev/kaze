package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"
	"github.com/moby/moby/client"
)

// Names of the two output streams of a container.
const (
	StreamStdout = "stdout"
	StreamStderr = "stderr"
)

// maxLogLine caps one log line. A longer line is cut into pieces, so a
// process that never prints a newline cannot use up memory.
const maxLogLine = 64 << 10

// LogParams says which part of a container's log to read.
type LogParams struct {
	// Tail is how many lines from the end to start with; 0 means all.
	Tail int
	// Since leaves out lines older than this; the zero time means no limit.
	Since time.Time
	// Follow keeps the stream open and sends new lines as they are written.
	Follow bool
	// WithTimestamps puts Docker's timestamp in front of every line.
	WithTimestamps bool
}

// LogLine is one line a container wrote.
type LogLine struct {
	// Stream is StreamStdout or StreamStderr.
	Stream string
	Text   string
}

// Stats is one sample of what a container is using.
type Stats struct {
	At time.Time
	// CPUPercent is 100 for one fully used CPU core, so it can go above 100.
	CPUPercent  float64
	MemoryUsed  uint64
	MemoryLimit uint64
	// The counters below are totals since the container started, in bytes.
	NetworkRx  uint64
	NetworkTx  uint64
	BlockRead  uint64
	BlockWrite uint64
	Processes  uint64
}

// Event is something that happened on a Docker daemon.
type Event struct {
	At time.Time
	// Type is the kind of object: container, image, volume, network, ...
	Type string
	// Action is what happened to it: start, die, pull, destroy, ...
	Action string
	// ID is the object's ID, or its name for volumes.
	ID         string
	Attributes map[string]string
}

// Logs reads a container's log and hands each line to emit. With
// params.Follow it keeps going until ctx ends or emit returns an error.
func (s *Service) Logs(
	ctx context.Context,
	serverID uuid.UUID,
	containerID string,
	params LogParams,
	emit func(LogLine) error,
) error {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return err
	}

	// A container with a TTY writes one raw stream; without one, Docker
	// mixes stdout and stderr in a framed stream that has to be split.
	inspected, err := docker.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
	if err != nil {
		return classify(err, "inspecting container")
	}

	hasTTY := inspected.Container.Config != nil && inspected.Container.Config.Tty

	options := client.ContainerLogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Follow:     params.Follow,
		Timestamps: params.WithTimestamps,
		Tail:       "all",
	}

	if params.Tail > 0 {
		options.Tail = strconv.Itoa(params.Tail)
	}

	if !params.Since.IsZero() {
		options.Since = strconv.FormatInt(params.Since.Unix(), 10)
	}

	body, err := docker.ContainerLogs(ctx, containerID, options)
	if err != nil {
		return classify(err, "reading container logs")
	}

	defer func() {
		// Closing is how the read is abandoned; its error says nothing new.
		_ = body.Close()
	}()

	stdout := &lineWriter{stream: StreamStdout, emit: emit}
	stderr := &lineWriter{stream: StreamStderr, emit: emit}

	if hasTTY {
		_, err = io.Copy(stdout, body)
	} else {
		_, err = stdcopy.StdCopy(stdout, stderr, body)
	}

	if err := endOfStream(ctx, err, "reading container logs"); err != nil {
		return err
	}

	return errors.Join(stdout.flush(), stderr.flush())
}

// StatsStream samples a container about once a second and hands each sample
// to emit, until ctx ends, the container is removed or emit returns an
// error.
func (s *Service) StatsStream(
	ctx context.Context,
	serverID uuid.UUID,
	containerID string,
	emit func(Stats) error,
) error {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return err
	}

	result, err := docker.ContainerStats(ctx, containerID, client.ContainerStatsOptions{Stream: true})
	if err != nil {
		return classify(err, "reading container stats")
	}

	defer func() {
		_ = result.Body.Close()
	}()

	decoder := json.NewDecoder(result.Body)

	for {
		var sample container.StatsResponse

		if err := decoder.Decode(&sample); err != nil {
			return endOfStream(ctx, err, "reading container stats")
		}

		if err := emit(toStats(sample)); err != nil {
			return err
		}
	}
}

// Events hands every Docker event of a server to emit, starting now, until
// ctx ends or emit returns an error.
func (s *Service) Events(ctx context.Context, serverID uuid.UUID, emit func(Event) error) error {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return err
	}

	// The client stops its goroutine and closes both channels when this
	// context ends, so it is cancelled on every way out.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	result := docker.Events(ctx, client.EventsListOptions{})

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-result.Err:
			return endOfStream(ctx, err, "reading docker events")
		case message := <-result.Messages:
			if err := emit(toEvent(message)); err != nil {
				return err
			}
		}
	}
}

// endOfStream decides whether a stream ended normally. The end of the data
// and the caller going away are both normal; anything else is an error.
func endOfStream(ctx context.Context, err error, doing string) error {
	isNormalEnd := err == nil || errors.Is(err, io.EOF) || ctx.Err() != nil
	if isNormalEnd {
		return nil
	}

	return classify(err, doing)
}

// lineWriter cuts what is written to it into lines and emits each one.
type lineWriter struct {
	stream  string
	emit    func(LogLine) error
	pending []byte
}

// Write implements io.Writer.
func (w *lineWriter) Write(data []byte) (int, error) {
	w.pending = append(w.pending, data...)

	for {
		end := bytes.IndexByte(w.pending, '\n')
		if end < 0 && len(w.pending) >= maxLogLine {
			end = maxLogLine - 1
		}

		if end < 0 {
			return len(data), nil
		}

		line := bytes.TrimRight(w.pending[:end+1], "\r\n")
		if err := w.emit(LogLine{Stream: w.stream, Text: string(line)}); err != nil {
			return 0, fmt.Errorf("emitting log line: %w", err)
		}

		w.pending = w.pending[end+1:]
	}
}

// flush emits the last line when it did not end with a newline.
func (w *lineWriter) flush() error {
	if len(w.pending) == 0 {
		return nil
	}

	line := LogLine{Stream: w.stream, Text: string(bytes.TrimRight(w.pending, "\r"))}
	w.pending = nil

	return w.emit(line)
}

func toStats(sample container.StatsResponse) Stats {
	stats := Stats{
		At:          sample.Read.UTC(),
		CPUPercent:  cpuPercent(sample),
		MemoryUsed:  memoryUsed(sample.MemoryStats),
		MemoryLimit: sample.MemoryStats.Limit,
		Processes:   sample.PidsStats.Current,
	}

	for _, iface := range sample.Networks {
		stats.NetworkRx += iface.RxBytes
		stats.NetworkTx += iface.TxBytes
	}

	for _, entry := range sample.BlkioStats.IoServiceBytesRecursive {
		switch entry.Op {
		case "read", "Read":
			stats.BlockRead += entry.Value
		case "write", "Write":
			stats.BlockWrite += entry.Value
		}
	}

	return stats
}

// cpuPercent compares a sample with the one before it, the way `docker
// stats` does. The first sample has nothing to compare with and gives 0.
func cpuPercent(sample container.StatsResponse) float64 {
	now := sample.CPUStats
	before := sample.PreCPUStats

	hasPrevious := before.SystemUsage > 0 &&
		now.SystemUsage > before.SystemUsage &&
		now.CPUUsage.TotalUsage >= before.CPUUsage.TotalUsage
	if !hasPrevious {
		return 0
	}

	used := float64(now.CPUUsage.TotalUsage - before.CPUUsage.TotalUsage)
	available := float64(now.SystemUsage - before.SystemUsage)

	cores := float64(now.OnlineCPUs)
	if cores == 0 {
		cores = float64(len(now.CPUUsage.PercpuUsage))
	}

	return used / available * cores * 100
}

// memoryUsed leaves out the page cache, which the kernel gives back when
// asked, so the number matches `docker stats`.
func memoryUsed(memory container.MemoryStats) uint64 {
	cache := memory.Stats["inactive_file"]
	if cache == 0 {
		cache = memory.Stats["total_inactive_file"]
	}

	if cache > memory.Usage {
		return memory.Usage
	}

	return memory.Usage - cache
}

func toEvent(message events.Message) Event {
	attributes := message.Actor.Attributes
	if attributes == nil {
		attributes = map[string]string{}
	}

	at := time.Unix(message.Time, 0)
	if message.TimeNano != 0 {
		at = time.Unix(0, message.TimeNano)
	}

	return Event{
		At:         at.UTC(),
		Type:       string(message.Type),
		Action:     string(message.Action),
		ID:         message.Actor.ID,
		Attributes: attributes,
	}
}
