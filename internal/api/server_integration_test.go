//go:build integration

package api

import (
	"bytes"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/identity"
)

// These tests drive the real HTTP API against a real PostgreSQL. Each test
// has its own server and database, so they run in parallel.

func TestServer_SetupAndLogin(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	user, link, err := h.identity.Create(t.Context(), identity.CreateParams{
		Email:        "root@example.com",
		Name:         "Root",
		IsSuperadmin: true,
	})
	require.NoError(t, err)

	token := link.Token
	visitor := h.newClient()

	// Before setup the account cannot log in, whatever the password.
	visitor.post("/auth/login", loginBody(user.Email, "correct horse battery")).problem(http.StatusUnauthorized)

	var info openapi.SetupInfo

	visitor.get("/auth/setup/" + token).expect(http.StatusOK).decode(&info)
	assert.Equal(t, user.Email, info.Email)
	assert.Contains(t, info.TotpUrl, "otpauth://totp/")
	assert.Contains(t, info.TotpUrl, info.TotpSecret)

	// Opening the link again shows the same secret: reloading the page must
	// not invalidate the QR code the user already scanned.
	var again openapi.SetupInfo

	visitor.get("/auth/setup/" + token).expect(http.StatusOK).decode(&again)
	assert.Equal(t, info.TotpSecret, again.TotpSecret)

	const password = "correct horse battery staple"

	// A password that is too short is refused before anything is stored.
	visitor.post("/auth/setup/"+token, openapi.CompleteSetupRequest{
		Password: "short",
		TotpCode: "123456",
	}).problem(http.StatusBadRequest)

	setupCode := h.code(info.TotpSecret)

	visitor.post("/auth/setup/"+token, openapi.CompleteSetupRequest{
		Password: password,
		TotpCode: setupCode,
	}).expect(http.StatusNoContent)

	// A setup link works once.
	visitor.get("/auth/setup/" + token).problem(http.StatusNotFound)
	visitor.post("/auth/setup/"+token, openapi.CompleteSetupRequest{
		Password: password,
		TotpCode: h.code(info.TotpSecret),
	}).problem(http.StatusNotFound)

	browser := h.newClient()

	browser.get("/auth/me").problem(http.StatusUnauthorized)

	// A wrong password and an unknown email give the same answer, so the
	// login page cannot be used to find out who has an account.
	wrongPassword := browser.post("/auth/login", loginBody(user.Email, "not the right password")).problem(http.StatusUnauthorized)
	unknownEmail := browser.post("/auth/login", loginBody("nobody@example.com", password)).problem(http.StatusUnauthorized)
	assert.Equal(t, wrongPassword, unknownEmail)

	// The TOTP step cannot be reached without the password step.
	browser.post("/auth/login/totp", openapi.TotpRequest{Code: h.code(info.TotpSecret)}).problem(http.StatusUnauthorized)

	var step openapi.LoginResult

	browser.post("/auth/login", loginBody(user.Email, password)).expect(http.StatusOK).decode(&step)
	assert.Equal(t, openapi.Totp, step.Next)

	pendingCookie := browser.cookie()
	require.NotEmpty(t, pendingCookie)

	// The password alone logs nobody in.
	browser.get("/auth/me").problem(http.StatusUnauthorized)

	// Email case does not matter.
	h.newClient().post("/auth/login", loginBody("ROOT@example.com", password)).expect(http.StatusOK)

	var me openapi.Me

	browser.post("/auth/login/totp", openapi.TotpRequest{Code: h.code(info.TotpSecret)}).expect(http.StatusOK).decode(&me)
	assert.Equal(t, user.ID, me.User.Id)
	assert.True(t, me.User.Ready)
	assert.True(t, me.Access.Superadmin)

	// Logging in gives a new session token, so a token an attacker planted
	// before login is worthless afterwards (session fixation).
	assert.NotEqual(t, pendingCookie, browser.cookie())

	browser.get("/auth/me").expect(http.StatusOK).decode(&me)
	assert.Equal(t, user.Email, me.User.Email)

	browser.post("/auth/logout", nil).expect(http.StatusNoContent)
	browser.get("/auth/me").problem(http.StatusUnauthorized)

	// Logging out twice is not an error.
	browser.post("/auth/logout", nil).expect(http.StatusNoContent)
}

