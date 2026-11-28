package auth

import (
	"context"

	"github.com/stashapp/stash-box/internal/gates"
	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/service/access"
)

func init() {
	// These are the refusal sites. DNA reads the registry, so changing one of
	// these strings or removing a call site must change the published posture.
	gates.MarkEnforced("vote_min_level", "auth.ValidateRoleWithTrust")
	gates.MarkEnforced("edit_min_level", "auth.ValidateRoleWithTrust")
	gates.MarkEnforced("upload_min_level", "auth.ValidateRoleWithTrust")
	gates.MarkEnforced("api_key_min_level", "api.authenticateHandler")
}

// TrustLevel returns the level resolved once by the HTTP auth middleware.
// A background context has no level: internal callers must not inherit one.
func TrustLevel(ctx context.Context) (int, bool) {
	v := ctx.Value(ContextTrustLevel)
	if v == nil {
		return 0, false
	}
	level, ok := v.(int)
	return level, ok
}

// GuestID returns the verified signed-cookie visitor ID, if this request has one.
func GuestID(ctx context.Context) (string, bool) {
	v := ctx.Value(ContextGuestID)
	if v == nil {
		return "", false
	}
	id, ok := v.(string)
	return id, ok && id != ""
}

// ValidateAPIKeyTrust applies the tier's API-key floor. The HTTP middleware
// calls it once per request that presented a key.
func ValidateAPIKeyTrust(level, minimum int) error {
	if level < minimum {
		return ErrUnauthorized
	}
	return nil
}

// ValidateRoleWithTrust adds the current tier's trust floor to the existing
// role check. It runs in the hasRole directive, so every field carrying one of
// the mapped roles is covered without a second policy path.
func ValidateRoleWithTrust(ctx context.Context, requiredRole models.RoleEnum) error {
	if err := ValidateRole(ctx, requiredRole); err != nil {
		return err
	}

	level, ok := TrustLevel(ctx)
	if !ok {
		return nil
	}
	// Role implication remains the override channel; the floor is for ordinary
	// contributors, not for staff already holding a stronger role.
	if IsRole(ctx, models.RoleEnumAdmin) || IsRole(ctx, models.RoleEnumModerate) {
		return nil
	}

	rules := access.CurrentPolicy()
	var minimum int
	var gate string
	switch requiredRole {
	case models.RoleEnumVote:
		minimum, gate = rules.VoteMinLevel, "vote_min_level"
	case models.RoleEnumEdit:
		minimum, gate = rules.EditMinLevel, "edit_min_level"
	case models.RoleEnumModify:
		minimum, gate = rules.UploadMinLevel, "upload_min_level"
	default:
		return nil
	}
	if !gates.IsEnforced(gate) {
		return nil
	}
	if level < minimum {
		return ErrUnauthorized
	}
	return nil
}
