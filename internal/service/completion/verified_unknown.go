package completion

// Verified-unknown overlay. Phase 3a (SPEC §7.24.1).

import (
	"time"

	"github.com/gofrs/uuid"
)

//
// # Why this is a separate function and not a line in Score()
//
// Score() takes `present map[Field]bool`, and the tempting implementation is to
// fetch the assertions and write `present[field] = true` for each one. That is wrong,
// and it is wrong in the way that destroys §7.24.1's actual content:
//
//	"not publicly knowable" and "nobody has looked yet" are different facts, and the
//	second must stay farmable.
//
// Folded into `present`, an assertion named `not_yet_looked` marks the field present
// and the gap disappears — the honest "still open" state becomes indistinguishable
// from "there is nothing to find", which is precisely the thing §7.24.1 was adopted to
// stop. The reason code has to survive all the way to the arithmetic.
//
// # What a suppression is and is not
//
// A suppression is NOT "this field is now complete". The field is still missing, and
// `Result.Missing` still lists it — a curator looking at the entity must still see
// what is unknown. What changes is that the field stops counting against the
// denominator, which is what lets an entity with an unknowable studio reach 100%.
//
// So a result carries two lists, and callers that render "what is missing" must use
// Missing, not Unsuppressed. Conflating them is the bug this shape prevents.

// ReasonCode is why a field was asserted unknown. Phase 3a (SPEC §7.24.1).
//
// The two values are NOT interchangeable, and the pair is load-bearing in both
// directions:
//
//   - ReasonNotPubliclyKnowable suppresses the gap. The fact does not exist to be
//     found, so keeping the entity below 100% forever would be a lie.
//   - ReasonNotYetLooked does NOT suppress, and does not need to. It records that
//     nobody has checked, which is the honest "still open" state — and it is where
//     the XP farm stays available, because there is real work left to do.
type ReasonCode string

const (
	// ReasonNotPubliclyKnowable means the fact does not exist to be found.
	ReasonNotPubliclyKnowable ReasonCode = "not_publicly_knowable"
	// ReasonNotYetLooked means nobody has checked yet. The gap stands.
	ReasonNotYetLooked ReasonCode = "not_yet_looked"
)

// Suppresses reports whether an assertion with this reason removes the field from
// the denominator.
//
// A method rather than a map lookup at the call sites, because the question "does
// this reason suppress?" is asked in the scoring loop, in the quest builder and in the
// API layer. A map consulted in three places is three places to forget, and forgetting
// one reintroduces exactly the collapse this file exists to prevent.
func (r ReasonCode) Suppresses() bool {
	return r == ReasonNotPubliclyKnowable
}

// Known reports whether the reason code is one this build understands.
//
// An unrecognised code suppresses NOTHING. That is the safe default in the direction
// that matters: a code this binary has never heard of is more likely to be a new kind
// of "nobody has looked" than a new kind of "there is nothing there", and treating it
// as a suppression would silently mark unanswerable work as complete.
func (r ReasonCode) Known() bool {
	return r == ReasonNotPubliclyKnowable || r == ReasonNotYetLooked
}

// Verification is one live assertion about one field of one entity.
type Verification struct {
	Field  Field
	Reason ReasonCode
	// AssertedBy and AssertedAt are carried but not used for scoring. They are on the
	// struct because the API returns them and a UI that shows "confirmed unknown by
	// <who>, <when>" is the difference between an assertion and a rumour.
	//
	// time.Time rather than the row's pgtype.Timestamptz, following the house rule
	// that a domain type carries a Go type and the pgtype stops at the queries
	// boundary. A zero AssertedAt means "no timestamp", which for an assertion is a
	// bug upstream rather than a case to render.
	AssertedBy uuid.UUID
	AssertedAt time.Time
}

// overlay is the scoring input: which fields are asserted unknown, and why.
type overlay map[Field]ReasonCode

// ResultFromScore adds verified-unknown suppressions to a scored result.
//
// PURE: it takes the already-computed Result and the live assertions, and returns a
// new Result. It reads no database and calls nothing, so Gate 2 -- the observation that
// `not_publicly_knowable` removes a gap and `not_yet_looked` does not -- is testable
// with hand-written fixtures and no integration harness at all.
//
// Denominator arithmetic: a suppressed field's weight leaves Total, and its value is
// neither added to Earned nor listed in Missing's suppressed half. That is what "leaves
// the missing list" means numerically -- the entity's earned weight is unchanged, so
// the score RISES rather than being recomputed against a smaller total with the same
// numerator.
//
// Total can reach 0 if every scored field is suppressed. That is the correct answer
// (an entity whose every gap is unknowable IS complete) and percent() already returns
// 100 for it.
func ResultFromScore(base Result, assertions []Verification) Result {
	live := overlay{}
	for _, a := range assertions {
		// A field with two live assertions cannot happen -- the schema's unique index
		// is on (entity_type, entity_id, field) -- but this function is also called
		// with fixtures, and a map's last-write-wins would make a fixture's result
		// depend on slice order. First assertion wins, which matches the unique index
		// and is at least deterministic.
		if _, seen := live[a.Field]; seen {
			continue
		}
		// Suppresses() alone decides. An unknown code returns false from it, so an
		// explicit Known() check here was unreachable: mutation V4 removed it and the
		// suite stayed green. A probe over every candidate string confirmed no
		// divergence -- nothing suppresses without being known -- so the guard was
		// dead code rather than a missing test. Removing it; the property it was
		// documenting is a test now (TestSuppressesImpliesKnown).
		if !a.Reason.Suppresses() {
			continue
		}
		live[a.Field] = a.Reason
	}
	if len(live) == 0 {
		// Return the base value rather than a copy of it, so a caller comparing with
		// == sees no difference when nothing was suppressed.
		return base
	}

	out := base
	out.Missing = make([]Field, 0, len(base.Missing))
	// Unsuppressed is the subset of Missing that stays farmable. Kept as its own field
	// rather than computed by the caller, because "missing" and "missing-and-still-
	// actionable" are the two questions a quest builder asks and they now differ.
	out.Unsuppressed = make([]Field, 0, len(base.Missing))

	suppressedWeight := 0
	for _, f := range base.Missing {
		if _, isSuppressed := live[f]; isSuppressed {
			suppressedWeight += weightOf(base.EntityType, f)
			continue
		}
		out.Missing = append(out.Missing, f)
		out.Unsuppressed = append(out.Unsuppressed, f)
	}

	out.Total -= suppressedWeight
	out.Score = percent(out.Earned, out.Total)
	return out
}

// weightOf is the weight of one field for one entity type.
//
// Zero for a field the type does not score, and zero for an unknown type. Both are
// safe: subtracting a weight the base Total never counted would push Total negative,
// and the field only appears in Missing if the base scored it, so a zero here means
// "already not counted".
func weightOf(entityType EntityType, f Field) int {
	w, err := WeightFor(entityType, f)
	if err != nil {
		return 0
	}
	return w
}
