package theme

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/queries"
)

// Store is the persistence half of the theme's governance (SPEC 7.25.5).
//
// It is a SEPARATE type from Service rather than methods on it, for one reason: Service is
// pure policy with no I/O and an injected clock, and every one of its seven guards is a
// named test that constructs a Service directly with no database. Adding store fields to
// Service would make every guard test need a Postgres instance, and the guards are the part
// that must be cheap to verify.
//
// The split also keeps the failure modes apart. A guard that refuses is policy and returns a
// distinct error the caller can render honestly; a store that fails is an infrastructure
// error and must not be confusable with a refusal. Collapsing the two into one type is how
// "your delegation has expired" and "the database is down" end up with the same message.

// Store reads and writes migration 112's four tables.
type Store struct {
	querier queries.Querier
}

// NewStore returns a Store over q. A nil querier is refused rather than tolerated: the
// in-memory Service is still usable without persistence, and a Store that silently did
// nothing would make "persistence is wired" indistinguishable from "persistence is missing"
// until a delegation was lost.
func NewStore(q queries.Querier) (*Store, error) {
	if q == nil {
		return nil, errors.New("theme: Store requires a querier")
	}
	return &Store{querier: q}, nil
}

// pgxNoRows is pgx's miss sentinel, aliased because this package also exports ErrNoRows --
// one is "the database had no such row", the other is the package's own normalised miss.
// Keeping two ErrNoRows in a package is a trap for the next reader.
var pgxNoRows = pgx.ErrNoRows

// ErrNoRows is the lookup miss. pgx's own pgx.ErrNoRows is deliberately NOT returned
// unwrapped, because "no current theme yet" is an expected state on a fresh instance and a
// caller must be able to branch on it without string matching.
var ErrNoRows = errors.New("theme: no row")

// ---------------------------------------------------------------- proposals

// SaveProposal records a pending change.
func (s *Store) SaveProposal(ctx context.Context, p Proposal) (int64, error) {
	if p.Proposer == "" {
		return 0, errors.New("theme: a proposal needs a proposer")
	}
	proposer, err := uuid.FromString(p.Proposer)
	if err != nil {
		// Not wrapped as a policy refusal: a malformed id is a caller bug, and an admin
		// whose message says "not a vanguard" for a bad UUID would be misled.
		return 0, fmt.Errorf("theme: proposer %q is not a UUID: %w", p.Proposer, err)
	}

	diff, err := json.Marshal(p.Diff)
	if err != nil {
		return 0, fmt.Errorf("theme: encoding proposal diff: %w", err)
	}

	row, err := s.querier.CreateThemeProposal(ctx, queries.CreateThemeProposalParams{
		Version:  p.Version,
		Name:     p.Name,
		Diff:     diff,
		Proposer: proposer,
	})
	if err != nil {
		return 0, fmt.Errorf("theme: saving proposal: %w", err)
	}
	return row.ID, nil
}

// GetProposal reads one proposal.
func (s *Store) GetProposal(ctx context.Context, id int64) (*Proposal, error) {
	row, err := s.querier.GetThemeProposal(ctx, id)
	if err != nil {
		return nil, wrapLookup(err, "proposal", id)
	}
	return proposalFromRow(row), nil
}

// OpenProposals is the admin's veto queue.
func (s *Store) OpenProposals(ctx context.Context) ([]Proposal, error) {
	rows, err := s.querier.ListOpenThemeProposals(ctx)
	if err != nil {
		return nil, fmt.Errorf("theme: listing open proposals: %w", err)
	}
	out := make([]Proposal, 0, len(rows))
	for _, row := range rows {
		out = append(out, *proposalFromRow(row))
	}
	return out, nil
}

