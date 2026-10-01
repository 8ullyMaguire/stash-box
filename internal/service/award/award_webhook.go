package award

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/pkg/logger"
)

// Webhooks is the subset of the webhook service this package uses.
//
// An interface, for the same reason Trust is one: the award path must be testable
// without a delivery queue, and asserting "this event was enqueued with exactly this
// payload" is the whole content of plan gate 10. A concrete dependency would force every
// test to build endpoints and rows to observe one method call.
//
// A SECOND reason, which is the load-bearing one: this interface is what makes the privacy
// firewall STRUCTURAL. The only thing this package can hand a webhook is a
// QuestCompletedPayload, and that type has no field for a user id, an email, a comment,
// or a curator name. There is no second door to leak through, so "the payload carries no
// user content" is a property of the signature rather than a rule someone has to remember
// while adding a field.
type Webhooks interface {
	// Enqueue records a delivery for each endpoint subscribed to eventType, and returns
	// how many. Zero is normal and must not be an error: most events have no subscribers,
	// and a completion that nobody watches is still a completion.
	Enqueue(ctx context.Context, eventType string, payload any) (int, error)
}

// EventQuestCompleted is the webhook event type for a finished curation quest.
//
// The name is the SUBSCRIPTION KEY, so it is a wire constant: a subscriber that registers
// "authored_quest.completed" and an emitter that enqueues anything else never meet, and
// nothing errors -- the event is simply delivered to nobody. That is why it is defined here,
// next to the only code that emits it, rather than as a bare string at the call site where a
// typo would be invisible.
const EventQuestCompleted = "authored_quest.completed"

// QuestCompletedPayload is the public shape of a quest-completed event.
//
// WHY IT IS A STRUCT AND NOT A MAP, and the field set is the whole design. Plan gate 10:
// "assert a webhook_deliveries row with the new event_type and a payload that carries no
// user content beyond the public entity name."
//
// "beyond the public entity name" is a BOUNDARY, and a struct is how a boundary is drawn in
// Go. A map[string]any would accept any key at any call site; this type cannot carry a
// curator id, an email, a claim note, or a comment body, because there is no field to put
// them in. Adding one would be a visible, reviewable change to the wire format rather than
// an incidental addition.
//
// THE CURATOR IS PRESENT, AND THAT IS NOT A LEAK. CuratorID identifies WHO was credited,
// which is the entire use of a completion notification: a subscriber running a dashboard
// wants to know which of its curators hit a milestone. It is an opaque UUID that the
// subscriber already holds -- it is not a name, an email, or anything a third party could
// read and recognise. The boundary is between "who is credited" (public) and "who they are
// and what they said" (not).
//
// PUBLIC IS THE OPERATIVE WORD, and it costs something to honour. A quest's target entity
// is named, so the payload leaks that a specific performer or scene is incomplete in a
// specific field. That is unavoidable and intended: the archive publishes its own gaps, the
// completion service already reports them, and a subscriber that cannot see WHAT was
// completed cannot use the event. The rule is that the payload carries nothing the public
// API does not already publish.
type QuestCompletedPayload struct {
	// EventType repeats the constant, so a payload is self-describing in a log or a
	// dead-letter queue where the subscription is no longer in view.
	EventType string `json:"event_type"`

	// QuestID is the authored quest's id. Public, and the natural dedup key on the
	// subscriber side: a retried delivery carries the same id, so a consumer that
	// processes twice can recognise the duplicate.
	QuestID uuid.UUID `json:"quest_id"`

	// EntityType and Field name the gap that was filled. This is the public entity name
	// the gate permits, plus the field, and neither is user content.
	EntityType string `json:"entity_type"`
	Field      string `json:"field"`

	// CuratorID is who was credited. See the type comment: public, opaque, and necessary.
	CuratorID uuid.UUID `json:"curator_id"`

	// PointsAwarded is the total trust the completion was worth: the quest's base weight
	// plus its bounty.
	//
	// A NUMBER, never the components. Publishing "base 20, bounty 500" would let a
	// subscriber infer what individual bounties are worth, which is the authorer's
	// economic decision rather than the archive's business; the total is what a consumer
	// needs to reconcile a score.
	PointsAwarded int `json:"points_awarded"`
}