func TestServer_TOTPCodeWorksOnce(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	root, _ := h.superadmin()

	first := h.newClient()
	first.post("/auth/login", loginBody(root.email, root.password)).expect(http.StatusOK)

	code := h.code(root.totpSecret)
	first.post("/auth/login/totp", openapi.TotpRequest{Code: code}).expect(http.StatusOK)

	// Someone who watched the code being typed tries it right away.
	second := h.newClient()
	second.post("/auth/login", loginBody(root.email, root.password)).expect(http.StatusOK)
	second.post("/auth/login/totp", openapi.TotpRequest{Code: code}).problem(http.StatusUnauthorized)
	second.get("/auth/me").problem(http.StatusUnauthorized)

	// A wrong code can be retried with the next real code.
	second.post("/auth/login/totp", openapi.TotpRequest{Code: h.code(root.totpSecret)}).expect(http.StatusOK)
}

func TestServer_SessionCookie(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	root, _ := h.superadmin()

	reply := h.newClient().post("/auth/login", loginBody(root.email, root.password)).expect(http.StatusOK)

	cookies := (&http.Response{Header: reply.header}).Cookies()
	require.Len(t, cookies, 1)

	cookie := cookies[0]
	assert.Equal(t, plainCookieName, cookie.Name)
	assert.True(t, cookie.HttpOnly, "scripts must not be able to read the session")
	assert.Equal(t, http.SameSiteStrictMode, cookie.SameSite)
	assert.Equal(t, "/", cookie.Path)
	assert.Empty(t, cookie.Domain, "the cookie must stay on the dashboard host")
}

