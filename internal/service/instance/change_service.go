// Change propagation and quorum: the DB-backed half of Phase 4 Step 4
// (SPEC §7.18.1).
//
// The ladder's order is in resolution.go, which is pure. This file owns intake,
// the quorum queue, the community tally, and steering a resolution to its
// recorded outcome.
//
// §7.18.1's intake rule, verbatim:
//
//	From a high-trust user on a trusted peer -- applied immediately.
//	From a new user or an untrusted peer -- held in a quorum queue until a
//	per-instance rule is satisfied (e.g. three trusted peers confirm).

package instance

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/queries"
)

// DefaultQuorum is the per-instance rule used when a receiver has not set one.
//
// §7.18.1's own example — "e.g. three trusted peers confirm" — and NOT a number
// this code invented. The "e.g." also means the spec does not fix it, which is
// why SetQuorumRule exists: a mesh where every receiver queues on the same number
// has not implemented the sentence "a per-instance rule".
const DefaultQuorum = 3

// Intake is which of §7.18.1's two intake paths a change arrived by.
type Intake string

const (
	// IntakeImmediate is "from a high-trust user on a trusted peer": applied
	// without queueing.
	IntakeImmediate Intake = "immediate"
	// IntakeQuorum is "from a new user or an untrusted peer": held until the
	// receiver's own rule is satisfied.
	IntakeQuorum Intake = "quorum"
)

// ErrChangeNotPending is returned when a transition is attempted from a state
// that does not allow it.
var ErrChangeNotPending = errors.New("instance: metadata change is not pending")

// MetadataChange is one recorded change and its recorded outcome.
type MetadataChange struct {
	ID                uuid.UUID
	OriginInstanceID  uuid.UUID
	OriginUserKey     string
	InstanceSignature string
	EntityType        string
	EntityID          uuid.UUID
	State             string
	// DivergedFrom is the change this one is retained alongside. Non-nil exactly
	// when State is 'forked' -- the schema enforces the biconditional, and a
	// forked row without one is the last-write-wins failure in the database's own
	// words.
	DivergedFrom *uuid.UUID
	CreatedAt    time.Time
}

// ChangeVote is one recorded community vote.
type ChangeVote struct {
	MetadataChangeID uuid.UUID
	VoterUserID      uuid.UUID
	// Side is 'keep' or 'discard', named from the VERSION's point of view.
	Side string
	// Weight is the voter's trust weight SNAPSHOTTED at cast time, so a dispute
	// already decided is not re-scored when policy changes.
	Weight float64
	Note   string
	CastAt time.Time
}

// Arbitration is one recorded steward decision.
type Arbitration struct {
	ID               uuid.UUID
	MetadataChangeID uuid.UUID
	StewardUserID    uuid.UUID
	// Outcome is 'keep' or 'discard'. There is no 'fork': forking is what the
	// ladder falls through TO, and letting a steward express it directly would
	// make the fourth pass reachable from the third.
	Outcome   string
	Rationale string
	DecidedAt time.Time
}

// Tally is the community vote, weighted and unweighted.
type Tally struct {
	KeepVotes       int64
	DiscardVotes    int64
	WeightedKeep    float64
	WeightedDiscard float64
}

// Decided reports whether the tally is decisive.
//
// Reported rather than computed at the call site, because the DECISIVE MARGIN is
// a policy number: a tally of 0.1 vs 0.09 is a different question from 1.0 vs
// 0.9, and a caller that invented its own margin would disagree with the ladder
// about whether a conflict was settled.
func (t Tally) Decided() bool {
	const margin = 0.01
	d := t.WeightedKeep - t.WeightedDiscard
	return d > margin || -d > margin
}

