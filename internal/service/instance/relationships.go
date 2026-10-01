// Peer relationship service: the DB-backed half of Phase 4 Step 2 (SPEC §7.17.3).
//
// The pure tier logic is in tier.go; this file owns reads and writes. Split
// because the two have different test needs: the rules need no database, and the
// revocation filter needs one, and putting them together means neither is
// testable without paying for both.

package instance

import (
	"context"
	"fmt"
	"time"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/queries"
)

// Service reads and writes peer relationships.
type Service struct {
	queries *queries.Queries
}

// NewService builds the peer-relationship service.
func NewService(q *queries.Queries) *Service { return &Service{queries: q} }

// QueryRelationships returns this instance's LIVE relationships, optionally
// filtered to a set of tiers.
//
// This is the only sanctioned read, and the revocation filter lives in the SQL
// (peer_relationships.sql, QueryLivePeerRelationships) rather than here, so it
// cannot be bypassed by a caller reaching for the querier directly. "A revoked
// peer is invisible to every query including discovery" — the plan's own
// verification for Step 2 — is then a property of one function rather than a
// habit four callers have to share.
//
// An empty tiers slice means "every live tier", which is what the discovery path
// wants. It is not "no tiers": a caller with no tiers in mind has not filtered,
// and returning nothing would make an unfiltered call indistinguishable from an
// over-filtered one.
func (s *Service) QueryRelationships(ctx context.Context, local uuid.UUID,
	tiers []Tier) ([]Relationship, error) {

	rows, err := s.queries.QueryLivePeerRelationships(ctx, local)
	if err != nil {
		return nil, err
	}

	// No filter requested means no filtering, so the map is built only when it is
	// needed and its emptiness is never mistaken for "match nothing".
	var want map[Tier]bool
	if len(tiers) > 0 {
		want = make(map[Tier]bool, len(tiers))
		for _, t := range tiers {
			want[t] = true
		}
	}

	out := make([]Relationship, 0, len(rows))
	for _, r := range rows {
		tier := Tier(r.Tier)
		if want != nil && !want[tier] {
			continue
		}
		out = append(out, rowToRelationship(r))
	}
	return out, nil
}

// Create records a new relationship. It is live by construction: RevokedAt is
// never set here, because "create then immediately revoke" is a handshake that
// failed, and a failed handshake belongs in the log, not in the table.
func (s *Service) Create(ctx context.Context, local, remote uuid.UUID, tier Tier,
	signature string, expiresAt *time.Time) (*Relationship, error) {

	if err := validateRelationship(local, remote, tier, signature); err != nil {
		return nil, err
	}

	row, err := s.queries.CreatePeerRelationship(ctx, queries.CreatePeerRelationshipParams{
		LocalInstanceID:    local,
		RemoteInstanceID:   remote,
		Tier:               string(tier),
		AgreementSignature: signature,
		AgreementExpiresAt: pgTimePtr(expiresAt),
	})
	if err != nil {
		return nil, err
	}
	rel := rowToRelationship(row)
	return &rel, nil
}

// Revoke ends the relationship. Idempotent: revoking twice succeeds and keeps the
// FIRST timestamp, so an audit of when peering ended cannot be rewritten by a
// retry.
func (s *Service) Revoke(ctx context.Context, id uuid.UUID) error {
	_, err := s.queries.RevokePeerRelationship(ctx, id)
	return err
}

// Get returns a relationship INCLUDING revoked ones.
//
// The one sanctioned exception to the revocation filter, and it exists for audit
// and for re-establishment. Callers deciding whether to ACT on a peer must use
// QueryRelationships instead.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (*Relationship, error) {
	row, err := s.queries.GetPeerRelationship(ctx, id)
	if err != nil {
		return nil, err
	}
	rel := rowToRelationship(row)
	return &rel, nil
}

// validateRelationship refuses a relationship that must not exist.
//
// Checked here as well as by the schema so that each refusal is reachable from a
// unit test without a database, and so the caller gets the offending value back
// instead of a Postgres constraint name. The schema remains the authority — this
// is not a replacement for it, since a psql session bypasses this entirely.
func validateRelationship(local, remote uuid.UUID, tier Tier, signature string) error {
	if local == remote {
		return fmt.Errorf("%w: an instance cannot hold a relationship with itself "+
			"(it would appear as its own peer in every capability query)", ErrInvalidRelationship)
	}
	if !KnownTier(tier) {
		return fmt.Errorf("%w: %q is not one of %v", ErrInvalidRelationship, tier, TierVocabulary())
	}
	if signature == "" {
		// SPEC §7.17.3 requires that a peer "cannot be re-classified by a third
		// instance". An unsigned tier has no attestant at all, so an empty
		// signature would make that requirement unenforceable rather than merely
		// inconvenient.
		return fmt.Errorf("%w: an unsigned tier has no attestant, and SPEC 7.17.3 "+
			"requires that a peer cannot be re-classified by a third instance",
			ErrInvalidRelationship)
	}
	return nil
}

// rowToRelationship converts the generated row to the domain type.
//
// Distinct from the row type so the network and service layers cannot reach a
// database column they have no business reading — the same boundary
// federation.FromRow draws.
func rowToRelationship(r queries.PeerRelationship) Relationship {
	return Relationship{
		ID:                 r.ID,
		LocalInstanceID:    r.LocalInstanceID,
		RemotePeerID:       r.RemoteInstanceID,
		Tier:               Tier(r.Tier),
		AgreementSignature: r.AgreementSignature,
		EstablishedAt:      r.EstablishedAt.Time,
		RevokedAt:          pgTime(r.RevokedAt),
		AgreementExpiresAt: pgTime(r.AgreementExpiresAt),
	}
}