func TestServer_AccessControl(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	var groupA, groupB openapi.Group

	admin.post("/groups", map[string]any{"name": "Production"}).expect(http.StatusCreated).decode(&groupA)
	admin.post("/groups", map[string]any{"name": "Staging", "description": "Test servers"}).
		expect(http.StatusCreated).decode(&groupB)

	var roles []openapi.Role

	admin.get("/roles").expect(http.StatusOK).decode(&roles)

	viewerID := uuid.Nil

	for _, role := range roles {
		if role.Name == "Viewer" {
			viewerID = role.Id

			assert.True(t, role.IsStarter)
		}
	}

	require.NotEqual(t, uuid.Nil, viewerID, "the Viewer starter role must exist")

	bob := h.createUser(admin, "bob@example.com", false)
	carol := h.createUser(admin, "carol@example.com", false)

	userRoute := "/users/" + bob.id.String()

	// Grants that name things that do not exist are refused as a whole.
	admin.put(userRoute+"/access", map[string]any{
		"roles":       []any{},
		"permissions": []any{map[string]any{"permission": "container.fly"}},
	}).problem(http.StatusBadRequest)
	admin.put(userRoute+"/access", map[string]any{
		"roles":       []any{map[string]any{"role_id": viewerID, "group_id": uuid.New()}},
		"permissions": []any{},
	}).problem(http.StatusBadRequest)

	var granted openapi.Access

	admin.put(userRoute+"/access", map[string]any{
		"roles":       []any{map[string]any{"role_id": viewerID, "group_id": groupA.Id}},
		"permissions": []any{},
	}).expect(http.StatusOK).decode(&granted)
	require.Len(t, granted.Roles, 1)
	assert.Empty(t, granted.Permissions)

	bobBrowser := h.login(bob)
	carolBrowser := h.login(carol)

	var me openapi.Me

	bobBrowser.get("/auth/me").expect(http.StatusOK).decode(&me)
	assert.False(t, me.Access.Superadmin)
	assert.Empty(t, me.Access.AllGroups)
	require.Len(t, me.Access.Groups, 1)
	assert.Equal(t, groupA.Id, me.Access.Groups[0].GroupId)
	assert.Contains(t, me.Access.Groups[0].Permissions, "container.view")
	assert.NotContains(t, me.Access.Groups[0].Permissions, "container.remove")

	// Managing users, roles and groups is for superadmins.
	bobBrowser.get("/users").problem(http.StatusForbidden)
	bobBrowser.get(userRoute).problem(http.StatusForbidden)
	bobBrowser.post("/groups", map[string]any{"name": "Mine"}).problem(http.StatusForbidden)
	bobBrowser.post("/roles", map[string]any{"name": "Mine", "permissions": []any{}}).problem(http.StatusForbidden)
	bobBrowser.put(userRoute+"/access", map[string]any{"roles": []any{}, "permissions": []any{}}).
		problem(http.StatusForbidden)
	bobBrowser.patch(userRoute, map[string]any{"is_superadmin": true}).problem(http.StatusForbidden)

	// Bob sees his group and nothing of the other one.
	var groups []openapi.Group

	bobBrowser.get("/groups").expect(http.StatusOK).decode(&groups)
	require.Len(t, groups, 1)
	assert.Equal(t, groupA.Id, groups[0].Id)

	bobBrowser.get("/groups/" + groupA.Id.String()).expect(http.StatusOK)
	bobBrowser.get("/groups/" + groupB.Id.String()).problem(http.StatusNotFound)

	// Carol has no grants at all: no groups, and no audit log.
	carolBrowser.get("/groups").expect(http.StatusOK).decode(&groups)
	assert.Empty(t, groups)
	assert.JSONEq(t, "[]", string(carolBrowser.get("/groups").body), "an empty list must be [] and not null")
	carolBrowser.get("/audit").problem(http.StatusForbidden)

	// A permission given directly, on top of the role, on another group.
	admin.put(userRoute+"/access", map[string]any{
		"roles":       []any{map[string]any{"role_id": viewerID, "group_id": groupA.Id}},
		"permissions": []any{map[string]any{"permission": "container.remove", "group_id": groupB.Id}},
	}).expect(http.StatusOK)

	// It applies on the next request, without logging in again.
	bobBrowser.get("/groups").expect(http.StatusOK).decode(&groups)
	assert.Len(t, groups, 2)

	// Deleting a group takes its grants with it.
	admin.delete("/groups/" + groupB.Id.String()).expect(http.StatusNoContent)
	admin.get(userRoute + "/access").expect(http.StatusOK).decode(&granted)
	assert.Empty(t, granted.Permissions)
}

func TestServer_Roles(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	var permissions []openapi.Permission

	admin.get("/permissions").expect(http.StatusOK).decode(&permissions)
	assert.Len(t, permissions, 51)

	var role openapi.Role

	admin.post("/roles", map[string]any{
		"name":        "Deployer",
		"description": "Can deploy compose projects",
		"permissions": []any{"compose.view", "compose.deploy"},
	}).expect(http.StatusCreated).decode(&role)
	assert.False(t, role.IsStarter)
	assert.ElementsMatch(t, []string{"compose.view", "compose.deploy"}, role.Permissions)

	roleRoute := "/roles/" + role.Id.String()

	admin.post("/roles", map[string]any{"name": "Deployer", "permissions": []any{}}).problem(http.StatusConflict)
	admin.post("/roles", map[string]any{"name": "Pilot", "permissions": []any{"container.fly"}}).
		problem(http.StatusBadRequest)

	admin.patch(roleRoute, map[string]any{"permissions": []any{"compose.view"}}).expect(http.StatusOK).decode(&role)
	assert.Equal(t, "Deployer", role.Name, "fields that were not sent must not change")
	assert.Equal(t, []string{"compose.view"}, role.Permissions)

	admin.patch(roleRoute, map[string]any{"name": "Viewer"}).problem(http.StatusConflict)

	admin.delete(roleRoute).expect(http.StatusNoContent)
	admin.get(roleRoute).problem(http.StatusNotFound)
	admin.delete(roleRoute).problem(http.StatusNotFound)
}

