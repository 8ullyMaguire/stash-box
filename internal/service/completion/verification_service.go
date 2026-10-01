package completion

// The database-backed half of §7.24.1. Phase 3a.
//
// verified_unknown.go holds the pure arithmetic; this file is the part that talks to
// the database, and the split is deliberate — the SCORE FORMULA stays a pure function
// a test can exercise with hand-built fixtures, while "which assertions are live" is a
// query that is separately tested. That is the same division the existing
// `*CompletionInputs` queries already use, and the reason they exist at all.
//
// # One score, one place
//
// SPEC §7.24.8 is explicit that this package must remain the ONLY definition of
// completion: "If you find yourself computing a score in a resolver or a page, that is
// the bug this phase is meant to prevent." So the overlay is applied HERE, on the way
// out of Score(), and not in the quest builder, not in the API resolver and not in a
// view. A caller that wants a score with suppressions applied calls
// PerformerWithVerifications; a caller that wants the raw score calls Performer, which
// is unchanged.
//
// The alternative — applying suppressions in each caller — would be six places to
// forget, and every one of them would report a confirmed-unknown field as a gap.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/stashapp/stash-box/internal/queries"
)

// nullUUIDFrom converts an optional source id for the queries boundary.
//
// Written as a function rather than inlined because the obvious inline form
//
//	uuid.NullUUID{UUID: *sourceID, Valid: sourceID != nil}
//
// dereferences sourceID BEFORE the nil check runs, so passing nil -- which is the
// COMMON case, since "I looked and there is nothing" is a legitimate assertion with no
// source -- panics. It panicked in the first integration test, which is the only place
// a nil sourceID exists.
//
// A source id is optional by design: 7.24.1's assertions are "I looked and there is
// nothing", and requiring a URL would push people to invent one.
func nullUUIDFrom(id *uuid.UUID) uuid.NullUUID {
	if id == nil {
		return uuid.NullUUID{}
	}
	return uuid.NullUUID{UUID: *id, Valid: true}
}

// timestamptzToTime unwraps the nullable timestamp at the queries boundary.
//
// asserted_at is NOT NULL with a DEFAULT NOW(), so Valid is true on every row that
// exists; an invalid one would mean the row was written outside the schema's
// guarantees. The zero time is returned rather than an error because a missing
// timestamp on an assertion is not worth failing a completion read over -- the
// assertion itself is still valid and still suppresses.
func timestamptzToTime(ts pgtype.Timestamptz) time.Time {
	if !ts.Valid {
		return time.Time{}
	}
	return ts.Time
}

// WithVerifications is a score plus the assertions that were folded into it.
//
// Returned rather than just the Result, because a UI showing "birthdate: confirmed
// unknown (not publicly knowable), asserted by <who>" needs the reason, and a caller
// that had to re-query to get it would be a second read path with its own idea of
// what counts as live.
type WithVerifications struct {
	Result
	// Assertions are the LIVE ones applied. Revoked assertions are absent, which is
	// the same rule the queries enforce in SQL.
	Assertions []Verification
}

// verificationsFor maps the stored rows onto the package's types.
//
// The stored field is a DOTTED path ("performer.birthdate") while the scorer works in
// bare Field names, and the entity type is a string. Stripping the prefix here rather
// than at the call sites is what keeps there one place that knows about the two
// spellings; a caller that stripped prefixes itself would eventually strip one that
// was not there and silently score the wrong field.
func verificationsFor(rows []queries.FieldVerificationState) []Verification {
	out := make([]Verification, 0, len(rows))
	for _, r := range rows {
		out = append(out, Verification{
			Field:      fieldFromStored(r.EntityType, r.Field),
			Reason:     ReasonCode(r.ReasonCode),
			AssertedBy: r.AssertedBy,
			AssertedAt: timestamptzToTime(r.AssertedAt),
		})
	}
	return out
}

// fieldFromStored strips the entity prefix from a stored field path.
//
// A stored path with no dot is taken as already-bare rather than rejected: the schema
// only checks that the field is non-blank, so "birthdate" is storable, and refusing to
// read it would turn a loose input into an unreadable row.
func fieldFromStored(entityType, stored string) Field {
	for i := 0; i < len(stored); i++ {
		if stored[i] == '.' {
			return Field(stored[i+1:])
		}
	}
	return Field(stored)
}

