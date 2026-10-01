package fingerprint

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/stashapp/stash-box/internal/queries"
)

// Demand is the public shape of an unmatched fingerprint's demand.
//
// THE TYPE IS THE BOUNDARY, and that is the design decision worth stating. §7.24.5 says
// "aggregate by hash and count only -- never store or expose the path, the user, or the
// scene", and the obvious way to honour that is a struct with the right fields. This type
// has no field a locator could go in: no user id, no scene id, no path, no duration, no
// created_at. A future change that wanted to add one would be adding a field to a type
// whose entire purpose is not having it, and the reviewer's question becomes "whose copy is
// this" rather than "is this aggregation efficient".
//
// FingerprintID is the one id present, and it names a HASH rather than a holder or a
// location: callers need it to correlate a demand row with a submission they hold, and it
// discloses nothing on its own.
type Demand struct {
	FingerprintID int32
	Algorithm     string
	Hash          string

	// Holders is a LOWER BOUND on the number of independent people holding a copy, not a
	// count of copies: one user holding three copies is ONE holder. Calling it a count is
	// the error this section exists to prevent, and the distinction is what stops a single
	// prolific submitter from manufacturing the appearance of a widely-held copy.
	Holders int64

	// Scenes is how many of THIS instance's scenes carry the fingerprint. It is a property
	// of the local archive rather than of anyone else's copy, so exposing it discloses
	// nothing -- and it is what lets a submitter see "we have this on 3 scenes, N other
	// people have it too".
	Scenes int64
}

// ErrUnknownFingerprint is returned for a fingerprint that has no demand row.
//
// An error rather than a zero Demand, for the reason lint's unknown detector is one: a
// fingerprint nobody submitted and a fingerprint that does not exist are different facts,
// and collapsing them makes "you asked about something that is not here" indistinguishable
// from "nobody has this" -- which is the answer a submitter would act on.
var ErrUnknownFingerprint = errors.New("fingerprint: unknown fingerprint")

// Refresh recomputes the demand table from the current submissions.
//
// It is a REFRESH rather than a per-read aggregate, and the reason is in 108's comment: a
// view cannot be built in this repo (sqlc and golang-migrate disagree about migration order),
// so the demand is a table. A table that is never refreshed is a table that lies, so the
// refresh is part of the service rather than an operator's memory -- and it runs on the same
// schedule as the popularity refreshes
// (internal/service/performer/service.go:38 uses REFRESH ... CONCURRENTLY).
//
// A FULL RECOMPUTE in one transaction, not a merge. A fingerprint whose last submission was
// deleted must DISAPPEAR from the board: a demand row for content this instance no longer has
// a submission for is a claim about other people's copies that nothing here supports. The
// transaction is what makes that safe -- a reader never sees a half-recomputed board, and a
// crash mid-refresh leaves the previous board rather than an empty one.
func (s *DemandService) Refresh(ctx context.Context) error {
	return s.withTxn(func(q *queries.Queries) error {
		if _, err := q.DB().Exec(ctx, `DELETE FROM fingerprint_demand`); err != nil {
			return fmt.Errorf("fingerprint: clearing demand: %w", err)
		}
		_, err := q.DB().Exec(ctx, `
			INSERT INTO fingerprint_demand (fingerprint_id, algorithm, hash, holders, scenes)
			SELECT sf.fingerprint_id,
			       f.algorithm,
			       f.hash,
			       count(DISTINCT sf.user_id),
			       count(DISTINCT sf.scene_id)
			  FROM scene_fingerprints sf
			  JOIN fingerprints f ON f.id = sf.fingerprint_id
			 GROUP BY sf.fingerprint_id, f.algorithm, f.hash`)
		if err != nil {
			return fmt.Errorf("fingerprint: recomputing demand: %w", err)
		}
		return nil
	})
}