func TestServer_LastSuperadmin(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	root, admin := h.superadmin()

	rootRoute := "/users/" + root.id.String()

	// Nothing may leave Kaze without a superadmin who can log in.
	admin.patch(rootRoute, map[string]any{"is_superadmin": false}).problem(http.StatusConflict)
	admin.patch(rootRoute, map[string]any{"disabled": true}).problem(http.StatusConflict)

	detail := admin.delete(rootRoute).problem(http.StatusConflict)
	assert.Contains(t, detail, "own account")

	admin.get("/auth/me").expect(http.StatusOK)

	alice := h.createUser(admin, "alice@example.com", true)

	// With a second superadmin, the first one can step down.
	admin.patch(rootRoute, map[string]any{"is_superadmin": false}).expect(http.StatusOK)

	// It takes effect at once, on the session that made the change.
	admin.get("/users").problem(http.StatusForbidden)

	aliceBrowser := h.login(alice)
	aliceBrowser.patch("/users/"+alice.id.String(), map[string]any{"disabled": true}).problem(http.StatusConflict)
	aliceBrowser.delete(rootRoute).expect(http.StatusNoContent)
	aliceBrowser.get(rootRoute).problem(http.StatusNotFound)

	// The deleted user's session is gone too.
	admin.get("/auth/me").problem(http.StatusUnauthorized)
}

func TestServer_Users(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	var created openapi.CreatedUser

	admin.post("/users", map[string]any{"email": "bob@example.com", "name": "Bob"}).
		expect(http.StatusCreated).decode(&created)
	assert.False(t, created.User.Ready, "a new user is not ready until they finish setup")
	assert.False(t, created.User.IsSuperadmin)
	assert.Contains(t, created.SetupLink.Url, "http://localhost:8080/setup/")

	admin.post("/users", map[string]any{"email": "BOB@example.com", "name": "Other Bob"}).problem(http.StatusConflict)
	admin.post("/users", map[string]any{"email": "not an email", "name": "X"}).problem(http.StatusBadRequest)
	admin.post("/users", map[string]any{"email": "x@example.com", "name": ""}).problem(http.StatusBadRequest)

	bobRoute := "/users/" + created.User.Id.String()

	// A new setup link replaces the old one.
	var link openapi.SetupLink

	admin.post(bobRoute+"/setup-link", nil).expect(http.StatusCreated).decode(&link)
	assert.NotEqual(t, created.SetupLink.Url, link.Url)

	visitor := h.newClient()
	visitor.get("/auth/setup/" + path.Base(created.SetupLink.Url)).problem(http.StatusNotFound)
	visitor.get("/auth/setup/" + path.Base(link.Url)).expect(http.StatusOK)

	var updated openapi.User

	admin.patch(bobRoute, map[string]any{"name": "Robert"}).expect(http.StatusOK).decode(&updated)
	assert.Equal(t, "Robert", updated.Name)
	assert.Equal(t, "bob@example.com", updated.Email)

	var users []openapi.User

	admin.get("/users").expect(http.StatusOK).decode(&users)
	assert.Len(t, users, 2)

	admin.get("/users/" + uuid.NewString()).problem(http.StatusNotFound)
	admin.get("/users/not-a-uuid").problem(http.StatusBadRequest)
	admin.post("/users/"+uuid.NewString()+"/setup-link", nil).problem(http.StatusNotFound)
	admin.put("/users/"+uuid.NewString()+"/access", map[string]any{"roles": []any{}, "permissions": []any{}}).
		problem(http.StatusNotFound)
}

