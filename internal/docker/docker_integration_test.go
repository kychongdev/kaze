//go:build integration

package docker

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/testdocker"
)

// testImage is small and has a shell, which is all the tests need.
const testImage = "busybox:1.37"

// waitFor is how long a test waits for Docker to get something done.
const (
	waitFor   = 30 * time.Second
	waitCheck = 100 * time.Millisecond
)

// daemon is the Docker-in-Docker daemon shared by the tests of this
// package. It is never the daemon of the machine the tests run on.
var daemon *testdocker.Daemon

// idle is a command that runs until it is stopped, and stops at once when
// asked. A bare `sleep` ignores the stop signal and costs ten seconds.
var idle = []string{"sh", "-c", `trap "exit 0" TERM; while :; do sleep 0.1; done`}

var errEnough = errors.New("the test has seen enough")

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	ctx := context.Background()

	started, err := testdocker.Start(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "starting test docker daemon:", err)

		return 1
	}

	defer func() {
		if err := started.Stop(); err != nil {
			fmt.Fprintln(os.Stderr, "stopping test docker daemon:", err)
		}
	}()

	daemon = started

	if err := pullTestImage(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "pulling test image:", err)

		return 1
	}

	return m.Run()
}

// pullTestImage downloads the image once, so tests that run side by side
// do not all start their own pull.
func pullTestImage(ctx context.Context) error {
	serverID := uuid.New()

	direct, err := NewDirect(daemon.Host(), serverID)
	if err != nil {
		return err
	}

	pullErr := New(direct).PullImage(ctx, serverID, testImage, nil, func(PullProgress) error { return nil })

	return errors.Join(pullErr, direct.Close())
}

// fixture is a Service connected to the test daemon.
type fixture struct {
	t        *testing.T
	service  *Service
	serverID uuid.UUID
	// raw is Docker's own client, for looking at what the Service did.
	raw *client.Client
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	serverID := uuid.New()

	direct, err := NewDirect(daemon.Host(), serverID)
	require.NoError(t, err)

	t.Cleanup(func() { require.NoError(t, direct.Close()) })

	raw, err := direct.Client(t.Context(), serverID)
	require.NoError(t, err)

	return &fixture{t: t, service: New(direct), serverID: serverID, raw: raw}
}

// unique returns a name no other test uses.
func unique(prefix string) string {
	return "kaze-test-" + prefix + "-" + strings.ToLower(rand.Text()[:10])
}

// create makes a container and removes it when the test ends.
func (f *fixture) create(spec ContainerSpec) Created {
	f.t.Helper()

	if spec.Image == "" {
		spec.Image = testImage
	}

	if spec.Name == "" {
		spec.Name = unique("c")
	}

	created, err := f.service.CreateContainer(f.t.Context(), f.serverID, spec)
	require.NoError(f.t, err)

	f.removeLater(spec.Name)

	return created
}

// run makes a container that keeps running, and returns its name.
func (f *fixture) run() string {
	f.t.Helper()

	name := unique("c")
	f.create(ContainerSpec{Name: name, Command: idle, ShouldStart: true})

	return name
}

// removeLater deletes a container when the test ends, if it still exists.
func (f *fixture) removeLater(name string) {
	f.t.Helper()

	f.t.Cleanup(func() {
		ctx := context.WithoutCancel(f.t.Context())

		err := f.service.RemoveContainer(ctx, f.serverID, name, RemoveParams{Force: true, WithVolumes: true})
		if err != nil {
			requireKind(f.t, KindNotFound, err)
		}
	})
}

func (f *fixture) inspect(name string) container.InspectResponse {
	f.t.Helper()

	result, err := f.raw.ContainerInspect(f.t.Context(), name, client.ContainerInspectOptions{})
	require.NoError(f.t, err)

	return result.Container
}

func (f *fixture) state(name string) string {
	f.t.Helper()

	return string(f.inspect(name).State.Status)
}

// find returns the container with this name from the Service's own list.
func (f *fixture) find(name string) (Container, bool) {
	f.t.Helper()

	containers, err := f.service.ListContainers(f.t.Context(), f.serverID, true)
	require.NoError(f.t, err)

	index := slices.IndexFunc(containers, func(item Container) bool { return item.Name == name })
	if index < 0 {
		return Container{}, false
	}

	return containers[index], true
}

func TestContainerLifecycle(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	name := unique("life")

	created := f.create(ContainerSpec{
		Name:        name,
		Command:     idle,
		Env:         []string{"GREETING=hello-secret"},
		Labels:      map[string]string{"kaze.test": "lifecycle", "com.docker.compose.project": "shop"},
		Restart:     RestartPolicy{Name: "on-failure", MaxRetries: 2},
		ShouldStart: true,
	})
	require.NotEmpty(t, created.ID)

	listed, isListed := f.find(name)
	require.True(t, isListed)
	assert.Equal(t, created.ID, listed.ID)
	assert.Equal(t, "running", listed.State)
	assert.Equal(t, testImage, listed.Image)
	assert.Equal(t, "lifecycle", listed.Labels["kaze.test"])
	assert.Equal(t, "shop", listed.Project)
	assert.WithinDuration(t, time.Now(), listed.CreatedAt, time.Minute)

	hidden, err := f.service.InspectContainer(ctx, f.serverID, name, false)
	require.NoError(t, err)
	assert.NotContains(t, string(hidden), "hello-secret")
	assert.Contains(t, string(hidden), "GREETING=********")

	shown, err := f.service.InspectContainer(ctx, f.serverID, name, true)
	require.NoError(t, err)
	assert.Contains(t, string(shown), "GREETING=hello-secret")
	assert.Equal(t, 2, f.inspect(name).HostConfig.RestartPolicy.MaximumRetryCount)

	processes, err := f.service.TopContainer(ctx, f.serverID, name)
	require.NoError(t, err)
	assert.Contains(t, processes.Titles, "PID")
	assert.NotEmpty(t, processes.Rows)

	require.NoError(t, f.service.PauseContainer(ctx, f.serverID, name))
	assert.Equal(t, "paused", f.state(name))

	require.NoError(t, f.service.UnpauseContainer(ctx, f.serverID, name))
	assert.Equal(t, "running", f.state(name))

	timeout := 5
	require.NoError(t, f.service.StopContainer(ctx, f.serverID, name, &timeout))
	assert.Equal(t, "exited", f.state(name))

	// Stopped containers are only listed when asked for.
	running, err := f.service.ListContainers(ctx, f.serverID, false)
	require.NoError(t, err)
	assert.False(t, slices.ContainsFunc(running, func(item Container) bool { return item.Name == name }))

	require.NoError(t, f.service.StartContainer(ctx, f.serverID, name))
	assert.Equal(t, "running", f.state(name))

	require.NoError(t, f.service.RestartContainer(ctx, f.serverID, name, &timeout))
	assert.Equal(t, "running", f.state(name))

	renamed := unique("renamed")
	f.removeLater(renamed)
	require.NoError(t, f.service.RenameContainer(ctx, f.serverID, name, renamed))

	_, hasOldName := f.find(name)
	assert.False(t, hasOldName)

	require.NoError(t, f.service.KillContainer(ctx, f.serverID, renamed, ""))
	require.Eventually(t, func() bool { return f.state(renamed) == "exited" }, waitFor, waitCheck)

	require.NoError(t, f.service.RemoveContainer(ctx, f.serverID, renamed, RemoveParams{}))

	_, err = f.service.InspectContainer(ctx, f.serverID, renamed, false)
	requireKind(t, KindNotFound, err)
}