// storedField is the inverse: the path a field is stored under.
//
// Written rather than concatenated at the call site, because the prefix has to be the
// ENTITY TYPE and not whatever the caller happened to have. Storing a scene's date
// under "scene.date" while scoring it as a performer field is the kind of mismatch that
// produces a suppression that never applies — silently, and in the safe-looking
// direction of "the gap stays".
func storedField(entityType EntityType, f Field) string {
	return string(entityType) + "." + string(f)
}

// applyVerifications is the shared tail of every scored read.
//
// Every entity type routes through here rather than repeating the three steps, so a
// fourth entity type cannot get them in a different order.
func (s *Service) applyVerifications(ctx context.Context, entityType EntityType, id uuid.UUID, base Result) (WithVerifications, error) {
	rows, err := s.queries.ListFieldVerifications(ctx, listVerificationsParams(entityType, id))
	if err != nil {
		return WithVerifications{}, err
	}
	vs := verificationsFor(rows)
	return WithVerifications{
		Result:     ResultFromScore(base, vs),
		Assertions: vs,
	}, nil
}

// PerformerWithVerifications scores a performer with §7.24.1's suppressions applied.
func (s *Service) PerformerWithVerifications(ctx context.Context, id uuid.UUID) (WithVerifications, error) {
	base, err := s.Performer(ctx, id)
	if err != nil {
		return WithVerifications{}, err
	}
	return s.applyVerifications(ctx, EntityPerformer, id, base)
}

// SceneWithVerifications scores a scene with §7.24.1's suppressions applied.
func (s *Service) SceneWithVerifications(ctx context.Context, id uuid.UUID) (WithVerifications, error) {
	base, err := s.Scene(ctx, id)
	if err != nil {
		return WithVerifications{}, err
	}
	return s.applyVerifications(ctx, EntityScene, id, base)
}

// StudioWithVerifications scores a studio with §7.24.1's suppressions applied.
func (s *Service) StudioWithVerifications(ctx context.Context, id uuid.UUID) (WithVerifications, error) {
	base, err := s.Studio(ctx, id)
	if err != nil {
		return WithVerifications{}, err
	}
	return s.applyVerifications(ctx, EntityStudio, id, base)
}

// SiteWithVerifications scores a site with §7.24.1's suppressions applied.
func (s *Service) SiteWithVerifications(ctx context.Context, id uuid.UUID) (WithVerifications, error) {
	base, err := s.Site(ctx, id)
	if err != nil {
		return WithVerifications{}, err
	}
	return s.applyVerifications(ctx, EntitySite, id, base)
}

// TagWithVerifications scores a tag with §7.24.1's suppressions applied.
func (s *Service) TagWithVerifications(ctx context.Context, id uuid.UUID) (WithVerifications, error) {
	base, err := s.Tag(ctx, id)
	if err != nil {
		return WithVerifications{}, err
	}
	return s.applyVerifications(ctx, EntityTag, id, base)
}

// WithVerificationsFor scores ANY entity type by its discriminator.
//
// The switch is exhaustive over AllEntityTypes rather than defaulting to an error, so
// adding an entity type to that list without adding a case here is a compile-time
// problem instead of a runtime "unsupported". That is the whole reason AllEntityTypes
// exists as a slice rather than only as documentation.
//
// The default arm still returns an error rather than guessing: a caller that passes a
// bad type gets told, rather than receiving a score for the wrong entity.
func (s *Service) WithVerificationsFor(ctx context.Context, entityType EntityType, id uuid.UUID) (WithVerifications, error) {
	switch entityType {
	case EntityPerformer:
		return s.PerformerWithVerifications(ctx, id)
	case EntityScene:
		return s.SceneWithVerifications(ctx, id)
	case EntityStudio:
		return s.StudioWithVerifications(ctx, id)
	case EntitySite:
		return s.SiteWithVerifications(ctx, id)
	case EntityTag:
		return s.TagWithVerifications(ctx, id)
	default:
		// The same sentinel and the same wrapping Score() uses, so a caller can
		// errors.Is() one error type regardless of which entry point it called.
		return WithVerifications{}, fmt.Errorf("%w: %q", ErrUnknownEntityType, entityType)
	}
}

