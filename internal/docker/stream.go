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

// firstLogWindow is how far back the newest lines before a time are looked
// for first. Each further try looks logWindowGrowth times as far back.
const (
	firstLogWindow  = time.Hour
	logWindowGrowth = 4
)

// maxTailBytes is how much text the newest lines before a time may take up
// in Kaze's memory for one read. A line can be maxLogLine long, so a count
// of lines alone would let a log of very long lines hold hundreds of
// megabytes per request.
const maxTailBytes = 16 << 20

// errLogLimit stops a read once it has seen one line more than it may send.
var errLogLimit = errors.New("docker: log limit reached")

// LogParams says which part of a container's log to read.
type LogParams struct {
	// Tail is how many lines from the end to start with; 0 means all.
	Tail int
	// Since leaves out lines older than this; the zero time means no limit.
	Since time.Time
	// Until leaves out lines newer than this; the zero time means no
	// limit. With Until the read does not follow.
	Until time.Time
	// Limit sends at most this many lines, the oldest first; 0 means no
	// limit. With Limit the read does not follow.
	Limit int
	// Follow keeps the stream open and sends new lines as they are written.
	Follow bool
	// WithTimestamps puts Docker's timestamp in front of every line.
	WithTimestamps bool
}

// LogResult says how a read of a log ended.
type LogResult struct {
	// IsCut is true when Tail or Limit left out lines that match the rest
	// of the request.
	IsCut bool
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
) (LogResult, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return LogResult{}, err
	}

	// A container with a TTY writes one raw stream; without one, Docker
	// mixes stdout and stderr in a framed stream that has to be split.
	inspected, err := docker.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
	if err != nil {
		return LogResult{}, classify(err, "inspecting container")
	}

	reader := logReader{
		docker:      docker,
		containerID: containerID,
		hasTTY:      inspected.Container.Config != nil && inspected.Container.Config.Tty,
		firstWindow: firstLogWindow,
		tailBytes:   maxTailBytes,
	}

	switch {
	case params.Tail > 0 && !params.Until.IsZero():
		// Docker counts tail from the end of the whole log before it applies
		// until, so the newest lines before a time are found here instead.
		created, _ := time.Parse(time.RFC3339Nano, inspected.Container.Created)

		return reader.tailBefore(ctx, params, created, emit)
	case params.Limit > 0:
		return reader.first(ctx, params, emit)
	default:
		return LogResult{}, reader.read(ctx, params, emit)
	}
}

// logReader reads the log of one container.
type logReader struct {
	docker      *client.Client
	containerID string
	hasTTY      bool
	// firstWindow is how far back tailBefore looks first.
	firstWindow time.Duration
	// tailBytes is how much text tailBefore keeps in memory at most.
	tailBytes int
}

// read hands every line params selects to emit. An error from emit is
// returned as it is.
func (r logReader) read(ctx context.Context, params LogParams, emit func(LogLine) error) error {
	options := client.ContainerLogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Follow:     params.Follow && params.Until.IsZero() && params.Limit == 0,
		Timestamps: params.WithTimestamps,
		Tail:       "all",
	}

	if params.Tail > 0 && params.Until.IsZero() {
		options.Tail = strconv.Itoa(params.Tail)
	}

	if !params.Since.IsZero() {
		options.Since = dockerTime(params.Since)
	}

	if !params.Until.IsZero() {
		options.Until = dockerTime(params.Until)
	}

	body, err := r.docker.ContainerLogs(ctx, r.containerID, options)
	if err != nil {
		return classify(err, "reading container logs")
	}

	defer func() {
		// Closing is how the read is abandoned; its error says nothing new.
		_ = body.Close()
	}()

	var emitErr error

	// The writers wrap what emit returns; it is kept here to be returned
	// unchanged.
	keep := func(line LogLine) error {
		emitErr = emit(line)

		return emitErr
	}

	stdout := &lineWriter{stream: StreamStdout, emit: keep}
	stderr := &lineWriter{stream: StreamStderr, emit: keep}

	if r.hasTTY {
		_, err = io.Copy(stdout, body)
	} else {
		_, err = stdcopy.StdCopy(stdout, stderr, body)
	}

	if emitErr != nil {
		return emitErr
	}

	if err := endOfStream(ctx, err, "reading container logs"); err != nil {
		return err
	}

	return errors.Join(stdout.flush(), stderr.flush())
}

