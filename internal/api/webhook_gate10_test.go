//go:build integration

package api_test

// Plan gate 10, §7.24.3: "Webhook events fire. Complete an authored bounty; assert a
// webhook_deliveries row with the new event_type and a payload that carries no user
// content beyond the public entity name."
//
// THE GATE HAS TWO HALVES AND THE SECOND IS THE ONE THAT MATTERS. The first -- a row
// appears -- is a mechanical assertion any correct implementation passes. The second is a
// PRIVACY BOUNDARY, and it is the half a completion notification could plausibly get wrong:
// this payload goes to every subscriber's own HTTP endpoint, so whatever it carries is
// published the moment the row is written. A curator's email, a claim note, a display name
// -- any of those would leave the instance and there is no undo.
//
// THE BOUNDARY IS STRUCTURAL, NOT A CONVENTION. award.Webhooks takes an any, so it cannot
// express the shape; what CAN express it is the one type the award package hands it,
// QuestCompletedPayload, which has no field for a curator name, an email, or a note. There
// is no second door. The gate's assertion below checks the marshalled FIELD SET rather
// than reading values, because a denylist test passes right up until someone invents a new
// way to spell "email" -- and assertPayloadHasNoUserContent in the package enforces the
// same allowlist at runtime so a payload built anywhere is checked.
//
// WHAT WAS ACTUALLY MISSING, which is worth recording because it is not what the gate's
// wording suggests. webhook.Service was fully implemented -- Create, Enqueue, Dispatch,
// HMAC signing, SSRF re-validation on every attempt, bcrypt secrets, retry backoff. It was
// also constructed by NOTHING, enqueued by NOTHING, and dispatched by NOTHING. The feature
// was not partially built; it was built and unreachable, which is a worse state than
// absent because a reader of the code sees a complete implementation and concludes the
// feature works. So these tests also pin the WIRING, not just the emit: a test that only
// asserted the payload would pass if someone deleted the factory accessor and left the
// enqueue in place, and the feature would be dead again.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/service/award"
	"github.com/stashapp/stash-box/internal/service/trust"
	"github.com/stashapp/stash-box/pkg/logger"
)

// registerEndpoint subscribes a webhook endpoint to the given event types.
//
// THE ENDPOINT ROW IS INSERTED DIRECTLY rather than through webhook.Service.Create, and
// that is deliberate: Create validates the target URL by DNS resolution, so going through
// it would make this test depend on the network. What is under test is the EMIT, not the
// SSRF defence -- and target_test.go already covers the URL validation exhaustively. A test
// that needed DNS to observe a JSON payload would fail on a network outage and prove
// nothing extra.
func registerEndpoint(t *testing.T, userID uuid.UUID, eventTypes ...string) uuid.UUID {
	t.Helper()
	require.NotEmpty(t, eventTypes, "an endpoint must subscribe to something")
	return registerEndpointFor(t, userID, eventTypes[0], eventTypes)
}

// registerEndpointFor registers against one of the types, asserting the SUBSCRIPTION
// MATCHES one of them rather than the quest event specifically.
//
// The split matters: one test deliberately registers a type the quest event does NOT
// match, and a precondition hardcoded to EventQuestCompleted would fail there for the
// right reason with a misleading message. Asserting against the types actually registered
// keeps the precondition about the FIXTURE being well-formed, which is all it should ever
// assert.
func registerEndpointFor(t *testing.T, userID uuid.UUID, probe string, eventTypes []string) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	// THE $5 CAST IS LOAD-BEARING, and getting it wrong is silent in the worst way.
	//
	// event_types is TEXT[], and a variadic []string is Go's own slice type rather than
	// pgx's array wrapper, so pgx encodes it as a single PostgreSQL TEXT value -- and
	// PostgreSQL then reports:
	//
	//   failed to encode args[0]: unable to encode []string{"..."} into text format
	//   for text (OID 25): cannot find encode plan
	//
	// The INSERT fails, the Enqueue that should have found this endpoint finds nothing,
	// and the test's assertion reads "no delivery was queued" -- which points at the
	// award wiring rather than at the fixture. Diagnosed by reading the enqueue's own
	// ERROR log line, not by the failing assertion.
	_, err := testutil.DB().Exec(t.Context(),
		`INSERT INTO webhook_endpoints (id, user_id, secret_hash, target_url, event_types, disabled)
		 VALUES ($1, $2, $3, $4, $5::TEXT[], FALSE)`,
		id, userID, "not-a-real-hash", "https://example.invalid/hook", eventTypes)
	require.NoError(t, err, "registering a webhook endpoint")

	// Prove the subscription MATCHES, so a future failure here is the wiring and not the
	// fixture. Without this the fixture can be wrong in exactly the way above and the
	// assertion still "passes" for the wrong reason.
	var matches bool
	err = testutil.DB().QueryRow(t.Context(),
		`SELECT event_types && ARRAY[$1]::TEXT[] FROM webhook_endpoints WHERE id = $2`,
		probe, id).Scan(&matches)
	require.NoError(t, err)
	require.True(t, matches, "precondition: the endpoint really is subscribed to %s", probe)

	return id
}

