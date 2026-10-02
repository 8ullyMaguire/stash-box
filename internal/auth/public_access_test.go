package auth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/models"
)

// PUBLIC-ACCESS MODE. Anonymous visitors may read metadata, browse and search; they may not write.
//
// THE PROPERTIES, each a way the obvious implementation is wrong:
//
//  1. OFF BY DEFAULT. An instance must not become public merely by being upgraded.
//  2. READ ONLY. `RoleEnum.Implies` walks UP the ladder, so a grant written with `Implies` instead of
//     equality would hand an anonymous caller MODIFY, MODERATE and ADMIN. This is the sharp edge.
//  3. ANONYMOUS MEANS NO USER, not "no roles". A real user whose roles are unresolved must NOT be handed
//     READ by this path — that would be privilege escalation on a cache miss.
//  4. AN AUTHENTICATED USER IS UNAFFECTED. The flag grants nothing to anyone holding a token.

// setPublicAccess flips the flag for one test and puts it back, so tests cannot leak state into each other.
func setPublicAccess(t *testing.T, on bool) {
	t.Helper()
	original := config.C.PublicAccess
	config.C.PublicAccess = on
	t.Cleanup(func() { config.C.PublicAccess = original })
}

// PROPERTY 2 — the sharp edge. READ yes; every role above it no.
func TestAnonymousPublicAccessGrantsReadOnly(t *testing.T) {
	setPublicAccess(t, true)

	ctx := context.Background() // no user in context: anonymous

	assert.True(t, IsRole(ctx, models.RoleEnumRead),
		"public access must grant READ to an anonymous caller")

	// Every role above READ must be refused. This is the property that matters: `Implies` walks up, so a
	// grant expressed with `Implies` rather than equality would pass the assertion above and fail each of
	// these. INVITE and MANAGE_INVITES are included because they are roles an anonymous caller must
	// obviously never hold.
	for _, role := range []models.RoleEnum{
		models.RoleEnumVote,
		models.RoleEnumEdit,
		models.RoleEnumModify,
		models.RoleEnumModerate,
		models.RoleEnumAdmin,
		models.RoleEnumInvite,
		models.RoleEnumManageInvites,
	} {
		assert.False(t, IsRole(ctx, role),
			"public access must NOT grant %s to an anonymous caller: `Implies` walks up the ladder, so the "+
				"equality check is what keeps this a read-only grant", role)
	}
}

// PROPERTY 1, from the negative side: with the flag off, even READ is refused. This is the walled-garden
// behaviour every existing instance depends on, and the reason the default is false.
func TestAnonymousReadIsRefusedWhenPublicAccessIsOff(t *testing.T) {
	setPublicAccess(t, false)

	assert.False(t, IsRole(context.Background(), models.RoleEnumRead),
		"with public_access off an anonymous caller must be refused — this is the walled-garden default")
}

// PROPERTY 3: a context carrying a USER but no roles is not anonymous. That is exactly the shape a cache
// miss produces, and it is why the grant tests `GetCurrentUser(ctx) == nil` rather than "no roles".
func TestAPublicInstanceDoesNotGrantReadToAUserWithoutRoles(t *testing.T) {
	setPublicAccess(t, true)

	ctx := context.WithValue(context.Background(), ContextUser, &AuthUser{ID: newID(t)})

	assert.False(t, IsRole(ctx, models.RoleEnumRead),
		"the public-access grant is for ANONYMOUS requests. A user whose roles are not yet resolved must "+
			"not be handed READ here, or a cache miss becomes privilege escalation")
}

// PROPERTY 4: an authenticated user's roles still work, and the flag grants them nothing extra.
func TestAnAuthenticatedUserIsUnaffectedByPublicAccess(t *testing.T) {
	setPublicAccess(t, true)

	ctx := context.WithValue(context.Background(), ContextRoles, []models.RoleEnum{models.RoleEnumModify})

	assert.True(t, IsRole(ctx, models.RoleEnumModify), "a real MODIFY user must still have MODIFY")
	assert.False(t, IsRole(ctx, models.RoleEnumAdmin),
		"and must still NOT have ADMIN — the flag grants nothing to an authenticated caller")
}