// DemandService answers "do other people hold this, and roughly how many".
//
// It is a separate type from Fingerprint rather than a method on it, because the
// fingerprint service is the WRITE path for submissions and the demand board is a read with
// a confidentiality boundary. Keeping them apart means a change to submission handling
// cannot quietly widen what the board exposes, and the two have opposite risk profiles:
// one stores what a user submitted, the other must never reveal it.
//
// THE QUERIES ARE HAND-WRITTEN RATHER THAN sqlc-COMPILED, and that is forced by the schema,
// not chosen. The view is created in 107, which sqlc parses in LEXICAL order -- before
// 34_fingerprints creates `fingerprints` -- so sqlc cannot model the view at all, and a
// query file referencing it fails generation with "relation fingerprint_demand does not
// exist". The house precedent for exactly this is the popularity service: migrations 60 and
// 65 create materialized views that no sqlc query references, and
// internal/service/performer/service.go reads them through queries.DB(). This is that
// pattern, and it is also strictly better for this feature: the query text is the
// confidentiality boundary, so it is more legible in one reviewed place than it would be
// split between a view definition and a generated row struct.
type DemandService struct {
	queries *queries.Queries

	// withTxn is injected rather than a pool Begin, because queries.DBTX has no Begin --
	// the house transaction helper is queries.WithTxnFunc, and the services that need one
	// take it in their constructor (internal/service/performer/service.go:26).
	withTxn queries.WithTxnFunc
}

// NewDemandService builds the demand service.
func NewDemandService(q *queries.Queries, withTxn queries.WithTxnFunc) *DemandService {
	return &DemandService{queries: q, withTxn: withTxn}
}

// demandColumns is the projection, named once.
//
// Every read in this file uses it, and that is the point: the boundary is enforced by there
// being ONE list of columns, and a column cannot be added to the response without adding it
// here. Note what is absent -- user_id, scene_id, path, duration, created_at.
const demandColumns = `fingerprint_id, algorithm, hash, holders, scenes`

// List returns the demand board, most-held first.
func (s *DemandService) List(ctx context.Context) ([]Demand, error) {
	// ORDER BY holders DESC because the board exists to show where a copy is most likely to
	// be, and a lower bound of 1 is the weakest evidence there is.
	rows, err := s.queries.DB().Query(ctx,
		`SELECT `+demandColumns+`
		   FROM fingerprint_demand
		  ORDER BY holders DESC, scenes DESC, fingerprint_id`)
	if err != nil {
		return nil, fmt.Errorf("fingerprint: listing demand: %w", err)
	}
	defer rows.Close()

	out := []Demand{}
	for rows.Next() {
		d, err := scanDemand(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("fingerprint: listing demand: %w", err)
	}
	return out, nil
}

// Get returns one fingerprint's demand.
//
// The ErrNoRows branch is load-bearing: a fingerprint with no submissions has no row in the
// view, and reporting that as Holders: 0 would be indistinguishable from a fingerprint that
// does not exist.
func (s *DemandService) Get(ctx context.Context, fingerprintID int32) (Demand, error) {
	row := s.queries.DB().QueryRow(ctx,
		`SELECT `+demandColumns+` FROM fingerprint_demand WHERE fingerprint_id = $1`, fingerprintID)
	d, err := scanDemand(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Demand{}, fmt.Errorf("%w: %d", ErrUnknownFingerprint, fingerprintID)
	}
	if err != nil {
		return Demand{}, fmt.Errorf("fingerprint: demand for %d: %w", fingerprintID, err)
	}
	return d, nil
}

// CountAtLeast returns how many hashes at least `holders` distinct people hold.
//
// This is the thresholded exposure §7.24.5 asks for. The threshold is the caller's because
// the right value is a policy that changes with the feature: the board itself shows 1,
// while a cross-instance "is this endangered?" check wants a higher bar, and baking either
// into the query would make the other a code change.
func (s *DemandService) CountAtLeast(ctx context.Context, holders int64) (int64, error) {
	if holders < 1 {
		// A threshold of 0 would count every hash in the vocabulary, which is a statistic
		// about the archive rather than a disclosure about anybody's copies.
		return 0, errors.New("fingerprint: holder threshold must be at least 1")
	}
	var n int64
	err := s.queries.DB().QueryRow(ctx,
		`SELECT count(*) FROM fingerprint_demand WHERE holders >= $1`, holders).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("fingerprint: counting demand: %w", err)
	}
	return n, nil
}

// scanner is satisfied by both pgx.Row and pgx.Rows, so scanDemand serves Get and List
// without either duplicating the column order -- and the column order is the boundary, so it
// is written down exactly once.
type scanner interface {
	Scan(dest ...any) error
}

func scanDemand(row scanner) (Demand, error) {
	var d Demand
	if err := row.Scan(&d.FingerprintID, &d.Algorithm, &d.Hash, &d.Holders, &d.Scenes); err != nil {
		return Demand{}, err
	}
	return d, nil
}
