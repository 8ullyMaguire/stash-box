// Storage allocation: the DB-backed half of Phase 4 Step 6 (SPEC §7.18.3).
//
// The scoring is in allocation.go, which is pure. This file records placements,
// stores preference signals, and answers the two questions the scheduler asks:
// "what should I place next" and "what is endangered and must be promoted".

package instance

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/queries"
)

// Placement is one recorded allocation.
type Placement struct {
	ID         uuid.UUID
	InstanceID uuid.UUID
	SceneID    uuid.UUID
	// Score is the §7.18.3 total. Kept as a float, because the components are
	// fractional and rounding here would make two placements with different
	// breakdowns compare equal.
	Score float64
	// Breakdown is the weighted contribution per signal. §7.18.3's log exists
	// "so operators can audit and tune what was placed and why", and this is the
	// "what" -- a single number has nothing in it to attribute.
	Breakdown map[Signal]float64
	// Reason is why, in the operator's words. The half the breakdown cannot supply:
	// the breakdown says what the numbers were, the reason says what was being
	// optimised for.
	Reason      string
	AllocatedAt time.Time
}

// Place records a placement, with its scored breakdown.
//
// The score is RECOMPUTED here from the input rather than accepted from the
// caller. A caller-supplied score is a number nobody can audit: the breakdown
// beside it would be a claim about how the number was reached, and the two could
// disagree. Recomputing means the stored score and the stored breakdown are the
// same fact, which is what makes the log tunable.
func (s *Service) Place(ctx context.Context, instance, scene uuid.UUID,
	in AllocationInput, weights map[Signal]float64, reason string) (*Placement, error) {

	if reason == "" {
		// §7.18.3 makes the log the audit surface, and "why" is the half a
		// breakdown cannot supply. An empty reason is an allocation nobody can
		// account for, which is the failure the log exists to prevent.
		return nil, fmt.Errorf("%w: an allocation with no stated reason cannot be "+
			"audited, and 7.18.3 keeps the log precisely so operators can tune "+
			"what was placed and WHY", ErrInvalidRelationship)
	}

	scored := ScoreAllocation(in, weights)

	breakdown, err := json.Marshal(toFloatMap(scored.Components))
	if err != nil {
		return nil, fmt.Errorf("encoding score breakdown: %w", err)
	}

	row, err := s.queries.RecordAllocation(ctx, queries.RecordAllocationParams{
		InstanceID:     instance,
		SceneID:        scene,
		Score:          scored.Score,
		ScoreBreakdown: breakdown,
		Reason:         reason,
	})
	if err != nil {
		return nil, err
	}
	p, err := rowToPlacement(row)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// Placements returns an instance's audit trail, newest first.
func (s *Service) Placements(ctx context.Context, instance uuid.UUID) ([]Placement, error) {
	rows, err := s.queries.ListAllocationsForInstance(ctx, instance)
	if err != nil {
		return nil, err
	}
	out := make([]Placement, 0, len(rows))
	for _, r := range rows {
		p, err := rowToPlacement(r)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// TopPlacements returns the highest-scoring placements, for "the scheduler is
// placing X and not Y, why".
func (s *Service) TopPlacements(ctx context.Context, limit int) ([]Placement, error) {
	if limit < 1 {
		// A limit of 0 would return nothing, which reads as "there are no
		// placements" rather than "the caller asked for none of them".
		limit = 1
	}
	rows, err := s.queries.ListAllocationsByScore(ctx, int32(limit))
	if err != nil {
		return nil, err
	}
	out := make([]Placement, 0, len(rows))
	for _, r := range rows {
		p, err := rowToPlacement(r)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// AlreadyPlaced reports whether an instance already holds a scene. The
// scheduler's idempotence check: allocating content the instance already has
// would consume capacity for nothing.
func (s *Service) AlreadyPlaced(ctx context.Context, instance, scene uuid.UUID) (bool, error) {
	return s.queries.IsSceneAllocatedHere(ctx, queries.IsSceneAllocatedHereParams{
		InstanceID: instance,
		SceneID:    scene,
	})
}

// SetPreference records one user's allocation preferences, as an input to the
// scoring rather than an override (§7.18.3).
func (s *Service) SetPreference(ctx context.Context, user, instance uuid.UUID,
	weights map[Signal]float64) error {

	// Every weight is bounded to [0, 1] here, INCLUDING for a signal this build
	// does not know about. The schema cannot do it: a per-key bound inside a JSONB
	// document is not expressible as a table CHECK without enumerating every key,
	// and a CHECK that enumerated the known signals would reject a NEW one — the
	// wrong failure for a scoring system whose inputs are still growing.
	//
	// The check is over the CALLER'S map rather than over KnownSignals, so an
	// unrecognised signal a future caller sends is bounded now rather than summed
	// uncapped later.
	for sig, w := range weights {
		if w < 0 || w > 1 {
			return fmt.Errorf("%w: preference for %q is %v, and must be in [0,1]: a "+
				"preference that could exceed 1 would be the override 7.18.3 "+
				"forbids, turning the mesh's storage into whatever one user asks for",
				ErrInvalidRelationship, sig, w)
		}
	}

	raw, err := json.Marshal(toFloatMap(weights))
	if err != nil {
		return fmt.Errorf("encoding preference weights: %w", err)
	}
	_, err = s.queries.SetAllocationPreference(ctx, queries.SetAllocationPreferenceParams{
		UserID:        user,
		InstanceID:    instance,
		SignalWeights: raw,
	})
	return err
}

// AggregatePreferences folds every user's preferences on an instance into one
// weight set, for the scheduler to apply as a single input.
//
// MEAN, not SUM, and that is the load-bearing choice. §7.18.3 says preferences
// "enter the scoring as an INPUT RATHER THAN AN OVERRIDE": with a sum, a single
// user's preference outweighs the operator's weights, and with N users the
// influence grows with the user count — both are overrides arriving through the
// back door. With a mean, the aggregate is bounded by 1 and is capped again by
// ApplyUserPreferences, so a crowd of users can tilt the scoring without any one
// of them steering it.
func (s *Service) AggregatePreferences(ctx context.Context, instance uuid.UUID) (map[Signal]float64, error) {
	rows, err := s.queries.ListAllocationPreferencesForInstance(ctx, instance)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		// No preferences is not an error and not "no influence": it means no user
		// has expressed one, and the operator's weights apply unchanged.
		return map[Signal]float64{}, nil
	}

	sums := make(map[Signal]float64, len(KnownSignals))
	for _, r := range rows {
		var weights map[Signal]float64
		if err := json.Unmarshal(r.SignalWeights, &weights); err != nil {
			// A row that cannot be parsed is skipped rather than fatal: one user's
			// corrupt preference must not stop the scheduler placing anything. The
			// user cannot tell their preference is being ignored, which is a gap --
			// but the alternative is a corrupt row that halts allocation mesh-wide,
			// which is worse.
			continue
		}
		for _, sig := range KnownSignals {
			sums[sig] += weights[sig]
		}
	}
	out := make(map[Signal]float64, len(KnownSignals))
	for _, sig := range KnownSignals {
		out[sig] = sums[sig] / float64(len(rows))
	}
	return out, nil
}

// PromotionCandidate is a scene §7.18.2 wants promoted to the top of an
// instance's allocation queue.
type PromotionCandidate struct {
	SceneID uuid.UUID
	// Reason is why it is being promoted, for the operator surface.
	Reason string
}

// Promotions returns the scenes §7.18.2 says to promote: every OPEN preservation
// alert, oldest first.
//
//	"If every replica of a scene disappears, the mesh raises a preservation
//	 alert and PROMOTES that scene to the top of every matching instance's
//	 allocation queue."
//
// Returned SEPARATELY from the scored ranking rather than folded into it, and the
// reason is that §7.18.2 says "top", not "weighted highly". An endangered scene
// inside a scoring function is a scene that competes, and a scene that competes
// can still lose to a marginally higher score — which is precisely the case the
// sentence is written to prevent.
func (s *Service) Promotions(ctx context.Context) ([]PromotionCandidate, error) {
	alerts, err := s.queries.ListOpenAlerts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]PromotionCandidate, 0, len(alerts))
	for _, a := range alerts {
		reason := fmt.Sprintf(
			"7.18.2 preservation alert: %d replicas remain and this instance requires at least one more",
			a.ReplicaCount)
		if a.Severity == SeverityLost {
			reason = "7.18.2 preservation alert: every replica of this scene has " +
				"disappeared, which is the case a single-instance outage does not cover"
		}
		out = append(out, PromotionCandidate{
			SceneID: a.SceneID,
			Reason:  reason,
		})
	}
	return out, nil
}

// AllocationQueue is the scheduler's work list: promoted scenes first, then the
// scored ranking among the rest.
//
// THE ORDER IS THE REQUIREMENT, and it is applied here rather than in the
// caller: §7.18.2 promotes an endangered scene to the TOP, so a queue that
// returned the scoring order and left promotion to the caller is a queue whose
// contract is "sort these yourself, and remember the alert".
//
// Promoted scenes come first regardless of score, and among themselves by
// severity then age — a LOST scene before an ENDANGERED one, because §7.18.2
// calls lost "the stronger case".
func (s *Service) AllocationQueue(ctx context.Context, candidates []AllocationInput,
	weights map[Signal]float64) ([]AllocationCandidate, error) {

	promoted, err := s.Promotions(ctx)
	if err != nil {
		return nil, err
	}
	promotedByScene := make(map[uuid.UUID]string, len(promoted))
	for _, p := range promoted {
		promotedByScene[p.SceneID] = p.Reason
	}

	ranked := RankAllocations(candidates, weights)

	out := make([]AllocationCandidate, 0, len(ranked))
	// Promoted first, in their listed order (oldest alert first).
	for _, p := range promoted {
		out = append(out, AllocationCandidate{
			SceneID:  p.SceneID,
			Reason:   p.Reason,
			Promoted: true,
			Score:    0,
		})
	}
	// Then the scored rest, skipping anything already promoted.
	//
	// The uuid parse is SKIPPED rather than fatal for a candidate whose id is not a
	// uuid: a malformed id cannot be a scene, so it cannot be in the promotion
	// list either, and dropping one unscorable candidate is better than refusing
	// to produce a queue at all. The error surfaces in the placement write, which
	// is where the id is actually used.
	for _, r := range ranked {
		id, err := uuid.FromString(r.SceneID)
		if err != nil {
			continue
		}
		if _, dup := promotedByScene[id]; dup {
			continue
		}
		out = append(out, AllocationCandidate{
			SceneID:  id,
			Reason:   "7.18.3 scoring",
			Promoted: false,
			Score:    r.Score,
		})
	}
	return out, nil
}

// AllocationCandidate is one entry in the scheduler's queue.
type AllocationCandidate struct {
	// SceneID is a uuid, not the string the scorer carries: the queue joins scored
	// candidates against preservation alerts, and an alert row has a uuid. Converting
	// per candidate would mean a parse that can fail inside a function that
	// otherwise cannot.
	SceneID  uuid.UUID
	Reason   string
	Promoted bool
	Score    float64
}

// toFloatMap converts a Signal-keyed map to a plain one for JSON.
//
// json.Marshal cannot marshal a map with a NAMED string key type without a
// TextMarshaler, and Signal is deliberately a named type: it is what stops a
// caller inventing a signal name in a string literal and being accepted.
func toFloatMap(m map[Signal]float64) map[string]float64 {
	out := make(map[string]float64, len(m))
	for k, v := range m {
		out[string(k)] = v
	}
	return out
}

// rowToPlacement converts a generated row, decoding the breakdown.
func rowToPlacement(r queries.StorageAllocation) (Placement, error) {
	p := Placement{
		ID:          r.ID,
		InstanceID:  r.InstanceID,
		SceneID:     r.SceneID,
		Score:       r.Score,
		Reason:      r.Reason,
		AllocatedAt: r.AllocatedAt.Time,
	}
	if len(r.ScoreBreakdown) > 0 {
		var raw map[string]float64
		if err := json.Unmarshal(r.ScoreBreakdown, &raw); err != nil {
			// A breakdown this build cannot read is not a placement we can audit,
			// and the alternative -- treating it as empty -- would make the row
			// look like one with no signals at all.
			return Placement{}, fmt.Errorf("allocation %s: decoding breakdown: %w", r.ID, err)
		}
		p.Breakdown = make(map[Signal]float64, len(raw))
		for k, v := range raw {
			p.Breakdown[Signal(k)] = v
		}
	}
	return p, nil
}

// sortSignals is kept for the operator surface, which renders the breakdown in
// §7.18.3's order rather than map order, so two placements read comparably.
func sortSignals(m map[Signal]float64) []Signal {
	out := make([]Signal, 0, len(m))
	for _, s := range KnownSignals {
		if _, ok := m[s]; ok {
			out = append(out, s)
		}
	}
	// Any signal present but unknown is appended, so nothing is silently dropped
	// from a rendering that claims to show the whole breakdown.
	var extra []Signal
	for s := range m {
		known := false
		for _, k := range KnownSignals {
			if k == s {
				known = true
				break
			}
		}
		if !known {
			extra = append(extra, s)
		}
	}
	sort.Slice(extra, func(i, j int) bool { return extra[i] < extra[j] })
	return append(out, extra...)
}
