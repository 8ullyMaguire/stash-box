package auth

import (
	"context"
	"errors"
	"github.com/stashapp/stash-box/internal/config"

	"github.com/gofrs/uuid"
	"github.com/stashapp/stash-box/internal/models"
)

type key int

const (
	ContextUser key = iota
	ContextRoles
)

const APIKeyHeader = "ApiKey"

var ErrUnauthorized = errors.New("not authorized")

func GetCurrentUser(ctx context.Context) *AuthUser {
	userCtxVal := ctx.Value(ContextUser)
	if userCtxVal != nil {
		currentUser := userCtxVal.(*AuthUser)
		return currentUser
	}

	return nil
}

func IsRole(ctx context.Context, requiredRole models.RoleEnum) bool {
	// PUBLIC-ACCESS MODE: an ANONYMOUS request carries READ when the operator has enabled it.
	//
	// HERE AND NOT IN THE MIDDLEWARE, because this is the single chokepoint every `@hasRole` directive
	// already passes through. In middleware the grant would be invisible at the call site, so a future
	// field marked `@hasRole(READ)` would silently become public without anyone deciding it should.
	//
	// THE ANONYMITY TEST IS "NO USER", NOT "NO ROLES". A nil ContextRoles can also mean a real user whose
	// roles have not been resolved yet, and granting READ there would hand out elevated access on a cache
	// miss. Only a request with no authenticated user at all is anonymous.
	//
	// READ ONLY, matched by equality. `Implies` walks UP the ladder, so a higher role here would grant
	// writes to anonymous callers. TestAnonymousPublicAccessGrantsReadOnly fails if that ever changes.
	if GetCurrentUser(ctx) == nil && config.GetPublicAccess() && requiredRole == models.RoleEnumRead {
		return true
	}

	var roles []models.RoleEnum

	roleCtxVal := ctx.Value(ContextRoles)
	if roleCtxVal != nil {
		roles = roleCtxVal.([]models.RoleEnum)
	} else if user := GetCurrentUser(ctx); user != nil {
		if _, cachedRoles, ok := CacheGet(user.ID); ok {
			roles = cachedRoles
		}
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
