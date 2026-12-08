package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/fleet"
)

// actionEnrollmentToken matches the action name of the same operation in
// api/openapi.yaml.
const actionEnrollmentToken = "server.enrollment_token"

// ErrGroupMissing is returned when a command names a server group that does
// not exist and was not told to create it.
var ErrGroupMissing = errors.New("app: no server group has this name; add --create-group to create it")

// EnrollmentParams describes a server to add from the command line.
type EnrollmentParams struct {
	// Group is the name of the server group the server joins.
	Group      string
	ServerName string
	// IsKazeHost marks the server Kaze itself runs on.
	IsKazeHost bool
	// ShouldCreateGroup creates the group when it does not exist.
	ShouldCreateGroup bool
}

// EnrollmentInvite is what an operator needs to enroll a server: the token
// and the address the agent must be pointed at.
type EnrollmentInvite struct {
	Group      string
	ServerName string
	Token      string
	ExpiresAt  time.Time
	// ServerURL is the address of Kaze for `kaze agent enroll --server`.
	ServerURL string
}

// CreateEnrollmentToken makes an enrollment token from the command line.
// It is how the first server is added, before anyone can use a dashboard.
func (a *App) CreateEnrollmentToken(ctx context.Context, params EnrollmentParams) (EnrollmentInvite, error) {
	if err := a.audit.EnsurePartitions(ctx, time.Now()); err != nil {
		return EnrollmentInvite{}, fmt.Errorf("preparing audit log: %w", err)
	}

	group, err := a.groupByName(ctx, params.Group, params.ShouldCreateGroup)
	if err != nil {
		return EnrollmentInvite{}, err
	}

	token, err := a.fleet.NewEnrollmentToken(ctx, fleet.TokenParams{
		GroupID:    group.ID,
		ServerName: params.ServerName,
		IsKazeHost: params.IsKazeHost,
	})
	if err != nil {
		return EnrollmentInvite{}, fmt.Errorf("creating enrollment token: %w", err)
	}

	// The token itself never goes into the audit log.
	a.recordCLI(ctx, actionEnrollmentToken, "group:"+group.ID.String(), map[string]any{
		"server_name": token.ServerName,
		"kaze_host":   params.IsKazeHost,
	})

	return EnrollmentInvite{
		Group:      group.Name,
		ServerName: token.ServerName,
		Token:      token.Token,
		ExpiresAt:  token.ExpiresAt,
		ServerURL:  a.cfg.PublicURL.String(),
	}, nil
}

// groupByName finds a server group by its name, and creates it when asked
// to and it does not exist.
func (a *App) groupByName(ctx context.Context, name string, shouldCreate bool) (access.Group, error) {
	groups, err := a.access.ListGroups(ctx, access.Scope{All: true})
	if err != nil {
		return access.Group{}, fmt.Errorf("listing groups: %w", err)
	}

	for _, group := range groups {
		if group.Name == name {
			return group, nil
		}
	}

	if !shouldCreate {
		return access.Group{}, fmt.Errorf("%w (group %q)", ErrGroupMissing, name)
	}

	group, err := a.access.CreateGroup(ctx, name, "")
	if err != nil {
		return access.Group{}, fmt.Errorf("creating group: %w", err)
	}

	return group, nil
}