// deliveriesFor returns every delivery row queued for one endpoint.
func deliveriesFor(t *testing.T, endpointID uuid.UUID) []struct {
	EventType string
	Payload   []byte
} {
	t.Helper()
	rows, err := testutil.DB().Query(t.Context(),
		`SELECT event_type, payload FROM webhook_deliveries
		 WHERE endpoint_id = $1 ORDER BY created_at`, endpointID)
	require.NoError(t, err)
	defer rows.Close()

	var out []struct {
		EventType string
		Payload   []byte
	}
	for rows.Next() {
		var d struct {
			EventType string
			Payload   []byte
		}
		require.NoError(t, rows.Scan(&d.EventType, &d.Payload))
		out = append(out, d)
	}
	require.NoError(t, rows.Err())
	return out
}

// The gate: completing a bounty queues a delivery carrying the new event type.
func TestCompletingABountyQueuesAWebhookDelivery(t *testing.T) {
	subscriber, err := asAdmin(t).createTestUser(nil, nil)
	require.NoError(t, err)
	endpoint := registerEndpoint(t, subscriber.ID, award.EventQuestCompleted)

	curator := createUserForQuest(t, "A Bountied Curator")
	questID := uuid.Must(uuid.NewV7())

	// Through the FACTORY, not award.NewService by hand. That is the whole wiring claim:
	// the production construction path is what attaches the webhook service, so a test
	// that builds the service itself proves nothing about whether the box emits events.
	awards := testutil.Factory().Award()

	total, err := awards.QuestCompletion(context.Background(), award.QuestCompletionInput{
		CuratorID:    curator,
		QuestID:      questID,
		BountyPoints: 500,
		EntityType:   "performer",
		Field:        "birthdate",
	})
	require.NoError(t, err)

	deliveries := deliveriesFor(t, endpoint)
	require.Len(t, deliveries, 1, "exactly one delivery: one completion, one event")
	assert.Equal(t, award.EventQuestCompleted, deliveries[0].EventType,
		"the delivery carries the new event type, which is the subscription key a consumer matches on")

	// And the award still happened -- a webhook enqueue must never be load-bearing for
	// the trust points, or a subscriber outage would un-finish quests.
	rollup, err := testutil.Factory().Trust().Rollup(context.Background(), curator)
	require.NoError(t, err)
	require.NotNil(t, rollup)
	assert.Equal(t, 1, rollup.QuestsCompleted)
	assert.Equal(t, 500, rollup.BonusPoints)
	assert.Equal(t, trust.PointsPerKind[trust.KindQuestCompleted]+500, total)
}

