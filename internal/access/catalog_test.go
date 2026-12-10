package access

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCatalog(t *testing.T) {
	t.Parallel()

	catalog := Catalog()
	namePattern := regexp.MustCompile(`^[a-z]+\.[a-z_]+$`)
	seen := map[Permission]bool{}

	require.Len(t, catalog, 57, "the plan lists 57 permissions; update docs/PLAN.md when this changes")

	for _, info := range catalog {
		assert.Regexp(t, namePattern, string(info.Name))
		assert.NotEmpty(t, info.Area, "%s has no area", info.Name)
		assert.NotEmpty(t, info.Description, "%s has no description", info.Name)
		assert.False(t, seen[info.Name], "%s is listed twice", info.Name)

		seen[info.Name] = true
	}
}

func TestCatalog_ReturnsACopy(t *testing.T) {
	t.Parallel()

	first := Catalog()
	first[0].Name = "changed.by_caller"

	assert.NotEqual(t, first[0].Name, Catalog()[0].Name, "callers must not be able to change the catalog")
}

func TestValid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected bool
	}{
		{name: "known permission", input: string(ContainerView), expected: true},
		{name: "another known permission", input: string(AuditView), expected: true},
		{name: "unknown permission", input: "container.fly"},
		{name: "wrong case", input: "Container.View"},
		{name: "empty", input: ""},
		{name: "wildcard", input: "*"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.expected, Valid(tt.input))
		})
	}
}

func TestStarterRoles(t *testing.T) {
	t.Parallel()

	roles := StarterRoles()
	require.Len(t, roles, 3)

	byName := map[string][]Permission{}

	for _, role := range roles {
		byName[role.Name] = role.Permissions

		assert.NotEmpty(t, role.Description)

		seen := map[Permission]bool{}

		for _, permission := range role.Permissions {
			assert.True(t, Valid(string(permission)), "%s grants unknown permission %s", role.Name, permission)
			assert.False(t, seen[permission], "%s grants %s twice", role.Name, permission)

			seen[permission] = true
		}
	}

	require.Contains(t, byName, "Admin")
	require.Contains(t, byName, "Operator")
	require.Contains(t, byName, "Viewer")

	assert.Len(t, byName["Admin"], len(Catalog()), "Admin holds every permission")
	assert.Subset(t, byName["Admin"], byName["Operator"])
	assert.Subset(t, byName["Operator"], byName["Viewer"])

	// A Viewer must not be able to change anything or read secrets.
	for _, permission := range []Permission{ContainerRemove, ContainerViewEnv, TerminalOpen, ComposeViewFile} {
		assert.NotContains(t, byName["Viewer"], permission)
	}

	// A host terminal is root on the server; only Admin gets it.
	assert.NotContains(t, byName["Operator"], TerminalOpen)
}
