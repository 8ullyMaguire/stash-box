//go:build integration

package api_test

// `require_scene_date`: an instance chooses whether a scene must carry a date.
//
// THE UNIT TESTS (internal/service/scene) prove what the guard DECIDES. These prove the chain is WIRED:
// the nullable schema field lets an undated request reach the service, the service reads the config, and the
// scene is stored. A guard that is correct but never called passes every unit test.
//
// PROVED IN BOTH DIRECTIONS, because a guard that always refuses passes the "off" direction's absence of an
// error just as well as one that always accepts — and an undated scene silently becoming storable on every
// instance would be exactly the kind of change nobody asked for.

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/models"
)

// The flag is process-global, so a test that leaves it flipped changes every later test in this package.
// The cleanup is the important line in this file.
func withSceneDatePolicy(t *testing.T, required bool) {
	t.Helper()
	previous := config.C.RequireSceneDate
	config.C.RequireSceneDate = required
	t.Cleanup(func() { config.C.RequireSceneDate = previous })
}

// WITH the flag OFF, an undated scene is created and STORED — and the stored row really has no date, which is
// the part that proves the value was not silently defaulted somewhere in the converter.
func TestAnUndatedSceneIsCreatedWhenTheFlagAllowsIt(t *testing.T) {
	withSceneDatePolicy(t, false)
	admin := asAdmin(t)

	scene, err := admin.createTestScene(&models.SceneCreateInput{
		Title:        pStr("undated, allowed"),
		Fingerprints: []models.FingerprintEditInput{},
	})
	require.NoError(t, err, "with require_scene_date off an undated scene must be created")

	// `findScene` is a graphqlClient method returning only the scene, so there is no error to check here.
	// `require.NoError` on the create above is what guarantees this is non-nil.
	stored, err := admin.client.findScene(mustParseUUID(t, scene.ID))
	require.NoError(t, err, "the scene was just created; finding it must not fail")

	// `sceneOutput.Date` is tagged `release_date`, not `date` — the schema deprecated Scene.date in favour of
	// release_date, so this reads the field the client would actually receive.
	assert.Nil(t, stored.Date,
		"the stored scene must have NO date, not a default one: the converter passes the nil through, and "+
			"this asserts that rather than trusting it")
}

// WITH the flag ON, the same request is refused — and refused with an error that NAMES the flag, because a
// caller who cannot tell an operator's policy from a bug has no way to resolve it.
func TestAnUndatedSceneIsRefusedWhenTheFlagRequiresOne(t *testing.T) {
	withSceneDatePolicy(t, true)
	admin := asAdmin(t)

	// THE RAW CLIENT, NOT createTestScene.
	//
	// `createTestScene` calls `s.t.Errorf` when the create fails, so it is only usable where success is
	// expected — and this is the one test that requires failure. Calling it here made the guard's correct
	// refusal read as an unexpected error, before `require.Error` was ever reached.
	_, err := admin.client.createScene(models.SceneCreateInput{
		Title:        pStr("undated, should be refused"),
		Fingerprints: []models.FingerprintEditInput{},
	})

	require.Error(t, err, "with require_scene_date on an undated scene must be refused")
	assert.Contains(t, err.Error(), "require_scene_date",
		"the error must name the flag so an admin knows what to change")
}

// A PARTIAL DATE is a date. It is accepted under EITHER policy, which is the property that makes the setting
// usable: an operator who insists on dates still gets `2024-07`, so a contributor who does not know the day
// is not forced to either invent one or leave the field empty.
func TestAPartialDateIsAcceptedUnderEitherPolicy(t *testing.T) {
	for _, required := range []bool{true, false} {
		required := required
		t.Run(map[bool]string{true: "required", false: "allowed"}[required], func(t *testing.T) {
			withSceneDatePolicy(t, required)
			admin := asAdmin(t)

			scene, err := admin.createTestScene(&models.SceneCreateInput{
				Title:        pStr("partially dated"),
				Date:         pStr("2024-07"),
				Fingerprints: []models.FingerprintEditInput{},
			})
			require.NoError(t, err, "a partial date satisfies a requirement for a date")
			stored, err := admin.client.findScene(mustParseUUID(t, scene.ID))
			require.NoError(t, err)
			assert.NotNil(t, stored.Date, "and it must be STORED, not discarded")
		})
	}
}