// AppliedInWindow is guard 2's rate-limit read: this proposer's applications since the
// window's start.
//
// The window boundary is a PARAMETER rather than a duration here, because the window is
// operator policy in Limits.RateWindow. Passing the duration in would give the guard a second
// source of truth for its own window.
func (s *Store) AppliedInWindow(ctx context.Context, proposer string, since time.Time) ([]Proposal, error) {
	proposerUUID, err := uuid.FromString(proposer)
	if err != nil {
		return nil, fmt.Errorf("theme: proposer %q is not a UUID: %w", proposer, err)
	}

	rows, err := s.querier.ListAppliedProposalsInWindow(ctx, queries.ListAppliedProposalsInWindowParams{
		Proposer: proposerUUID,
		Since:    pgtype.Timestamptz{Time: since, Valid: true},
	})
	if err != nil {
		return nil, fmt.Errorf("theme: listing applied proposals: %w", err)
	}
	out := make([]Proposal, 0, len(rows))
	for _, row := range rows {
		out = append(out, *proposalFromRow(row))
	}
	return out, nil
}

// MarkApplied stamps an application. The time comes from the DATABASE (NOW() in the query),
// not from Go: a caller with a skewed clock could otherwise write an applied_at outside its
// own rate-limit window and reset its own limit.
func (s *Store) MarkApplied(ctx context.Context, id int64) error {
	_, err := s.querier.ApplyThemeProposal(ctx, id)
	if err != nil {
		return fmt.Errorf("theme: marking proposal %d applied: %w", id, err)
	}
	return nil
}

// MarkVetoed records the admin's veto (guard 3).
//
// A second veto returns pgx.ErrNoRows from the query's `AND NOT vetoed` guard rather than an
// error, and that surfaces as ErrNoRows here. Deliberate: a double-click must not overwrite
// the first reason, and "nothing to veto" is a normal answer rather than a failure.
func (s *Store) MarkVetoed(ctx context.Context, id int64, reason string) error {
	_, err := s.querier.VetoThemeProposal(ctx, queries.VetoThemeProposalParams{
		ID:     id,
		Reason: reason,
	})
	if err != nil {
		if errors.Is(err, pgxNoRows) {
			return fmt.Errorf("%w: proposal %d is already vetoed or not found", ErrNoRows, id)
		}
		return fmt.Errorf("theme: vetoing proposal %d: %w", id, err)
	}
	return nil
}

// ---------------------------------------------------------------- delegations

// GrantDelegation grants or renews a seat (guard 4).
//
// One UPSERT rather than insert-then-find-the-duplicate, because user_id is the primary key
// specifically so a renewal is atomic. A read-then-write races two concurrent grants into two
// seats for one person.
func (s *Store) GrantDelegation(ctx context.Context, userID string, termEnds time.Time, grantedBy *string) error {
	user, err := uuid.FromString(userID)
	if err != nil {
		return fmt.Errorf("theme: delegate %q is not a UUID: %w", userID, err)
	}

	params := queries.UpsertThemeDelegationParams{
		UserID:     user,
		TermEndsAt: pgtype.Timestamptz{Time: termEnds, Valid: true},
	}
	if grantedBy != nil {
		by, err := uuid.FromString(*grantedBy)
		if err != nil {
			return fmt.Errorf("theme: granter %q is not a UUID: %w", *grantedBy, err)
		}
		params.GrantedBy = uuid.NullUUID{UUID: by, Valid: true}
	}

	if _, err := s.querier.UpsertThemeDelegation(ctx, params); err != nil {
		return fmt.Errorf("theme: granting delegation to %s: %w", userID, err)
	}
	return nil
}

// Delegation reads one user's grant. ErrNoRows means they hold none.
func (s *Store) Delegation(ctx context.Context, userID string) (*Delegation, error) {
	user, err := uuid.FromString(userID)
	if err != nil {
		return nil, fmt.Errorf("theme: delegate %q is not a UUID: %w", userID, err)
	}

	row, err := s.querier.GetThemeDelegation(ctx, user)
	if err != nil {
		if errors.Is(err, pgxNoRows) {
			return nil, fmt.Errorf("%w: %s holds no delegation", ErrNoRows, userID)
		}
		return nil, fmt.Errorf("theme: reading delegation for %s: %w", userID, err)
	}

	return &Delegation{
		UserID:     userID,
		GrantedAt:  row.GrantedAt.Time,
		TermEndsAt: row.TermEndsAt.Time,
	}, nil
}