func TestCreateContainer_Errors(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	name := f.run()

	_, err := f.service.CreateContainer(ctx, f.serverID, ContainerSpec{Name: name, Image: testImage, Command: idle})
	requireKind(t, KindConflict, err)

	_, err = f.service.CreateContainer(ctx, f.serverID, ContainerSpec{Image: testImage, Env: []string{"NO_EQUALS_SIGN"}})
	requireKind(t, KindInvalid, err)

	_, err = f.service.CreateContainer(ctx, f.serverID, ContainerSpec{Image: "Not A Name"})
	requireKind(t, KindInvalid, err)

	// A running container cannot be removed without force.
	err = f.service.RemoveContainer(ctx, f.serverID, name, RemoveParams{})
	requireKind(t, KindConflict, err)

	err = f.service.StartContainer(ctx, f.serverID, unique("missing"))
	requireKind(t, KindNotFound, err)
}

func TestCreateContainer_NotStarted(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	name := unique("idle")

	f.create(ContainerSpec{Name: name, Command: idle})

	assert.Equal(t, "created", f.state(name))
}

func TestCreateContainer_PortsAndMounts(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	name := unique("ports")
	volumeName := unique("v")

	_, err := f.service.CreateVolume(ctx, f.serverID, VolumeSpec{Name: volumeName})
	require.NoError(t, err)

	t.Cleanup(func() {
		assert.NoError(t, f.service.RemoveVolume(context.WithoutCancel(ctx), f.serverID, volumeName, true))
	})

	f.create(ContainerSpec{
		Name:    name,
		Command: idle,
		// Host port 0 lets Docker pick a free one, so tests cannot collide.
		Ports: []Port{
			{ContainerPort: 80, Protocol: "tcp", HostIP: "127.0.0.1"},
			{ContainerPort: 53, Protocol: "udp", HostIP: "0.0.0.0"},
		},
		Mounts:      []Mount{{Type: MountVolume, Source: volumeName, Target: "/data", IsReadOnly: true}},
		ShouldStart: true,
	})

	listed, isListed := f.find(name)
	require.True(t, isListed)

	web := slices.IndexFunc(listed.Ports, func(port Port) bool { return port.ContainerPort == 80 && port.IsPublished() })
	require.GreaterOrEqual(t, web, 0, "ports: %+v", listed.Ports)
	assert.Equal(t, "127.0.0.1", listed.Ports[web].HostIP)
	assert.False(t, listed.Ports[web].IsPublic(), "a port on loopback is not open to other machines")

	dns := slices.IndexFunc(listed.Ports, func(port Port) bool { return port.ContainerPort == 53 && port.IsPublished() })
	require.GreaterOrEqual(t, dns, 0, "ports: %+v", listed.Ports)
	assert.Equal(t, "udp", listed.Ports[dns].Protocol)
	assert.True(t, listed.Ports[dns].IsPublic())

	mounts := f.inspect(name).Mounts
	require.Len(t, mounts, 1)
	assert.Equal(t, volumeName, mounts[0].Name)
	assert.Equal(t, "/data", mounts[0].Destination)
	assert.False(t, mounts[0].RW)

	// A volume a container uses cannot be removed without force.
	err = f.service.RemoveVolume(ctx, f.serverID, volumeName, false)
	requireKind(t, KindConflict, err)
}

func TestLogs(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	name := unique("logs")

	f.create(ContainerSpec{
		Name:        name,
		Command:     []string{"sh", "-c", "echo to-stdout; echo to-stderr >&2; sleep 0.3; echo last-line"},
		ShouldStart: true,
	})
	require.Eventually(t, func() bool { return f.state(name) == "exited" }, waitFor, waitCheck)

	collect := func(params LogParams) []LogLine {
		var lines []LogLine

		_, err := f.service.Logs(ctx, f.serverID, name, params, func(line LogLine) error {
			lines = append(lines, line)

			return nil
		})
		require.NoError(t, err)

		return lines
	}

	all := collect(LogParams{})
	assert.ElementsMatch(t, []LogLine{
		{Stream: StreamStdout, Text: "to-stdout"},
		{Stream: StreamStderr, Text: "to-stderr"},
		{Stream: StreamStdout, Text: "last-line"},
	}, all)

	tail := collect(LogParams{Tail: 1})
	require.Len(t, tail, 1)
	assert.Equal(t, "last-line", tail[0].Text)

	stamped := collect(LogParams{Tail: 1, WithTimestamps: true})
	require.Len(t, stamped, 1)
	assert.Regexp(t, `^\d{4}-\d{2}-\d{2}T\S+ last-line$`, stamped[0].Text)

	future := collect(LogParams{Since: time.Now().Add(time.Hour)})
	assert.Empty(t, future)

	_, err := f.service.Logs(ctx, f.serverID, unique("missing"), LogParams{}, func(LogLine) error { return nil })
	requireKind(t, KindNotFound, err)
}

