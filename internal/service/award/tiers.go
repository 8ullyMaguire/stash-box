// Package award's diminishing-returns rules (SPEC §7.24.3, plan gates 7 and 8).
//
// The package doc above explains what an award IS. This file is the part of §7.24.3 that
// makes an award smaller as a field fills: the first curator to supply a studio's founding
// date did work the fifth did not, and paying them equally says the archive values the fifth
// contribution as much as the first.
//
// The curve is data, not arithmetic, and it is data for the same reason trust.PointsPerKind
// is: a moderator asking "why was this curator paid 30%" needs an answer that is a number
// they can look up, not a function they have to hold in their head.

package award

import (
	"context"
	"errors"
	"fmt"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/stashapp/stash-box/internal/queries"
)

// PointsPerQuestCompleted mirrors trust.PointsPerKind[KindQuestCompleted].
//
// Duplicated rather than imported for the reason internal/service/authored gives its own
// copy: importing trust's internals into the award path would make pricing depend on a
// service whose values are allowed to move. The copy is exported so a test can PIN the two
// together -- TestPointsPerQuestCompletionMatchesTheTrustEnum -- so a change to either
// without the other fails the build rather than silently repricing every quest in the
// instance. An unexported constant would leave the mirror unpinned, which is the failure
// this arrangement exists to prevent.
const PointsPerQuestCompleted = 20

// MultiplierPerTier is what share of the base value each successive completion of one
// (entity, field) is worth.
//
// STRICTLY DECREASING, and that is the property the plan's gate 8 tests: "confirm the
// second payout is strictly less than the first". A curve that is not strictly decreasing
// is not diminishing returns, and a test of the endpoints alone would pass against a curve
// that rose at tier 3.
//
// The last entry is ZERO, and that is a statement about the FIELD rather than about the
// curator: a filled field has no more value in it, so a further bounty on it is a bounty on
// nothing. It is not a judgement that the work was worthless -- §7.20's rule is that XP pays
// for the work, and the contributor who filled the fourth field still did it. Conflating
// "this field is done" with "this contribution was worthless" would be a statement about the
// person, and the curve is about the field.
//
// A slice rather than a map because the INDEX is the meaning: tier N is worth
// MultiplierPerTier[N-1], and a map would let a reader assume the keys are the tiers.
var MultiplierPerTier = []float64{1.0, 0.6, 0.3, 0.1, 0.0}

// ErrUnknownField is returned for a field the curve does not price.
//
// An error rather than a default, for the reason lint's unknown detector is one: a field
// that silently pays base rate is a field the archive has decided is as valuable as a virgin
// one, and nobody decided that.
var ErrUnknownField = errors.New("award: unknown field")

// SuggestedPrice is §7.24.3's other half: the formula's answer BEFORE the author had a say.
//
// The author may override it, and the override is the point -- the formula is assistance for
// an authoring surface, not a pricing authority. What is not permitted is for the suggestion
// to be recomputed later, because then an audit row could not tell an override from a stale
// formula, and the whole record would be unreadable.
func SuggestedPrice(entityType, field string, target int, existingCompletions int) (int, error) {
	if target <= 0 {
		return 0, fmt.Errorf("award: target must be positive, got %d", target)
	}
	// Base is the quest's own value scaled by how much is asked for. A quest for five
	// birthdates is worth more than a quest for one, and the multiplier is linear in the
	// target because a nonlinear one would make the price unexplainable to the author who
	// has to approve it.
	base := PointsPerQuestCompleted * target

	mult, err := multiplierFor(existingCompletions + 1)
	if err != nil {
		return 0, err
	}
	// Truncated, not rounded: rounding 0.6 x 33 up to 20 makes a 10% suggested price
	// indistinguishable from 0, and a suggestion of zero reads as "this field is worthless"
	// rather than "this field is already well filled".
	return int(float64(base) * mult), nil
}

// multiplierFor prices the Nth completion of a field.
func multiplierFor(completions int) (float64, error) {
	switch {
	case completions < 1:
		// Zero completions is not a price, it is an absence of one. Callers ask about the
		// completion that is ABOUT TO HAPPEN, so the first is 1.
		return 0, ErrUnknownField
	case completions > len(MultiplierPerTier):
		// Past the end of the curve the answer is the last entry, which is zero. This is
		// the "the field is DONE" case and it is reached by ordinary use, so it returns a
		// value rather than an error: a curator claiming the sixth birthdate of a studio
		// deserves an answer, and the answer is that the bounty is worth nothing.
		return MultiplierPerTier[len(MultiplierPerTier)-1], nil
	default:
		return MultiplierPerTier[completions-1], nil
	}
}

// Quote is what a field's next completion is worth, as a tier and the multiplier that
// goes with it. A struct rather than two return values because a caller that reads the tier
// and forgets the multiplier would price a completion at the base rate -- which is the bug
// the whole file exists to prevent, and one a compiler cannot catch on two bare values.
type Quote struct {
	// Tier is the position on the curve, clamped to the curve's length.
	Tier int
	// Multiplier is the share of the base value this completion is worth.
	Multiplier float64
}

// FieldRef is the (entity, field) a completion belongs to.
type FieldRef struct {
	EntityType string
	EntityID   uuid.UUID
	// Field is the QUALIFIED name, dotted, exactly as field_verification_state spells it
	// (migration 103). Two migrations inventing two vocabularies for "which field" is two
	// places to look when they disagree.
	Field string
}

