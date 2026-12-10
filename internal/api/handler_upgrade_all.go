package api

import (
	"context"
	"errors"
	"sync"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/hub"
	"github.com/kychongdev/kaze/internal/upgrade"
)

// upgradesAtOnce is how many agents "Upgrade all" upgrades at the same
// time. Each one downloads its binary from Kaze.
const upgradesAtOnce = 3

// UpgradeAllAgents upgrades every agent the user may upgrade that runs
// another version than this Kaze, a few at a time. Agents that cannot be
// reached are listed, for a repair over SSH.
func (s *Server) UpgradeAllAgents(
	ctx context.Context,
	_ openapi.UpgradeAllAgentsRequestObject,
) (openapi.UpgradeAllAgentsResponseObject, error) {
	user, _ := currentUser(ctx)

	scope, err := s.access.ScopeOf(ctx, subjectOf(user), access.ServerUpgradeAgent)
	if err != nil {
		return nil, err
	}

	servers, err := s.fleet.ListServers(ctx, scope)
	if err != nil {
		return nil, err
	}

	version := s.upgrades.Version()
	auditDetail(ctx, "version", version)

	return s.streamToEnd(ctx, func(send sendFunc) error {
		run := &upgradeRun{send: send, names: map[openapi.AgentUpgradeProgressStatus][]string{}}
		slots := make(chan struct{}, upgradesAtOnce)

		var running sync.WaitGroup

		for _, server := range servers {
			// The development server has no agent, and an agent of this
			// version has nothing to do.
			if server.AgentVersion == "" || server.AgentVersion == version {
				continue
			}

			if reason := unreachableReason(s.hub.Status(server.ID)); reason != "" {
				run.tell(server, openapi.Unreachable, reason)

				continue
			}

			slots <- struct{}{}

			running.Go(func() {
				defer func() { <-slots }()

				s.upgradeOne(context.WithoutCancel(ctx), run, server)
			})
		}

		running.Wait()

		auditDetail(ctx, "upgraded", run.names[openapi.Upgraded])
		auditDetail(ctx, "failed", run.names[openapi.Failed])
		auditDetail(ctx, "unreachable", run.names[openapi.Unreachable])

		return send(eventDone, run.totals)
	}), nil
}

// upgradeOne upgrades the agent of one server and tells how it went.
func (s *Server) upgradeOne(ctx context.Context, run *upgradeRun, server fleet.Server) {
	run.tell(server, openapi.Upgrading, "")

	err := s.upgrades.Upgrade(ctx, server.ID, server.AgentVersion)
	if err == nil || errors.Is(err, upgrade.ErrCurrent) {
		run.tell(server, openapi.Upgraded, "")

		return
	}

	_, detail, isKnown := problemFor(err)
	if !isKnown {
		s.logger.ErrorContext(ctx, "upgrading agent", "server_id", server.ID, "error", err)
	}

	run.tell(server, openapi.Failed, detail)
}

// unreachableReason says why an agent cannot be upgraded through its
// connection, or "" when it can.
func unreachableReason(status hub.Status) string {
	switch status {
	case hub.StatusOnline:
		return ""
	case hub.StatusOutdated:
		return "The agent speaks a protocol this Kaze does not, so it cannot connect."
	case hub.StatusOffline, hub.StatusUnknown:
		return "The agent is not connected."
	default:
		return "The agent is not connected."
	}
}

// upgradeRun is one "Upgrade all": what it told the client so far.
type upgradeRun struct {
	send sendFunc

	mu     sync.Mutex
	totals openapi.AgentUpgradeTotals
	// names lists the servers of each outcome, for the audit log.
	names map[openapi.AgentUpgradeProgressStatus][]string
}

func (r *upgradeRun) tell(server fleet.Server, status openapi.AgentUpgradeProgressStatus, detail string) {
	progress := openapi.AgentUpgradeProgress{
		ServerId: server.ID, ServerName: server.Name, FromVersion: server.AgentVersion, Status: status,
	}
	if detail != "" {
		progress.Detail = &detail
	}

	r.mu.Lock()

	switch status {
	case openapi.Upgraded:
		r.totals.Upgraded++
	case openapi.Failed:
		r.totals.Failed++
	case openapi.Unreachable:
		r.totals.Unreachable++
	case openapi.Upgrading:
	}

	if status != openapi.Upgrading {
		r.names[status] = append(r.names[status], server.Name)
	}

	r.mu.Unlock()

	// A client that left misses the rest; the upgrades go on.
	_ = r.send(eventServer, progress)
}