// CreateChange records an incoming change and queues it.
//
// intake is an ARGUMENT rather than something derived here. Deriving it would
// mean this function consults attestation policy and peer tiers to decide, and
// the decision would then have no name, no test, and no record of why — so
// "why was this applied without a quorum" would be unanswerable. The caller
// computes intake and this function records what it was told.
func (s *Service) CreateChange(ctx context.Context, origin uuid.UUID,
	originUserKey, instanceSignature, entityType string, entityID uuid.UUID,
	intake Intake) (*MetadataChange, error) {

	if intake != IntakeImmediate && intake != IntakeQuorum {
		return nil, fmt.Errorf("%w: intake %q is not one of immediate/quorum, and an "+
			"unclassified intake is not a safe default", ErrInvalidRelationship, intake)
	}
	if originUserKey == "" {
		return nil, fmt.Errorf("%w: 7.18.1 requires the change to be signed by the "+
			"originating user's reputation key, so there is no attestant without one",
			ErrInvalidRelationship)
	}
	if instanceSignature == "" {
		return nil, fmt.Errorf("%w: 7.18.1 requires the instance's signature as well; "+
			"a user signature alone has no instance accountable for the change",
			ErrInvalidRelationship)
	}

	row, err := s.queries.CreateMetadataChange(ctx, queries.CreateMetadataChangeParams{
		OriginInstanceID:  origin,
		OriginUserKey:     originUserKey,
		InstanceSignature: instanceSignature,
		EntityType:        entityType,
		EntityID:          entityID,
	})
	if err != nil {
		return nil, err
	}

	// §7.18.1's immediate path. The change is transitioned to 'applied' here
	// rather than merely not being queued, so an observer asking "was this
	// applied without a quorum, and by what route" has a row to read. A change
	// absent from the queue is indistinguishable from one never received.
	if intake == IntakeImmediate {
		return s.SetState(ctx, row.ID, "applied")
	}
	return rowToChangePtr(row)
}

// SetState transitions a change's state.
func (s *Service) SetState(ctx context.Context, id uuid.UUID, state string) (*MetadataChange, error) {
	row, err := s.queries.SetMetadataChangeState(ctx, queries.SetMetadataChangeStateParams{
		ID:    id,
		State: state,
	})
	if err != nil {
		return nil, err
	}
	return rowToChangePtr(row)
}

// Reject marks a change rejected, RETAINING the row: §7.18.1's resolution must
// be auditable, and deleting the change makes "what did instance A try to
// change, and what happened to it" unanswerable.
func (s *Service) Reject(ctx context.Context, id uuid.UUID) (*MetadataChange, error) {
	return s.SetState(ctx, id, "rejected")
}

// Confirm records one peer's confirmation of a change. Idempotent per
// (change, peer): §7.18.1 counts PEERS, so a retry must not move the count.
func (s *Service) Confirm(ctx context.Context, changeID, peer uuid.UUID) error {
	_, err := s.queries.AddQuorumConfirmation(ctx, queries.AddQuorumConfirmationParams{
		MetadataChangeID:     changeID,
		ConfirmingInstanceID: peer,
		Note:                 nil,
	})
	return err
}

// QuorumCount reports how many DISTINCT peers have confirmed.
func (s *Service) QuorumCount(ctx context.Context, changeID uuid.UUID) (int64, error) {
	return s.queries.CountQuorumConfirmations(ctx, changeID)
}

// QuorumReached reports whether the receiver's own rule is satisfied.
//
// receiver is an argument, not ambient: §7.18.1's rule is PER-INSTANCE, so
// "is the quorum reached" has no answer without knowing whose rule applies.
func (s *Service) QuorumReached(ctx context.Context, receiver, changeID uuid.UUID) (bool, error) {
	required, err := s.QuorumRequirement(ctx, receiver)
	if err != nil {
		return false, err
	}
	have, err := s.QuorumCount(ctx, changeID)
	if err != nil {
		return false, err
	}
	return have >= required, nil
}

// QuorumRequirement reads the receiver's rule, defaulting to §7.18.1's example.
//
// A missing rule is NOT an error and NOT zero. A receiver with no row has not
// said "no quorum"; it has not configured one, and the spec's own example is the
// documented default. Zero would mean a quorum satisfied by nobody — the queue
// that is not a queue — which the schema refuses and this must not produce.
func (s *Service) QuorumRequirement(ctx context.Context, receiver uuid.UUID) (int64, error) {
	row, err := s.queries.GetQuorumRule(ctx, receiver)
	if isNoRows(err) {
		return DefaultQuorum, nil
	}
	if err != nil {
		return 0, err
	}
	return int64(row.RequiredConfirmations), nil
}

