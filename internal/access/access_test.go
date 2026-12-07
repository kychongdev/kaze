package access

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

func TestScope_Any(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		scope    Scope
		expected bool
	}{
		{name: "nothing", scope: Scope{}},
		{name: "every group", scope: Scope{All: true}, expected: true},
		{name: "one group", scope: Scope{Groups: []uuid.UUID{uuid.New()}}, expected: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.expected, tt.scope.Any())
		})
	}
}

func TestScope_Contains(t *testing.T) {
	t.Parallel()

	inScope := uuid.New()
	outside := uuid.New()

	tests := []struct {
		name     string
		scope    Scope
		groupID  uuid.UUID
		expected bool
	}{
		{name: "empty scope", scope: Scope{}, groupID: inScope},
		{name: "every group", scope: Scope{All: true}, groupID: outside, expected: true},
		{name: "listed group", scope: Scope{Groups: []uuid.UUID{inScope}}, groupID: inScope, expected: true},
		{name: "group not listed", scope: Scope{Groups: []uuid.UUID{inScope}}, groupID: outside},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.expected, tt.scope.Contains(tt.groupID))
		})
	}
}

func TestEffective_VisibleGroups(t *testing.T) {
	t.Parallel()

	groupID := uuid.New()

	tests := []struct {
		name      string
		effective Effective
		expected  Scope
	}{
		{
			name:      "no access",
			effective: Effective{},
			expected:  Scope{Groups: []uuid.UUID{}},
		},
		{
			name:      "superadmin sees every group",
			effective: Effective{IsSuperadmin: true},
			expected:  Scope{All: true, Groups: []uuid.UUID{}},
		},
		{
			name:      "a permission on all groups shows every group",
			effective: Effective{AllGroups: []Permission{ContainerView}},
			expected:  Scope{All: true, Groups: []uuid.UUID{}},
		},
		{
			name:      "a permission on one group shows that group only",
			effective: Effective{Groups: map[uuid.UUID][]Permission{groupID: {ContainerView}}},
			expected:  Scope{Groups: []uuid.UUID{groupID}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := tt.effective.VisibleGroups()

			assert.Equal(t, tt.expected.All, got.All)
			assert.ElementsMatch(t, tt.expected.Groups, got.Groups)
		})
	}
}