// SeatCount is guard 4's cap read.
//
// Counts EVERY row, including lapsed ones. That is the load-bearing part: a delegate who
// waits their term out still holds their seat until an admin renews or removes it, and
// counting only unexpired rows would let the cap be sidestepped by waiting. Expiry is
// decided by the Go guard against its injected clock; this is the seat tally.
func (s *Store) SeatCount(ctx context.Context) (int, error) {
	n, err := s.querier.CountActiveThemeDelegations(ctx)
	if err != nil {
		return 0, fmt.Errorf("theme: counting delegation seats: %w", err)
	}
	return int(n), nil
}

// Delegations lists every seat, for the admin's view.
func (s *Store) Delegations(ctx context.Context) ([]Delegation, error) {
	rows, err := s.querier.ListThemeDelegations(ctx)
	if err != nil {
		return nil, fmt.Errorf("theme: listing delegations: %w", err)
	}
	out := make([]Delegation, 0, len(rows))
	for _, row := range rows {
		out = append(out, Delegation{
			UserID:     row.UserID.String(),
			GrantedAt:  row.GrantedAt.Time,
			TermEndsAt: row.TermEndsAt.Time,
		})
	}
	return out, nil
}

// RevokeDelegation frees a seat. It reports whether a seat was actually freed, so a caller
// can distinguish revoking a delegate from revoking someone who held nothing.
func (s *Store) RevokeDelegation(ctx context.Context, userID string) (bool, error) {
	user, err := uuid.FromString(userID)
	if err != nil {
		return false, fmt.Errorf("theme: delegate %q is not a UUID: %w", userID, err)
	}

	rows, err := s.querier.DeleteThemeDelegation(ctx, user)
	if err != nil {
		return false, fmt.Errorf("theme: revoking delegation for %s: %w", userID, err)
	}
	return rows > 0, nil
}

// ---------------------------------------------------------------- audit (guard 7)

// Audit appends to the trail SPEC 7.25.5 guard 7 requires.
//
// userID is optional and the row survives the user either way: the column is nullable with
// ON DELETE SET NULL, because an audit row that vanishes with its subject records nothing.
// That is why the parameter is a pointer rather than a string.
func (s *Store) Audit(ctx context.Context, e AuditEntry) error {
	data, err := json.Marshal(e.Data)
	if err != nil {
		return fmt.Errorf("theme: encoding audit data: %w", err)
	}

	params := queries.CreateThemeAuditEntryParams{
		Action: string(e.Action),
		Data:   data,
		Reason: e.Reason,
	}
	if e.UserID != "" {
		user, err := uuid.FromString(e.UserID)
		if err != nil {
			return fmt.Errorf("theme: audit user %q is not a UUID: %w", e.UserID, err)
		}
		params.UserID = uuid.NullUUID{UUID: user, Valid: true}
	}
	if e.TargetID != 0 {
		params.TargetID = pgtype.Int8{Int64: e.TargetID, Valid: true}
	}

	if _, err := s.querier.CreateThemeAuditEntry(ctx, params); err != nil {
		return fmt.Errorf("theme: writing audit entry %s: %w", e.Action, err)
	}
	return nil
}

// AuditTrail reads the trail newest-first. Backs the admin view and SPEC 7.26 phase E's CSV
// export.
func (s *Store) AuditTrail(ctx context.Context, limit int) ([]AuditEntry, error) {
	if limit <= 0 {
		// Bounded by default rather than unbounded. This reads an append-only table with
		// no retention of its own, and "load the whole trail" is never what a caller meant.
		limit = 100
	}

	rows, err := s.querier.ListThemeAuditEntries(ctx, int32(limit))
	if err != nil {
		return nil, fmt.Errorf("theme: reading audit trail: %w", err)
	}
	return auditFromRows(rows), nil
}