// SetQuorumRule records this receiver's rule.
func (s *Service) SetQuorumRule(ctx context.Context, receiver uuid.UUID, required int) error {
	if required < 1 {
		return fmt.Errorf("%w: a quorum of %d is satisfied by nobody, so the change "+
			"is applied on arrival -- the queue would not be a queue",
			ErrInvalidRelationship, required)
	}
	_, err := s.queries.SetQuorumRule(ctx, queries.SetQuorumRuleParams{
		InstanceID:            receiver,
		RequiredConfirmations: required,
	})
	return err
}

// Vote records or revises one community vote, snapshotting the voter's weight.
func (s *Service) Vote(ctx context.Context, changeID, voter uuid.UUID,
	keep bool, weight float64, note string) (*ChangeVote, error) {

	// A vote's weight is a trust weight, so the bound attestation.go enforces
	// applies: a vote may not exceed 1, or a remote attestation could outweigh a
	// local user. Checked here so the caller gets the offending value back.
	if weight < 0 || weight > 1 {
		return nil, fmt.Errorf("%w: vote weight %v must be in [0,1]: a vote may "+
			"never outweigh local evidence", ErrInvalidRelationship, weight)
	}

	side := "discard"
	if keep {
		side = "keep"
	}
	row, err := s.queries.AddCommunityVote(ctx, queries.AddCommunityVoteParams{
		MetadataChangeID: changeID,
		VoterUserID:      voter,
		Side:             side,
		Weight:           weight,
		Note:             nullableString(note),
	})
	if err != nil {
		return nil, err
	}
	v := rowToVote(row)
	return &v, nil
}

// Tally reports the community vote, weighted and unweighted.
//
// Both are returned: the headcount is what a human reads, the weighted total is
// what §7.18.1's trust rule uses. A surface showing only the weighted number
// would make "three people said so" invisible; one showing only the headcount
// would be the headcount §7.17.2's weighting exists to avoid.
func (s *Service) Tally(ctx context.Context, changeID uuid.UUID) (*Tally, error) {
	row, err := s.queries.TallyCommunityVotes(ctx, changeID)
	if err != nil {
		return nil, err
	}
	// The weighted columns come back as interface{} because sqlc could not infer
	// the type through COALESCE(sum(...), 0). Converted here rather than with a
	// type assertion that could panic, because a panic in a tally is a denial of
	// the dispute-resolution path.
	t := &Tally{
		KeepVotes:    row.KeepVotes,
		DiscardVotes: row.DiscardVotes,
	}
	var err2 error
	if t.WeightedKeep, err2 = asFloat(row.WeightedKeep); err2 != nil {
		return nil, fmt.Errorf("tally for %s: weighted keep: %w", changeID, err2)
	}
	if t.WeightedDiscard, err2 = asFloat(row.WeightedDiscard); err2 != nil {
		return nil, fmt.Errorf("tally for %s: weighted discard: %w", changeID, err2)
	}
	return t, nil
}

// Arbitrate records a steward's decision — the THIRD ordered pass, stored as a
// row so the order stays auditable after the fact.
func (s *Service) Arbitrate(ctx context.Context, changeID, steward uuid.UUID,
	keepVersion bool, rationale string) (*Arbitration, error) {

	if rationale == "" {
		return nil, fmt.Errorf("%w: an arbitration nobody can explain is one nobody "+
			"can audit, and this is the DEAREST pass in the ladder",
			ErrInvalidRelationship)
	}
	outcome := "discard"
	if keepVersion {
		outcome = "keep"
	}
	row, err := s.queries.CreateStewardArbitration(ctx, queries.CreateStewardArbitrationParams{
		MetadataChangeID: changeID,
		StewardUserID:    steward,
		Outcome:          outcome,
		Rationale:        rationale,
	})
	if err != nil {
		return nil, err
	}
	a := rowToArbitration(row)
	return &a, nil
}

// LatestArbitration returns the most recent arbitration, which is the one that
// stands. Taking the first would freeze a decision a steward has since revised.
func (s *Service) LatestArbitration(ctx context.Context, changeID uuid.UUID) (*Arbitration, error) {
	row, err := s.queries.GetLatestStewardArbitration(ctx, changeID)
	if err != nil {
		return nil, err
	}
	a := rowToArbitration(row)
	return &a, nil
}