// A log of 12 lines, written in three bursts a little apart, read in parts
// the way the dashboard pages through it.
func TestLogs_Range(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	name := unique("range")

	f.create(ContainerSpec{
		Name: name,
		Command: []string{
			"sh", "-c",
			`for burst in 1 2 3; do for i in 1 2 3 4; do echo "line $(( (burst-1)*4 + i ))"; done; sleep 0.2; done`,
		},
		ShouldStart: true,
	})
	require.Eventually(t, func() bool { return f.state(name) == "exited" }, waitFor, waitCheck)

	type read struct {
		texts []string
		at    []time.Time
		cut   bool
	}

	collect := func(params LogParams) read {
		t.Helper()

		var got read

		params.WithTimestamps = true

		result, err := f.service.Logs(ctx, f.serverID, name, params, func(line LogLine) error {
			stamp, text, _ := strings.Cut(line.Text, " ")
			at, err := time.Parse(time.RFC3339Nano, stamp)
			require.NoError(t, err)

			got.texts = append(got.texts, text)
			got.at = append(got.at, at)

			return nil
		})
		require.NoError(t, err)

		got.cut = result.IsCut

		return got
	}

	all := collect(LogParams{})
	require.Len(t, all.texts, 12)

	// The first lines from a time on, as "Next 1000" asks.
	next := collect(LogParams{Since: all.at[4], Limit: 3})
	assert.Equal(t, []string{"line 5", "line 6", "line 7"}, next.texts)
	assert.True(t, next.cut)

	rest := collect(LogParams{Since: all.at[8], Limit: 10})
	assert.Equal(t, []string{"line 9", "line 10", "line 11", "line 12"}, rest.texts)
	assert.False(t, rest.cut)

	// The newest lines up to a time, as "Previous 1000" asks.
	previous := collect(LogParams{Until: all.at[7], Tail: 3})
	assert.Equal(t, []string{"line 6", "line 7", "line 8"}, previous.texts)
	assert.True(t, previous.cut)

	start := collect(LogParams{Until: all.at[2], Tail: 10})
	assert.Equal(t, []string{"line 1", "line 2", "line 3"}, start.texts)
	assert.False(t, start.cut)

	// Between two times, both included.
	between := collect(LogParams{Since: all.at[3], Until: all.at[5]})
	assert.Equal(t, []string{"line 4", "line 5", "line 6"}, between.texts)

	// Following ends with until or limit.
	followed := collect(LogParams{Since: all.at[10], Limit: 5, Follow: true})
	assert.Equal(t, []string{"line 11", "line 12"}, followed.texts)
}

// Looking back from a time widens until it has enough lines or reaches the
// container's start.
func TestLogs_TailBeforeLooksFurtherBack(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	name := unique("further")

	f.create(ContainerSpec{
		Name:        name,
		Command:     []string{"sh", "-c", `echo early; sleep 0.5; echo late`},
		ShouldStart: true,
	})
	require.Eventually(t, func() bool { return f.state(name) == "exited" }, waitFor, waitCheck)

	docker, err := f.service.connector.Client(ctx, f.serverID)
	require.NoError(t, err)

	inspected := f.inspect(name)
	created, err := time.Parse(time.RFC3339Nano, inspected.Created)
	require.NoError(t, err)

	// A first window too short to hold both lines.
	reader := logReader{
		docker: docker, containerID: name,
		firstWindow: 50 * time.Millisecond, tailBytes: maxTailBytes,
	}

	var texts []string

	result, err := reader.tailBefore(ctx, LogParams{Until: time.Now(), Tail: 5}, created, func(line LogLine) error {
		texts = append(texts, line.Text)

		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"early", "late"}, texts)
	assert.False(t, result.IsCut)
}

func TestLogs_TailBeforeKeepsLittleOfLongLines(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	name := unique("long")

	// Twenty lines of a thousand characters each, numbered in front.
	f.create(ContainerSpec{
		Name: name,
		Command: []string{
			"sh", "-c",
			`i=0; while [ $i -lt 20 ]; do i=$((i+1)); printf "%02d " $i; head -c 1000 /dev/zero | tr "\\0" x; echo; done`,
		},
		ShouldStart: true,
	})
	require.Eventually(t, func() bool { return f.state(name) == "exited" }, waitFor, waitCheck)

	docker, err := f.service.connector.Client(ctx, f.serverID)
	require.NoError(t, err)

	created, err := time.Parse(time.RFC3339Nano, f.inspect(name).Created)
	require.NoError(t, err)

	// Room for four of the lines, with their timestamps, and not for five.
	reader := logReader{docker: docker, containerID: name, firstWindow: time.Hour, tailBytes: 4500}

	// page reads up to fifteen lines before until and returns their
	// numbers and the time of the oldest.
	page := func(until time.Time) (numbers []string, oldest time.Time, isCut bool) {
		params := LogParams{Until: until, Tail: 15, WithTimestamps: true}

		result, err := reader.tailBefore(ctx, params, created, func(line LogLine) error {
			stamp, text, _ := strings.Cut(line.Text, " ")

			at, err := time.Parse(time.RFC3339Nano, stamp)
			require.NoError(t, err)

			if len(numbers) == 0 {
				oldest = at
			}

			numbers = append(numbers, text[:2])

			return nil
		})
		require.NoError(t, err)

		return numbers, oldest, result.IsCut
	}

	// Fewer lines than asked for, the newest ones, and said to be cut.
	numbers, oldest, isCut := page(time.Now())
	assert.Equal(t, []string{"17", "18", "19", "20"}, numbers)
	assert.True(t, isCut)

	// The next read starts at the oldest line it got, which Docker sends
	// again, so the pages join without a gap.
	numbers, _, isCut = page(oldest)
	assert.Equal(t, []string{"14", "15", "16", "17"}, numbers)
	assert.True(t, isCut)
}

