//go:build integration

package api_test

// THE NOTIFICATION GUARDS, ASSERTED DIRECTLY ON THE FIELD RESOLVERS THEY SIT ON.
//
// A separate file from the roleless test on purpose. `QueryNotifications` -- the top-level query -- does not
// touch the current user at all; it echoes its input back:
//
//     return &models.QueryNotificationsResult{Input: input}, nil
//
// The three guards are in the FIELD resolvers beneath it (`queryNotificationsResolver.Count`,
// `.Notifications`, and `GetUnreadNotificationCount`). Asserting them through the top-level query let the
// parent stand in for the field, which is why the mutation gate for the notification guard could not fire:
// removing the guard left the test passing, because nothing it asserted went through that code.
//
// These tests query the FIELD and nothing else, so the only thing that can make them fail is the guard.

import (
	"testing"
	"time"

	"github.com/99designs/gqlgen/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/config"
)

// The count FIELD, with no roles in context. This is the field the first guard protects.
func TestTheNotificationCountFieldRefusesACallerWithNoRoles(t *testing.T) {
	previous := config.C.PublicAccess
	config.C.PublicAccess = true
	t.Cleanup(func() { config.C.PublicAccess = previous })

	runner := asAnonymous(t)

	var resp struct {
		QueryNotifications *struct {
			Count *int `json:"count"`
		} `json:"queryNotifications"`
	}

	err := runner.client.Post(`
		query NoRolesCount($input: QueryNotificationsInput!) {
			queryNotifications(input: $input) { count }
		}
	`, &resp, client.Var("input", map[string]any{"per_page": 5}))

	require.Error(t, err,
		"queryNotifications.Count passes the current user straight into the service with NO ownership filter "+
			"downstream, so for a caller with no roles this must be refused")

	assert.Contains(t, err.Error(), "not authorized",
		"and it must be the authorization refusal, not an internal system error -- gqlgen recovers a nil "+
			"dereference and reports it as an error too, so without this assertion a deleted guard would look "+
			"exactly like a working one")
}

// The notifications FIELD -- the second guard, and the one that returns rows rather than a count.
func TestTheNotificationsFieldRefusesACallerWithNoRoles(t *testing.T) {
	previous := config.C.PublicAccess
	config.C.PublicAccess = true
	t.Cleanup(func() { config.C.PublicAccess = previous })

	runner := asAnonymous(t)

	var resp struct {
		QueryNotifications *struct {
			Notifications *[]struct {
				Created *time.Time `json:"created"`
			} `json:"notifications"`
		} `json:"queryNotifications"`
	}

	err := runner.client.Post(`
		query NoRolesList($input: QueryNotificationsInput!) {
			queryNotifications(input: $input) { notifications { created } }
		}
	`, &resp, client.Var("input", map[string]any{"per_page": 5}))

	require.Error(t, err,
		"the notifications field returns ROWS for the current user and applies no ownership filter, so it "+
			"must be refused for a caller with no roles")
	assert.Contains(t, err.Error(), "not authorized",
		"same distinction: an internal system error means the guard is gone and the nil user was dereferenced")
}

// The unread-count field -- the third guard.
func TestTheUnreadNotificationCountFieldRefusesACallerWithNoRoles(t *testing.T) {
	previous := config.C.PublicAccess
	config.C.PublicAccess = true
	t.Cleanup(func() { config.C.PublicAccess = previous })

	runner := asAnonymous(t)

	var resp struct {
		GetUnreadNotificationCount *struct {
			Total *int `json:"total"`
		} `json:"getUnreadNotificationCount"`
	}

	err := runner.client.Post(`query { getUnreadNotificationCount { total } }`, &resp)

	require.Error(t, err,
		"an unread count is per-account and the service applies no filter, so it must be refused")
	assert.Contains(t, err.Error(), "not authorized",
		"same distinction: an internal system error means the guard is gone")
}