// ---------------------------------------------------------------- the user's own slider

// SetGravity stores the user's own preference (SPEC 7.25.6).
//
// Clamped HERE, in Go, through config.ClampThemeShare -- and that is the point. The clamp is
// not duplicated for the database's sake: the column CHECK is a separate, later line of
// defence, and this is the single definition. A value the clamp rejects is clamped rather
// than refused, so a slider cannot be parked outside the unit range by a client that sends
// one anyway.
func (s *Store) SetGravity(ctx context.Context, userID string, gravity float64) (float64, error) {
	user, err := uuid.FromString(userID)
	if err != nil {
		return 0, fmt.Errorf("theme: user %q is not a UUID: %w", userID, err)
	}

	clamped := config.ClampThemeShare(gravity)
	row, err := s.querier.SetUserGravityPreference(ctx, queries.SetUserGravityPreferenceParams{
		UserID:  user,
		Gravity: clamped,
	})
	if err != nil {
		return 0, fmt.Errorf("theme: setting gravity for %s: %w", userID, err)
	}
	return row.Gravity, nil
}

// Gravity reads the user's slider, falling back to the configured resting position when no
// row exists.
//
// The fallback is config.GetThemeDefault()'s value and is passed in rather than read here, so
// this stays a persistence concern and the spec's 0.25 lives in one place. Migration 112's
// test asserts the column DEFAULT and that config value agree, because they implement the
// same default by different routes and a mismatch makes the slider depend on whether a row
// happens to exist.
func (s *Store) Gravity(ctx context.Context, userID string, fallback float64) (float64, error) {
	user, err := uuid.FromString(userID)
	if err != nil {
		return 0, fmt.Errorf("theme: user %q is not a UUID: %w", userID, err)
	}

	got, err := s.querier.GetUserGravityPreference(ctx, queries.GetUserGravityPreferenceParams{
		UserID:   user,
		Fallback: config.ClampThemeShare(fallback),
	})
	if err != nil {
		return 0, fmt.Errorf("theme: reading gravity for %s: %w", userID, err)
	}
	return got, nil
}

// ---------------------------------------------------------------- the theme itself

// CurrentTheme reads the theme in force.
//
// Returns ErrNoRows on a fresh instance, which is an expected state rather than a failure --
// an instance that has never had a theme set has none, and a caller must be able to branch on
// that without matching an error string.
func (s *Store) CurrentTheme(ctx context.Context) (Vector, error) {
	row, err := s.querier.GetCurrentTheme(ctx)
	if err != nil {
		if errors.Is(err, pgxNoRows) {
			return nil, fmt.Errorf("%w: this instance has no theme yet", ErrNoRows)
		}
		return nil, fmt.Errorf("theme: reading the current theme: %w", err)
	}

	var v Vector
	if err := json.Unmarshal(row.Vector, &v); err != nil {
		return nil, fmt.Errorf("theme: decoding theme vector for version %d: %w", row.Version, err)
	}
	return v, nil
}

// ThemeHistory reads the version history newest-first (migration 111's table).
func (s *Store) ThemeHistory(ctx context.Context) ([]ThemeVersion, error) {
	rows, err := s.querier.ListThemeVersions(ctx)
	if err != nil {
		return nil, fmt.Errorf("theme: reading theme history: %w", err)
	}

	out := make([]ThemeVersion, 0, len(rows))
	for _, row := range rows {
		var v Vector
		if err := json.Unmarshal(row.Vector, &v); err != nil {
			return nil, fmt.Errorf("theme: decoding theme vector for version %d: %w", row.Version, err)
		}
		out = append(out, ThemeVersion{
			Version:     row.Version,
			Name:        row.Name,
			Description: row.Description,
			Vector:      v,
			GMax:        GMax(row.GMax),
			CreatedAt:   row.CreatedAt.Time,
		})
	}
	return out, nil
}

