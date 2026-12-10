package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/identity"
)

// Login is step one of logging in: it checks the email and password. Nobody
// is logged in until LoginTotp succeeds in the same session.
func (s *Server) Login(ctx context.Context, request openapi.LoginRequestObject) (openapi.LoginResponseObject, error) {
	email := string(request.Body.Email)

	user, err := s.identity.CheckPassword(ctx, email, request.Body.Password)
	// The email makes a login of a real account useful in the audit log,
	// also once the account is throttled: that is when someone is guessing
	// at it. What was typed for an account that does not exist is not
	// recorded: it may be a typo, someone else's address, or a password
	// typed into the wrong field. The password is never recorded.
	isRealAccount := err == nil ||
		errors.Is(err, identity.ErrWrongPassword) ||
		errors.Is(err, identity.ErrAccountThrottled)
	if isRealAccount {
		auditDetail(ctx, "email", email)
	}

	if err != nil {
		return nil, err
	}

	auditActor(ctx, user)

	if err := s.startPending(ctx, user); err != nil {
		return nil, err
	}

	return openapi.Login200JSONResponse{Next: openapi.Totp}, nil
}

// LoginTotp is step two of logging in: it checks the 6-digit code and starts
// the session.
func (s *Server) LoginTotp(
	ctx context.Context,
	request openapi.LoginTotpRequestObject,
) (openapi.LoginTotpResponseObject, error) {
	userID, epoch, hasPending := s.pendingUser(ctx)
	if !hasPending {
		s.clearPending(ctx)

		return nil, newProblem(http.StatusUnauthorized, "Start again with your email and password.")
	}

	user, err := s.identity.CheckTOTP(ctx, userID, epoch, request.Body.Code)
	if err != nil {
		// A wrong code may be retried. Anything else ends the attempt.
		if !errors.Is(err, identity.ErrInvalidCode) {
			s.clearPending(ctx)
		}

		return nil, err
	}

	auditActor(ctx, user)

	if err := s.startSession(ctx, user); err != nil {
		return nil, err
	}

	me, err := s.me(ctx, user)
	if err != nil {
		return nil, err
	}

	return openapi.LoginTotp200JSONResponse(me), nil
}

// Logout ends the session. It succeeds even when nobody is logged in.
func (s *Server) Logout(ctx context.Context, _ openapi.LogoutRequestObject) (openapi.LogoutResponseObject, error) {
	if _, isLoggedIn := currentUser(ctx); !isLoggedIn {
		// Nothing happened, so there is nothing to audit.
		auditSkip(ctx)
	}

	if err := s.sessions.Destroy(ctx); err != nil {
		return nil, fmt.Errorf("destroying session: %w", err)
	}

	return openapi.Logout204Response{}, nil
}

// GetMe returns the logged-in user and what they are allowed to do.
func (s *Server) GetMe(ctx context.Context, _ openapi.GetMeRequestObject) (openapi.GetMeResponseObject, error) {
	user, _ := currentUser(ctx)

	me, err := s.me(ctx, user)
	if err != nil {
		return nil, err
	}

	return openapi.GetMe200JSONResponse(me), nil
}

// ChangePassword changes the logged-in user's password. Their other sessions
// end; the current one stays.
func (s *Server) ChangePassword(
	ctx context.Context,
	request openapi.ChangePasswordRequestObject,
) (openapi.ChangePasswordResponseObject, error) {
	current, _ := currentUser(ctx)

	user, err := s.identity.ChangePassword(
		ctx,
		current.ID,
		request.Body.CurrentPassword,
		request.Body.NewPassword,
	)
	if errors.Is(err, identity.ErrInvalidCredentials) {
		// 403, not 401: the user is logged in, and a 401 would make the
		// dashboard send them back to the login page.
		return nil, newProblem(http.StatusForbidden, "The current password is wrong.")
	}

	if err != nil {
		return nil, err
	}

	// Changing the password moved the user's session epoch, which ends every
	// session. Start this one again so the user stays logged in here.
	if err := s.startSession(ctx, user); err != nil {
		return nil, err
	}

	return openapi.ChangePassword204Response{}, nil
}

// GetSetup opens a setup link and returns the TOTP secret to enrol.
func (s *Server) GetSetup(
	ctx context.Context,
	request openapi.GetSetupRequestObject,
) (openapi.GetSetupResponseObject, error) {
	info, err := s.identity.Setup(ctx, request.Token)
	if err != nil {
		return nil, err
	}

	return openapi.GetSetup200JSONResponse{
		Email:      info.Email,
		Name:       info.Name,
		TotpSecret: info.TOTPSecret,
		TotpUrl:    info.TOTPURL,
		ExpiresAt:  info.ExpiresAt,
	}, nil
}

// CompleteSetup sets the password and confirms TOTP through a setup link.
// The user then logs in the normal way.
func (s *Server) CompleteSetup(
	ctx context.Context,
	request openapi.CompleteSetupRequestObject,
) (openapi.CompleteSetupResponseObject, error) {
	user, err := s.identity.CompleteSetup(ctx, request.Token, request.Body.Password, request.Body.TotpCode)
	if err != nil {
		return nil, err
	}

	auditActor(ctx, user)
	auditTarget(ctx, "user", user.ID)

	return openapi.CompleteSetup204Response{}, nil
}

// me builds the "who am I" answer for a user.
func (s *Server) me(ctx context.Context, user identity.User) (openapi.Me, error) {
	effective, err := s.access.EffectiveFor(ctx, subjectOf(user))
	if err != nil {
		return openapi.Me{}, err
	}

	script, err := s.settings.SetupScript(ctx)
	if err != nil {
		return openapi.Me{}, err
	}

	return openapi.Me{
		User:           toAPIUser(user),
		Access:         toAPIEffective(effective),
		KazeVersion:    s.upgrades.Version(),
		HasSetupScript: script != "",
	}, nil
}