// Fork records a genuine divergence: BOTH changes become 'forked' and each points
// at the other.
//
// Called with the PAIR, never with one side. §7.18.1's fork is "both are kept and
// shown with a divergence marker"; a single-sided call would mark one row forked
// while the change it disagrees with stays 'applied', which is a fork with one
// side hidden — last-write-wins wearing a marker.
func (s *Service) Fork(ctx context.Context, one, other uuid.UUID) error {
	if one == other {
		return fmt.Errorf("%w: a change cannot diverge from itself", ErrInvalidRelationship)
	}
	if _, err := s.queries.MarkMetadataChangeDiverged(ctx, queries.MarkMetadataChangeDivergedParams{
		ID:           one,
		DivergedFrom: uuid.NullUUID{UUID: other, Valid: true},
	}); err != nil {
		return err
	}
	_, err := s.queries.MarkMetadataChangeDiverged(ctx, queries.MarkMetadataChangeDivergedParams{
		ID:           other,
		DivergedFrom: uuid.NullUUID{UUID: one, Valid: true},
	})
	return err
}

// ResolveConflict runs the ladder over the changes held for an entity, using the
// recorded votes and the latest arbitration, and PERSISTS the outcome.
//
// Two rules in the recording step matter as much as the ladder itself:
//
//   - A FORK is recorded as a fork, with BOTH rows marked. If the ladder's answer
//     is ambiguous, nothing here picks a winner.
//   - A RESOLVED conflict sets the winner 'applied' and the losers 'rejected',
//     with NO divergence marker — a resolved conflict has one version, and
//     retaining a loser unmarked would present it as an unresolved fork.
//
// The trust weight of each version is NOT derived here. It is per-receiver
// attestation state, and a version with no attested trust weighs 0 — the
// fail-closed reading, not a silent 1.
func (s *Service) ResolveConflict(ctx context.Context, entityType string,
	entityID uuid.UUID, weights map[uuid.UUID]float64) (*Resolution, error) {

	rows, err := s.queries.ListMetadataChangesForEntity(ctx, queries.ListMetadataChangesForEntityParams{
		EntityType: entityType,
		EntityID:   entityID,
	})
	if err != nil {
		return nil, err
	}
	versions := make([]Version, 0, len(rows))
	for _, r := range rows {
		c, err := rowToChange(r)
		if err != nil {
			return nil, err
		}
		versions = append(versions, Version{
			ChangeID:            c.ID,
			OriginatingInstance: c.OriginInstanceID,
			EntityType:          c.EntityType,
			EntityID:            c.EntityID,
			OriginatedAt:        c.CreatedAt,
			TrustWeight:         weights[c.ID],
		})
	}

	votes, err := s.ladderVotes(ctx, rows)
	if err != nil {
		return nil, err
	}
	arb, err := s.ladderArbitration(ctx, rows)
	if err != nil {
		return nil, err
	}

	res := ResolveConflict(versions, votes, arb)

	// Persist the outcome.
	switch {
	case res.Stage == StageFork && len(res.Falses) >= 2:
		// Both sides marked. §7.18.1's legitimate, permanent outcome.
		for i := 0; i < len(res.Falses); i++ {
			partner := res.Falses[(i+1)%len(res.Falses)].ChangeID
			if _, err := s.queries.MarkMetadataChangeDiverged(ctx, queries.MarkMetadataChangeDivergedParams{
				ID:           res.Falses[i].ChangeID,
				DivergedFrom: uuid.NullUUID{UUID: partner, Valid: true},
			}); err != nil {
				return nil, err
			}
		}
	case res.Winner != nil:
		// Winner is a *Version, so the change id is .ChangeID -- the winner is
		// carried with its instance and timestamp, not as a bare id.
		winnerID := res.Winner.ChangeID
		if _, err := s.queries.SetMetadataChangeState(ctx, queries.SetMetadataChangeStateParams{
			ID:    winnerID,
			State: "applied",
		}); err != nil {
			return nil, err
		}
		for _, v := range versions {
			if v.ChangeID == winnerID {
				continue
			}
			if _, err := s.queries.SetMetadataChangeState(ctx, queries.SetMetadataChangeStateParams{
				ID:    v.ChangeID,
				State: "rejected",
			}); err != nil {
				return nil, err
			}
		}
	}
	// A unanimous result (fewer than two versions) has no winner and nothing to
	// mark: there is no conflict, so no state transition is recorded. Transitioning
	// here would claim a resolution that did not happen.
	return &res, nil
}