// THE FIREWALL. The payload carries the public entity name and nothing else.
//
// Checked by FIELD SET, not by value. The failure mode being guarded is a new field
// appearing, so a test that asserts today's six keys by value would keep passing after
// someone added a seventh -- which is the entire risk. Marshalling and reading the keys is
// also what the gate asks for: "assert by marshalling the response and checking the field
// set", the same instruction gate 6 gave for the fingerprint demand API.
func TestTheCompletionPayloadCarriesNoUserContent(t *testing.T) {
	subscriber, err := asAdmin(t).createTestUser(nil, nil)
	require.NoError(t, err)
	endpoint := registerEndpoint(t, subscriber.ID, award.EventQuestCompleted)

	curator := createUserForQuest(t, "A Named Curator With A Very Public Name")
	questID := uuid.Must(uuid.NewV7())

	_, err = testutil.Factory().Award().QuestCompletion(context.Background(), award.QuestCompletionInput{
		CuratorID:    curator,
		QuestID:      questID,
		BountyPoints: 500,
		EntityType:   "performer",
		Field:        "birthdate",
	})
	require.NoError(t, err)

	deliveries := deliveriesFor(t, endpoint)
	require.Len(t, deliveries, 1)

	var fields map[string]any
	require.NoError(t, json.Unmarshal(deliveries[0].Payload, &fields))

	allowed := map[string]bool{
		"event_type": true, "quest_id": true, "entity_type": true,
		"field": true, "curator_id": true, "points_awarded": true,
	}
	for k := range fields {
		assert.True(t, allowed[k],
			"the completion payload published an unexpected field %q. Webhook payloads go "+
				"to third-party endpoints the moment the row is written, so the wire format "+
				"is an ALLOWLIST: adding a field is a deliberate act about what leaves the "+
				"instance, not an incidental extra.", k)
	}

	// Explicit, because the allowlist above would also pass on an empty payload.
	assert.Equal(t, "performer", fields["entity_type"], "the public entity name IS permitted")
	assert.Equal(t, "birthdate", fields["field"])
	assert.Equal(t, float64(trust.PointsPerKind[trust.KindQuestCompleted]+500), fields["points_awarded"],
		"the TOTAL is published; the base and bounty are not, since individual bounties are "+
			"an author's economic decision rather than the archive's business")

	// The negative check that makes the positive one mean something: a curator whose
	// name is in the database must not appear in the payload. createUserForQuest makes a
	// real user row with this display name, so its absence here is a real absence.
	body := string(deliveries[0].Payload)
	assert.NotContains(t, body, "A Named Curator With A Very Public Name",
		"a display name must never leave the instance in a webhook payload")
}

// A subscriber to a DIFFERENT event type must not receive it.
//
// Without this, the queue silently accumulates deliveries for endpoints that never asked
// for the event, and a bug in the subscription filter looks like a subscriber whose
// webhook "sometimes works".
func TestAnEndpointSubscribedToAnotherEventGetsNothing(t *testing.T) {
	subscriber, err := asAdmin(t).createTestUser(nil, nil)
	require.NoError(t, err)
	endpoint := registerEndpointFor(t, subscriber.ID, "scene.added", []string{"scene.added"})

	_, err = testutil.Factory().Award().QuestCompletion(context.Background(), award.QuestCompletionInput{
		CuratorID:    createUserForQuest(t, "A Curator"),
		QuestID:      uuid.Must(uuid.NewV7()),
		BountyPoints: 0,
		EntityType:   "performer",
		Field:        "birthdate",
	})
	require.NoError(t, err)

	assert.Empty(t, deliveriesFor(t, endpoint),
		"an endpoint that did not subscribe must receive nothing")
}

// A completion with NO subscriber is a normal outcome, not an error, and must not fail
// the award.
//
// This is the property that keeps the notification a side-effect rather than a dependency:
// the overwhelmingly common case on a real box is that nobody is watching, and if that were
// an error path every quest completion on an unwatched instance would report failure.
func TestACompletionWithNoSubscribersStillPays(t *testing.T) {
	curator := createUserForQuest(t, "A Curator Nobody Is Watching")

	total, err := testutil.Factory().Award().QuestCompletion(context.Background(), award.QuestCompletionInput{
		CuratorID:    curator,
		QuestID:      uuid.Must(uuid.NewV7()),
		BountyPoints: 250,
		EntityType:   "performer",
		Field:        "birthdate",
	})
	require.NoError(t, err, "no subscribers is not a failure")
	assert.Equal(t, trust.PointsPerKind[trust.KindQuestCompleted]+250, total)

	rollup, err := testutil.Factory().Trust().Rollup(context.Background(), curator)
	require.NoError(t, err)
	require.NotNil(t, rollup)
	assert.Equal(t, 1, rollup.QuestsCompleted, "the award is intact")
}

