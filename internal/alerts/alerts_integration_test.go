//go:build integration

package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/containerwatch"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/hub"
	"github.com/kychongdev/kaze/internal/secret"
	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/testdb"
	"github.com/kychongdev/kaze/internal/tunnel"
)

// database is the PostgreSQL container shared by the tests of this package.
var database *testdb.Server

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	server, err := testdb.Start(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, "starting test database:", err)

		return 1
	}

	defer func() {
		if err := server.Stop(); err != nil {
			fmt.Fprintln(os.Stderr, "stopping test database:", err)
		}
	}()

	database = server

	return m.Run()
}

// fakeServers says whether servers are online and what they measured.
type fakeServers struct {
	mu      sync.Mutex
	status  map[uuid.UUID]hub.Status
	samples map[uuid.UUID]tunnel.MetricsSample
}

func (f *fakeServers) Status(id uuid.UUID) hub.Status {
	f.mu.Lock()
	defer f.mu.Unlock()

	if status, known := f.status[id]; known {
		return status
	}

	return hub.StatusOffline
}

func (f *fakeServers) LatestWithin(id uuid.UUID, _ time.Duration) (tunnel.MetricsSample, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	sample, known := f.samples[id]

	return sample, known
}

func (f *fakeServers) set(id uuid.UUID, status hub.Status, sample *tunnel.MetricsSample) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.status[id] = status
	if sample == nil {
		delete(f.samples, id)
	} else {
		f.samples[id] = *sample
	}
}

// fakeMailer records the email it is given.
type fakeMailer struct {
	mu   sync.Mutex
	sent []string
}

func (f *fakeMailer) Send(_ context.Context, to []string, subject, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.sent = append(f.sent, strings.Join(to, ",")+"|"+subject+"|"+body)

	return nil
}

// hook is a webhook receiver that records what it is sent.
type hook struct {
	mu     sync.Mutex
	paths  []string
	bodies []map[string]any
	status int
	server *httptest.Server
}

func newHook(t *testing.T) *hook {
	t.Helper()

	h := &hook{status: http.StatusOK}
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		var decoded map[string]any

		_ = json.Unmarshal(body, &decoded)

		h.mu.Lock()
		h.paths = append(h.paths, r.URL.Path)
		h.bodies = append(h.bodies, decoded)
		status := h.status
		h.mu.Unlock()

		w.WriteHeader(status)
	}))
	t.Cleanup(h.server.Close)

	return h
}

func (h *hook) received() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()

	return append([]map[string]any(nil), h.bodies...)
}

func (h *hook) path(index int) string {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.paths[index]
}

func (h *hook) setStatus(status int) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.status = status
}

type fixture struct {
	pool    *pgxpool.Pool
	queries *store.Queries
	service *Service
	servers *fakeServers
	// containers is what the container rules see.
	containers *fakeContainers
	mailer     *fakeMailer
	hook       *hook
	group      uuid.UUID
	server     fleet.Server
	user       uuid.UUID
	start      time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	pool := database.NewPool(t)
	queries := store.New(pool)

	sealer, err := secret.NewSealer(bytes.Repeat([]byte{7}, secret.KeySize))
	require.NoError(t, err)

	group, err := queries.CreateGroup(t.Context(), store.CreateGroupParams{ID: uuid.New(), Name: "g-" + uuid.NewString()})
	require.NoError(t, err)

	user, err := queries.CreateUser(t.Context(), store.CreateUserParams{
		ID: uuid.New(), Email: "ann-" + uuid.NewString() + "@example.com", Name: "Ann",
	})
	require.NoError(t, err)

	f := &fixture{
		pool:       pool,
		queries:    queries,
		servers:    &fakeServers{status: map[uuid.UUID]hub.Status{}, samples: map[uuid.UUID]tunnel.MetricsSample{}},
		containers: &fakeContainers{byServer: map[uuid.UUID][]containerwatch.Container{}},
		mailer:     &fakeMailer{},
		hook:       newHook(t),
		group:      group.ID,
		user:       user.ID,
		start:      time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
	}

	f.server = f.addServer(t, group.ID, "web-1")

	publicURL, err := url.Parse("https://kaze.example.com")
	require.NoError(t, err)

	f.service = New(pool, sealer, fleet.New(pool, sealer), f.servers, f.servers, f.mailer, publicURL,
		slog.New(slog.DiscardHandler),
		WithTelegramBase(f.hook.server.URL),
		WithRetryDelays(time.Millisecond, time.Millisecond),
		WithContainers(f.containers),
	)

	return f
}