func TestServer_SessionRevocation(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	root, admin := h.superadmin()
	bob := h.createUser(admin, "bob@example.com", false)
	bobBrowser := h.login(bob)

	bobRoute := "/users/" + bob.id.String()

	// Disabling a user ends their session on the next request.
	admin.patch(bobRoute, map[string]any{"disabled": true}).expect(http.StatusOK)
	bobBrowser.get("/auth/me").problem(http.StatusUnauthorized)
	h.newClient().post("/auth/login", loginBody(bob.email, bob.password)).problem(http.StatusUnauthorized)

	// Enabling them again does not bring the old session back.
	admin.patch(bobRoute, map[string]any{"disabled": false}).expect(http.StatusOK)
	bobBrowser.get("/auth/me").problem(http.StatusUnauthorized)

	// Changing the password keeps this session and ends the others.
	other := h.login(root)

	const newPassword = "a brand new long password"

	detail := admin.post("/auth/password", map[string]any{
		"current_password": "not the current password",
		"new_password":     newPassword,
	}).problem(http.StatusForbidden)
	assert.Contains(t, detail, "current password")

	admin.post("/auth/password", map[string]any{
		"current_password": root.password,
		"new_password":     newPassword,
	}).expect(http.StatusNoContent)

	admin.get("/auth/me").expect(http.StatusOK)
	other.get("/auth/me").problem(http.StatusUnauthorized)

	h.newClient().post("/auth/login", loginBody(root.email, root.password)).problem(http.StatusUnauthorized)

	root.password = newPassword
	h.login(root).get("/auth/me").expect(http.StatusOK)
}