func TestLogs_Follow(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	name := unique("follow")

	f.create(ContainerSpec{
		Name:        name,
		Command:     []string{"sh", "-c", `trap "exit 0" TERM; i=0; while :; do i=$((i+1)); echo "tick $i"; sleep 0.1; done`},
		ShouldStart: true,
	})

	// The emit function ending the stream is how a slow or gone client
	// stops the read.
	seen := 0
	_, err := f.service.Logs(t.Context(), f.serverID, name, LogParams{Follow: true}, func(line LogLine) error {
		assert.Regexp(t, `^tick \d+$`, line.Text)

		seen++
		if seen == 3 {
			return errEnough
		}

		return nil
	})
	require.ErrorIs(t, err, errEnough)

	// A cancelled context is a normal end, not an error.
	ctx, cancel := context.WithCancel(t.Context())

	_, err = f.service.Logs(ctx, f.serverID, name, LogParams{Follow: true, Tail: 1}, func(LogLine) error {
		cancel()

		return nil
	})
	require.NoError(t, err)
}

func TestStatsStream(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	name := f.run()

	var samples []Stats

	err := f.service.StatsStream(t.Context(), f.serverID, name, func(sample Stats) error {
		samples = append(samples, sample)
		if len(samples) == 2 {
			return errEnough
		}

		return nil
	})
	require.ErrorIs(t, err, errEnough)

	last := samples[1]
	assert.WithinDuration(t, time.Now(), last.At, time.Minute)
	assert.Positive(t, last.MemoryLimit)
	assert.Positive(t, last.MemoryUsed)
	assert.Positive(t, last.Processes)
	assert.GreaterOrEqual(t, last.CPUPercent, 0.0)

	err = f.service.StatsStream(t.Context(), f.serverID, unique("missing"), func(Stats) error { return nil })
	requireKind(t, KindNotFound, err)
}

func TestEvents(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	prefix := unique("ev")

	var (
		mu     sync.Mutex
		events []Event
		done   = make(chan error, 1)
	)

	go func() {
		done <- f.service.Events(ctx, f.serverID, func(event Event) error {
			mu.Lock()
			defer mu.Unlock()

			events = append(events, event)

			return nil
		})
	}()

	// There is no way to know when the subscription is live, so volumes are
	// created until an event for one of them comes back.
	attempt := 0

	require.Eventually(t, func() bool {
		attempt++
		volumeName := fmt.Sprintf("%s-%d", prefix, attempt)

		_, err := f.service.CreateVolume(ctx, f.serverID, VolumeSpec{Name: volumeName})
		require.NoError(t, err)

		t.Cleanup(func() {
			assert.NoError(t, f.service.RemoveVolume(context.WithoutCancel(ctx), f.serverID, volumeName, true))
		})

		mu.Lock()
		defer mu.Unlock()

		return slices.ContainsFunc(events, func(event Event) bool {
			return event.Type == "volume" && event.Action == "create" && strings.HasPrefix(event.ID, prefix)
		})
	}, waitFor, 250*time.Millisecond)

	mu.Lock()
	assert.WithinDuration(t, time.Now(), events[0].At, time.Minute)
	mu.Unlock()

	// Cancelling is how a client leaves; it is a normal end.
	cancel()
	require.NoError(t, <-done)
}

func TestExec(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	name := f.run()

	session, err := f.service.Exec(ctx, f.serverID, name, ExecParams{Command: []string{"sh"}, Cols: 80, Rows: 24})
	require.NoError(t, err)

	t.Cleanup(func() {
		// The test closes the session itself; a second close only reports
		// that, which is not worth failing for.
		_ = session.Close()
	})

	var (
		mu      sync.Mutex
		printed strings.Builder
		ended   = make(chan struct{})
	)

	go func() {
		defer close(ended)

		buffer := make([]byte, 4096)

		for {
			count, err := session.Read(buffer)

			mu.Lock()
			printed.Write(buffer[:count])
			mu.Unlock()

			// Read ends with io.EOF when the shell exits.
			if err != nil {
				return
			}
		}
	}()

	hasPrinted := func(text string) func() bool {
		return func() bool {
			mu.Lock()
			defer mu.Unlock()

			return strings.Contains(printed.String(), text)
		}
	}

	// The terminal echoes what is typed, so the marker is computed by the
	// shell: "marker-42" can only come from the command having run.
	_, err = session.Write([]byte("echo marker-$((40+2)); stty size\n"))
	require.NoError(t, err)
	require.Eventually(t, hasPrinted("marker-42"), waitFor, waitCheck)
	require.Eventually(t, hasPrinted("24 80"), waitFor, waitCheck, "the terminal starts with the size that was asked for")

	require.NoError(t, session.Resize(ctx, 132, 43))

	_, err = session.Write([]byte("stty size; exit 7\n"))
	require.NoError(t, err)

	select {
	case <-ended:
	case <-time.After(waitFor):
		require.FailNow(t, "the shell did not exit")
	}

	require.True(t, hasPrinted("43 132")(), "a resize reaches the terminal")

	code, err := session.ExitCode(ctx)
	require.NoError(t, err)
	assert.Equal(t, 7, code)

	require.NoError(t, session.Close())
}

func TestExec_Errors(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	stopped := unique("stopped")
	f.create(ContainerSpec{Name: stopped, Command: idle})

	_, err := f.service.Exec(ctx, f.serverID, stopped, ExecParams{Command: []string{"sh"}})
	requireKind(t, KindConflict, err)

	_, err = f.service.Exec(ctx, f.serverID, unique("missing"), ExecParams{Command: []string{"sh"}})
	requireKind(t, KindNotFound, err)

	_, err = f.service.Exec(ctx, f.serverID, stopped, ExecParams{})
	requireKind(t, KindInvalid, err)
}

