package api

import (
	"cmp"
	"net/http"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/access"
)

// TestLoadSpec checks the real api/openapi.yaml. It is the safety net for
// the rule that every endpoint says who may call it and how it is audited.
func TestLoadSpec(t *testing.T) {
	t.Parallel()

	spec, operations, err := loadSpec(t.Context())
	require.NoError(t, err)
	require.NotNil(t, spec)
	require.NotEmpty(t, operations)

	for id, op := range operations {
		assert.NotEqual(t, accessUnknown, op.access, "%s does not say who may call it", id)
		assert.NotEmpty(t, op.route, "%s has no route", id)
	}

	// Only these may be called without logging in. Adding to this list is a
	// security decision, so it is written out here on purpose.
	public := []string{}

	for id, op := range operations {
		if op.access == accessPublic {
			public = append(public, id)
		}
	}

	// EnrollAgent is called by a server that joins: its proof is the
	// one-time enrollment token in the request.
	//
	// CheckPreviewHost is asked by the web server in front of Kaze, which
	// has no login. It answers only "this hostname is an open preview" or
	// not, which anyone can find out by opening the hostname.
	//
	// CallDeployHook and CallDeployHookBearer are called by CI: the hook's
	// secret is the proof, and they can only deploy what is there already.
	assert.ElementsMatch(
		t,
		[]string{
			"Login", "LoginTotp", "Logout", "GetSetup", "CompleteSetup", "EnrollAgent", "CheckPreviewHost",
			"CallDeployHook", "CallDeployHookBearer",
		},
		public,
	)

	// Only an agent's credential opens these. No user may call them.
	agentOnly := []string{}

	for id, op := range operations {
		if op.access == accessAgent {
			agentOnly = append(agentOnly, id)
		}
	}

	// DownloadAgentBinary is how an upgrading agent fetches its new binary.
	assert.ElementsMatch(t, []string{"ConnectAgent", "DownloadAgentBinary"}, agentOnly)

	// Managing users, roles and groups is for superadmins only.
	superadminOnly := []string{
		"ListUsers", "CreateUser", "GetUser", "UpdateUser", "DeleteUser",
		"CreateSetupLink", "GetUserAccess", "SetUserAccess",
		"CreateRole", "UpdateRole", "DeleteRole",
		"CreateGroup", "UpdateGroup", "DeleteGroup",
	}

	for _, id := range superadminOnly {
		op, isKnown := operations[id]
		require.True(t, isKnown, "%s is not in the spec", id)
		assert.Equal(t, accessSuperadmin, op.access, "%s must be superadmin only", id)
	}

	listAudit, isKnown := operations["ListAudit"]
	require.True(t, isKnown, "ListAudit is not in the spec")
	assert.Equal(t, accessPermission, listAudit.access)
	assert.Equal(t, []access.Permission{access.AuditView}, listAudit.permissions)
}

func TestLoadSpec_CredentialOperationsExist(t *testing.T) {
	t.Parallel()

	_, operations, err := loadSpec(t.Context())
	require.NoError(t, err)

	// A typo in credentialOperations would silently remove the strict rate
	// limit from a login endpoint.
	for id := range credentialOperations {
		_, isKnown := operations[id]
		assert.True(t, isKnown, "credentialOperations names %q, which is not in the spec", id)
	}
}

func TestReadOperation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		method string
		// path is /things when empty.
		path       string
		id         string
		extensions map[string]any
		expected   operation
		wantErr    bool
	}{
		{
			name:       "public read",
			method:     http.MethodGet,
			id:         "getThing",
			extensions: map[string]any{extAccess: "public"},
			expected:   operation{id: "getThing", route: "/things", access: accessPublic},
		},
		{
			name:       "permission read",
			method:     http.MethodGet,
			id:         "listThings",
			extensions: map[string]any{extAccess: "permission:audit.view"},
			expected:   operation{id: "listThings", route: "/things", access: accessPermission, permissions: []access.Permission{access.AuditView}},
		},
		{
			name:       "any of two permissions",
			method:     http.MethodGet,
			id:         "getThing",
			extensions: map[string]any{extAccess: "permission:settings.manage,server.install_ssh"},
			expected: operation{
				id: "getThing", route: "/things", access: accessPermission,
				permissions: []access.Permission{access.SettingsManage, access.ServerInstallSSH},
			},
		},
		{
			name:       "two permissions in one group",
			method:     http.MethodGet,
			path:       "/groups/{id}/things",
			id:         "getThing",
			extensions: map[string]any{extAccess: "permission:server.view,server.edit"},
			wantErr:    true,
		},
		{
			name:       "one unknown permission of two",
			method:     http.MethodGet,
			id:         "getThing",
			extensions: map[string]any{extAccess: "permission:server.view,thing.fly"},
			wantErr:    true,
		},
		{
			name:       "superadmin write with audit action",
			method:     http.MethodPost,
			id:         "createThing",
			extensions: map[string]any{extAccess: "superadmin", extAudit: "thing.create"},
			expected:   operation{id: "createThing", route: "/things", access: accessSuperadmin, auditAction: "thing.create"},
		},
		{
			name:       "agent read",
			method:     http.MethodGet,
			id:         "connectThing",
			extensions: map[string]any{extAccess: "agent"},
			expected:   operation{id: "connectThing", route: "/things", access: accessAgent},
		},
		{
			name:       "missing operation id",
			method:     http.MethodGet,
			extensions: map[string]any{extAccess: "public"},
			wantErr:    true,
		},
		{
			name:    "missing access rule",
			method:  http.MethodGet,
			id:      "getThing",
			wantErr: true,
		},
		{
			name:       "unknown access rule",
			method:     http.MethodGet,
			id:         "getThing",
			extensions: map[string]any{extAccess: "everyone"},
			wantErr:    true,
		},
		{
			name:       "unknown permission",
			method:     http.MethodGet,
			id:         "getThing",
			extensions: map[string]any{extAccess: "permission:thing.fly"},
			wantErr:    true,
		},
		{
			name:       "write without audit action",
			method:     http.MethodDelete,
			id:         "deleteThing",
			extensions: map[string]any{extAccess: "superadmin"},
			wantErr:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			declared := &openapi3.Operation{OperationID: tt.id, Extensions: tt.extensions}

			path := cmp.Or(tt.path, "/things")

			got, err := readOperation(tt.method, path, declared)

			if tt.wantErr {
				require.ErrorIs(t, err, errSpec)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected, got)
		})
	}
}
