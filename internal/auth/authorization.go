package auth

import (
	"context"
	"errors"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/gates"
	"github.com/stashapp/stash-box/internal/models"
)

type key int

const (
	ContextUser key = iota
	ContextRoles
	ContextTrustLevel
	ContextGuestID
)

const APIKeyHeader = "ApiKey"

var ErrUnauthorized = errors.New("not authorized")

func init() { gates.MarkEnforced("anonymous_read", "auth.IsRole") }

func GetCurrentUser(ctx context.Context) *AuthUser {
	userCtxVal := ctx.Value(ContextUser)
	if userCtxVal != nil {
		currentUser := userCtxVal.(*AuthUser)
		return currentUser
	}

	return nil
}

// CurrentUserID is for read queries that accept an anonymous caller. Write
// paths should keep using GetCurrentUser and reject a missing user explicitly.
func CurrentUserID(ctx context.Context) uuid.UUID {
	if user := GetCurrentUser(ctx); user != nil {
		return user.ID
	}
	return uuid.Nil
}

func IsRole(ctx context.Context, requiredRole models.RoleEnum) bool {
	var roles []models.RoleEnum

	roleCtxVal := ctx.Value(ContextRoles)
	requestContext := roleCtxVal != nil
	if requestContext {
		roles = roleCtxVal.([]models.RoleEnum)
	} else if user := GetCurrentUser(ctx); user != nil {
		if _, cachedRoles, ok := CacheGet(user.ID); ok {
			roles = cachedRoles
		}
	}

	// An anonymous HTTP request has no user and an empty role set. With public_access
	// it receives exactly READ. A background context has no ContextRoles value and
	// therefore never gets a grant: internal callers must not inherit a user's rights.
	if requestContext && GetCurrentUser(ctx) == nil &&
		config.GetPublicAccess() && gates.IsEnforced("anonymous_read") &&
		requiredRole == models.RoleEnumRead {
		return true
	}

	valid := false

	for _, role := range roles {
		if role.Implies(requiredRole) {
			valid = true
			break
		}
	}

	return valid
}

func ValidateRole(ctx context.Context, requiredRole models.RoleEnum) error {
	if !IsRole(ctx, requiredRole) {
		return ErrUnauthorized
	}

	return nil
}

func ValidateInvite(ctx context.Context) error {
	return ValidateRole(ctx, models.RoleEnumInvite)
}

func ValidateManageInvites(ctx context.Context) error {
	return ValidateRole(ctx, models.RoleEnumManageInvites)
}

func ValidateAdmin(ctx context.Context) error {
	return ValidateRole(ctx, models.RoleEnumAdmin)
}

func ValidateOwner(ctx context.Context, userID uuid.UUID) error {
	user := GetCurrentUser(ctx)
	if user != nil && user.ID == userID {
		return nil
	}

	return ErrUnauthorized
}

func ValidateUserOrAdmin(ctx context.Context, userID uuid.UUID) error {
	if err := ValidateOwner(ctx, userID); err == nil {
		return nil
	}
	return ValidateRole(ctx, models.RoleEnumAdmin)
}

func ValidateBot(ctx context.Context) error {
	return ValidateRole(ctx, models.RoleEnumBot)
}
