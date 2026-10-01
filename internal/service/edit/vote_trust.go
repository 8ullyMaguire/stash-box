package edit

import (
	"context"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/service/trust"
	"github.com/stashapp/stash-box/pkg/logger"
)

// voteTrustNamespace is the DNS-style namespace for the derived vote identity below.
//
// A namespace rather than a bare hash because the key must be REPRODUCIBLE ACROSS
// PROCESSES: the dedup guard in trust_events is a database constraint, so a second
// process recording the same vote has to derive byte-identical UUIDs. Anything seeded per
// process (a random namespace, a pointer, a counter) would defeat the guard and turn the
// constraint into decoration.
//
// It is a var rather than a const because uuid.NamespaceURL is a VAR of array type in
// gofrs/uuid, not a constant -- a const here does not compile. The value is fixed and
// hardcoded, so it is still deterministic across processes; only its declaration kind is
// forced.
//
// NamespaceURL is used rather than a namespace of our own inventing, so the derivation is
// namespaced by a URL convention every UUID library already agrees on. A private namespace
// would be equally deterministic and would work equally well -- the only gain here is that
// the name reads as what it is when someone inspects a trust_events row.
var voteTrustNamespace = uuid.NamespaceURL

// recordVoteTrust pays the vote weight for having cast a judgement on a pending edit, on
// EITHER verdict.
//
// Plan gate 9: "Review-queue XP pays for the vote, not the outcome. Vote 'no' on an old
// pending edit and confirm XP was still paid."
//
// WHY IT IS PAID HERE, ON CreateVote, AND NOT WHERE THE EDIT RESOLVES: the whole point is
// that the reward cannot depend on the outcome. By the time ApplyEdit or CloseEdit runs,
// the outcome is known and the vote is merely the reason -- paying there is paying for the
// outcome by a longer route, and it would pay nothing at all for a vote whose edit sat in
// the queue undecided, which is exactly the vote that keeps the queue moving.
//
// ABSTAIN DOES NOT PAY, and that is the one judgement worth stating out loud. An abstention
// is the absence of a judgement, and countVotes treats it as inert -- it moves neither
// counter and cannot resolve an edit. Paying for it would make the cheapest way to earn
// trust be to touch every pending edit and decline to opine, which is the queue equivalent
// of drive-by voting: the edit records activity and the reviewer contributes nothing. The
// paid types are exactly the ones that move the tally.
//
// ONLY CreateVote PAYS, and the other two write paths deliberately do not. Cancel and
// Apply write an "immediate" vote (IMMEDIATE_REJECT / IMMEDIATE_ACCEPT) and both then act
// directly, bypassing the tally -- they are a MODERATOR DECIDING, not a reviewer's
// deliberation. A moderator already holds RoleEnumModerate, so paying them the review
// weight would be double-counting a privilege they have by role rather than earning by
// review. This is the same reasoning as the bot guard in recordTrustEvent: a category of
// contribution that earns nothing, decided where the earning happens.
//
// A VOTER NEVER EARNS FROM THEIR OWN EDIT. The self-vote is already refused in CreateVote
// by ValidateOwner, so no guard is needed here -- but the invariant is worth stating, because
// it is the same one the bot guard exists to protect and a future call site would not know
// to check it.
//
// NOT AN ERROR PATH. Like every other trust write in this service, a failure here is logged
// and swallowed: reputation is a side-effect, and failing a reviewer's vote because the
// reputation write lost a race would be a worse outcome than the lost weight.
func (s *Edit) recordVoteTrust(ctx context.Context, editID uuid.UUID, vote models.VoteTypeEnum, voterID uuid.UUID) {
	if !votePaysTrust(vote) {
		return
	}
	if s.trust == nil {
		logger.Errorf("trust service not wired into edit service; vote_cast for edit %s not recorded", editID)
		return
	}
	if voterID.IsNil() {
		// A vote row's user_id is nullable, and an anonymous vote is real (bots and
		// federated peers vote without a local user). There is nobody to pay.
		return
	}

	entityID := voteTrustEntity(editID, voterID)
	if _, err := s.trust.RecordEvent(ctx, trust.Event{
		UserID:     voterID,
		Kind:       trust.KindVoteCast,
		Delta:      1,
		EntityType: "vote",
		EntityID:   &entityID,
	}); err != nil {
		logger.Errorf("Failed to record vote_cast trust event for edit %s by user %s: %v", editID, voterID, err)
	}
}

// votePaysTrust reports whether a stored vote is a reviewer's judgement worth paying for.
//
// It exists so the payment rule is decided ONCE and NAMED, rather than being encoded as
// "this call site happens to be the right one". The immediate and abstaining types are
// excluded here by construction, so a future caller cannot pay a moderator's decision or
// an empty non-decision by reaching for the wrong helper.
func votePaysTrust(vote models.VoteTypeEnum) bool {
	switch vote {
	case models.VoteTypeEnumAccept, models.VoteTypeEnumReject:
		return true
	default:
		// ABSTAIN: inert in the tally, so inert for pay too.
		// IMMEDIATE_ACCEPT / IMMEDIATE_REJECT: a moderator's decision, already paid by role.
		return false
	}
}

// voteTrustEntity derives the stable identity of one (edit, voter) vote.
//
// THE PROBLEM IT SOLVES: edit_votes has NO ID COLUMN. Its primary key is (edit_id,
// user_id), so a vote is identified only by the pair that makes it, and there is nothing
// stable to point trust_events.entity_id at. Both obvious choices are wrong:
//
//   - The EDIT id. Too coarse. The dedup key is (user_id, kind, entity_type, entity_id), so
//     a user voting on five edits would have their first vote accepted and the next four
//     silently dropped. A regular voter would earn trust for one vote ever, and the bug
//     would read as "voting stopped working" rather than as a key collision.
//
//   - Nothing. No dedup at all, so a client that retried -- or an attacker who replayed --
//     would farm the vote weight by resubmitting one vote. At 2 points a replay is the
//     cheapest XP in the system and it needs no review queue to obtain.
//
// A v5 UUID over the edit and voter addresses is injective (both components are rendered
// in full, so no two distinct pairs share a name) and deterministic, so the same vote
// derives the same key on every process and every retry -- which is what makes the
// database constraint an actual exactly-once guard.
func voteTrustEntity(editID, voterID uuid.UUID) uuid.UUID {
	return uuid.NewV5(voteTrustNamespace, editID.String()+":"+voterID.String())
}