// first sends the oldest params.Limit lines params selects.
func (r logReader) first(ctx context.Context, params LogParams, emit func(LogLine) error) (LogResult, error) {
	sent := 0

	err := r.read(ctx, params, func(line LogLine) error {
		// One line more than the limit says the limit cut the log short.
		if sent == params.Limit {
			return errLogLimit
		}

		sent++

		return emit(line)
	})
	if errors.Is(err, errLogLimit) {
		return LogResult{IsCut: true}, nil
	}

	return LogResult{}, err
}

// tailBefore sends the newest params.Tail lines up to params.Until. It
// looks back a while first, and further while it has found too few lines
// and the container is older than where it looked.
//
// The lines wait in memory until the read is over, so they may take up
// r.tailBytes at most: of very long lines it sends fewer than params.Tail,
// the newest ones, and says the log was cut. The caller reads on from the
// oldest line it got.
func (r logReader) tailBefore(
	ctx context.Context,
	params LogParams,
	created time.Time,
	emit func(LogLine) error,
) (LogResult, error) {
	window := r.firstWindow

	for {
		from := params.Until.Add(-window)
		// A container of unknown age is read back to its start at once.
		reachesStart := created.IsZero() || !from.After(created)

		if reachesStart || from.Before(params.Since) {
			from = params.Since
		}

		// One line more than wanted, to know whether the tail cut the log.
		kept := newLineRing(params.Tail+1, r.tailBytes)

		read := params
		read.Since = from

		if err := r.read(ctx, read, kept.add); err != nil {
			return LogResult{}, err
		}

		lines := kept.lines()

		hasOneMore := len(lines) > params.Tail
		if hasOneMore {
			lines = lines[1:]
		}

		// Lines left out for their size are older lines too, and looking
		// further back would only find more to leave out.
		isCut := hasOneMore || kept.isOverBytes
		if isCut || reachesStart || from.Equal(params.Since) {
			for _, line := range lines {
				if err := emit(line); err != nil {
					return LogResult{}, err
				}
			}

			return LogResult{IsCut: isCut}, nil
		}

		window *= logWindowGrowth
	}
}

// lineRing keeps the newest lines it is given: as many as its size, and
// no more text than maxBytes. It always keeps the newest line, however
// long.
type lineRing struct {
	buffer []LogLine
	// first is where the oldest kept line is, and count how many are kept.
	first, count int
	// bytes is the length of the kept lines' text together.
	bytes, maxBytes int
	// isOverBytes is true once a line was dropped to stay under maxBytes.
	// The count of lines then no longer says whether older ones exist.
	isOverBytes bool
}

func newLineRing(size, maxBytes int) *lineRing {
	return &lineRing{buffer: make([]LogLine, size), maxBytes: maxBytes}
}

// add never fails; it returns an error to be used as an emit function.
func (r *lineRing) add(line LogLine) error {
	if r.count == len(r.buffer) {
		r.dropOldest()
	}

	r.buffer[(r.first+r.count)%len(r.buffer)] = line
	r.count++
	r.bytes += len(line.Text)

	for r.bytes > r.maxBytes && r.count > 1 {
		r.dropOldest()
		r.isOverBytes = true
	}

	return nil
}

func (r *lineRing) dropOldest() {
	r.bytes -= len(r.buffer[r.first].Text)
	// Emptied, so the text can be freed before the slot is used again.
	r.buffer[r.first] = LogLine{}
	r.first = (r.first + 1) % len(r.buffer)
	r.count--
}

// lines returns the kept lines, the oldest first.
func (r *lineRing) lines() []LogLine {
	kept := make([]LogLine, 0, r.count)

	for i := range r.count {
		kept = append(kept, r.buffer[(r.first+i)%len(r.buffer)])
	}

	return kept
}

// dockerTime writes a time the way Docker's log options take it: seconds
// and nanoseconds since 1970, so paging by a line's timestamp is exact.
func dockerTime(at time.Time) string {
	return fmt.Sprintf("%d.%09d", at.Unix(), at.Nanosecond())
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
		CPUPercent:  CPUPercent(sample),
		MemoryUsed:  MemoryUsed(sample.MemoryStats),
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

// CPUPercent compares a sample with the one before it, the way `docker
// stats` does. The first sample has nothing to compare with and gives 0.
func CPUPercent(sample container.StatsResponse) float64 {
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

// MemoryUsed leaves out the page cache, which the kernel gives back when
// asked, so the number matches `docker stats`.
func MemoryUsed(memory container.MemoryStats) uint64 {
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