// addServer adds a server whose agent has connected once.
func (f *fixture) addServer(t *testing.T, groupID uuid.UUID, name string) fleet.Server {
	t.Helper()

	row, err := f.queries.CreateServer(t.Context(), store.CreateServerParams{
		ID: uuid.New(), GroupID: groupID, Name: name + "-" + uuid.NewString()[:8],
	})
	require.NoError(t, err)
	require.NoError(t, f.queries.TouchServer(t.Context(), row.ID))

	return fleet.Server{ID: row.ID, GroupID: groupID, Name: row.Name}
}

func (f *fixture) webhook(t *testing.T) Channel {
	t.Helper()

	channel, err := f.service.CreateChannel(t.Context(), ChannelParams{
		Name: "hook-" + uuid.NewString()[:8], Kind: KindWebhook, URL: f.hook.server.URL + "/secret-path",
	}, &f.user)
	require.NoError(t, err)

	return channel
}

// checkAt runs one round of checks at start plus offset, then sends what
// it queued.
func (f *fixture) checkAt(t *testing.T, offset time.Duration) {
	t.Helper()

	require.NoError(t, f.service.check(t.Context(), f.start.Add(offset)))

	for {
		select {
		case item := <-f.service.outbox:
			f.service.deliverAll(t.Context(), item)
		default:
			return
		}
	}
}

func (f *fixture) events(t *testing.T) []Event {
	t.Helper()

	events, err := f.service.ListEvents(t.Context(), EventFilter{GroupIDs: []uuid.UUID{f.group}})
	require.NoError(t, err)

	return events
}

func pct(value float64) *float64 { return new(value) }

// field reads a field of an object in a webhook body.
func field(t *testing.T, body map[string]any, object, name string) any {
	t.Helper()

	inner, isObject := body[object].(map[string]any)
	require.True(t, isObject, "%s is not an object", object)

	return inner[name]
}

// sampleWith is a sample with this CPU use and this share of /data used.
func sampleWith(cpu float64, dataUsed uint64) *tunnel.MetricsSample {
	return &tunnel.MetricsSample{
		At:         time.Now(),
		CPUPercent: cpu,
		MemUsed:    1, MemTotal: 4,
		Disks: []tunnel.DiskSample{{Mount: "/", Used: 50, Total: 100}, {Mount: "/data", Used: dataUsed, Total: 100}},
	}
}

func TestCheck_OfflineFiresOnceAndRecovers(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	channel := f.webhook(t)

	rule, err := f.service.CreateRule(t.Context(), RuleParams{
		Name: "Server down", Kind: RuleOffline, Duration: time.Minute,
		ServerID: &f.server.ID, IsEnabled: true, ChannelIDs: []uuid.UUID{channel.ID},
	}, &f.user)
	require.NoError(t, err)

	// Offline from the start of the checks: not yet a minute.
	f.checkAt(t, 15*time.Second)
	f.checkAt(t, 45*time.Second)
	assert.Empty(t, f.hook.received())
	assert.Empty(t, f.events(t))

	f.checkAt(t, 75*time.Second)
	f.checkAt(t, 90*time.Second)
	f.checkAt(t, 105*time.Second)

	received := f.hook.received()
	require.Len(t, received, 1, "a rule notifies once when it starts firing")
	assert.Equal(t, "alert.firing", received[0]["event"])
	assert.Equal(t, rule.ID.String(), field(t, received[0], "rule", "id"))
	assert.Equal(t, f.server.Name, field(t, received[0], "server", "name"))
	assert.Equal(t, "https://kaze.example.com/servers/"+f.server.ID.String(), received[0]["url"])
	assert.Contains(t, received[0]["message"], "offline")

	events := f.events(t)
	require.Len(t, events, 1)
	assert.Nil(t, events[0].ResolvedAt)
	assert.Equal(t, f.server.Name, valueOf(events[0].ServerName))

	f.servers.set(f.server.ID, hub.StatusOnline, nil)
	f.checkAt(t, 3*time.Minute)
	f.checkAt(t, 4*time.Minute)

	received = f.hook.received()
	require.Len(t, received, 2, "and once when it recovers")
	assert.Equal(t, "alert.resolved", received[1]["event"])
	assert.Contains(t, received[1]["message"], "back online after")

	events = f.events(t)
	require.Len(t, events, 1)
	require.NotNil(t, events[0].ResolvedAt)
	assert.Equal(t, ResolutionRecovered, *events[0].Resolution)
	assert.Nil(t, events[0].DeliveryError)
}

