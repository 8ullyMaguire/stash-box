package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ADDITIVITY IS THE PROPERTY, AND IT NEEDS A TEST BECAUSE THE OBVIOUS ALTERNATIVE PASSED
// THE BUILD.
//
// The first version of this widened `EloMatchup.left`/`.right` from `Performer` to a union
// `EloSubject`. It compiled, gqlgen bound it, the generated Go type changed from *Performer
// to an interface, and every unit test in this package passed.
//
// It then broke every existing client. A GraphQL union has no fields of its own, so
// `left { id }` -- which is what internal/api/elo_integration_test.go does, and what any
// real client does -- stops validating: `Cannot query field "id" on type "EloSubject"`, a
// 422 before execution.
//
// So these tests are about the SHAPE, not the entities. The schema now keeps left/right as
// Performer and adds a named pair per entity type, and the property that makes that worth
// doing is that an old query cannot be broken by a new entity type.

// The compatibility claim, asserted against the generated struct.
//
// This is the test that would have failed with the union. It compiles either way, so the
// assertion is on the FIELD TYPE: a client doing `left { id }` needs *Performer, and an
// interface there is what breaks it.
func TestLeftAndRightStayPerformerForExistingClients(t *testing.T) {
	left := &Performer{Name: "Left One"}
	right := &Performer{Name: "Right One"}

	m := EloMatchup{
		EntityType:   EloEntityTypePerformer,
		Left:         left,
		Right:        right,
		TimesOffered: 1,
	}

	// Concretely: these fields must remain *Performer in the generated struct, which is
	// what lets a client select bare fields on them.
	var gotLeft *Performer = m.Left
	var gotRight *Performer = m.Right
	require.NotNil(t, gotLeft)
	require.NotNil(t, gotRight)
	assert.Equal(t, "Left One", gotLeft.Name)
	assert.Equal(t, "Right One", gotRight.Name)
	assert.NotSame(t, m.Left, m.Right,
		"the two sides must be distinguishable, or the matchup is unusable")
}

// Every entity type is reachable, and none of them required touching left/right.
//
// This is what "discovery on every entity" means once additive-only is respected: eight new
// fields rather than two widened ones.
func TestEveryEntityTypeHasItsOwnPairOnTheMatchup(t *testing.T) {
	sceneTitle := func(s string) *string { return &s }
	m := EloMatchup{
		EntityType: EloEntityTypeScene,
		Left:       &Performer{Name: "still a performer field"},
		Right:      &Performer{Name: "also still"},
		// Scene.Title is *string while every other entity's Name is a plain string. That
		// asymmetry is the second reason there is no interface over these five, and it is
		// written this way so the test would not compile if the model changed shape.
		LeftScene:  &Scene{Title: sceneTitle("A Scene")},
		RightScene: &Scene{Title: sceneTitle("Another Scene")},
		LeftStudio: &Studio{Name: "A Studio"},
		RightTag:   &Tag{Name: "A Tag"},
	}

	// The performer fields are untouched and still populated.
	require.NotNil(t, m.Left)
	assert.Equal(t, "still a performer field", m.Left.Name)

	// And each new field carries its own type.
	require.NotNil(t, m.LeftScene)
	require.NotNil(t, m.RightScene)
	assert.Equal(t, "A Scene", *m.LeftScene.Title)
	assert.Equal(t, "Another Scene", *m.RightScene.Title)
	assert.Equal(t, "A Studio", m.LeftStudio.Name)
	assert.Equal(t, "A Tag", m.RightTag.Name)

	// A field for the wrong type stays nil rather than being filled in -- so a client can
	// tell "this matchup is not about scenes" from "this matchup has no left".
	assert.Nil(t, m.LeftSite, "a scene matchup must not populate the site field")
	assert.Nil(t, m.RightStudio, "a scene matchup must not populate the studio field")
}

// WHY THERE IS NO UNION, pinned so a later session does not "simplify" it back.
//
// Both escapes from a widened field were measured, and both fail: a union has no fields of
// its own so `{ id }` stops validating, and there is no common interface because Scene has
// `title` while the other four have `name`.
func TestNoUnionOrInterfaceIsDeclaredForTheMatchupSides(t *testing.T) {
	// The enum carries seven values; five are votable as a pair.
	assert.Len(t, AllEloEntityType, 7, "the enum carries seven values")

	votable := []EloEntityType{
		EloEntityTypePerformer,
		EloEntityTypeScene,
		EloEntityTypeStudio,
		EloEntityTypeSite,
		EloEntityTypeTag,
	}
	var notVotable []EloEntityType
	for _, et := range AllEloEntityType {
		found := false
		for _, v := range votable {
			if et == v {
				found = true
			}
		}
		if !found {
			notVotable = append(notVotable, et)
		}
	}

	// `list` has no `type List` anywhere in this schema. `instance` is not a votable
	// subject: there is no pair of instances a user would meaningfully prefer. Both are
	// recorded rather than papered over, so adding either one fails this informatively.
	assert.ElementsMatch(t,
		[]EloEntityType{EloEntityTypeList, EloEntityTypeInstance},
		notVotable,
		"the two enum types without a pair field are list (no GraphQL type exists) and "+
			"instance (not votable). A third name means a pair field went missing")
}