func TestServer_Audit(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	root, admin := h.superadmin()

	var group openapi.Group

	admin.post("/groups", map[string]any{"name": "Production"}).expect(http.StatusCreated).decode(&group)

	bob := h.createUser(admin, "bob@example.com", false)
	bobBrowser := h.login(bob)

	bobBrowser.get("/users").problem(http.StatusForbidden)
	h.newClient().post("/auth/login", loginBody(bob.email, "not the right password")).problem(http.StatusUnauthorized)

	var entries []openapi.AuditEntry

	admin.get("/audit").expect(http.StatusOK).decode(&entries)
	require.NotEmpty(t, entries)

	for i := 1; i < len(entries); i++ {
		assert.Greater(t, entries[i-1].Id, entries[i].Id, "entries must be newest first")
	}

	find := func(action string, result openapi.AuditEntryResult) *openapi.AuditEntry {
		for i := range entries {
			if entries[i].Action == action && entries[i].Result == result {
				return &entries[i]
			}
		}

		return nil
	}

	created := find("user.create", openapi.Ok)
	require.NotNil(t, created, "creating a user must be audited")
	assert.Equal(t, root.email, created.UserEmail)
	assert.Equal(t, "user:"+bob.id.String(), created.Target)
	assert.Equal(t, "bob@example.com", created.Detail["email"])
	require.NotNil(t, created.Ip)
	assert.Equal(t, "127.0.0.1", *created.Ip)

	require.NotNil(t, find("group.create", openapi.Ok))
	require.NotNil(t, find("auth.complete_setup", openapi.Ok))
	require.NotNil(t, find("auth.login_totp", openapi.Ok))

	denied := find("access.ListUsers", openapi.Denied)
	require.NotNil(t, denied, "a refused request must be audited")
	assert.Equal(t, bob.email, denied.UserEmail)

	failedLogin := find("auth.login", openapi.Denied)
	require.NotNil(t, failedLogin, "a failed login must be audited")
	assert.Equal(t, bob.email, failedLogin.Detail["email"])

	// Nothing secret is ever written to the audit log.
	body := string(admin.get("/audit").body)
	assert.NotContains(t, body, bob.password)
	assert.NotContains(t, body, root.password)
	assert.NotContains(t, body, bob.totpSecret)
	assert.NotContains(t, body, "not the right password")
	assert.NotContains(t, body, "/setup/")

	// Filters and paging.
	var filtered []openapi.AuditEntry

	admin.get("/audit?action=user.create").expect(http.StatusOK).decode(&filtered)
	require.Len(t, filtered, 1)

	// An area: every auth action, and nothing else.
	admin.get("/audit?action=auth.*").expect(http.StatusOK).decode(&filtered)
	require.NotEmpty(t, filtered)

	for _, entry := range filtered {
		assert.True(t, strings.HasPrefix(entry.Action, "auth."), entry.Action)
	}

	admin.get("/audit?user_id=" + bob.id.String()).expect(http.StatusOK).decode(&filtered)
	require.NotEmpty(t, filtered)

	for _, entry := range filtered {
		require.NotNil(t, entry.UserId)
		assert.Equal(t, bob.id, *entry.UserId)
	}

	var page []openapi.AuditEntry

	admin.get("/audit?limit=2").expect(http.StatusOK).decode(&page)
	require.Len(t, page, 2)
	assert.Equal(t, entries[0].Id, page[0].Id)

	admin.get("/audit?limit=2&before_id=" + strconv.FormatInt(page[1].Id, 10)).expect(http.StatusOK).decode(&page)
	require.Len(t, page, 2)
	assert.Equal(t, entries[2].Id, page[0].Id)

	admin.get("/audit?limit=0").problem(http.StatusBadRequest)
	admin.get("/audit?limit=501").problem(http.StatusBadRequest)

	// With audit.view on one group, Bob may open the audit log, but logins
	// and user management belong to no group and stay hidden from him.
	admin.put("/users/"+bob.id.String()+"/access", map[string]any{
		"roles":       []any{},
		"permissions": []any{map[string]any{"permission": "audit.view", "group_id": group.Id}},
	}).expect(http.StatusOK)

	var visible []openapi.AuditEntry

	bobBrowser.get("/audit").expect(http.StatusOK).decode(&visible)
	assert.Empty(t, visible)

	// The list of actions has what was recorded above.
	var actions []string

	admin.get("/audit/actions").expect(http.StatusOK).decode(&actions)
	assert.Contains(t, actions, "user.create")
	assert.Contains(t, actions, "access.ListUsers")
	assert.True(t, slices.IsSorted(actions))
	h.login(h.createUser(admin, "carol@example.com", false)).get("/audit/actions").problem(http.StatusForbidden)
}

func TestServer_RequestHandling(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	visitor := h.newClient()

	health := visitor.send(http.MethodGet, h.baseURL+"/healthz", nil, nil).expect(http.StatusOK)
	assert.Equal(t, "ok\n", string(health.body))
	visitor.send(http.MethodGet, h.baseURL+"/readyz", nil, nil).expect(http.StatusOK)

	visitor.get("/nope").problem(http.StatusNotFound)
	visitor.put("/auth/login", loginBody("a@example.com", "x")).problem(http.StatusMethodNotAllowed)

	visitor.post("/auth/login", []byte(`{"email":`)).problem(http.StatusBadRequest)
	visitor.post("/auth/login", map[string]any{"email": "a@example.com"}).problem(http.StatusBadRequest)

	// A validation message must say what is wrong without repeating what
	// was sent: the body can hold a password.
	const secretValue = "hunter2-hunter2-hunter2"

	detail := visitor.post("/auth/login", map[string]any{"email": 7, "password": secretValue}).
		problem(http.StatusBadRequest)
	assert.NotContains(t, detail, secretValue)

	// A body over the limit is refused instead of read.
	huge := fmt.Appendf(nil, `{"email":"a@example.com","password":%q}`, bytes.Repeat([]byte("a"), maxBodyBytes))
	visitor.post("/auth/login", huge).problem(http.StatusRequestEntityTooLarge)

	// A page on another site cannot make the browser send a request here.
	crossSite := http.Header{"Sec-Fetch-Site": []string{"cross-site"}}
	visitor.do(http.MethodPost, "/auth/login", loginBody("a@example.com", "x"), crossSite).problem(http.StatusForbidden)

	otherOrigin := http.Header{"Origin": []string{"https://evil.example"}}
	visitor.do(http.MethodPost, "/auth/logout", nil, otherOrigin).problem(http.StatusForbidden)

	// Every response carries the browser protections.
	for _, reply := range []*response{visitor.get("/auth/me"), health} {
		assert.Equal(t, "nosniff", reply.header.Get("X-Content-Type-Options"), reply.what)
		assert.Equal(t, "DENY", reply.header.Get("X-Frame-Options"), reply.what)
		assert.Equal(t, "no-store", reply.header.Get("Cache-Control"), reply.what)
		assert.NotEmpty(t, reply.header.Get("Content-Security-Policy"), reply.what)
	}
}