func TestCheck_Metrics(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	channel := f.webhook(t)

	_, err := f.service.CreateRule(t.Context(), RuleParams{
		Name: "High CPU", Kind: RuleCPU, ThresholdPct: pct(90), Duration: time.Minute,
		GroupID: &f.group, IsEnabled: true, ChannelIDs: []uuid.UUID{channel.ID},
	}, &f.user)
	require.NoError(t, err)

	_, err = f.service.CreateRule(t.Context(), RuleParams{
		Name: "Disk full", Kind: RuleDisk, ThresholdPct: pct(95), Duration: 0,
		IsEnabled: true, ChannelIDs: []uuid.UUID{channel.ID},
	}, &f.user)
	require.NoError(t, err)

	f.servers.set(f.server.ID, hub.StatusOnline, sampleWith(97, 96))
	f.checkAt(t, 0)

	// The fullest disk is at 96%, and the disk rule has no wait.
	received := f.hook.received()
	require.Len(t, received, 1)
	assert.Equal(t, "Disk full", field(t, received[0], "rule", "name"))
	assert.Equal(t, "disk /data at 96%, above 95%", received[0]["message"])

	// The CPU dips below the threshold: the minute starts over.
	f.checkAt(t, 30*time.Second)
	f.servers.set(f.server.ID, hub.StatusOnline, sampleWith(50, 96))
	f.checkAt(t, 45*time.Second)
	f.servers.set(f.server.ID, hub.StatusOnline, sampleWith(97, 96))
	f.checkAt(t, 60*time.Second)
	f.checkAt(t, 90*time.Second)
	assert.Len(t, f.hook.received(), 1)

	f.checkAt(t, 120*time.Second)

	received = f.hook.received()
	require.Len(t, received, 2)
	assert.Equal(t, "High CPU", field(t, received[1], "rule", "name"))
	assert.Equal(t, "CPU at 97%, above 90% for 1 minute", received[1]["message"])

	// Offline, the server's metrics say nothing: no recovery is claimed.
	f.servers.set(f.server.ID, hub.StatusOffline, sampleWith(10, 20))
	f.checkAt(t, 3*time.Minute)
	assert.Len(t, f.hook.received(), 2)

	f.servers.set(f.server.ID, hub.StatusOnline, sampleWith(10, 20))
	f.checkAt(t, 4*time.Minute)

	received = f.hook.received()
	require.Len(t, received, 4, "both rules recover")

	messages := []any{received[2]["message"], received[3]["message"]}
	assert.Contains(t, messages, "CPU at 10%, back below 90% after 2 minutes")
	assert.Contains(t, messages, "disk / at 50%, back below 95% after 4 minutes")
}

func TestCheck_ScopeAndServersNeverSeen(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	channel := f.webhook(t)

	otherGroup, err := f.queries.CreateGroup(t.Context(), store.CreateGroupParams{ID: uuid.New(), Name: "g-" + uuid.NewString()})
	require.NoError(t, err)

	other := f.addServer(t, otherGroup.ID, "db-1")

	// A server whose agent never connected is not set up yet.
	_, err = f.queries.CreateServer(t.Context(), store.CreateServerParams{
		ID: uuid.New(), GroupID: f.group, Name: "new-" + uuid.NewString()[:8],
	})
	require.NoError(t, err)

	_, err = f.service.CreateRule(t.Context(), RuleParams{
		Name: "Down", Kind: RuleOffline, Duration: time.Minute,
		GroupID: &f.group, IsEnabled: true, ChannelIDs: []uuid.UUID{channel.ID},
	}, &f.user)
	require.NoError(t, err)

	f.servers.set(other.ID, hub.StatusOffline, nil)
	f.checkAt(t, 0)
	f.checkAt(t, 2*time.Minute)

	received := f.hook.received()
	require.Len(t, received, 1, "only the group's server that was set up fires")
	assert.Equal(t, f.server.Name, field(t, received[0], "server", "name"))
}