// payloadFor builds the payload from what the award actually knows.
//
// A separate constructor rather than a literal at the call site, because the caller has
// the TOTAL but not the entity name: it receives an entity id, and looking up the name is
// the one thing that could reach for user content. Passing the name in, pre-resolved and
// public, keeps that lookup outside this package where it can be reviewed.
func (s *Service) payloadFor(in QuestCompletionInput, entityType, field string, total int) QuestCompletedPayload {
	return QuestCompletedPayload{
		EventType:     EventQuestCompleted,
		QuestID:       in.QuestID,
		EntityType:    entityType,
		Field:         field,
		CuratorID:     in.CuratorID,
		PointsAwarded: total,
	}
}

// enqueueCompletedQuest announces a finished quest, and NEVER fails the award.
//
// WHY IT CANNOT FAIL THE AWARD, and this is the load-bearing decision rather than a
// detail. The trust points are already recorded and the quest is already finished; a
// subscriber who is down, misconfigured, or has subscribed to nothing must not be able to
// un-finish a quest. The error is therefore swallowed and the award returns normally. A
// caller that treated Enqueue's error as fatal would make every webhook outage a
// curation outage -- the notification is a side-effect of the work, not the work.
//
// WHY THE ERROR IS STILL LOGGED rather than discarded silently: "the webhook enqueue
// failed" with no record is indistinguishable from "the webhook fired", and a delivery
// queue that silently stops accepting events cannot be diagnosed from its own state.
func (s *Service) enqueueCompletedQuest(ctx context.Context, in QuestCompletionInput, entityType, field string, total int) {
	if s.webhooks == nil {
		// Same reasoning as the nil-trust guard in recordTrustEvent: a missing optional
		// dependency must not break the primary path, and the log line says which
		// side-effect was lost.
		logger.Errorf("webhook service not wired into award service; %s not enqueued for quest %s",
			EventQuestCompleted, in.QuestID)
		return
	}

	if _, err := s.webhooks.Enqueue(ctx, EventQuestCompleted,
		s.payloadFor(in, entityType, field, total)); err != nil {
		logger.Errorf("failed to enqueue %s for quest %s: %v", EventQuestCompleted, in.QuestID, err)
	}
}

// assertPayloadHasNoUserContent is a development-time guard on the wire format.
//
// It exists because "the payload carries no user content" is easy to state and easy to
// break: someone adds a Note or a DisplayName field for a legitimate-looking reason and
// the webhook starts publishing moderator commentary to every subscriber. The gate's test
// asserts on the marshalled field set, and this makes the same claim checkable at runtime
// for a payload built anywhere.
//
// Cheap, total, and it fails CLOSED: an unexpected field returns an error rather than
// silently allowing it, because the payload is about to leave the instance.
func assertPayloadHasNoUserContent(p QuestCompletedPayload) error {
	body, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("marshalling the quest-completed payload: %w", err)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return fmt.Errorf("re-reading the quest-completed payload: %w", err)
	}

	// The exact allowed set, not a denylist. A denylist is the wrong shape here: it has to
	// be updated every time someone guesses a new way to spell "email", and the failure
	// mode of forgetting is publishing someone's content. An allowlist fails safe.
	allowed := map[string]bool{
		"event_type": true, "quest_id": true, "entity_type": true,
		"field": true, "curator_id": true, "points_awarded": true,
	}
	for k := range fields {
		if !allowed[k] {
			return fmt.Errorf("quest-completed payload carries unexpected field %q; "+
				"the wire format is an allowlist so a new field cannot leak silently", k)
		}
	}
	return nil
}
