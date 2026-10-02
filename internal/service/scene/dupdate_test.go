//go:build integration

package scene_test

// The pre-submit duplicate check's DATE term (SPEC §7.26 phase B).
//
// The property is PRECISION-AWARE AGREEMENT. `scenes.date` is TEXT (migration 42 converted it from
// `date` so a partial date could be stored), and two submissions of one scene are routinely recorded
// at different precisions — one author knows the year, another the full date. Plain equality misses
// exactly that, which is the case the check exists for.
//
// These go through the real query against real rows, because the comparison lives in SQL and a
// test that re-implemented the prefix logic in Go would verify its own transcription rather than the
// query.

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/models"
)

// seedStudio writes a real studio row.
//
// The FK is load-bearing, not decoration: my first version invented a studio id and the insert
// failed on `scenes_studio_id_fkey`, which is the database correctly refusing a scene attributed to
// a studio that does not exist. A duplicate check seeded against phantom studios would be testing
// nothing.
func seedStudio(t *testing.T, name string) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := testutil.DB().Exec(context.Background(),
		`INSERT INTO studios (id, name, created_at, updated_at) VALUES ($1, $2, NOW(), NOW())`,
		id, name)
	require.NoError(t, err)
	return id
}

// seedScene writes a scene with a given title, studio and date, as the date TEXT it really is.
func seedScene(t *testing.T, title, date string, studioID *uuid.UUID) uuid.UUID {
	t.Helper()

	id := uuid.Must(uuid.NewV7())
	_, err := testutil.DB().Exec(context.Background(),
		`INSERT INTO scenes (id, title, date, studio_id, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, NOW(), NOW())`,
		id, title, nullable(date), nullableUUID(studioID))
	require.NoError(t, err)
	return id
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullableUUID(u *uuid.UUID) any {
	if u == nil {
		return nil
	}
	return *u
}

func str(s string) *string { return &s }

// findExisting runs the check the way the resolver does: through the service, not the query, so the
// input wiring is exercised too.
func findExisting(t *testing.T, title, date string, studioID *uuid.UUID) []string {
	t.Helper()
	// The nil guard is what keeps a broken harness a visible failure rather than a silent
	// vacuous pass: TestMain for this package lives in title_overflow_integration_test.go.
	db := testutil.DB()
	require.NotNil(t, db, "testutil.DB() is nil: this test must run under TestWithDatabase")

	input := models.QueryExistingSceneInput{Title: str(title), StudioID: studioID}
	if date != "" {
		input.Date = str(date)
	}

	found, err := testutil.Factory().Scene().FindExistingScenes(context.Background(), input)
	require.NoError(t, err)

	// `Scene.Title` is *string because the column is nullable. A row with no title cannot be
	// compared by title anyway, so it is rendered as the empty string rather than skipped -- and
	// the assertions below are all Contains/NotContains, so a nil title can never satisfy one by
	// accident.
	out := make([]string, 0, len(found))
	for _, s := range found {
		if s.Title == nil {
			out = append(out, "")
			continue
		}
		out = append(out, *s.Title)
	}
	return out
}

// ---- THE PRECISION CASES, which is the whole reason the term exists

// A row stored at YEAR precision matches a submission carrying the FULL date. One author knew only
// the year; the check must still find the scene.
func TestAYearPrecisionRowMatchesAFullDateSubmission(t *testing.T) {
	studio := seedStudio(t, "Studio A")
	seedScene(t, "The Long Afternoon", "2019", &studio)

	assert.Contains(t, findExisting(t, "The Long Afternoon", "2019-08-23", &studio), "The Long Afternoon",
		"a submitter with the full date must match a row recorded with only the year")
}

// And the reverse: a full-date row matches a year-only submission.
func TestAFullDateRowMatchesAYearSubmission(t *testing.T) {
	studio := seedStudio(t, "Studio A")
	seedScene(t, "Second Light", "2021-03-04", &studio)

	assert.Contains(t, findExisting(t, "Second Light", "2021", &studio), "Second Light",
		"a submitter who knows only the year must still match a fully recorded row")
}

// Month precision, both directions.
func TestMonthPrecisionAgreesWithADayInThatMonth(t *testing.T) {
	studio := seedStudio(t, "Studio A")
	seedScene(t, "Held Over", "2020-11", &studio)

	assert.Contains(t, findExisting(t, "Held Over", "2020-11-30", &studio), "Held Over")
	assert.Contains(t, findExisting(t, "Held Over", "2020-11", &studio), "Held Over")
}

// THE CASE THAT MUST NOT MATCH. A day in a DIFFERENT month is a different date, and calling it the
// same would show the author a real scene as a duplicate.
func TestADayInADifferentMonthDoesNotMatch(t *testing.T) {
	studio := seedStudio(t, "Studio A")
	seedScene(t, "Held Over", "2020-11", &studio)

	assert.NotContains(t, findExisting(t, "Held Over", "2020-12-30", &studio), "Held Over",
		"a different month is a different date, and a false merge is the expensive error here")
}

// Two different films of the SAME YEAR must not match. This is why the comparison is not "agree on
// the year": a year is not a date.
func TestTwoDifferentDaysOfTheSameYearDoNotMatch(t *testing.T) {
	studio := seedStudio(t, "Studio A")
	seedScene(t, "The Quiet Part", "2022-05-01", &studio)

	assert.NotContains(t, findExisting(t, "The Quiet Part", "2022-09-17", &studio), "The Quiet Part",
		"two different days of one year are two different dates")
}

// ---- the degradation and the independence

// Omitting the date leaves the check EXACTLY as strong as it was before: title plus studio. A
// caller who does not know the date still gets the match.
func TestOmittingTheDateLeavesTheTitleStudioMatchIntact(t *testing.T) {
	studio := seedStudio(t, "Studio A")
	seedScene(t, "Nightshift", "2018-07-01", &studio)

	assert.Contains(t, findExisting(t, "Nightshift", "", &studio), "Nightshift",
		"a submitter who does not know the date must still get the title+studio match")
}

// A different studio is a different film even with the same title and date, so the studio term is
// still required. This is what makes the date a REFINEMENT rather than a third independent route.
func TestTheSameTitleAndDateInADifferentStudioDoesNotMatch(t *testing.T) {
	studioA := seedStudio(t, "Studio A")
	studioB := seedStudio(t, "Studio B")
	seedScene(t, "Reprise", "2017-05-05", &studioA)

	assert.NotContains(t, findExisting(t, "Reprise", "2017-05-05", &studioB), "Reprise",
		"title plus date is not enough on its own; two studios can release the same title")
}