func TestCheck_ChangedRuleEndsQuietly(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	channel := f.webhook(t)

	rule, err := f.service.CreateRule(t.Context(), RuleParams{
		Name: "Down", Kind: RuleOffline, Duration: time.Minute,
		ServerID: &f.server.ID, IsEnabled: true, ChannelIDs: []uuid.UUID{channel.ID},
	}, &f.user)
	require.NoError(t, err)

	f.checkAt(t, 0)
	f.checkAt(t, 2*time.Minute)
	require.Len(t, f.hook.received(), 1)

	_, err = f.service.UpdateRule(t.Context(), rule.ID, RuleParams{
		Name: "Down long", Duration: 5 * time.Minute,
		ServerID: &f.server.ID, IsEnabled: true, ChannelIDs: []uuid.UUID{channel.ID},
	})
	require.NoError(t, err)

	events := f.events(t)
	require.Len(t, events, 1)
	require.NotNil(t, events[0].Resolution)
	assert.Equal(t, ResolutionRuleChanged, *events[0].Resolution)

	// The changed rule counts from the first check that sees it.
	f.checkAt(t, 3*time.Minute)
	f.checkAt(t, 7*time.Minute)
	assert.Len(t, f.hook.received(), 1, "a changed rule ends its event without a notification")

	f.checkAt(t, 8*time.Minute+time.Second)
	require.Len(t, f.hook.received(), 2)
	assert.Len(t, f.events(t), 2)

	// Turned off, the rule ends its event quietly too.
	_, err = f.service.UpdateRule(t.Context(), rule.ID, RuleParams{
		Name: "Down long", Duration: 5 * time.Minute, ServerID: &f.server.ID, IsEnabled: false,
	})
	require.NoError(t, err)

	f.checkAt(t, 9*time.Minute)
	assert.Len(t, f.hook.received(), 2)

	for _, event := range f.events(t) {
		assert.NotNil(t, event.ResolvedAt)
	}

	require.NoError(t, f.service.DeleteRule(t.Context(), rule.ID))
	assert.Len(t, f.events(t), 2, "the history stays after the rule is deleted")
	require.ErrorIs(t, f.service.DeleteRule(t.Context(), rule.ID), ErrNotFound)
}

func TestRun_RestartDoesNotNotifyAgain(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	channel := f.webhook(t)

	_, err := f.service.CreateRule(t.Context(), RuleParams{
		Name: "Down", Kind: RuleOffline, Duration: time.Minute,
		ServerID: &f.server.ID, IsEnabled: true, ChannelIDs: []uuid.UUID{channel.ID},
	}, &f.user)
	require.NoError(t, err)

	f.checkAt(t, 0)
	f.checkAt(t, 2*time.Minute)
	require.Len(t, f.hook.received(), 1)

	// Kaze restarts: a new service picks up the open event.
	sealer, err := secret.NewSealer(bytes.Repeat([]byte{7}, secret.KeySize))
	require.NoError(t, err)

	f.service = New(f.pool, sealer, fleet.New(f.pool, sealer), f.servers, f.servers, f.mailer, nil,
		slog.New(slog.DiscardHandler), WithRetryDelays())
	f.start = f.start.Add(10 * time.Minute)
	require.NoError(t, f.service.loadOpen(t.Context()))

	f.checkAt(t, 2*time.Minute)
	assert.Len(t, f.hook.received(), 1, "the open event is not announced again")

	f.servers.set(f.server.ID, hub.StatusOnline, nil)
	f.checkAt(t, 3*time.Minute)

	received := f.hook.received()
	require.Len(t, received, 2)
	assert.Equal(t, "alert.resolved", received[1]["event"])
	assert.Contains(t, received[1]["message"], "after 11 minutes")
}

// checkWithoutSending runs one round of checks, then drops what it queued,
// as if Kaze stopped before sending it.
func (f *fixture) checkWithoutSending(t *testing.T, offset time.Duration) {
	t.Helper()

	require.NoError(t, f.service.check(t.Context(), f.start.Add(offset)))

	for {
		select {
		case <-f.service.outbox:
		default:
			return
		}
	}
}

// restart replaces the service with a new one, as a restart of Kaze does,
// and sends what the new one queues at start.
func (f *fixture) restart(t *testing.T) {
	t.Helper()

	sealer, err := secret.NewSealer(bytes.Repeat([]byte{7}, secret.KeySize))
	require.NoError(t, err)

	f.service = New(f.pool, sealer, fleet.New(f.pool, sealer), f.servers, f.servers, f.mailer, nil,
		slog.New(slog.DiscardHandler), WithRetryDelays())
	require.NoError(t, f.service.loadOpen(t.Context()))
	require.NoError(t, f.service.queueUnnotified(t.Context()))

	for {
		select {
		case item := <-f.service.outbox:
			f.service.deliverAll(t.Context(), item)
		default:
			return
		}
	}
}

