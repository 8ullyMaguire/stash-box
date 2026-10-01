// Attestation service: the DB-backed half of Phase 4 Step 3 (SPEC §7.17.2).
//
// The rules are in attestation.go; this file owns issuing, revoking, and the
// per-receiver policy reads.

package instance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/stashapp/stash-box/internal/queries"
)

// Issue records an attestation.
//
// The `events` argument is not optional and not merely advisory: §7.17.2 requires
// that an attestation carry "the recomputed claim plus the rows needed to
// re-derive it", and a receiver that stores the claim without the events has
// adopted a second source of truth it cannot audit. The schema enforces the same
// rule (reputation_attestations_must_cite_events); this check exists so the
// caller gets ErrAttestationWithoutEvents instead of a Postgres constraint name,
// and so it is reachable from a unit test with no database.
func (s *Service) Issue(ctx context.Context, attestor, subjectInstance uuid.UUID,
	subjectUser uuid.UUID, claim Claim, events []int64, expiresAt time.Time,
	signature string) (*Attestation, error) {

	if len(events) == 0 {
		// Refused, not down-weighted. §7.17.2's rule is about verifiability, and
		// an unverifiable claim cannot be made verifiable by weighting it low --
		// there is no weight at which "we cannot check this" becomes "we checked
		// and it did not matter".
		return nil, fmt.Errorf("%w: 7.17.2 requires the rows the claim was "+
			"computed from, so a receiver can re-derive it", ErrAttestationWithoutEvents)
	}
	if signature == "" {
		return nil, fmt.Errorf("%w: an unsigned attestation has no attestant, and "+
			"7.17.2 makes disagreement arbitrable, which requires knowing who said it",
			ErrInvalidRelationship)
	}

	raw, err := encodeClaim(claim)
	if err != nil {
		return nil, err
	}

	row, err := s.queries.CreateAttestation(ctx, queries.CreateAttestationParams{
		AttestingInstanceID: attestor,
		SubjectUserID:       subjectUser,
		SubjectInstanceID:   subjectInstance,
		Claim:               raw,
		SupportingEventIds:  events,
		ExpiresAt:           pgtype.Timestamptz{Time: expiresAt, Valid: true},
		Signature:           signature,
	})
	if err != nil {
		return nil, err
	}
	a, err := rowToAttestation(row)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// GetAttestation returns a stored attestation INCLUDING revoked and expired ones.
//
// The audit read. A receiver must be able to see a withdrawn claim beside the
// live one, or a revocation is invisible to the very review that would catch a
// lying attestor — and §7.17.2 makes disagreement a first-class outcome arbitrated
// by a steward, which cannot happen against claims nobody can look up.
//
// Named GetAttestation rather than Get: Service.Get is the peer-relationship
// fetch, and Go has no method overloading, so one name cannot serve both. The
// compiler settled this, which is the only honest way to settle it.
func (s *Service) GetAttestation(ctx context.Context, id uuid.UUID) (*Attestation, error) {
	row, err := s.queries.GetAttestation(ctx, id)
	if err != nil {
		return nil, err
	}
	a, err := rowToAttestation(row)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// RevokeAttestation withdraws an attestation. Idempotent.
//
// Named distinctly from Service.Revoke (peer relationships): both revoke, they
// revoke different things, and one method name for both would make the wrong one
// a plausible-looking call.
func (s *Service) RevokeAttestation(ctx context.Context, id uuid.UUID) error {
	_, err := s.queries.RevokeAttestation(ctx, id)
	return err
}

// Honour reports whether this receiver may honour the attestation, and at what
// weight.
//
// THIS is the function §7.17.2's whole mechanism turns on, and it takes the
// receiver explicitly rather than reading it from a package global, because the
// per-receiver part is the requirement: the same attestation yields different
// answers at different receivers, and a function that resolved the receiver from
// ambient state could not express that at all.
//
// No attestation means ErrAttestationWithoutEvents even if a stored row somehow
// carries an empty array — the service-level rule does not trust the row.
func (s *Service) Honour(ctx context.Context, receiver uuid.UUID,
	a Attestation, now time.Time) (float64, error) {

	if len(a.SupportingEventIDs) == 0 {
		return 0, fmt.Errorf("%w: refusing to honour a claim that cites nothing",
			ErrAttestationWithoutEvents)
	}

	policy, err := s.queries.GetAttestationPolicy(ctx, queries.GetAttestationPolicyParams{
		ReceiverInstanceID: receiver,
		AttestorInstanceID: a.AttestingInstanceID,
	})
	if err != nil {
		// A missing policy is not a database error; it is ErrNoPolicy, and it is
		// emphatically NOT an implicit accept. §7.17.2 requires that honouring is
		// "never automatic".
		if isNoRows(err) {
			return 0, fmt.Errorf("%w: %s", ErrNoPolicy, a.AttestingInstanceID)
		}
		return 0, err
	}

	p := policyToPolicy(policy)
	if _, err := a.LiveFor(now, &p); err != nil {
		return 0, err
	}
	return a.EffectiveWeight(now, &p), nil
}

// ClaimFor returns the receiver's view of what the mesh claims about a subject.
//
// Returns ErrNoPolicy when there is no live attestation, and ErrNoPolicy is also
// what a missing policy produces — deliberately the same error, because in both
// cases the answer to "what may I believe about this user" is "nothing", and a
// caller that could tell them apart could use the difference to enumerate which
// attestors this receiver has a policy toward.
func (s *Service) ClaimFor(ctx context.Context, receiver uuid.UUID,
	subjectInstance, subjectUser uuid.UUID, now time.Time) (float64, Claim, error) {

	row, err := s.queries.GetLiveAttestationForSubject(ctx, queries.GetLiveAttestationForSubjectParams{
		SubjectInstanceID: subjectInstance,
		SubjectUserID:     subjectUser,
	})
	if err != nil {
		if isNoRows(err) {
			return 0, Claim{}, fmt.Errorf("%w: no live attestation for %s/%s",
				ErrNoPolicy, subjectInstance, subjectUser)
		}
		return 0, Claim{}, err
	}

	a, err := rowToAttestation(row)
	if err != nil {
		return 0, Claim{}, err
	}
	w, err := s.Honour(ctx, receiver, a, now)
	if err != nil {
		return 0, Claim{}, err
	}
	return w, a.Claim, nil
}

// SetPolicy records this receiver's stance toward an attestor.
func (s *Service) SetPolicy(ctx context.Context, receiver, attestor uuid.UUID,
	decision Decision, weight *float64, rationale string) (*Policy, error) {

	if receiver == attestor {
		return nil, fmt.Errorf("%w: a policy about ourselves is meaningless -- we "+
			"do not need permission to honour our own attestations", ErrInvalidRelationship)
	}
	if !knownDecision(decision) {
		return nil, fmt.Errorf("%w: %q is not one of accept/weight/reject",
			ErrInvalidRelationship, decision)
	}
	// The weight/decision coupling is schema-enforced; checked here so the caller
	// gets the offending value back and so it is unit-testable without a database.
	if decision == DecisionWeight && weight == nil {
		return nil, fmt.Errorf("%w: decision %q requires a weight", ErrInvalidRelationship, decision)
	}
	if decision != DecisionWeight && weight != nil {
		return nil, fmt.Errorf("%w: a weight beside decision %q is a number "+
			"nothing reads, and beside %q it contradicts the decision",
			ErrInvalidRelationship, decision, DecisionReject)
	}
	if weight != nil && (*weight <= 0 || *weight > 1) {
		// Above 1 would let a remote attestation outrank a local vote, which is
		// the one thing per-receiver weighting must never do.
		return nil, fmt.Errorf("%w: weight %v must be in (0,1]: a remote claim "+
			"may never outweigh local evidence", ErrInvalidRelationship, *weight)
	}
	if rationale == "" {
		return nil, fmt.Errorf("%w: an unexplained policy is unauditable, and 7.17.2 "+
			"makes honouring a decision somebody has to be able to account for",
			ErrInvalidRelationship)
	}

	row, err := s.queries.SetAttestationPolicy(ctx, queries.SetAttestationPolicyParams{
		ReceiverInstanceID: receiver,
		AttestorInstanceID: attestor,
		Decision:           string(decision),
		Weight:             pgFloat8(weight),
		Rationale:          rationale,
	})
	if err != nil {
		return nil, err
	}
	p := policyToPolicy(row)
	return &p, nil
}

// Policies returns every stance this receiver has taken, for the operator surface.
func (s *Service) Policies(ctx context.Context, receiver uuid.UUID) ([]Policy, error) {
	rows, err := s.queries.ListAttestationPolicies(ctx, receiver)
	if err != nil {
		return nil, err
	}
	out := make([]Policy, 0, len(rows))
	for _, r := range rows {
		out = append(out, policyToPolicy(r))
	}
	return out, nil
}

// knownDecision reports whether d is one of the three states §7.17.2 names.
func knownDecision(d Decision) bool {
	switch d {
	case DecisionAccept, DecisionWeight, DecisionReject:
		return true
	}
	return false
}

// rowToAttestation converts a generated row, decoding the claim.
func rowToAttestation(r queries.ReputationAttestation) (Attestation, error) {
	claim, err := DecodeClaim(r.Claim)
	if err != nil {
		// A stored claim this build cannot parse is a claim this build must not
		// honour: the alternative is treating a level it failed to read as a
		// level it understood.
		return Attestation{}, fmt.Errorf("attestation %s: decoding claim: %w", r.ID, err)
	}
	return Attestation{
		ID:                  r.ID,
		AttestingInstanceID: r.AttestingInstanceID,
		SubjectUserID:       r.SubjectUserID,
		SubjectInstanceID:   r.SubjectInstanceID,
		Claim:               claim,
		SupportingEventIDs:  r.SupportingEventIds,
		IssuedAt:            r.IssuedAt.Time,
		ExpiresAt:           r.ExpiresAt.Time,
		Signature:           r.Signature,
		RevokedAt:           pgTime(r.RevokedAt),
	}, nil
}

// policyToPolicy converts a generated policy row.
func policyToPolicy(r queries.AttestationPolicy) Policy {
	p := Policy{
		ID:        r.ID,
		Receiver:  r.ReceiverInstanceID,
		Attestor:  r.AttestorInstanceID,
		Decision:  Decision(r.Decision),
		Rationale: r.Rationale,
	}
	if r.Weight.Valid {
		w := r.Weight.Float64
		p.Weight = &w
	}
	return p
}

// pgFloat8 converts an optional weight to a nullable float8.
func pgFloat8(w *float64) pgtype.Float8 {
	if w == nil {
		return pgtype.Float8{}
	}
	return pgtype.Float8{Float64: *w, Valid: true}
}

// encodeClaim marshals a claim for storage.
func encodeClaim(c Claim) ([]byte, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return nil, fmt.Errorf("encoding claim: %w", err)
	}
	return b, nil
}

// isNoRows reports whether err is pgx's empty-result error.
func isNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }
