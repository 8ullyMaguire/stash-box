package sdbimport

// Source-qualified identity for imported records (docs/SPEC-full-two-source-import.md).
//
// The importer's old natural-key dedupe answers "is there a row with this name", which is the wrong question
// once two registries are in play: StashDB and FansDB can each publish a person with the same name, and the
// owner decided those are two local rows. The right question is "did THIS source's id already produce a local
// row", which is what this store answers. It is also what makes the scene import repeatable: scene creation
// is blind by design, so the identity check before it is the only thing standing between a re-run and a
// doubled catalogue.

import (
	"context"
	"errors"
	"fmt"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/stashapp/stash-box/internal/queries"
)

// ValidImportEntities is the importer's own vocabulary. It is deliberately a small closed set: a typo in a
// caller would otherwise create a namespace no later run would ever look in, and the row would look imported
// while every re-run created another one.
var ValidImportEntities = map[string]bool{
	"tag":       true,
	"site":      true,
	"studio":    true,
	"performer": true,
	"scene":     true,
}

// IdentityStore reads and writes the source-qualified identity tables.
type IdentityStore struct {
	q *queries.Queries
}

func NewIdentityStore(q *queries.Queries) *IdentityStore {
	return &IdentityStore{q: q}
}

func validateIdentityKey(source, entity, sourceID string) error {
	if source == "" {
		return errors.New("import identity source is empty")
	}
	if !ValidImportEntities[entity] {
		return fmt.Errorf("import identity entity %q is not one of tag, site, studio, performer, scene", entity)
	}
	if sourceID == "" {
		return errors.New("import identity source id is empty")
	}
	return nil
}

// Find returns the local row this source's id already produced, if any.
func (s *IdentityStore) Find(ctx context.Context, source, entity, sourceID string) (uuid.UUID, bool, error) {
	if err := validateIdentityKey(source, entity, sourceID); err != nil {
		return uuid.Nil, false, err
	}
	id, err := s.q.FindImportIdentity(ctx, queries.FindImportIdentityParams{
		Source: source, Entity: entity, SourceID: sourceID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, err
	}
	return id, true, nil
}

// Bind records that this source's id produced this local row. A repeat is a no-op; a second source id claiming
// the SAME local row is refused by the unique index and returned as an error rather than silently merging two
// upstream records.
func (s *IdentityStore) Bind(ctx context.Context, source, entity, sourceID string, localID uuid.UUID) error {
	if err := validateIdentityKey(source, entity, sourceID); err != nil {
		return err
	}
	if localID == uuid.Nil {
		return errors.New("import identity local id is nil")
	}
	err := s.q.InsertImportIdentity(ctx, queries.InsertImportIdentityParams{
		Source: source, Entity: entity, SourceID: sourceID, LocalID: localID,
	})
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return fmt.Errorf("%s/%s/%s: local row %s is already bound to another source id", source, entity, sourceID, localID)
	}
	return err
}

// identityFor is the importer's wrapper: an importer with no store (legacy unit tests) behaves as if no id
// had been seen, and production always has a store bound to the live database.
func (i *Importer) identityFor(ctx context.Context, entity, sourceID string) (uuid.UUID, bool, error) {
	if i.Identity == nil || i.Source == "" || sourceID == "" {
		return uuid.Nil, false, nil
	}
	return i.Identity.Find(ctx, i.Source, entity, sourceID)
}

func (i *Importer) bindIdentity(ctx context.Context, entity, sourceID string, localID uuid.UUID) error {
	if i.Identity == nil || i.Source == "" || sourceID == "" || i.DryRun {
		return nil
	}
	return i.Identity.Bind(ctx, i.Source, entity, sourceID, localID)
}

// FindImage returns the local image row stored for one source URL, if any.
func (s *IdentityStore) FindImage(ctx context.Context, source, sourceURL string) (uuid.UUID, bool, error) {
	if source == "" || sourceURL == "" {
		return uuid.Nil, false, errors.New("image identity needs a source and a source URL")
	}
	id, err := s.q.FindImageIdentity(ctx, queries.FindImageIdentityParams{
		Source: source, SourceUrl: sourceURL,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, err
	}
	return id, true, nil
}

// BindImage records that one source URL already became one local image. Re-fetching the same bytes on every
// repeat walk is days of traffic for no new data, so this check happens BEFORE any HTTP request.
func (s *IdentityStore) BindImage(ctx context.Context, source, sourceURL string, imageID uuid.UUID) error {
	if source == "" || sourceURL == "" {
		return errors.New("image identity needs a source and a source URL")
	}
	if imageID == uuid.Nil {
		return errors.New("image identity image id is nil")
	}
	return s.q.InsertImageIdentity(ctx, queries.InsertImageIdentityParams{
		Source: source, SourceUrl: sourceURL, ImageID: imageID,
	})
}