func TestRun_RestartSendsWhatWasNotSent(t *testing.T) {
	t.Parallel()

	t.Run("a firing", func(t *testing.T) {
		t.Parallel()

		f := newFixture(t)
		channel := f.webhook(t)

		_, err := f.service.CreateRule(t.Context(), RuleParams{
			Name: "Down", Kind: RuleOffline, Duration: time.Minute,
			ServerID: &f.server.ID, IsEnabled: true, ChannelIDs: []uuid.UUID{channel.ID},
		}, &f.user)
		require.NoError(t, err)

		f.checkAt(t, 0)
		f.checkWithoutSending(t, 2*time.Minute)
		require.Empty(t, f.hook.received())

		f.restart(t)

		received := f.hook.received()
		require.Len(t, received, 1)
		assert.Equal(t, "alert.firing", received[0]["event"])

		// Sent once: the next start has nothing left.
		f.restart(t)
		assert.Len(t, f.hook.received(), 1)
	})

	t.Run("a firing and its recovery, in that order", func(t *testing.T) {
		t.Parallel()

		f := newFixture(t)
		channel := f.webhook(t)

		_, err := f.service.CreateRule(t.Context(), RuleParams{
			Name: "Down", Kind: RuleOffline, Duration: time.Minute,
			ServerID: &f.server.ID, IsEnabled: true, ChannelIDs: []uuid.UUID{channel.ID},
		}, &f.user)
		require.NoError(t, err)

		f.checkAt(t, 0)
		f.checkWithoutSending(t, 2*time.Minute)
		f.servers.set(f.server.ID, hub.StatusOnline, nil)
		f.checkWithoutSending(t, 5*time.Minute)

		f.restart(t)

		received := f.hook.received()
		require.Len(t, received, 2)
		assert.Equal(t, "alert.firing", received[0]["event"])
		assert.Equal(t, "alert.resolved", received[1]["event"])
		assert.Contains(t, received[1]["message"], "after 3 minutes")
	})

	t.Run("not a firing of a rule that changed", func(t *testing.T) {
		t.Parallel()

		f := newFixture(t)
		channel := f.webhook(t)

		rule, err := f.service.CreateRule(t.Context(), RuleParams{
			Name: "Down", Kind: RuleOffline, Duration: time.Minute,
			ServerID: &f.server.ID, IsEnabled: true, ChannelIDs: []uuid.UUID{channel.ID},
		}, &f.user)
		require.NoError(t, err)

		f.checkAt(t, 0)
		f.checkWithoutSending(t, 2*time.Minute)
		require.NoError(t, f.service.DeleteRule(t.Context(), rule.ID))

		f.restart(t)
		assert.Empty(t, f.hook.received())
	})
}

func TestDelivery_FailureIsRecorded(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	channel := f.webhook(t)

	_, err := f.service.CreateRule(t.Context(), RuleParams{
		Name: "Down", Kind: RuleOffline, Duration: time.Minute,
		ServerID: &f.server.ID, IsEnabled: true, ChannelIDs: []uuid.UUID{channel.ID},
	}, &f.user)
	require.NoError(t, err)

	f.hook.setStatus(http.StatusInternalServerError)
	f.checkAt(t, 0)
	f.checkAt(t, 2*time.Minute)

	assert.Len(t, f.hook.received(), 3, "a failed delivery is tried three times")

	events := f.events(t)
	require.Len(t, events, 1)
	require.NotNil(t, events[0].DeliveryError)
	assert.Equal(t, "Not sent to "+channel.Name+": the receiver answered 500 Internal Server Error", *events[0].DeliveryError)
	assert.NotContains(t, *events[0].DeliveryError, "secret-path", "the address of a webhook is a secret")
}