// SetTheme appends a new version of the theme. This is the only write path to instance_theme.
//
// APPEND-ONLY. SPEC 7.25.5 treats the theme's history as the record of who decided what, so an
// in-place update would rewrite the archive's own provenance. A correction is a new version.
//
// createdBy is optional: a theme can be seeded without an author, and created_by is nullable
// with ON DELETE SET NULL so the record survives the admin who set it.
//
// The version is supplied rather than computed here for the reason the query comment gives --
// max(version)+1 is a read-then-write, and the UNIQUE constraint on version turns a lost update
// into a visible collision rather than two rows both claiming to be live.
func (s *Store) SetTheme(ctx context.Context, version int, name, description string, vector Vector, gMax float64, maxStep float64, createdBy *string) error {
	encoded, err := json.Marshal(vector)
	if err != nil {
		return fmt.Errorf("theme: encoding theme vector: %w", err)
	}

	params := queries.CreateThemeVersionParams{
		Version:     version,
		Name:        name,
		Description: description,
		Vector:      encoded,

		// Both bounds go through the ONE clamp. A theme row with g_max of 5 would be a cap
		// that does not cap, and max_step of 5 would make guard 1 (the bounded step)
		// meaningless -- so neither value is trusted from a caller.
		GMax:    config.ClampThemeShare(gMax),
		MaxStep: config.ClampThemeShare(maxStep),
	}
	if createdBy != nil {
		by, err := uuid.FromString(*createdBy)
		if err != nil {
			return fmt.Errorf("theme: author %q is not a UUID: %w", *createdBy, err)
		}
		params.CreatedBy = uuid.NullUUID{UUID: by, Valid: true}
	}

	if _, err := s.querier.CreateThemeVersion(ctx, params); err != nil {
		return fmt.Errorf("theme: writing version %d: %w", version, err)
	}
	return nil
}

// ThemeVersion is one row of the theme's history.
type ThemeVersion struct {
	Version     int
	Name        string
	Description string
	Vector      Vector
	GMax        GMax
	CreatedAt   time.Time
}

// ---------------------------------------------------------------- mapping

func proposalFromRow(row queries.InstanceThemeProposal) *Proposal {
	p := &Proposal{
		ID:         row.ID,
		Version:    int(row.Version),
		Name:       row.Name,
		Diff:       Diff{},
		Proposer:   row.Proposer.String(),
		CreatedAt:  row.CreatedAt.Time,
		Vetoed:     row.Vetoed,
		VetoReason: row.VetoReason,
		Applied:    row.Applied,
	}
	if row.AppliedAt.Valid {
		p.AppliedAt = row.AppliedAt.Time
	}

	// A malformed diff becomes an EMPTY diff rather than an error. The database has a
	// CHECK-free JSONB column, so this is reachable, and refusing the whole read over one
	// bad row would hide the other 999 proposals in the queue. An empty diff is safe: the
	// guards bound the DELTA, and a proposal with no delta changes nothing.
	var d Diff
	if err := json.Unmarshal(row.Diff, &d); err == nil && d != nil {
		p.Diff = d
	}
	return p
}

func auditFromRows(rows []queries.InstanceThemeAudit) []AuditEntry {
	out := make([]AuditEntry, 0, len(rows))
	for _, row := range rows {
		e := AuditEntry{
			Action: AuditAction(row.Action),
			Reason: row.Reason,
			At:     row.At.Time,
			Data:   map[string]any{},
		}
		if row.UserID.Valid {
			e.UserID = row.UserID.UUID.String()
		}
		if row.TargetID.Valid {
			e.TargetID = row.TargetID.Int64
		}
		var data map[string]any
		if err := json.Unmarshal(row.Data, &data); err == nil && data != nil {
			e.Data = data
		}
		out = append(out, e)
	}
	return out
}

// wrapLookup normalises a lookup miss to ErrNoRows so callers branch on one value.
func wrapLookup(err error, what string, id int64) error {
	if errors.Is(err, pgxNoRows) {
		return fmt.Errorf("%w: %s %d", ErrNoRows, what, id)
	}
	return fmt.Errorf("theme: reading %s %d: %w", what, id, err)
}