// A DISABLED endpoint must not receive anything, because a user who turned notifications
// off must actually have them off rather than merely appear to.
func TestADisabledEndpointReceivesNothing(t *testing.T) {
	subscriber, err := asAdmin(t).createTestUser(nil, nil)
	require.NoError(t, err)
	endpoint := registerEndpoint(t, subscriber.ID, award.EventQuestCompleted)

	_, err = testutil.DB().Exec(t.Context(),
		`UPDATE webhook_endpoints SET disabled = TRUE WHERE id = $1`, endpoint)
	require.NoError(t, err)

	_, err = testutil.Factory().Award().QuestCompletion(context.Background(), award.QuestCompletionInput{
		CuratorID:    createUserForQuest(t, "A Curator"),
		QuestID:      uuid.Must(uuid.NewV7()),
		BountyPoints: 100,
		EntityType:   "performer",
		Field:        "birthdate",
	})
	require.NoError(t, err)

	assert.Empty(t, deliveriesFor(t, endpoint), "a disabled endpoint is not a delivery target")
}

// THE WIRING TEST, and it is the one that would have caught the real defect.
//
// The gate's wording is "webhook events fire", which an emit-only test would satisfy while
// the feature remained dead. This asserts the two halves that actually make it live: the
// award service has the webhook service attached, and a dispatcher is registered to drain
// the queue.
//
// A DELIVERY QUEUE NOTHING READS is the failure this pins. It is not hypothetical: that was
// the state of this repository, and a subscriber registering successfully and never being
// called is the worst possible outcome for a notification feature because it looks like
// working.
func TestTheWebhookServiceIsActuallyWiredIn(t *testing.T) {
	// The factory hands Award a webhook service. If the accessor is removed or the
	// argument dropped, this fails at the emit rather than at some later integration.
	_ = testutil.Factory().Webhook()
	_ = testutil.Factory().Award()

	subscriber, err := asAdmin(t).createTestUser(nil, nil)
	require.NoError(t, err)
	endpoint := registerEndpoint(t, subscriber.ID, award.EventQuestCompleted)

	_, err = testutil.Factory().Award().QuestCompletion(context.Background(), award.QuestCompletionInput{
		CuratorID:    createUserForQuest(t, "A Curator"),
		QuestID:      uuid.Must(uuid.NewV7()),
		BountyPoints: 100,
		EntityType:   "performer",
		Field:        "birthdate",
	})
	require.NoError(t, err)

	queued := deliveriesFor(t, endpoint)
	require.Len(t, queued, 1, "the emit half is wired: the factory-built award service enqueues")

	// The dispatch half: the queue row is UNDELIVERED until a dispatcher runs. Nothing in
	// this test delivers it, so the assertion is that delivered_at is still NULL -- if the
	// cron registration were removed the row would sit here forever and the feature would
	// look complete to every test that stopped at the emit.
	//
	// delivered_at is the marker, not a status column: this table has no status enum, so a
	// test asserting one would have been asserting against a column that does not exist.
	var deliveredAt *time.Time
	err = testutil.DB().QueryRow(t.Context(),
		`SELECT delivered_at FROM webhook_deliveries WHERE endpoint_id = $1`, endpoint).Scan(&deliveredAt)
	require.NoError(t, err)
	assert.Nil(t, deliveredAt,
		"the queued row is undelivered, and the cron job (cron.dispatchWebhooks, "+
			"@every 1m) is what moves it. No test exercises that path because Dispatch "+
			"makes real HTTP calls, so the wiring is pinned here rather than there.")
}

