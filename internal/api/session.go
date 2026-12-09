package api

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/identity"
)

// Keys of the values kept in a session.
const (
	// sessionUserID holds the ID of the logged-in user.
	sessionUserID = "uid"
	// sessionEpoch holds the user's SessionEpoch at login. The session stops
	// working when the user's epoch moves on.
	sessionEpoch = "epoch"
	// sessionPendingID holds the user who passed the password step and still
	// owes a TOTP code.
	sessionPendingID = "pending_uid"
	// sessionPendingAt holds when the password step was passed, in Unix seconds.
	sessionPendingAt = "pending_at"
	// sessionPendingEpoch holds the user's session epoch at the password
	// step. A password change since then ends the pending login.
	sessionPendingEpoch = "pending_epoch"
)

// pendingTimeout is how long a user has to enter their TOTP code after the
// password was accepted.
const pendingTimeout = 5 * time.Minute

// startPending remembers that the password step was passed. Nobody is logged
// in yet; any earlier login in this session is dropped.
func (s *Server) startPending(ctx context.Context, user identity.User) error {
	// A fresh token for the new privilege level prevents session fixation.
	if err := s.sessions.RenewToken(ctx); err != nil {
		return fmt.Errorf("renewing session token: %w", err)
	}

	s.sessions.Remove(ctx, sessionUserID)
	s.sessions.Remove(ctx, sessionEpoch)
	s.sessions.Put(ctx, sessionPendingID, user.ID.String())
	s.sessions.Put(ctx, sessionPendingAt, s.now().Unix())
	s.sessions.Put(ctx, sessionPendingEpoch, user.SessionEpoch)

	return nil
}

// pendingUser returns the user who passed the password step in this
// session and their session epoch at that moment. hasPending is false when
// there is none or it has timed out.
func (s *Server) pendingUser(ctx context.Context) (id uuid.UUID, epoch int, hasPending bool) {
	rawID := s.sessions.GetString(ctx, sessionPendingID)
	if rawID == "" {
		return uuid.Nil, 0, false
	}

	startedAt := time.Unix(s.sessions.GetInt64(ctx, sessionPendingAt), 0)
	if s.now().Sub(startedAt) > pendingTimeout {
		return uuid.Nil, 0, false
	}

	id, err := uuid.Parse(rawID)
	if err != nil {
		// A value this package did not write: treat it as no pending login.
		return uuid.Nil, 0, false
	}

	// A pending login from before Kaze stored the epoch has none: it
	// counts as no pending login, and the user signs in again.
	if !s.sessions.Exists(ctx, sessionPendingEpoch) {
		return uuid.Nil, 0, false
	}

	return id, s.sessions.GetInt(ctx, sessionPendingEpoch), true
}

// clearPending forgets the password step.
func (s *Server) clearPending(ctx context.Context) {
	s.sessions.Remove(ctx, sessionPendingID)
	s.sessions.Remove(ctx, sessionPendingAt)
	s.sessions.Remove(ctx, sessionPendingEpoch)
}

// startSession logs the user in.
func (s *Server) startSession(ctx context.Context, user identity.User) error {
	if err := s.sessions.RenewToken(ctx); err != nil {
		return fmt.Errorf("renewing session token: %w", err)
	}

	s.clearPending(ctx)
	s.sessions.Put(ctx, sessionUserID, user.ID.String())
	s.sessions.Put(ctx, sessionEpoch, user.SessionEpoch)

	return nil
}