// listVerificationsParams builds the sqlc params for a stored field's entity type.
//
// The stored entity_type is TEXT-comparable to our EntityType string, so this is a
// conversion and not a mapping table.
func listVerificationsParams(entityType EntityType, id uuid.UUID) queries.ListFieldVerificationsParams {
	return queries.ListFieldVerificationsParams{
		EntityType: string(entityType),
		EntityID:   id,
	}
}

// AssertVerifiedUnknown records an assertion through the QUERIES directly.
//
// It exists so the schema is reachable and testable, and it is deliberately NOT the
// product write path: §7.24.1 says an assertion "is an edit, not a moderator field",
// so the supported route is an edit through internal/service/edit and consensus. This
// is the function that applies a verified edit's payload, and it takes the asserting
// user as an argument rather than reading it from context — because the apply path
// runs with the VOTER's context, not the original contributor's, and reading the
// context here would attribute the assertion to whoever closed the vote.
func (s *Service) AssertVerifiedUnknown(
	ctx context.Context,
	id uuid.UUID,
	entityType EntityType,
	entityID uuid.UUID,
	field Field,
	reason ReasonCode,
	assertedBy uuid.UUID,
	sourceID *uuid.UUID,
) (Verification, error) {
	row, err := s.queries.CreateFieldVerification(ctx, queries.CreateFieldVerificationParams{
		ID:         id,
		EntityType: string(entityType),
		EntityID:   entityID,
		Field:      storedField(entityType, field),
		ReasonCode: string(reason),
		AssertedBy: assertedBy,
		SourceID:   nullUUIDFrom(sourceID),
	})
	if err != nil {
		return Verification{}, err
	}
	return Verification{
		Field:      field,
		Reason:     ReasonCode(row.ReasonCode),
		AssertedBy: row.AssertedBy,
		AssertedAt: timestamptzToTime(row.AssertedAt),
	}, nil
}

// ErrNoAssertionToRevoke is returned when a consensus rejection arrives for a
// (entity, field) that has no live assertion.
//
// A sentinel rather than a bare error because the caller needs to tell "nothing to
// revoke" from "the revocation failed": the first is a normal outcome of a redelivered
// queue message and the second is an incident.
var ErrNoAssertionToRevoke = errors.New("no live assertion for that entity and field")

// RevokeVerifiedUnknown withdraws the live assertion about one (entity, field).
//
// KEYED ON (entity, field), NOT on the assertion's id, and that is the whole reason
// this method exists rather than a direct call to the query.
//
// A consensus rejection knows what was rejected -- "the assertion about this
// performer's birthdate" -- and not the row id, which was minted when the edit was
// applied and is not carried in the rejection's payload. Keyed on the id, every caller
// would have to look the id up first, and the first version of this method took an id
// directly, which made the integration test fail with a foreign-key violation because
// it naturally passed a fresh UUID. That is the API being wrong, not the test.
//
// The lookup uses GetFieldVerification, which already excludes revoked rows, so a
// second call finds nothing and returns ErrNoAssertionToRevoke -- the idempotence is
// in the LOOKUP rather than in a conflict clause, and it works for a reason that
// carries over if the storage changes.
func (s *Service) RevokeVerifiedUnknown(
	ctx context.Context,
	entityType EntityType,
	entityID uuid.UUID,
	field Field,
	revokedBy uuid.UUID,
) error {
	existing, err := s.queries.GetFieldVerification(ctx, queries.GetFieldVerificationParams{
		EntityType: string(entityType),
		EntityID:   entityID,
		Field:      storedField(entityType, field),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoAssertionToRevoke
		}
		return err
	}

	rid := uuid.Must(uuid.NewV7())
	if _, err := s.queries.RevokeFieldVerification(ctx, queries.RevokeFieldVerificationParams{
		ID:             rid,
		VerificationID: existing.ID,
		RevokedBy:      revokedBy,
	}); err != nil {
		return err
	}
	return nil
}
