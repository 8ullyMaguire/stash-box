//go:build integration

package api_test

// MUTATION GATE for the leak fixes: it rewrites each guard to the naive version and REQUIRES a named test to
// go red, so these tests cannot silently stop guarding anything.
//
// WHY A GATE AT ALL, GIVEN THE TESTS ALREADY EXIST. The fix for a leak is usually to ADD a nil check, and a
// nil check is invisible to every other test in the suite. Remove the IsRole half of a guard, or swap
// ErrUnauthorized for a nil UUID, and the code still builds, vet stays quiet, and 44 packages still pass --
// because the ONE test that notices lives in a file nobody diffs carefully.
//
// A GREEN TEST IS NOT EVIDENCE THE GUARD IS STILL THERE. It is evidence the test passed, which is only the same
// thing if the test fails when the guard is gone. That is what this file proves, by taking each guard away.

import (
	"testing"
)

// THE GUARD AS A WHOLE IS LOAD-BEARING -- and NEITHER HALF ALONE IS, which took three attempts to find out.
//
// Attempt one mutated the ROLE half of
//
//	if user == nil || !auth.IsRole(ctx, models.RoleEnumRead) {
//
// and pointed the gate at an anonymous test. It did not fire: for a caller with no roles `IsRole(ctx, READ)`
// is already false, so the role half is redundant there. Attempt two assumed the anonymous test was too weak
// and targeted an "authenticated user with an insufficient role" -- and failed too, because
// `RoleEnum.Implies` grants READ to every valid role, so no such caller exists. Attempt three mutated the NIL
// half and likewise did not fire, because the role half still refused.
//
// So for today's anonymous caller the two halves are REDUNDANTLY SUFFICIENT: either one refuses, which is
// exactly why no single-half gate can work. The guard is nonetheless worth keeping -- it is cheap, and the
// role half keeps the refusal explicit if the NONE role that `RoleEnum.Implies` anticipates ever lands.
//
// THE GATE THEREFORE REMOVES THE WHOLE GUARD, which is the only mutation that can be detected. It works
// because the paired assertion is on the ERROR MESSAGE: with the guard gone the resolver dereferences nil,
// gqlgen recovers it, and the response says "internal system error" rather than "not authorized". An earlier
// version asserted only that an error came back, which a panic also satisfies -- so the guard could have been
// deleted outright and every test here would still have passed.
func TestTheWholeDraftGuardIsLoadBearing(t *testing.T) {
	mutateInPackage(t,
		"resolver_query_draft.go",
		"if user == nil || !auth.IsRole(ctx, models.RoleEnumRead) {\n\t\treturn nil, auth.ErrUnauthorized\n\t}",
		"if false {\n\t\treturn nil, auth.ErrUnauthorized\n\t}",
		"TestACallerWithNoRolesIsRefusedRead",
		"./api/",
	)
}

// Same for notifications, whose service applies no ownership filter at all -- so this guard is the only thing
// between an anonymous caller and somebody else's notification count.
func TestTheWholeNotificationGuardIsLoadBearing(t *testing.T) {
	mutateInPackage(t,
		"resolver_query_notifications.go",
		"if currentUser == nil || !auth.IsRole(ctx, models.RoleEnumRead) {\n\t\treturn 0, auth.ErrUnauthorized\n\t}",
		"if false {\n\t\treturn 0, auth.ErrUnauthorized\n\t}",
		"TestTheNotificationCountFieldRefusesACallerWithNoRoles",
		"./api/",
	)
}

// THE PANIC GATE: the nil guard in `scene.QueryForPerformer`, which is the fault the deployed instance
// actually had.
//
// The mutation restores `user.ID`, which is the pre-fix code verbatim. The paired test must go red, proving
// the nil guard there is load-bearing rather than decorative.
//
// The mutation is in a DIFFERENT PACKAGE (`internal/service/scene`) from the test that detects it
// (`internal/api`), which is the whole reason this gate exists: nothing in the service package can see that a
// resolver panicked, and nothing in the api package would notice the guard being deleted if it were not for
// this. The child is run in `../service/scene` because the mutated file lives there.
//
// ALREADY OBSERVED IN PRODUCTION, so this is not a hypothetical guard: the deployed instance returned
// "invalid memory address or nil pointer dereference" for an anonymous scene browse, and this is that line.
func TestThePanicGuardInSceneQueryIsLoadBearing(t *testing.T) {
	mutateInPackage(t,
		"../service/scene/query.go",
		"userID := uuid.Nil\n\tif user := auth.GetCurrentUser(ctx); user != nil {\n\t\tuserID = user.ID\n\t}",
		"userID := auth.GetCurrentUser(ctx).ID",
		"TestAnAnonymousSceneBrowseReturnsData",
		"./api/",
	)
}