func TestRecreateContainer(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	name := unique("edit")
	volumeName := unique("v")
	networkName := unique("n")

	_, err := f.service.CreateVolume(ctx, f.serverID, VolumeSpec{Name: volumeName})
	require.NoError(t, err)

	networkID, err := f.service.CreateNetwork(ctx, f.serverID, NetworkSpec{Name: networkName})
	require.NoError(t, err)

	t.Cleanup(func() {
		cleanupCtx := context.WithoutCancel(ctx)

		assert.NoError(t, f.service.RemoveVolume(cleanupCtx, f.serverID, volumeName, true))
		assert.NoError(t, f.service.RemoveNetwork(cleanupCtx, f.serverID, networkID))
	})

	old := f.create(ContainerSpec{
		Name:        name,
		Command:     idle,
		Env:         []string{"MODE=old", "KEEP=no"},
		Labels:      map[string]string{"team": "web"},
		Mounts:      []Mount{{Type: MountVolume, Source: volumeName, Target: "/data"}},
		Restart:     RestartPolicy{Name: "unless-stopped"},
		Network:     networkName,
		ShouldStart: true,
	})

	// The image's own PATH must not be pinned: after an edit of the
	// environment the new container still gets it from the image.
	env := []string{"MODE=new", "EXTRA=1"}

	created, err := f.service.RecreateContainer(ctx, f.serverID, name, Edit{Env: &env})
	require.NoError(t, err)
	assert.NotEqual(t, old.ID, created.ID)
	assert.Empty(t, created.Warnings)

	replaced := f.inspect(name)
	assert.Equal(t, created.ID, replaced.ID)
	assert.True(t, replaced.State.Running, "a container that was running is started again")
	assert.Contains(t, replaced.Config.Env, "MODE=new")
	assert.Contains(t, replaced.Config.Env, "EXTRA=1")
	assert.NotContains(t, replaced.Config.Env, "KEEP=no", "the edit replaces the whole environment")
	assert.True(t, slices.ContainsFunc(replaced.Config.Env, func(entry string) bool {
		return strings.HasPrefix(entry, "PATH=")
	}), "env: %v", replaced.Config.Env)

	// Everything the edit did not name is carried over.
	assert.Equal(t, "web", replaced.Config.Labels["team"])
	assert.Equal(t, idle, replaced.Config.Cmd)
	assert.Equal(t, container.RestartPolicyUnlessStopped, replaced.HostConfig.RestartPolicy.Name)
	assert.Contains(t, replaced.NetworkSettings.Networks, networkName)
	require.Len(t, replaced.Mounts, 1)
	assert.Equal(t, volumeName, replaced.Mounts[0].Name)
	assert.NotEqual(t, old.ID[:12], replaced.Config.Hostname, "the old container's ID must not live on as hostname")

	// The old container is gone, not left behind under its parked name.
	f.requireNoParked(name)

	_, err = f.raw.ContainerInspect(ctx, old.ID, client.ContainerInspectOptions{})
	require.Error(t, err)
}

// A container started on the default bridge and connected to another
// network later keeps that network, and its alias there, when it is
// edited.
func TestRecreateContainer_KeepsNetworksJoinedLater(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	name := unique("joined")
	networkName := unique("n")

	networkID, err := f.service.CreateNetwork(ctx, f.serverID, NetworkSpec{Name: networkName})
	require.NoError(t, err)

	t.Cleanup(func() {
		cleanupCtx := context.WithoutCancel(ctx)

		_, _ = f.raw.ContainerRemove(cleanupCtx, name, client.ContainerRemoveOptions{Force: true})
		assert.NoError(t, f.service.RemoveNetwork(cleanupCtx, f.serverID, networkID))
	})

	old := f.create(ContainerSpec{Name: name, Command: idle, ShouldStart: true})

	_, err = f.raw.NetworkConnect(ctx, networkID, client.NetworkConnectOptions{
		Container:      old.ID,
		EndpointConfig: &network.EndpointSettings{Aliases: []string{"db"}},
	})
	require.NoError(t, err)

	restart := RestartPolicy{Name: "unless-stopped"}

	_, err = f.service.RecreateContainer(ctx, f.serverID, name, Edit{Restart: &restart})
	require.NoError(t, err)

	replaced := f.inspect(name)
	assert.Contains(t, replaced.NetworkSettings.Networks, network.NetworkBridge, "the main network stays")
	require.Contains(t, replaced.NetworkSettings.Networks, networkName, "the network joined later stays")
	assert.Contains(t, replaced.NetworkSettings.Networks[networkName].Aliases, "db")
}

// unnamedVolumes creates a container with two volumes without a name: one
// on a path the container declares as a volume, one asked for as a mount
// without a source. It returns the container's name and a function that
// gives the volume on each path now.
func (f *fixture) unnamedVolumes() (name string, volumesOf func() map[string]string) {
	f.t.Helper()

	ctx := f.t.Context()
	name = unique("unnamed")

	_, err := f.raw.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: name,
		Config: &container.Config{
			Image:   testImage,
			Cmd:     idle,
			Volumes: map[string]struct{}{"/declared": {}},
		},
		HostConfig: &container.HostConfig{
			Mounts: []mount.Mount{{Type: mount.TypeVolume, Target: "/asked"}},
		},
	})
	require.NoError(f.t, err)
	f.removeLater(name)

	volumesOf = func() map[string]string {
		names := map[string]string{}
		for _, point := range f.inspect(name).Mounts {
			names[point.Destination] = point.Name
		}

		return names
	}

	first := volumesOf()
	require.Len(f.t, first, 2)
	require.NotEmpty(f.t, first["/declared"])
	require.NotEmpty(f.t, first["/asked"])

	f.t.Cleanup(func() {
		cleanupCtx := context.WithoutCancel(ctx)

		// Cleanups run last first: the container still exists here, and
		// a volume in use cannot be removed.
		err := f.service.RemoveContainer(cleanupCtx, f.serverID, name, RemoveParams{Force: true, WithVolumes: true})
		if err != nil {
			requireKind(f.t, KindNotFound, err)
		}

		for _, volume := range first {
			err := f.service.RemoveVolume(cleanupCtx, f.serverID, volume, true)
			if err != nil {
				requireKind(f.t, KindNotFound, err)
			}
		}
	})

	return name, volumesOf
}

