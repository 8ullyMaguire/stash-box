//go:build integration

package api_test

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/api"
	dbtest "github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/dataloader"
	"github.com/stashapp/stash-box/internal/models"
)

// Anonymous reads are a public surface. None of the list resolvers may assume
// that a user row is present in the context.
func TestAnonymousListQueriesDoNotDereferenceAUser(t *testing.T) {
	f := dbtest.Factory()
	r := api.NewResolver(*f)
	q := r.Query()
	ctx := context.Background()

	var performersPanic any
	func() {
		defer func() { performersPanic = recover() }()
		got, err := q.QueryPerformers(ctx, models.PerformerQueryInput{Page: 1, PerPage: 1})
		require.NoError(t, err)
		require.NotNil(t, got)
		_, err = r.QueryPerformersResultType().Count(ctx, got)
		require.NoError(t, err)
		_, err = r.QueryPerformersResultType().Performers(ctx, got)
		require.NoError(t, err)
	}()
	assert.Nil(t, performersPanic, "performer query panicked with no user")

	var studiosPanic any
	func() {
		defer func() { studiosPanic = recover() }()
		got, err := q.QueryStudios(ctx, models.StudioQueryInput{Page: 1, PerPage: 1})
		require.NoError(t, err)
		require.NotNil(t, got)
	}()
	assert.Nil(t, studiosPanic, "studio query panicked with no user")

	var scenesPanic any
	func() {
		defer func() { scenesPanic = recover() }()
		got, err := q.QueryScenes(ctx, models.SceneQueryInput{Page: 1, PerPage: 1})
		require.NoError(t, err)
		require.NotNil(t, got)
		_, err = r.QueryScenesResultType().Count(ctx, got)
		require.NoError(t, err)
		_, err = r.QueryScenesResultType().Scenes(ctx, got)
		require.NoError(t, err)
	}()
	assert.Nil(t, scenesPanic, "scene query panicked with no user")

	var editsPanic any
	func() {
		defer func() { editsPanic = recover() }()
		got, err := q.QueryEdits(ctx, models.EditQueryInput{Page: 1, PerPage: 1})
		require.NoError(t, err)
		require.NotNil(t, got)
		_, err = r.QueryEditsResultType().Count(ctx, got)
		require.NoError(t, err)
		_, err = r.QueryEditsResultType().Edits(ctx, got)
		require.NoError(t, err)
	}()
	assert.Nil(t, editsPanic, "edit query panicked with no user")
}

func TestAnonymousFavoriteLoaderDoesNotDereferenceAUser(t *testing.T) {
	f := dbtest.Factory()
	r := api.NewResolver(*f)
	ctx := context.Background()
	ctx = context.WithValue(ctx, dataloader.GetLoadersKey(), dataloader.GetLoaders(ctx, *f))

	var loaderPanic any
	func() {
		defer func() { loaderPanic = recover() }()
		_, err := r.Performer().IsFavorite(ctx, &models.Performer{ID: uuid.Must(uuid.NewV4())})
		require.NoError(t, err)
	}()
	assert.Nil(t, loaderPanic, "favorite loader panicked with no user")
}
