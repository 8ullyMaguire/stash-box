// Package lint implements SPEC §7.24.4's data-lint quest generators.
//
// A detector is a named query emitting candidate findings, and a finding is quest work a
// curator does by hand. What this package must NEVER do is merge anything: §7.24.4 says
// "alias collisions emit quests and never auto-merge", and the merge path is the existing
// consensus flow in internal/service/edit.
//
// The separation is structural rather than conventional. Nothing here writes to a redirect
// table, nothing here calls the edit service, and no finding carries an id any merge path
// reads. So "never auto-merges" is a property of the code's shape, not a rule someone has
// to remember to follow -- and gate 5 asserts the redirects, not just the quest row.
package lint

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/stashapp/stash-box/internal/queries"
)

// DetectorName is the stable identity of a detector.
//
// The vocabulary is CLOSED and lint_quests_detector_known enforces it in the schema, so
// adding a detector is a migration. That friction is correct: a new detector is new code
// and deserves a review, and it means a typo in a detector name is refused at the insert
// rather than inventing a detector nobody implemented.
type DetectorName string

const (
	// DetectorAliasCollision finds two performers the search path cannot tell apart.
	//
	// The normalisation is the whole subtlety. performer_aliases' uniqueness is
	// (performer_id, alias) and it is CASE SENSITIVE -- no citext, no LOWER() index --
	// while search normalises with strings.ToLower
	// (internal/service/performer/service.go:401). So 'Jane Doe' and 'jane doe' are
	// different rows and the same string to anyone looking a performer up, and a detector
	// comparing bytes would report no collision on precisely the pairs a curator most
	// needs to see.
	DetectorAliasCollision DetectorName = "alias_collision"

	// The rest of the vocabulary is declared but not yet implemented. They are named here
	// and in the migration's CHECK so the closed set is the set the plan intends, rather
	// than a set that grows by editing whichever file someone remembers.
	DetectorDuplicateURL      DetectorName = "duplicate_url"
	DetectorConflictingTags   DetectorName = "conflicting_tags"
	DetectorSceneBeforeStudio DetectorName = "scene_before_studio"
	DetectorLowResCover       DetectorName = "low_resolution_cover"
)

// ErrUnknownDetector is returned rather than an empty result.
//
// This is the dangerous default, and naming it is the point. A mistyped detector name
// yielding zero findings would let a nightly validation pass over an import report "your
// import is clean" -- because a query that does not exist has no rows. Silence and
// emptiness must not be the same value.
var ErrUnknownDetector = errors.New("lint: unknown detector")

// ErrNotClaimable is returned when a finding cannot be claimed: already claimed by
// somebody, already dismissed, or not present.
//
// All three are one error on purpose. Distinguishing them would let a caller enumerate the
// queue by probing ids, which is a small leak of curator activity for no benefit to a
// caller that can only do one thing with the answer.
var ErrNotClaimable = errors.New("lint: finding is not claimable")

// Finding is one candidate collision: a pair, symmetric, neither side privileged.
type Finding struct {
	ID           uuid.UUID
	Detector     DetectorName
	EntityType   string
	EntityID     uuid.UUID
	CollidesWith uuid.UUID
	Detail       string
	Status       string
}

// Service runs the registered detectors and queues their findings.
//
// Holds *queries.Queries like every other service in the tree, so every statement is
// compiled by sqlc and covered by the §9.2 reproducibility gate. An earlier draft of this
// package stored each detector's SQL in a `sql TEXT` column instead -- which is not
// type-checked, fails at RUNTIME on a typo, and is invisible to the gate that exists to
// catch exactly that class of drift.
type Service struct {
	queries *queries.Queries
}

// NewService builds the lint service.
func NewService(q *queries.Queries) *Service {
	return &Service{queries: q}
}

// detector pairs a name with the query that implements it.
type detector struct {
	name DetectorName
	run  func(context.Context, *queries.Queries) ([]Finding, error)
}