func TestChannels(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	channel, err := f.service.CreateChannel(t.Context(), ChannelParams{
		Name: " Ops Slack ", Kind: KindSlack, URL: f.hook.server.URL + "/services/T000/B000/XXXX",
	}, &f.user)
	require.NoError(t, err)
	assert.Equal(t, "Ops Slack", channel.Name)
	assert.Equal(t, "127.0.0.1", channel.Target, "the target shows the host, not the secret path")

	_, err = f.service.CreateChannel(t.Context(), ChannelParams{Name: "Ops Slack", Kind: KindSlack, URL: "https://hooks.slack.com/x"}, nil)
	require.ErrorIs(t, err, ErrNameTaken)

	// Renamed without its address: the address stays.
	renamed, err := f.service.UpdateChannel(t.Context(), channel.ID, ChannelUpdate{Name: new("Ops")})
	require.NoError(t, err)
	assert.Equal(t, "Ops", renamed.Name)

	require.NoError(t, f.service.TestChannel(t.Context(), channel.ID))

	received := f.hook.received()
	require.Len(t, received, 1)
	assert.Equal(t, `A test from Kaze. The channel "Ops" works.`+"\nhttps://kaze.example.com/alerts", received[0]["text"])

	discord, err := f.service.CreateChannel(t.Context(), ChannelParams{Name: "Discord", Kind: KindDiscord, URL: f.hook.server.URL + "/api/webhooks/1/x"}, nil)
	require.NoError(t, err)
	require.NoError(t, f.service.TestChannel(t.Context(), discord.ID))
	assert.Contains(t, f.hook.received()[1]["content"], "A test from Kaze.")

	telegram, err := f.service.CreateChannel(t.Context(), ChannelParams{
		Name: "Telegram", Kind: KindTelegram, BotToken: "123456:ABCDEFGHIJKLMNOPQRSTUVWXYZ012345", ChatID: "-1001234567890",
	}, nil)
	require.NoError(t, err)
	assert.Equal(t, "chat -1001234567890", telegram.Target)
	require.NoError(t, f.service.TestChannel(t.Context(), telegram.ID))
	assert.Equal(t, "-1001234567890", f.hook.received()[2]["chat_id"])
	assert.Equal(t, "/bot123456:ABCDEFGHIJKLMNOPQRSTUVWXYZ012345/sendMessage", f.hook.path(2))

	email, err := f.service.CreateChannel(t.Context(), ChannelParams{
		Name: "Email", Kind: KindEmail, Addresses: []string{"ops@example.com", " dev@example.com "},
	}, nil)
	require.NoError(t, err)
	assert.Equal(t, "ops@example.com, dev@example.com", email.Target)
	require.NoError(t, f.service.TestChannel(t.Context(), email.ID))
	require.Len(t, f.mailer.sent, 1)
	assert.True(t, strings.HasPrefix(f.mailer.sent[0], "ops@example.com,dev@example.com|[Kaze] Test notification|"))

	require.NoError(t, f.service.DeleteChannel(t.Context(), email.ID))
	require.ErrorIs(t, f.service.DeleteChannel(t.Context(), email.ID), ErrNotFound)

	channels, err := f.service.ListChannels(t.Context())
	require.NoError(t, err)
	assert.Len(t, channels, 3)
}

func TestChannels_Invalid(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	tests := []struct {
		name   string
		params ChannelParams
	}{
		{name: "no name", params: ChannelParams{Name: " ", Kind: KindWebhook, URL: "https://example.com"}},
		{name: "unknown kind", params: ChannelParams{Name: "x", Kind: "pager", URL: "https://example.com"}},
		{name: "not http", params: ChannelParams{Name: "x", Kind: KindWebhook, URL: "ftp://example.com"}},
		{name: "a login in the url", params: ChannelParams{Name: "x", Kind: KindWebhook, URL: "https://user:pw@example.com"}},
		{name: "bad bot token", params: ChannelParams{Name: "x", Kind: KindTelegram, BotToken: "nope", ChatID: "1"}},
		{name: "bad chat", params: ChannelParams{Name: "x", Kind: KindTelegram, BotToken: "123456:ABCDEFGHIJKLMNOPQRSTUVWXYZ012345", ChatID: "x y"}},
		{name: "no addresses", params: ChannelParams{Name: "x", Kind: KindEmail}},
		{name: "bad address", params: ChannelParams{Name: "x", Kind: KindEmail, Addresses: []string{"Ann <ann@example.com>"}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := f.service.CreateChannel(t.Context(), tt.params, nil)
			require.ErrorIs(t, err, ErrInvalid)

			var reason *InvalidError
			require.ErrorAs(t, err, &reason)
			assert.NotEmpty(t, reason.Reason)
		})
	}
}

func TestChannels_EmailOff(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.service.mailer = nil

	_, err := f.service.CreateChannel(t.Context(), ChannelParams{Name: "x", Kind: KindEmail, Addresses: []string{"a@example.com"}}, nil)
	require.ErrorIs(t, err, ErrEmailOff)
}

func TestDelivery_ErrorsHideTheAddress(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	closedBase := "http://" + listener.Addr().String()
	require.NoError(t, listener.Close())

	f.service.telegramBase = closedBase

	telegram, err := f.service.CreateChannel(t.Context(), ChannelParams{
		Name: "Telegram", Kind: KindTelegram, BotToken: "123456:SECRETSECRETSECRETSECRETSECRET", ChatID: "42",
	}, nil)
	require.NoError(t, err)

	err = f.service.TestChannel(t.Context(), telegram.ID)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "SECRET", "a bot token is a password")
}