// A volume without a name holds data like any other. An edit that has
// nothing to do with mounts must not swap it for an empty one.
func TestRecreateContainer_KeepsUnnamedVolumes(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	name, volumesOf := f.unnamedVolumes()
	before := volumesOf()

	restart := RestartPolicy{Name: "unless-stopped"}

	_, err := f.service.RecreateContainer(ctx, f.serverID, name, Edit{Restart: &restart})
	require.NoError(t, err)
	assert.Equal(t, before, volumesOf(), "the new container has the old one's volumes")

	// A second edit finds them as volumes with a name, and keeps them too.
	env := []string{"A=b"}

	_, err = f.service.RecreateContainer(ctx, f.serverID, name, Edit{Env: &env})
	require.NoError(t, err)
	assert.Equal(t, before, volumesOf())
}

// An edit of the mounts takes away the volume that was asked for as a
// mount. The path the container declares stays a volume whatever the
// mounts are, so it keeps its data.
func TestRecreateContainer_NewMountsKeepDeclaredVolume(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	name, volumesOf := f.unnamedVolumes()
	before := volumesOf()

	noMounts := []Mount{}

	_, err := f.service.RecreateContainer(t.Context(), f.serverID, name, Edit{Mounts: &noMounts})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"/declared": before["/declared"]}, volumesOf())
}

func TestRecreateContainer_NewImage(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	name := f.run()
	newImage := "kaze-test/" + unique("img") + ":v2"

	require.NoError(t, f.service.TagImage(ctx, f.serverID, testImage, newImage))

	t.Cleanup(func() {
		_, err := f.service.RemoveImage(context.WithoutCancel(ctx), f.serverID, newImage, true)
		assert.NoError(t, err)
	})

	_, err := f.service.RecreateContainer(ctx, f.serverID, name, Edit{Image: &newImage})
	require.NoError(t, err)

	assert.Equal(t, newImage, f.inspect(name).Config.Image)
	assert.Equal(t, "running", f.state(name))
}

func TestRecreateContainer_StoppedStaysStopped(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	name := unique("stopped")

	f.create(ContainerSpec{Name: name, Command: idle})

	restart := RestartPolicy{Name: "always"}

	_, err := f.service.RecreateContainer(t.Context(), f.serverID, name, Edit{Restart: &restart})
	require.NoError(t, err)

	assert.Equal(t, "created", f.state(name))
	assert.Equal(t, container.RestartPolicyAlways, f.inspect(name).HostConfig.RestartPolicy.Name)
}

func TestRecreateContainer_RollsBackWhenImageIsMissing(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	name := f.run()
	before := f.inspect(name)

	// The image is looked for before the old container is touched.
	missing := "localhost:1/kaze-test/missing:1"

	_, err := f.service.RecreateContainer(t.Context(), f.serverID, name, Edit{Image: &missing})
	require.Error(t, err)

	after := f.inspect(name)
	assert.Equal(t, before.ID, after.ID)
	assert.True(t, after.State.Running)
	assert.Equal(t, before.State.StartedAt, after.State.StartedAt, "the old container was never stopped")
	f.requireNoParked(name)
}

func TestRecreateContainer_RollsBackWhenNewOneCannotStart(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	// A second container holds a host port. Giving the first one the same
	// port makes its replacement fail when it starts.
	blocker := unique("blocker")
	f.create(ContainerSpec{
		Name:        blocker,
		Command:     idle,
		Ports:       []Port{{ContainerPort: 80, Protocol: "tcp", HostIP: "127.0.0.1"}},
		ShouldStart: true,
	})

	listed, isListed := f.find(blocker)
	require.True(t, isListed)

	taken := slices.IndexFunc(listed.Ports, func(port Port) bool { return port.IsPublished() })
	require.GreaterOrEqual(t, taken, 0)

	name := f.run()
	before := f.inspect(name)
	ports := []Port{{ContainerPort: 80, Protocol: "tcp", HostIP: "127.0.0.1", HostPort: listed.Ports[taken].HostPort}}

	_, err := f.service.RecreateContainer(ctx, f.serverID, name, Edit{Ports: &ports})
	assert.Contains(t, requireKind(t, KindFailed, err), "port is already allocated")

	// The old container is back under its name and running again.
	after := f.inspect(name)
	assert.Equal(t, before.ID, after.ID)
	assert.True(t, after.State.Running)
	assert.Empty(t, after.HostConfig.PortBindings)
	f.requireNoParked(name)
}

func TestRecreateContainer_Refused(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	// Docker removes this container the moment it stops, so there would be
	// nothing to put back if its replacement failed.
	selfRemoving := unique("rm")

	_, err := f.raw.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:       selfRemoving,
		Config:     &container.Config{Image: testImage, Cmd: idle},
		HostConfig: &container.HostConfig{AutoRemove: true},
	})
	require.NoError(t, err)
	f.removeLater(selfRemoving)

	env := []string{"A=b"}

	_, err = f.service.RecreateContainer(ctx, f.serverID, selfRemoving, Edit{Env: &env})
	requireKind(t, KindInvalid, err)

	name := f.run()
	badEnv := []string{"no equals sign"}

	_, err = f.service.RecreateContainer(ctx, f.serverID, name, Edit{Env: &badEnv})
	requireKind(t, KindInvalid, err)
	assert.Equal(t, "running", f.state(name), "a refused edit changes nothing")

	_, err = f.service.RecreateContainer(ctx, f.serverID, unique("missing"), Edit{Env: &env})
	requireKind(t, KindNotFound, err)
}

// requireNoParked checks that no stopped copy of a container was left
// behind by a recreate.
func (f *fixture) requireNoParked(name string) {
	f.t.Helper()

	containers, err := f.service.ListContainers(f.t.Context(), f.serverID, true)
	require.NoError(f.t, err)

	for _, item := range containers {
		require.NotContains(f.t, item.Name, name+"-kaze-old-")
	}
}