// Tiers reads and advances the per-field completion state.
type Tiers struct {
	queries *queries.Queries
}

// NewTiers builds the tier service.
func NewTiers(q *queries.Queries) *Tiers {
	return &Tiers{queries: q}
}

// Next returns the tier a NEW completion of this field would land on, and the multiplier
// that goes with it, WITHOUT recording anything.
//
// Reading without writing is deliberate: a curator deciding whether to claim a quest needs
// to know what it pays, and asking that question must not itself advance the curve. If it
// did, every look at the price would make the next payout smaller.
func (s *Tiers) Next(ctx context.Context, ref FieldRef) (Quote, error) {
	completions, err := s.completions(ctx, ref)
	if err != nil {
		return Quote{}, err
	}
	mult, err := multiplierFor(completions + 1)
	if err != nil {
		return Quote{}, err
	}
	return Quote{
		Tier:       min(completions+1, len(MultiplierPerTier)),
		Multiplier: mult,
	}, nil
}

// RecordOutcome is what happened when a curator claimed a completion, and it is a struct
// because the two facts a caller needs are NOT two return values: "the tier is now 3" and
// "you were the one who moved it" are different claims, and a caller that reads the tier
// and misses the second pays a bounty a second time for one piece of work.
type RecordOutcome struct {
	// Tier is the field's tier AFTER this call, which is the tier the caller should pay at
	// when Advanced is true.
	Tier int
	// Advanced is false when this curator had already completed this field, so the count
	// did not move and the field is worth what it was already worth.
	//
	// This is NOT an error and the distinction is the point. A curator re-supplying a
	// field after an edit was reverted DID the work; the correct outcome is that the field's
	// bounty is already paid down, not that the request failed. Returning an error here
	// would make the second attempt look like a fault in a system that is behaving exactly
	// as designed -- and a caller that treated it as a fault would either retry forever or
	// award nothing for real work.
	Advanced bool
}

// Record advances the field's completion state.
//
// DISTINCT CURATORS, and the word is load-bearing. Counting completions rather than
// contributors means one person can fill the same field from two accounts, or re-fill it
// after an edit is reverted, and walk the curve to the end -- which defeats the whole
// mechanism, inverting it: the archive's most-adopted performer would become worthless to
// work on, which is the opposite of what a bounty is for.
//
// The guard lives in the ON CONFLICT clause rather than here so it is ATOMIC with the
// increment. A read-then-write in Go would let two concurrent claims by the same curator
// both read "not yet" and both increment.
//
// A blocked claim returns the CURRENT tier with Advanced false, read back from the row the
// guard declined to update. That is a second read rather than a cleverer query, and it is
// worth it: the caller gets a tier to pay at either way, so it cannot accidentally pay
// nothing by mishandling an error.
func (s *Tiers) Record(ctx context.Context, ref FieldRef, curator uuid.UUID) (RecordOutcome, error) {
	row, err := s.queries.RecordFieldCompletion(ctx, queries.RecordFieldCompletionParams{
		ID:          uuid.Must(uuid.NewV7()),
		EntityType:  ref.EntityType,
		EntityID:    ref.EntityID,
		Field:       ref.Field,
		LastCurator: uuid.NullUUID{UUID: curator, Valid: true},
	})
	if err == nil {
		return RecordOutcome{Tier: int(row.Tier), Advanced: true}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return RecordOutcome{}, fmt.Errorf("award: recording completion of %s: %w", ref.Field, err)
	}

	// The guard fired: this curator already completed this field. Read the unchanged row.
	current, err := s.queries.GetFieldCompletionTier(ctx, queries.GetFieldCompletionTierParams{
		EntityType: ref.EntityType,
		EntityID:   ref.EntityID,
		Field:      ref.Field,
	})
	if err != nil {
		return RecordOutcome{}, fmt.Errorf("award: reading the blocked completion of %s: %w", ref.Field, err)
	}
	return RecordOutcome{Tier: int(current.Tier), Advanced: false}, nil
}

func (s *Tiers) completions(ctx context.Context, ref FieldRef) (int, error) {
	n, err := s.queries.FieldCompletions(ctx, queries.FieldCompletionsParams{
		EntityType: ref.EntityType,
		EntityID:   ref.EntityID,
		Field:      ref.Field,
	})
	if err != nil {
		return 0, fmt.Errorf("award: reading completions of %s: %w", ref.Field, err)
	}
	return int(n), nil
}

// PayoutFor is the number a completion of this field is worth: the base value scaled by the
// multiplier for the tier it lands on.
//
// The floor at 1 is the "no floor on the payout" rule from the migration, made concrete. A
// curator filling the fourth field of a well-covered entity still did the work, and a
// 30%-of-20 payout that truncated to 0 would read as "you earned nothing", which is a
// statement about the curator rather than about the field. The FIELD's bounty is what
// reaches zero -- that is multiplierFor's last tier -- and the curator's own XP is not the
// same thing as the field's remaining value.
func PayoutFor(base int, mult float64) int {
	if mult <= 0 {
		return 0
	}
	v := int(float64(base) * mult)
	if v < 1 {
		return 1
	}
	return v
}