func TestServer_RateLimitCredentials(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	visitor := h.newClient()

	// The limit counts the requests of one address within a minute of real
	// time, so the attempts must be quick ones. A wrong password is slow on
	// purpose, and twenty of them take longer than a minute on a busy
	// machine: the window would move on and the test would count wrong. A
	// wrong enrollment token is refused at once and is counted by the same
	// limit.
	for range defaultAuthRateLimit {
		visitor.post("/agent/enroll", map[string]any{"token": "not-an-enrollment-token-at-all"}).
			problem(http.StatusUnauthorized)
	}

	// The limit is one for every endpoint that takes credentials: a login
	// from that address is refused now too.
	visitor.post("/auth/login", loginBody("someone@example.com", "not the right password")).
		problem(http.StatusTooManyRequests)
	visitor.post("/agent/enroll", map[string]any{"token": "not-an-enrollment-token-at-all"}).
		problem(http.StatusTooManyRequests)

	// The rest of the API is still reachable.
	visitor.get("/auth/me").problem(http.StatusUnauthorized)
}

func TestServer_LoginGuard(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	root, _ := h.superadmin()

	visitor := h.newClient()

	for range 5 {
		visitor.post("/auth/login", loginBody(root.email, "not the right password")).problem(http.StatusUnauthorized)
	}

	// After five failures even the right password is refused for a while.
	visitor.post("/auth/login", loginBody(root.email, root.password)).problem(http.StatusTooManyRequests)

	h.clock.Advance(15*time.Minute + time.Second)

	visitor.post("/auth/login", loginBody(root.email, root.password)).expect(http.StatusOK)
}

// The test API is built without the dashboard. Addresses that are not the
// API must say so, through the same middleware as everything else.
func TestServer_NoDashboardInThisBuild(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	visitor := h.newClient()

	for _, target := range []string{"/", "/servers", "/setup/some-token"} {
		reply := visitor.send(http.MethodGet, h.baseURL+target, nil, nil)

		require.Equal(t, http.StatusNotFound, reply.status, target)
		assert.Contains(t, string(reply.body), "no dashboard", target)
		assert.Equal(t, "DENY", reply.header.Get("X-Frame-Options"), target)
		assert.Equal(t, "nosniff", reply.header.Get("X-Content-Type-Options"), target)
	}

	// A mistyped API address is still answered as the API answers.
	reply := visitor.send(http.MethodGet, h.baseURL+"/api/v2/servers", nil, nil)
	require.Equal(t, http.StatusNotFound, reply.status)
	assert.Equal(t, "application/problem+json", reply.header.Get("Content-Type"))

	// Nothing but reading is possible outside the API.
	reply = visitor.send(http.MethodPost, h.baseURL+"/servers", nil, nil)
	assert.Equal(t, http.StatusMethodNotAllowed, reply.status)
}