func TestImages(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	// The image is there already; a pull still reports what it found.
	var progress []PullProgress

	err := f.service.PullImage(ctx, f.serverID, testImage, nil, func(update PullProgress) error {
		progress = append(progress, update)

		return nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, progress)
	assert.NotEmpty(t, progress[len(progress)-1].Status)

	images, err := f.service.ListImages(ctx, f.serverID)
	require.NoError(t, err)

	index := slices.IndexFunc(images, func(image Image) bool { return slices.Contains(image.Tags, testImage) })
	require.GreaterOrEqual(t, index, 0)
	assert.Positive(t, images[index].Size)
	assert.True(t, strings.HasPrefix(images[index].ID, "sha256:"))
	assert.NotNil(t, images[index].Labels)

	raw, err := f.service.InspectImage(ctx, f.serverID, testImage)
	require.NoError(t, err)

	var inspected struct {
		ID string `json:"Id"`
	}

	require.NoError(t, json.Unmarshal(raw, &inspected))
	assert.Equal(t, images[index].ID, inspected.ID)

	tag := "kaze-test/" + unique("tag") + ":v1"
	require.NoError(t, f.service.TagImage(ctx, f.serverID, images[index].ID, tag))

	removed, err := f.service.RemoveImage(ctx, f.serverID, tag, false)
	require.NoError(t, err)
	assert.True(t, slices.ContainsFunc(removed, func(item RemovedImage) bool { return item.Untagged == tag }), "%+v", removed)

	// Only the extra name went away; the image itself is still there.
	_, err = f.service.InspectImage(ctx, f.serverID, testImage)
	require.NoError(t, err)

	_, err = f.service.InspectImage(ctx, f.serverID, "kaze-test/"+unique("missing"))
	requireKind(t, KindNotFound, err)

	err = f.service.TagImage(ctx, f.serverID, testImage, "Not A Name")
	requireKind(t, KindInvalid, err)

	err = f.service.PullImage(ctx, f.serverID, "Not A Name", nil, func(PullProgress) error { return nil })
	requireKind(t, KindInvalid, err)

	// Nothing listens on port 1, so the registry cannot be reached.
	err = f.service.PullImage(ctx, f.serverID, "localhost:1/kaze-test/missing:1", nil, func(PullProgress) error { return nil })
	require.Error(t, err)
}

func TestUntagImage(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	images, err := f.service.ListImages(ctx, f.serverID)
	require.NoError(t, err)

	index := slices.IndexFunc(images, func(image Image) bool { return slices.Contains(image.Tags, testImage) })
	require.GreaterOrEqual(t, index, 0)

	imageID := images[index].ID
	first := "kaze-test/" + unique("untag") + ":v1"
	second := "kaze-test/" + unique("untag") + ":v2"

	require.NoError(t, f.service.TagImage(ctx, f.serverID, imageID, first))
	require.NoError(t, f.service.TagImage(ctx, f.serverID, imageID, second))

	removed, err := f.service.UntagImage(ctx, f.serverID, imageID, first)
	require.NoError(t, err)
	assert.Equal(t, []RemovedImage{{Untagged: first}}, removed)

	// Only that one name went away.
	raw, err := f.service.InspectImage(ctx, f.serverID, imageID)
	require.NoError(t, err)

	var inspected struct {
		RepoTags []string
	}

	require.NoError(t, json.Unmarshal(raw, &inspected))
	assert.NotContains(t, inspected.RepoTags, first)
	assert.Contains(t, inspected.RepoTags, second)
	assert.Contains(t, inspected.RepoTags, testImage)

	// A name the image does not have is refused. Docker would happily
	// remove whatever image has that name, so the check is Kaze's.
	_, err = f.service.UntagImage(ctx, f.serverID, imageID, first)
	requireKind(t, KindNotFound, err)

	_, err = f.service.UntagImage(ctx, f.serverID, strings.Repeat("a", 64), second)
	requireKind(t, KindNotFound, err)

	_, err = f.service.UntagImage(ctx, f.serverID, imageID, second)
	require.NoError(t, err)
}

func TestVolumes(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	name := unique("vol")

	created, err := f.service.CreateVolume(ctx, f.serverID, VolumeSpec{Name: name, Labels: map[string]string{"team": "db"}})
	require.NoError(t, err)
	assert.Equal(t, name, created.Name)
	assert.Equal(t, "local", created.Driver)
	assert.NotEmpty(t, created.Mountpoint)

	found, err := f.service.GetVolume(ctx, f.serverID, name)
	require.NoError(t, err)
	assert.Equal(t, "db", found.Labels["team"])

	volumes, err := f.service.ListVolumes(ctx, f.serverID)
	require.NoError(t, err)
	assert.True(t, slices.ContainsFunc(volumes, func(volume Volume) bool { return volume.Name == name }))

	require.NoError(t, f.service.RemoveVolume(ctx, f.serverID, name, false))

	_, err = f.service.GetVolume(ctx, f.serverID, name)
	requireKind(t, KindNotFound, err)

	err = f.service.RemoveVolume(ctx, f.serverID, name, false)
	requireKind(t, KindNotFound, err)
}

func TestNetworks(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	name := unique("net")
	containerName := f.run()

	id, err := f.service.CreateNetwork(ctx, f.serverID, NetworkSpec{
		Name:       name,
		IsInternal: true,
		Labels:     map[string]string{"team": "web"},
	})
	require.NoError(t, err)

	t.Cleanup(func() {
		err := f.service.RemoveNetwork(context.WithoutCancel(ctx), f.serverID, id)
		if err != nil {
			requireKind(t, KindNotFound, err)
		}
	})

	_, err = f.service.CreateNetwork(ctx, f.serverID, NetworkSpec{Name: name})
	requireKind(t, KindConflict, err)

	_, err = f.service.CreateNetwork(ctx, f.serverID, NetworkSpec{Name: unique("bad"), Subnet: "not-a-subnet"})
	requireKind(t, KindInvalid, err)

	networks, err := f.service.ListNetworks(ctx, f.serverID)
	require.NoError(t, err)

	index := slices.IndexFunc(networks, func(network Network) bool { return network.ID == id })
	require.GreaterOrEqual(t, index, 0)
	assert.Equal(t, name, networks[index].Name)
	assert.Equal(t, "bridge", networks[index].Driver)
	assert.True(t, networks[index].IsInternal)
	assert.NotEmpty(t, networks[index].Subnets)
	assert.Equal(t, "web", networks[index].Labels["team"])

	require.NoError(t, f.service.ConnectNetwork(ctx, f.serverID, id, containerName))
	assert.Contains(t, f.inspect(containerName).NetworkSettings.Networks, name)

	raw, err := f.service.InspectNetwork(ctx, f.serverID, id)
	require.NoError(t, err)
	assert.Contains(t, string(raw), containerName, "inspect lists the attached containers")

	// A network with a container on it cannot be removed.
	err = f.service.RemoveNetwork(ctx, f.serverID, id)
	require.Error(t, err)

	require.NoError(t, f.service.DisconnectNetwork(ctx, f.serverID, id, containerName, false))
	assert.NotContains(t, f.inspect(containerName).NetworkSettings.Networks, name)

	require.NoError(t, f.service.RemoveNetwork(ctx, f.serverID, id))

	_, err = f.service.InspectNetwork(ctx, f.serverID, id)
	requireKind(t, KindNotFound, err)
}

func TestSystem(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	info, err := f.service.Info(ctx, f.serverID)
	require.NoError(t, err)

	var decodedInfo struct {
		ServerVersion string
		NCPU          int
	}

	require.NoError(t, json.Unmarshal(info, &decodedInfo))
	assert.NotEmpty(t, decodedInfo.ServerVersion)
	assert.Positive(t, decodedInfo.NCPU)

	version, err := f.service.Version(ctx, f.serverID)
	require.NoError(t, err)

	var decodedVersion struct {
		Version    string
		APIVersion string `json:"ApiVersion"`
	}

	require.NoError(t, json.Unmarshal(version, &decodedVersion))
	assert.Equal(t, decodedInfo.ServerVersion, decodedVersion.Version)
	assert.NotEmpty(t, decodedVersion.APIVersion)

	facts, err := f.service.Facts(ctx, f.serverID)
	require.NoError(t, err)
	assert.Equal(t, decodedInfo.ServerVersion, facts.DockerVersion)
	assert.NotEmpty(t, facts.Hostname)
	assert.NotEmpty(t, facts.OS)
	assert.NotEmpty(t, facts.Arch)
	assert.NotEmpty(t, facts.Kernel)

	usage, err := f.service.DiskUsage(ctx, f.serverID)
	require.NoError(t, err)
	require.Len(t, usage, 4)
	assert.Equal(t, UsageImages, usage[0].Kind)
	assert.Positive(t, usage[0].Total)
	assert.Positive(t, usage[0].Size)
}

func TestUnreachableDaemon(t *testing.T) {
	t.Parallel()

	serverID := uuid.New()

	// Nothing listens on port 1.
	direct, err := NewDirect("tcp://127.0.0.1:1", serverID)
	require.NoError(t, err)

	t.Cleanup(func() { require.NoError(t, direct.Close()) })

	_, err = New(direct).ListContainers(t.Context(), serverID, true)

	assert.NotContains(t, requireKind(t, KindUnavailable, err), "127.0.0.1", "the daemon's address is not for users")
}

// TestPrune removes every unused object on the daemon, which would take
// the containers of other tests with it. Tests that are not parallel run
// before the parallel ones start, so it has the daemon to itself.
func TestPrune(t *testing.T) { //nolint:paralleltest // prunes the whole daemon
	f := newFixture(t)
	ctx := t.Context()

	stopped := unique("stopped")
	f.create(ContainerSpec{Name: stopped, Command: idle})

	volumeName := unique("unused")
	_, err := f.service.CreateVolume(ctx, f.serverID, VolumeSpec{Name: volumeName})
	require.NoError(t, err)

	networkName := unique("unused")
	_, err = f.service.CreateNetwork(ctx, f.serverID, NetworkSpec{Name: networkName})
	require.NoError(t, err)

	// A volume and a network that are in use must survive.
	usedVolume := unique("used")
	_, err = f.service.CreateVolume(ctx, f.serverID, VolumeSpec{Name: usedVolume})
	require.NoError(t, err)

	usedNetwork := unique("used")
	usedNetworkID, err := f.service.CreateNetwork(ctx, f.serverID, NetworkSpec{Name: usedNetwork})
	require.NoError(t, err)

	running := unique("running")
	f.create(ContainerSpec{
		Name:        running,
		Command:     idle,
		Mounts:      []Mount{{Type: MountVolume, Source: usedVolume, Target: "/data"}},
		Network:     usedNetwork,
		ShouldStart: true,
	})

	t.Cleanup(func() {
		cleanupCtx := context.WithoutCancel(ctx)

		assert.NoError(t, f.service.RemoveContainer(cleanupCtx, f.serverID, running, RemoveParams{Force: true}))
		assert.NoError(t, f.service.RemoveVolume(cleanupCtx, f.serverID, usedVolume, true))
		assert.NoError(t, f.service.RemoveNetwork(cleanupCtx, f.serverID, usedNetworkID))
	})

	report, err := f.service.Prune(ctx, f.serverID, PruneParams{
		Containers: true,
		Images:     true,
		Volumes:    true,
		Networks:   true,
		BuildCache: true,
	})
	require.NoError(t, err)
	assert.Equal(t, 1, report.Containers)
	assert.Equal(t, 1, report.Volumes)
	assert.Equal(t, 1, report.Networks)
	assert.Zero(t, report.Images, "the test image has a tag, so it is not dangling")

	_, isListed := f.find(stopped)
	assert.False(t, isListed)

	_, err = f.service.GetVolume(ctx, f.serverID, volumeName)
	requireKind(t, KindNotFound, err)

	_, err = f.service.GetVolume(ctx, f.serverID, usedVolume)
	require.NoError(t, err)
	assert.Equal(t, "running", f.state(running))

	// Nothing chosen means nothing removed.
	nothing, err := f.service.Prune(ctx, f.serverID, PruneParams{})
	require.NoError(t, err)
	assert.Equal(t, PruneReport{}, nothing)
}
