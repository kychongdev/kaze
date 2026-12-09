//go:build integration

package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/api/openapi"
)

// A login that passed the password step before the password changed cannot
// be finished with a code afterwards: the password it checked is the old
// one.
func TestServer_LoginTotp_RefusedAfterPasswordChange(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	root, rootBrowser := h.superadmin()

	attacker := h.newClient()
	attacker.post("/auth/login", loginBody(root.email, root.password)).expect(http.StatusOK)

	rootBrowser.post("/auth/password", openapi.ChangePasswordRequest{
		CurrentPassword: root.password,
		NewPassword:     "a brand new password for root",
	}).expect(http.StatusNoContent)

	detail := attacker.post("/auth/login/totp", openapi.TotpRequest{Code: h.code(root.totpSecret)}).
		problem(http.StatusUnauthorized)
	assert.Equal(t, "Start again with your email and password.", detail)

	// The pending login is gone, not only refused once.
	attacker.post("/auth/login/totp", openapi.TotpRequest{Code: h.code(root.totpSecret)}).
		problem(http.StatusUnauthorized)

	// The new password works from the start.
	root.password = "a brand new password for root"
	h.login(root)
}

// The audit log names the account of a failed login only when the account
// exists. What was typed for an unknown one is not kept.
func TestServer_Login_AuditsEmailOnlyOfRealAccounts(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	root, admin := h.superadmin()

	h.newClient().post("/auth/login", loginBody("nobody-here@example.com", "some password")).
		problem(http.StatusUnauthorized)
	h.newClient().post("/auth/login", loginBody(root.email, "not the right password")).
		problem(http.StatusUnauthorized)

	var entries []openapi.AuditEntry

	admin.get("/audit?action=auth.login").expect(http.StatusOK).decode(&entries)

	var withEmail, withoutEmail int

	for _, entry := range entries {
		if entry.Result != openapi.Denied {
			continue
		}

		if email, hasEmail := entry.Detail["email"]; hasEmail {
			assert.Equal(t, root.email, email)

			withEmail++
		} else {
			withoutEmail++
		}
	}

	require.Equal(t, 1, withEmail, "the failed login of a real account names it")
	require.Equal(t, 1, withoutEmail, "the failed login of an unknown account names nobody")
	assert.NotContains(t, string(admin.get("/audit").body), "nobody-here@example.com")
}

func TestServer_Login_AuditsEmailOfThrottledRealAccount(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	// admin is logged in already, so throttling root does not lock the
	// test out.
	root, admin := h.superadmin()

	// Five failures throttle an account, whether it exists or not. The
	// sixth attempt is refused before the password is looked at.
	for _, email := range []string{root.email, "nobody-here@example.com"} {
		visitor := h.newClient()

		for range 5 {
			visitor.post("/auth/login", loginBody(email, "not the right password")).
				problem(http.StatusUnauthorized)
		}

		visitor.post("/auth/login", loginBody(email, "not the right password")).
			problem(http.StatusTooManyRequests)
	}

	var entries []openapi.AuditEntry

	admin.get("/audit?action=auth.login").expect(http.StatusOK).decode(&entries)

	var named, unnamed int

	for _, entry := range entries {
		if entry.Result != openapi.Denied {
			continue
		}

		if email, hasEmail := entry.Detail["email"]; hasEmail {
			assert.Equal(t, root.email, email)

			named++
		} else {
			unnamed++
		}
	}

	assert.Equal(t, 6, named, "the throttled attempt at a real account names it too")
	assert.Equal(t, 6, unnamed, "no attempt at an unknown account names anybody")
}
