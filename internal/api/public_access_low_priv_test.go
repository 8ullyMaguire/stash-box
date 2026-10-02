//go:build integration

package api_test

// THE SECOND HALF OF THE LEAK GATE, and the reason the first half did not fire.
//
// `TestTheDraftLeakGateFiresWhenTheRoleCheckIsWeakenedToANilCheck` mutates
//
//     if user == nil || !auth.IsRole(ctx, models.RoleEnumRead) {
//
// down to
//
//     if user == nil {
//
// and then watches an ANONYMOUS test, expecting it to go red. It did not, and the reason is instructive:
// an anonymous context carries no roles at all, so `IsRole(ctx, READ)` is ALREADY false. The two halves of the
// guard are redundant for a visitor -- which means that particular test cannot tell them apart, no matter how
// the mutation is written.
//
// SO THE NAIVE VERSION IS NOT ACTUALLY WRONG FOR ANONYMOUS CALLERS. It is wrong for a caller who HAS roles and
// lacks READ: a user who authenticated and was granted, say, only EDIT. They have a user, so the bare nil
// check passes, and `FindByUser(ctx, user.ID)` then returns THEIR drafts from a query that was supposed to be
// a public-read query. THAT is the leak, and it is a much quieter one than the anonymous case.
//
// Therefore the gate has to mutate and then test against a LOW-PRIVILEGE AUTHENTICATED user, not an anonymous
// one. Without `public_access` the directive refuses them before the resolver runs, so the test must set the
// flag ON -- that is the whole point of the feature: it turns these queries into reachable code for people who
// are not full citizens.
//
// This is why the guard tests a ROLE and not merely "is there a user", and why the mutation gate was worth
// building: without it I would have shipped a nil-only guard, seen both tests green, and shipped the leak.

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/models"
)

// EVERY VALID ROLE IMPLIES READ -- the fact that made my leak claim impossible, pinned here so nobody has to
// rediscover it from a failing test.
//
// `RoleEnum.Implies` says, in as many words: "until we add a NONE value, all values imply read". So
// `IsRole(ctx, READ)` is TRUE for every authenticated caller, and the `!auth.IsRole(ctx, READ)` half of the
// guards in FindDrafts and QueryNotifications can never fire for one of them. Only an ANONYMOUS caller -- who
// has no roles in context at all -- can be refused by it.
//
// This is asserted rather than left as a comment because it is the load-bearing assumption under the guards,
// and because the codebase says the assumption is TEMPORARY. When a NONE role lands, this test goes red and
// someone re-examines the guards -- which is the correct outcome, and the opposite of the fictional leak test
// this replaces.
func TestEveryValidRoleImpliesRead(t *testing.T) {
	// Enumerated rather than sampled: the whole point is that there is no exception to find.
	for _, role := range []models.RoleEnum{
		models.RoleEnumRead,
		models.RoleEnumEdit,
		models.RoleEnumModify,
		models.RoleEnumModerate,
		models.RoleEnumManageInvites,
		models.RoleEnumAdmin,
	} {
		assert.True(t, role.Implies(models.RoleEnumRead),
			"%s must imply READ while RoleEnum.Implies says all valid values do. If this fails, a NONE role has "+
				"probably landed, and the guards in FindDrafts and QueryNotifications need re-examining.", role)
	}
}

// And the converse, which is the half that actually protects an anonymous caller: with NO roles in context,
// IsRole refuses. This is the anonymous leak test's real guarantee, stated directly.
func TestACallerWithNoRolesIsRefusedRead(t *testing.T) {
	previous := config.C.PublicAccess
	config.C.PublicAccess = true
	t.Cleanup(func() { config.C.PublicAccess = previous })

	// No user, no roles -- the shape `server.go` produces for a request with no session.
	runner := asAnonymous(t)

	var resp struct {
		FindDrafts *[]struct {
			ID string `json:"id"`
		} `json:"findDrafts"`
	}

	postErr := runner.client.Post(`query { findDrafts { id } }`, &resp)
	require.Error(t, postErr,
		"a caller with no roles must be refused -- this is the branch that protects an anonymous visitor, "+
			"since every AUTHENTICATED role implies READ")

	// THE MESSAGE IS THE ASSERTION, and it is what makes this test able to see a guard at all. gqlgen
	// RECOVERS a nil dereference and returns it as an "Internal system error", so `require.Error` passes for
	// a CRASH exactly as it passes for a clean refusal. Asserting the authorization message is what
	// separates "refused" from "dereferenced nil" -- and without it, deleting the whole guard leaves every
	// test in this file green while the resolver panics.
	assert.Contains(t, postErr.Error(), "not authorized",
		"the refusal must be the authorization one. An \"internal system error\" here means the guard is gone "+
			"and the resolver is dereferencing a nil user, which is a crash that also looks like an error.")

	// The notification guards are asserted separately, in
	// public_access_notification_field_test.go. They live in FIELD resolvers under a parent that does not
	// touch the user at all, so asserting them here -- through the same combined query -- let the parent's
	// behaviour stand in for the field's and made the mutation undetectable.
}
