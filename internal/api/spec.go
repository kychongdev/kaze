package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
)

// Extension names used in api/openapi.yaml.
const (
	extAccess = "x-kaze-access"
	extAudit  = "x-kaze-audit"

	permissionPrefix = "permission:"
)

// errSpec is returned when api/openapi.yaml breaks one of Kaze's own rules.
var errSpec = errors.New("api: openapi spec is not usable")

// accessKind says who may call an operation.
type accessKind int

const (
	accessUnknown accessKind = iota
	// accessPublic needs no login.
	accessPublic
	// accessAuthenticated needs any logged-in user.
	accessAuthenticated
	// accessSuperadmin needs a superadmin.
	accessSuperadmin
	// accessPermission needs a user holding the operation's permission.
	accessPermission
	// accessAgent needs the credential of a server's agent. No user can
	// call such an operation, not even a superadmin.
	accessAgent
)

// operation is what the OpenAPI spec declares about one endpoint.
type operation struct {
	id string
	// route is the path as written in the spec, such as /users/{id}. It is
	// safe to log: it never contains the values of path parameters.
	route  string
	access accessKind
	// permissions are those of a permission-gated operation: holding any
	// one of them is enough. Only an operation that spans groups may name
	// more than one.
	permissions []access.Permission
	// auditAction is the audit log action; empty for read-only operations.
	auditAction string
}

// loadSpec reads the embedded OpenAPI document and what each operation
// declares. It fails when an operation does not say who may call it, or when
// one that changes something has no audit action. That makes it impossible to
// add an endpoint and forget either.
func loadSpec(ctx context.Context) (*openapi3.T, map[string]operation, error) {
	spec, err := openapi.GetSpec()
	if err != nil {
		return nil, nil, fmt.Errorf("loading openapi spec: %w", err)
	}

	if err := spec.Validate(ctx); err != nil {
		return nil, nil, fmt.Errorf("validating openapi spec: %w", err)
	}

	operations := map[string]operation{}

	for path, item := range spec.Paths.Map() {
		for method, declared := range item.Operations() {
			op, err := readOperation(method, path, declared)
			if err != nil {
				return nil, nil, err
			}

			if _, isDuplicate := operations[op.id]; isDuplicate {
				return nil, nil, fmt.Errorf("%w: operation id %q is used twice", errSpec, op.id)
			}

			operations[op.id] = op
		}
	}

	return spec, operations, nil
}

func readOperation(method, path string, declared *openapi3.Operation) (operation, error) {
	where := method + " " + path

	if declared.OperationID == "" {
		return operation{}, fmt.Errorf("%w: %s has no operation id", errSpec, where)
	}

	op := operation{id: declared.OperationID, route: path}

	rule, _ := declared.Extensions[extAccess].(string)

	switch {
	case rule == "public":
		op.access = accessPublic
	case rule == "authenticated":
		op.access = accessAuthenticated
	case rule == "superadmin":
		op.access = accessSuperadmin
	case rule == "agent":
		op.access = accessAgent
	case strings.HasPrefix(rule, permissionPrefix):
		permissions, err := readPermissions(where, strings.TrimPrefix(rule, permissionPrefix))
		if err != nil {
			return operation{}, err
		}

		if len(permissions) > 1 && isInGroup(path) {
			return operation{}, fmt.Errorf("%w: %s acts in one group and must name one permission", errSpec, where)
		}

		op.access = accessPermission
		op.permissions = permissions
	default:
		return operation{}, fmt.Errorf(
			"%w: %s must set %s to public, authenticated, superadmin, agent or permission:<name>",
			errSpec, where, extAccess,
		)
	}

	op.auditAction, _ = declared.Extensions[extAudit].(string)

	isReadOnly := method == http.MethodGet || method == http.MethodHead
	if !isReadOnly && op.auditAction == "" {
		return operation{}, fmt.Errorf("%w: %s changes something and must set %s", errSpec, where, extAudit)
	}

	return op, nil
}

// readPermissions reads the names after "permission:", separated by
// commas, of which the user needs any one.
func readPermissions(where, names string) ([]access.Permission, error) {
	var permissions []access.Permission

	for name := range strings.SplitSeq(names, ",") {
		if !access.Valid(name) {
			return nil, fmt.Errorf("%w: %s names unknown permission %q", errSpec, where, name)
		}

		permissions = append(permissions, access.Permission(name))
	}

	return permissions, nil
}
