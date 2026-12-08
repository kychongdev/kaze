package app

import (
	"context"
	"fmt"
	"time"

	"github.com/kychongdev/kaze/internal/api"
	"github.com/kychongdev/kaze/internal/audit"
	"github.com/kychongdev/kaze/internal/identity"
)

// Audit actions of the admin commands. They match the action names of the
// same operations in api/openapi.yaml.
const (
	actionUserCreate    = "user.create"
	actionUserSetupLink = "user.setup_link"
)

// SetupInvite is what an operator passes on to a user so they can set their
// password and TOTP.
type SetupInvite struct {
	Email     string
	URL       string
	ExpiresAt time.Time
}

// CreateUserParams describes a user to create from the command line.
type CreateUserParams struct {
	Email        string
	Name         string
	IsSuperadmin bool
}

// CreateUser adds a user from the command line and returns their setup
// link. It is how the first superadmin is made, before anyone can log in.
func (a *App) CreateUser(ctx context.Context, params CreateUserParams) (SetupInvite, error) {
	if err := a.audit.EnsurePartitions(ctx, time.Now()); err != nil {
		return SetupInvite{}, fmt.Errorf("preparing audit log: %w", err)
	}

	user, link, err := a.identity.Create(ctx, identity.CreateParams{
		Email:        params.Email,
		Name:         params.Name,
		IsSuperadmin: params.IsSuperadmin,
	})
	if err != nil {
		return SetupInvite{}, fmt.Errorf("creating user: %w", err)
	}

	a.recordCLI(ctx, actionUserCreate, userTarget(user), map[string]any{
		"email":         user.Email,
		"is_superadmin": user.IsSuperadmin,
	})

	return a.invite(user, link), nil
}

// ResetUser issues a new setup link for an existing user. Opening it lets
// them choose a new password and enrol TOTP again, which is the way back in
// for someone who lost their phone, including the only superadmin.
func (a *App) ResetUser(ctx context.Context, email string) (SetupInvite, error) {
	if err := a.audit.EnsurePartitions(ctx, time.Now()); err != nil {
		return SetupInvite{}, fmt.Errorf("preparing audit log: %w", err)
	}

	user, err := a.identity.ByEmail(ctx, email)
	if err != nil {
		return SetupInvite{}, fmt.Errorf("finding user: %w", err)
	}

	link, err := a.identity.NewSetupLink(ctx, user.ID, nil)
	if err != nil {
		return SetupInvite{}, fmt.Errorf("creating setup link: %w", err)
	}

	a.recordCLI(ctx, actionUserSetupLink, userTarget(user), nil)

	return a.invite(user, link), nil
}

func (a *App) invite(user identity.User, link identity.SetupLink) SetupInvite {
	return SetupInvite{
		Email:     user.Email,
		URL:       api.SetupURL(a.cfg.PublicURL, link.Token),
		ExpiresAt: link.ExpiresAt,
	}
}

// recordCLI writes an audit entry for something done on the command line.
// There is no logged-in user there, so the entry has no actor and says
// where it came from instead.
func (a *App) recordCLI(ctx context.Context, action, target string, detail map[string]any) {
	if detail == nil {
		detail = map[string]any{}
	}

	detail["source"] = "cli"

	a.audit.Record(ctx, audit.Entry{
		Action: action,
		Target: target,
		Detail: detail,
		Result: audit.ResultOK,
	})
}

func userTarget(user identity.User) string {
	return "user:" + user.ID.String()
}