func TestRules_Invalid(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	tests := []struct {
		name   string
		params RuleParams
	}{
		{name: "offline without a wait", params: RuleParams{Name: "x", Kind: RuleOffline, Duration: 30 * time.Second}},
		{name: "offline with a threshold", params: RuleParams{Name: "x", Kind: RuleOffline, Duration: time.Minute, ThresholdPct: pct(5)}},
		{name: "cpu without a threshold", params: RuleParams{Name: "x", Kind: RuleCPU}},
		{name: "threshold above 100", params: RuleParams{Name: "x", Kind: RuleMemory, ThresholdPct: pct(101)}},
		{name: "longer than a day", params: RuleParams{Name: "x", Kind: RuleCPU, ThresholdPct: pct(90), Duration: 25 * time.Hour}},
		{name: "server and group", params: RuleParams{Name: "x", Kind: RuleCPU, ThresholdPct: pct(90), ServerID: &f.server.ID, GroupID: &f.group}},
		{name: "unknown channel", params: RuleParams{Name: "x", Kind: RuleCPU, ThresholdPct: pct(90), ChannelIDs: []uuid.UUID{uuid.New()}}},
		{name: "unknown server", params: RuleParams{Name: "x", Kind: RuleCPU, ThresholdPct: pct(90), ServerID: new(uuid.New())}},
		{name: "unknown kind", params: RuleParams{Name: "x", Kind: "load"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := f.service.CreateRule(t.Context(), tt.params, nil)
			require.ErrorIs(t, err, ErrInvalid)
		})
	}

	rule, err := f.service.CreateRule(t.Context(), RuleParams{Name: "x", Kind: RuleCPU, ThresholdPct: pct(90)}, nil)
	require.NoError(t, err)

	// The kind of a rule stays what it was.
	updated, err := f.service.UpdateRule(t.Context(), rule.ID, RuleParams{Name: "y", Kind: RuleOffline, ThresholdPct: pct(80)})
	require.NoError(t, err)
	assert.Equal(t, RuleCPU, updated.Kind)

	_, err = f.service.UpdateRule(t.Context(), uuid.New(), RuleParams{Name: "y", ThresholdPct: pct(80)})
	require.ErrorIs(t, err, ErrNotFound)
}

func TestEvents_ShownByGroup(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	otherGroup, err := f.queries.CreateGroup(t.Context(), store.CreateGroupParams{ID: uuid.New(), Name: "g-" + uuid.NewString()})
	require.NoError(t, err)

	other := f.addServer(t, otherGroup.ID, "db-1")

	_, err = f.service.CreateRule(t.Context(), RuleParams{Name: "Down", Kind: RuleOffline, Duration: time.Minute, IsEnabled: true}, nil)
	require.NoError(t, err)

	f.servers.set(other.ID, hub.StatusOffline, nil)
	f.checkAt(t, 0)
	f.checkAt(t, 2*time.Minute)

	mine := f.events(t)
	require.Len(t, mine, 1)
	assert.Equal(t, f.server.Name, valueOf(mine[0].ServerName))

	all, err := f.service.ListEvents(t.Context(), EventFilter{AllGroups: true, OnlyOpen: true})
	require.NoError(t, err)

	var names []string
	for _, event := range all {
		names = append(names, valueOf(event.ServerName))
	}

	assert.Contains(t, names, f.server.Name)
	assert.Contains(t, names, other.Name)

	// Continuing after the first event gives the rest.
	if len(all) > 1 {
		rest, err := f.service.ListEvents(t.Context(), EventFilter{AllGroups: true, BeforeID: &all[0].ID})
		require.NoError(t, err)
		assert.Equal(t, all[1].ID, rest[0].ID)
	}
}

// addCheck adds an uptime check of the fixture's group, as the uptime
// package would, and returns it.
func (f *fixture) addCheck(t *testing.T, name, address string) store.UptimeCheck {
	t.Helper()

	row, err := f.queries.CreateUptimeCheck(t.Context(), store.CreateUptimeCheckParams{
		ID: uuid.New(), GroupID: f.group, Name: name, Kind: "http",
		Url: &address, Method: new("GET"), StatusMin: new(int32(200)), StatusMax: new(int32(399)),
		TimeoutSeconds: 10, IntervalSeconds: 60, FailuresToDown: 2, IsEnabled: true,
	})
	require.NoError(t, err)

	return row
}