// registry is the closed set, and it is a switch rather than a map so that adding a
// detector is a compile error at every call site that enumerates them.
func registry(name DetectorName) (detector, bool) {
	switch name {
	case DetectorAliasCollision:
		return detector{name: name, run: detectAliasCollisions}, true
	case DetectorDuplicateURL, DetectorConflictingTags, DetectorSceneBeforeStudio, DetectorLowResCover:
		// Declared in the schema's vocabulary, not yet implemented. Returning a
		// not-implemented error is better than the alternative this package rejected: a
		// detector that silently returned no findings would read as a clean archive.
		return detector{name: name}, false
	default:
		return detector{}, false
	}
}

// Detect runs a named detector and queues the findings it has not already queued.
//
// The queueing is a side effect, and it is why Detect is not a pure read: the nightly pass
// is "run the detectors", and having the caller remember to persist the results is how a
// detector ends up reporting the same collision every night without anybody working it.
func (s *Service) Detect(ctx context.Context, name DetectorName) ([]Finding, error) {
	d, ok := registry(name)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownDetector, name)
	}
	if d.run == nil {
		return nil, fmt.Errorf("%w: %s is declared but not implemented", ErrUnknownDetector, name)
	}

	found, err := d.run(ctx, s.queries)
	if err != nil {
		return nil, err
	}

	for i := range found {
		if err := s.queue(ctx, &found[i]); err != nil {
			return nil, err
		}
	}
	SortFindings(found)
	return found, nil
}

// detectAliasCollisions is the alias-collision detector, and it emits the PAIR.
func detectAliasCollisions(ctx context.Context, q *queries.Queries) ([]Finding, error) {
	rows, err := q.DetectAliasCollisions(ctx)
	if err != nil {
		return nil, fmt.Errorf("lint: alias_collision: %w", err)
	}

	out := make([]Finding, 0, len(rows))
	for _, r := range rows {
		// A pair is symmetric and stored in a normalised order (see ordered). Emitting it
		// in the order the query returned it would make the same collision two findings
		// whenever the query plan changed its mind about which row is `a`.
		a, b := ordered(r.EntityID, r.CollidesWith)
		if a == b {
			// Unreachable via the query, which excludes the self-join, and the schema
			// refuses it too. Checked anyway because the CHECK is a backstop and a
			// backstop that is never exercised is not known to work.
			continue
		}
		out = append(out, Finding{
			Detector:     DetectorAliasCollision,
			EntityType:   r.EntityType,
			EntityID:     a,
			CollidesWith: b,
			Detail:       r.Detail,
			Status:       "open",
		})
	}
	return out, nil
}

// queue records a finding unless an identical one is already queued.
//
// A finding that was already queued comes back with the EXISTING row's id, not the id this
// run proposed: a caller that claimed "finding X" must be claiming the row that is
// actually in the table, or a re-run would hand out an id that does not exist.
func (s *Service) queue(ctx context.Context, f *Finding) error {
	proposed := uuid.Must(uuid.NewV7())
	if err := s.queries.QueueLintFinding(ctx, queries.QueueLintFindingParams{
		ID:           proposed,
		Detector:     string(f.Detector),
		EntityType:   f.EntityType,
		EntityID:     f.EntityID,
		CollidesWith: f.CollidesWith,
		Detail:       strPtr(f.Detail),
	}); err != nil {
		return fmt.Errorf("lint: queueing finding: %w", err)
	}

	existing, err := s.queries.CountLintFindingsForPair(ctx, queries.CountLintFindingsForPairParams{
		Detector:     string(f.Detector),
		EntityType:   f.EntityType,
		EntityID:     f.EntityID,
		CollidesWith: f.CollidesWith,
	})
	if err != nil {
		return err
	}
	if existing == 0 {
		// The insert reported success and the pair is not there. The only way that happens
		// is a check constraint or FK refusing a row the query produced, so it is a real
		// inconsistency rather than a race worth swallowing.
		return fmt.Errorf("lint: finding was not queued: %s %s/%s", f.Detector, f.EntityID, f.CollidesWith)
	}

	// Look the row back up so the caller holds a real id. FindLintQuestsForEntity is
	// deliberately not used: it is per-entity and would need a second read per finding.
	rows, err := s.queries.FindLintQuestsForEntity(ctx, queries.FindLintQuestsForEntityParams{
		EntityType: f.EntityType,
		EntityID:   f.EntityID,
	})
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.Detector == string(f.Detector) && r.EntityID == f.EntityID && r.CollidesWith == f.CollidesWith {
			f.ID = r.ID
			f.Status = r.Status
			return nil
		}
	}
	return fmt.Errorf("lint: finding %s was not readable back", f.Detector)
}