// ladderVotes reads the recorded votes into the ladder's input shape.
func (s *Service) ladderVotes(ctx context.Context, rows []queries.MetadataChange) ([]LadderVote, error) {
	var out []LadderVote
	for _, r := range rows {
		vs, err := s.queries.ListCommunityVotes(ctx, r.ID)
		if err != nil {
			return nil, err
		}
		for _, v := range vs {
			lv := LadderVote{
				VoterUserID: v.VoterUserID,
				Keep:        v.Side == "keep",
			}
			lv.Weight = v.Weight
			out = append(out, lv)
		}
	}
	return out, nil
}

// ladderArbitration reads the LATEST arbitration into the ladder's input shape.
//
// Only consulted once the ladder has reached pass 3, by which point the vote and
// recency passes have both failed to decide. Read here rather than passed in so
// the ladder cannot be handed a stale arbitration from an earlier dispute.
func (s *Service) ladderArbitration(ctx context.Context, rows []queries.MetadataChange) (*LadderArbitration, error) {
	for _, r := range rows {
		row, err := s.queries.GetLatestStewardArbitration(ctx, r.ID)
		if isNoRows(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return &LadderArbitration{
			StewardUserID: row.StewardUserID,
			KeepVersion:   row.Outcome == "keep",
			Rationale:     row.Rationale,
		}, nil
	}
	return nil, nil
}

// asFloat converts a sqlc interface{} column to a float, without panicking.
func asFloat(v any) (float64, error) {
	switch n := v.(type) {
	case float64:
		return n, nil
	case float32:
		return float64(n), nil
	case int64:
		return float64(n), nil
	case int:
		return float64(n), nil
	case nil:
		// A NULL where a number was expected is 0, not a crash: COALESCE should
		// prevent it, and if the column ever stops being COALESCE'd the tally
		// should read as empty rather than take the dispute path down.
		return 0, nil
	}
	return 0, fmt.Errorf("tally column has unexpected type %T", v)
}

// rowToChangePtr converts a generated row.
func rowToChangePtr(r queries.MetadataChange) (*MetadataChange, error) {
	c, err := rowToChange(r)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// rowToChange converts a generated row.
func rowToChange(r queries.MetadataChange) (MetadataChange, error) {
	c := MetadataChange{
		ID:                r.ID,
		OriginInstanceID:  r.OriginInstanceID,
		OriginUserKey:     r.OriginUserKey,
		InstanceSignature: r.InstanceSignature,
		EntityType:        r.EntityType,
		EntityID:          r.EntityID,
		State:             r.State,
		CreatedAt:         r.CreatedAt.Time,
	}
	if r.DivergedFrom.Valid {
		d := r.DivergedFrom.UUID
		c.DivergedFrom = &d
	}
	return c, nil
}

// rowToVote converts a generated vote row.
func rowToVote(r queries.MetadataChangeVote) ChangeVote {
	v := ChangeVote{
		MetadataChangeID: r.MetadataChangeID,
		VoterUserID:      r.VoterUserID,
		Side:             r.Side,
		Weight:           r.Weight,
		CastAt:           r.CastAt.Time,
	}
	if r.Note != nil {
		v.Note = *r.Note
	}
	return v
}

// rowToArbitration converts a generated arbitration row.
func rowToArbitration(r queries.StewardArbitration) Arbitration {
	return Arbitration{
		ID:               r.ID,
		MetadataChangeID: r.MetadataChangeID,
		StewardUserID:    r.StewardUserID,
		Outcome:          r.Outcome,
		Rationale:        r.Rationale,
		DecidedAt:        r.DecidedAt.Time,
	}
}

// nullableString maps "" to SQL NULL, so an absent note is absent rather than
// stored as an empty string nobody can tell apart from "no note given".
func nullableString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