// found records what the uptime check found last.
func (f *fixture) found(t *testing.T, check store.UptimeCheck, state string, problem *string, certExpiresAt *time.Time) {
	t.Helper()

	updated, err := f.queries.SetUptimeCheckFound(t.Context(), store.SetUptimeCheckFoundParams{
		ID: check.ID, UpdatedAt: check.UpdatedAt, State: &state, At: new(time.Now()),
		LastError: problem, CertExpiresAt: certExpiresAt,
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, updated)
}

func TestCheck_UptimeCheckDown(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	channel := f.webhook(t)
	check := f.addCheck(t, "Shop", "https://shop.example.com/health")
	other := f.addCheck(t, "Blog", "https://blog.example.com")

	rule, err := f.service.CreateRule(t.Context(), RuleParams{
		Name: "Site down", Kind: RuleCheckDown, CheckID: &check.ID,
		IsEnabled: true, ChannelIDs: []uuid.UUID{channel.ID},
	}, &f.user)
	require.NoError(t, err)

	// Not checked yet: nothing to judge by.
	f.checkAt(t, 0)
	assert.Empty(t, f.hook.received())

	f.found(t, check, "down", new("connection refused"), nil)
	f.found(t, other, "down", new("connection refused"), nil)
	f.checkAt(t, 15*time.Second)

	received := f.hook.received()
	require.Len(t, received, 1, "the rule covers one check")
	assert.Equal(t, "alert.firing", received[0]["event"])
	assert.Equal(t, rule.ID.String(), field(t, received[0], "rule", "id"))
	assert.Equal(t, "Shop", field(t, received[0], "check", "name"))
	assert.Nil(t, received[0]["server"])
	assert.Equal(t, "down: connection refused", received[0]["message"])
	assert.Equal(t, "https://kaze.example.com/uptime/"+check.ID.String(), received[0]["url"])

	events := f.events(t)
	require.Len(t, events, 1)
	assert.Equal(t, "Shop", valueOf(events[0].CheckName))
	assert.Nil(t, events[0].ServerName)
	assert.Equal(t, f.group, *events[0].GroupID)

	f.found(t, check, "up", nil, nil)
	f.checkAt(t, 30*time.Second)

	received = f.hook.received()
	require.Len(t, received, 2)
	assert.Equal(t, "alert.resolved", received[1]["event"])
	assert.Contains(t, received[1]["message"], "up again after")
}

func TestCheck_CertExpiring(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	channel := f.webhook(t)
	soon := f.addCheck(t, "Shop", "https://shop.example.com/health")
	later := f.addCheck(t, "Blog", "https://blog.example.com")

	_, err := f.service.CreateRule(t.Context(), RuleParams{
		Name: "Certificates", Kind: RuleCertExpiring, ThresholdDays: new(14), GroupID: &f.group,
		IsEnabled: true, ChannelIDs: []uuid.UUID{channel.ID},
	}, &f.user)
	require.NoError(t, err)

	f.found(t, soon, "up", nil, new(f.start.Add(9*24*time.Hour+time.Hour)))
	f.found(t, later, "up", nil, new(f.start.Add(60*24*time.Hour)))
	f.checkAt(t, 0)

	received := f.hook.received()
	require.Len(t, received, 1, "only the certificate that runs out within 14 days")
	assert.Equal(t, "Shop", field(t, received[0], "check", "name"))
	assert.Equal(t, "the certificate of shop.example.com runs out in 9 days, on "+
		f.start.Add(9*24*time.Hour).Format("2 Jan 2006"), received[0]["message"])
}

func TestRules_CheckScope(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	check := f.addCheck(t, "Shop", "https://shop.example.com")

	tests := []struct {
		name   string
		params RuleParams
		reason string
	}{
		{name: "check rule for a server", params: RuleParams{Kind: RuleCheckDown, ServerID: &f.server.ID}, reason: "not a server"},
		{name: "server rule for a check", params: RuleParams{Kind: RuleOffline, Duration: time.Minute, CheckID: &check.ID}, reason: "not an uptime check"},
		{name: "check and group", params: RuleParams{Kind: RuleCheckDown, CheckID: &check.ID, GroupID: &f.group}, reason: "not a check and a group"},
		{name: "certificate without days", params: RuleParams{Kind: RuleCertExpiring}, reason: "days ahead"},
		{name: "days on another kind", params: RuleParams{Kind: RuleCheckDown, ThresholdDays: new(3)}, reason: "Only a certificate rule"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tt.params.Name = "rule"

			_, err := f.service.CreateRule(t.Context(), tt.params, &f.user)
			require.ErrorIs(t, err, ErrInvalid)
			assert.Contains(t, err.Error(), tt.reason)
		})
	}
}