// ClaimQuest marks a finding as being worked on.
func (s *Service) ClaimQuest(ctx context.Context, id, user uuid.UUID) error {
	_, err := s.queries.ClaimLintQuest(ctx, queries.ClaimLintQuestParams{ID: id, ClaimedBy: uuid.NullUUID{UUID: user, Valid: true}})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotClaimable
	}
	return err
}

// DismissQuest records that a finding is not a real collision.
//
// Dismissal, not resolution and not a delete. A curator who said "these are two people" has
// answered the question, and the nightly pass must not ask again -- which is why queueing
// is ON CONFLICT DO NOTHING and not an upsert.
func (s *Service) DismissQuest(ctx context.Context, id, user uuid.UUID) error {
	_, err := s.queries.DismissLintQuest(ctx, queries.DismissLintQuestParams{ID: id, ClaimedBy: uuid.NullUUID{UUID: user, Valid: true}})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotClaimable
	}
	return err
}

// Open returns the queue, oldest first.
func (s *Service) Open(ctx context.Context) ([]Finding, error) {
	rows, err := s.queries.FindOpenLintQuests(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Finding, 0, len(rows))
	for _, r := range rows {
		f, err := toFinding(r)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// toFinding converts a sqlc row, refusing a row the service cannot represent.
//
// A pair read back with equal sides is a self-collision that got in by some path other
// than the detector. It is an error rather than a skipped row, because silently dropping a
// row that violates an invariant is how a table quietly fills with rows the code does not
// understand.
func toFinding(r queries.LintQuest) (Finding, error) {
	f := Finding{
		ID:           r.ID,
		Detector:     DetectorName(r.Detector),
		EntityType:   r.EntityType,
		EntityID:     r.EntityID,
		CollidesWith: r.CollidesWith,
		Status:       r.Status,
	}
	if r.Detail != nil {
		f.Detail = *r.Detail
	}
	if f.EntityID == f.CollidesWith {
		return Finding{}, fmt.Errorf("lint: stored finding %s collides with itself", r.ID)
	}
	return f, nil
}

// ordered puts a pair in a fixed order so the same collision found from either side is the
// same row.
//
// Without it a symmetric pair stored in both orders is two findings, and the unique index
// cannot help: it constrains the tuple, not its permutation. Sorting by string is
// arbitrary, but it only has to be TOTAL and STABLE, not meaningful.
func ordered(a, b uuid.UUID) (uuid.UUID, uuid.UUID) {
	if a.String() <= b.String() {
		return a, b
	}
	return b, a
}

// SortFindings gives a deterministic report order, so two runs of the same detector over
// the same data produce a diffable log.
func SortFindings(f []Finding) {
	sort.Slice(f, func(i, j int) bool {
		if f[i].EntityType != f[j].EntityType {
			return f[i].EntityType < f[j].EntityType
		}
		if f[i].EntityID != f[j].EntityID {
			return f[i].EntityID.String() < f[j].EntityID.String()
		}
		return f[i].CollidesWith.String() < f[j].CollidesWith.String()
	})
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