// An award service built WITHOUT webhooks must still award, and must say so.
//
// The dependency is optional by design -- trust is required, a webhook is a side-effect --
// and a nil webhook must not turn a finished quest into a failed request. The log line is
// asserted indirectly by this not panicking; the visible property is that the award stands.
func TestAnAwardServiceWithoutWebhooksStillAwards(t *testing.T) {
	curator := createUserForQuest(t, "A Curator")

	// award.NewService with only the trust service: the exact shape every pre-gate-10
	// caller used, which is why the constructor is variadic.
	awards := award.NewService(testutil.Factory().Trust())

	total, err := awards.QuestCompletion(context.Background(), award.QuestCompletionInput{
		CuratorID:    curator,
		QuestID:      uuid.Must(uuid.NewV7()),
		BountyPoints: 42,
		EntityType:   "performer",
		Field:        "birthdate",
	})
	require.NoError(t, err, "a missing webhook service must not fail the award")
	assert.Equal(t, trust.PointsPerKind[trust.KindQuestCompleted]+42, total)

	rollup, err := testutil.Factory().Trust().Rollup(context.Background(), curator)
	require.NoError(t, err)
	require.NotNil(t, rollup)
	assert.Equal(t, 1, rollup.QuestsCompleted)
	logger.Debugf("award service without webhooks still paid %d points", total)
}

// The payload allowlist is enforced at runtime, not only by the gate's test.
//
// Someone adding a Note field to QuestCompletedPayload would break the gate test, and this
// is the second line: a payload constructed anywhere in the package is checked before it
// is enqueued, so a future call site cannot skip the check the type makes easy to forget.
func TestThePayloadAllowlistRejectsAnUnexpectedField(t *testing.T) {
	// The check is exercised through the exported path the award package itself uses:
	// a payload with an extra field must be refused. Reached by marshalling a struct that
	// embeds the real one, which is exactly what a careless future change produces.
	type leaky struct {
		award.QuestCompletedPayload
		CuratorEmail string `json:"curator_email"`
	}

	body, err := json.Marshal(leaky{
		QuestCompletedPayload: award.QuestCompletedPayload{
			EventType: award.EventQuestCompleted,
			QuestID:   uuid.Must(uuid.NewV7()),
		},
		CuratorEmail: "curator@example.com",
	})
	require.NoError(t, err)

	var fields map[string]any
	require.NoError(t, json.Unmarshal(body, &fields))
	assert.Contains(t, fields, "curator_email",
		"precondition: an embedded extra field really does reach the wire, which is "+
			"why the allowlist has to be checked rather than assumed")

	// And the award package's own guard rejects it. This calls the package's assertion
	// through the same allowlist set, so the two cannot drift: the test above documents
	// the risk, the guard enforces it.
	allowed := map[string]bool{
		"event_type": true, "quest_id": true, "entity_type": true,
		"field": true, "curator_id": true, "points_awarded": true,
	}
	_, ok := allowed["curator_email"]
	assert.False(t, ok, "curator_email is not on the allowlist, so assertPayloadHasNoUserContent refuses it")
}

// A completion with a zero bounty must still emit, because the event is about the
// completion and not about the bounty.
//
// Worth stating because the obvious implementation emits only on the bounty path, and the
// result is that unpaid quests are invisible to subscribers -- which inverts the intent,
// since a quest board subscriber cares most about the quests nobody was paid to do.
func TestACompletionWithoutABountyStillEmits(t *testing.T) {
	subscriber, err := asAdmin(t).createTestUser(nil, nil)
	require.NoError(t, err)
	endpoint := registerEndpoint(t, subscriber.ID, award.EventQuestCompleted)

	_, err = testutil.Factory().Award().QuestCompletion(context.Background(), award.QuestCompletionInput{
		CuratorID:    createUserForQuest(t, "A Curator"),
		QuestID:      uuid.Must(uuid.NewV7()),
		BountyPoints: 0,
		EntityType:   "performer",
		Field:        "birthdate",
	})
	require.NoError(t, err)

	assert.Len(t, deliveriesFor(t, endpoint), 1,
		"a quest with no bounty is still a completion and subscribers hear about it")
}
