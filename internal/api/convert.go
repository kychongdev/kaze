package api

import (
	"slices"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/audit"
	"github.com/kychongdev/kaze/internal/identity"
)

// This file turns the types of the feature packages into the JSON shapes of
// api/openapi.yaml. Lists are always non-nil, so they are sent as [] and
// never as null.

func toAPIUser(user identity.User) openapi.User {
	return openapi.User{
		Id:           user.ID,
		Email:        user.Email,
		Name:         user.Name,
		IsSuperadmin: user.IsSuperadmin,
		Disabled:     user.IsDisabled,
		Ready:        user.IsReady,
		CreatedAt:    user.CreatedAt,
	}
}

func (s *Server) toAPISetupLink(link identity.SetupLink) openapi.SetupLink {
	return openapi.SetupLink{
		Url:       SetupURL(s.publicURL, link.Token),
		ExpiresAt: link.ExpiresAt,
	}
}

func toAPIRole(role access.Role) openapi.Role {
	return openapi.Role{
		Id:          role.ID,
		Name:        role.Name,
		Description: role.Description,
		IsStarter:   role.IsStarter,
		Permissions: permissionNames(role.Permissions),
	}
}

func toAPIGroup(group access.Group) openapi.Group {
	return openapi.Group{
		Id:          group.ID,
		Name:        group.Name,
		Description: group.Description,
	}
}

func toAPIAccess(grants access.Grants) openapi.Access {
	result := openapi.Access{
		Roles:       make([]openapi.RoleAssignment, 0, len(grants.Roles)),
		Permissions: make([]openapi.PermissionGrant, 0, len(grants.Permissions)),
	}

	for _, grant := range grants.Roles {
		result.Roles = append(result.Roles, openapi.RoleAssignment{
			RoleId:  grant.RoleID,
			GroupId: grant.GroupID,
		})
	}

	for _, grant := range grants.Permissions {
		result.Permissions = append(result.Permissions, openapi.PermissionGrant{
			Permission: string(grant.Permission),
			GroupId:    grant.GroupID,
		})
	}

	return result
}

func fromAPIAccess(body openapi.Access) access.Grants {
	grants := access.Grants{
		Roles:       make([]access.RoleGrant, 0, len(body.Roles)),
		Permissions: make([]access.PermissionGrant, 0, len(body.Permissions)),
	}

	for _, grant := range body.Roles {
		grants.Roles = append(grants.Roles, access.RoleGrant{
			RoleID:  grant.RoleId,
			GroupID: grant.GroupId,
		})
	}

	for _, grant := range body.Permissions {
		grants.Permissions = append(grants.Permissions, access.PermissionGrant{
			Permission: access.Permission(grant.Permission),
			GroupID:    grant.GroupId,
		})
	}

	return grants
}

func toAPIEffective(effective access.Effective) openapi.EffectiveAccess {
	result := openapi.EffectiveAccess{
		Superadmin: effective.IsSuperadmin,
		AllGroups:  permissionNames(effective.AllGroups),
		Groups:     make([]openapi.GroupPermissions, 0, len(effective.Groups)),
	}

	for groupID, permissions := range effective.Groups {
		result.Groups = append(result.Groups, openapi.GroupPermissions{
			GroupId:     groupID,
			Permissions: permissionNames(permissions),
		})
	}

	// Map order is random; sort so the response is the same every time.
	slices.SortFunc(result.Groups, func(a, b openapi.GroupPermissions) int {
		return slices.Compare(a.GroupId[:], b.GroupId[:])
	})

	return result
}

func toAPIAuditEntry(entry audit.Entry) openapi.AuditEntry {
	result := openapi.AuditEntry{
		Id:        entry.ID,
		At:        entry.At,
		UserId:    entry.UserID,
		UserEmail: entry.UserEmail,
		Action:    entry.Action,
		GroupId:   entry.GroupID,
		ServerId:  entry.ServerID,
		Target:    entry.Target,
		Detail:    entry.Detail,
		Result:    openapi.AuditEntryResult(entry.Result),
	}

	if entry.IP != nil {
		result.Ip = new(entry.IP.String())
	}

	if result.Detail == nil {
		result.Detail = map[string]any{}
	}

	return result
}

func permissionNames(permissions []access.Permission) []string {
	names := make([]string, 0, len(permissions))
	for _, permission := range permissions {
		names = append(names, string(permission))
	}

	return names
}

func toPermissions(names []string) []access.Permission {
	permissions := make([]access.Permission, 0, len(names))
	for _, name := range names {
		permissions = append(permissions, access.Permission(name))
	}

	return permissions
}

// valueOr returns the value a pointer points at, or fallback for nil.
func valueOr[T any](pointer *T, fallback T) T {
	if pointer == nil {
		return fallback
	}

	return *pointer
}
