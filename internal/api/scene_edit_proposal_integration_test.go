//go:build integration

package api_test

// #25 inline creation of a missing studio, tag or performer from a scene edit.
//
// THE DESIGN UNDER TEST, and it is the reason these tests exist in this shape. Inline creation does NOT
// create the entity at submit time. `sceneEdit` is `@hasRole(role: EDIT)` while `studioCreate` is
// `@hasRole(role: MODIFY)`, so creating directly would escalate every EDIT-role author to MODIFY for the
// duration of one form — and would put an entity in the database that nobody voted on, which is what
// §3.3 exists to prevent. So the submit stages a PROPOSAL on the edit's jsonb payload, and the entity
// appears only when the edit is applied.
//
// These drive the real resolver rather than calling the service, because the role check lives on the
// GraphQL directive and a service-level test would pass while an EDIT-role user could still create a
// studio by another route.
//
// THE PROPERTIES, each a way the obvious implementation is wrong:
//
//  1. NOTHING IS CREATED AT SUBMIT TIME. The whole point: an unreviewed studio must not exist yet.
//  2. THE ENTITY APPEARS AT APPLY, and the scene points at it.
//  3. THE PAYLOAD IS REWRITTEN to reference the ID, so the edit afterwards reads "studio X" rather than
//     "create studio X" — a reviewer looking at an APPLIED edit must not be told it was a proposal.
//  4. REUSE, NOT DUPLICATE. If the entity appeared between submit and apply, attach the existing one.
//  5. A STUDIO ID AND A STUDIO PROPOSAL TOGETHER ARE REFUSED, not silently resolved in favour of one.
//  6. AN EMPTY PROPOSAL NAME IS REFUSED at submit, naming the field — `name` is NOT NULL on all three
//     tables, and a proposal with a blank name would fail at apply time on a different person's watch.

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/99designs/gqlgen/client"
	"github.com/gofrs/uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/models"
)

// proposalRunner carries the runner plus the scene the edit is staged against.
// EMBEDS editTestRunner RATHER THAN testRunner because it already carries testRunner and adds findEdit,
// which takes a uuid.UUID. Declaring findEdit here would shadow that one and the two would drift.
type proposalRunner struct {
	*editTestRunner
	// admin is used only to CREATE the scene and to APPROVE the edit. Both need more than EDIT:
	// `sceneCreate` is MODIFY and `approveEdit` is MODERATE. The author is an ordinary EDIT user, which
	// is the case the feature exists for.
	admin   *testRunner
	sceneID uuid.UUID
}

// newProposalRunner creates the scene as an admin and returns a runner whose context is an EDIT user.
func newProposalRunner(t *testing.T) *proposalRunner {
	t.Helper()

	admin := asAdmin(t)
	scene, err := admin.createTestScene(nil)
	require.NoError(t, err)
	sceneID, err := uuid.FromString(scene.ID)
	require.NoError(t, err)

	return &proposalRunner{
		editTestRunner: &editTestRunner{testRunner: *asEdit(t)},
		admin:          admin,
		sceneID:        sceneID,
	}
}

// approve applies the edit, as an admin. Separated from stage() so every test reads as
// "an EDIT user stages it, then it is applied" rather than hiding the two roles in one helper.
func (r *proposalRunner) approve(edit *models.Edit) (*models.Edit, error) {
	r.t.Helper()
	return r.admin.resolver.Mutation().ApproveEdit(r.admin.ctx, models.ApproveEditInput{ID: edit.ID})
}

// ptrT is named rather than called `ptr` because this package already has one taking a uuid.UUID
// (streak_integration_test.go:44), and a generic version under the same name would collide. It is
// generic rather than string-typed because the fields these tests set are `*string`.
func ptrT[T any](v T) *T { return &v }

// stage submits a scene MODIFY edit carrying the details, and returns the created edit.
//
// Raw GraphQL rather than the generated client, because `proposed_studio` etc. are new fields and the
// generated `createTestSceneEdit` helper's fragment does not select them. The VALUES go in through
// variables for the same reason the alias tests use them: an author-supplied name containing a quote must
// not be able to change the shape of the query being tested.
func (r *proposalRunner) stage(details models.SceneEditDetailsInput) (*models.Edit, error) {
	r.t.Helper()

	var resp struct {
		SceneEdit struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"sceneEdit"`
	}

	// The details go in as a VARIABLE rather than interpolated into the query text. gqlgen's client
	// encodes a Go struct as GraphQL input, so field naming is its problem rather than mine -- an earlier
	// attempt marshalled the struct with encoding/json and produced `{"Name": ...}` where the schema
	// wants `{"name": ...}`, and an author-supplied name containing a quote could have broken the query.
	query := `
		mutation StageProposal($details: SceneEditDetailsInput!) {
			sceneEdit(input: {
				edit: { id: %q, operation: MODIFY }
				details: $details
			}) {
				id
				status
			}
		}
	`

	if err := r.client.Post(fmt.Sprintf(query, r.sceneID.String()), &resp,
		client.Var("details", details)); err != nil {
		return nil, err
	}

	if len(resp.SceneEdit.ID) == 0 {
		return nil, fmt.Errorf("sceneEdit returned no edit; the mutation was refused")
	}
	parsed, err := uuid.FromString(resp.SceneEdit.ID)
	if err != nil {
		return nil, err
	}
	return r.findEdit(parsed), nil
}

// PROPERTY 1, the reason the feature exists: an unreviewed entity must NOT exist at submit time.
func TestAProposalCreatesNothingAtSubmitTime(t *testing.T) {
	s := newProposalRunner(t)

	const studioName = "Studio That Does Not Exist Yet"
	edit, err := s.stage(models.SceneEditDetailsInput{
		ProposedStudio: &models.StudioProposalInput{Name: studioName},
	})
	require.NoError(t, err)
	require.NotNil(t, edit)

	// Not created: the edit is a proposal, and an entity nobody voted on is exactly what §3.3 forbids.
	err = testutil.DB().QueryRow(context.Background(),
		`SELECT id FROM studios WHERE name = $1`, studioName).Scan(new(uuid.UUID))
	assert.Error(t, err, "the studio must not exist until the edit is APPLIED: creating it at submit "+
		"time would put an unreviewed entity in the database and escalate EDIT to MODIFY")
}

// PROPERTY 2 and 3: applying creates the entity, points the scene at it, and rewrites the payload.
func TestApplyingAProposalCreatesTheStudioAndRewritesThePayload(t *testing.T) {
	s := newProposalRunner(t)

	const studioName = "Studio Created By An Applied Proposal"
	edit, err := s.stage(models.SceneEditDetailsInput{
		ProposedStudio: &models.StudioProposalInput{Name: studioName},
	})
	require.NoError(t, err)

	applied, err := s.approve(edit)
	require.NoError(t, err)
	require.NotNil(t, applied, "approving a pending edit must return the applied edit")

	// Created.
	var studioID uuid.UUID
	err = testutil.DB().QueryRow(context.Background(),
		`SELECT id FROM studios WHERE name = $1`, studioName).Scan(&studioID)
	require.NoError(t, err, "applying the edit must create the proposed studio")

	// The scene points at it.
	var sceneStudio uuid.UUID
	err = testutil.DB().QueryRow(context.Background(),
		`SELECT studio_id FROM scenes WHERE id = $1`, s.sceneID).Scan(&sceneStudio)
	require.NoError(t, err)
	assert.Equal(t, studioID, sceneStudio,
		"the scene must end up pointing at the studio the proposal created, not at the one it had before")

	// PROPERTY 3: the payload no longer claims to be a proposal. A reviewer reading an APPLIED edit must
	// not be told the studio is being created, because it already was.
	// PROPERTY 3, asserted against the STORED ROW. That is the claim that matters: the edit page, the
	// diff and the activity log all read `edits.data`, so if the row still says "proposed_studio" then a
	// reviewer looking at an applied edit is told it was a proposal when it was not.
	var storedPayload []byte
	err = testutil.DB().QueryRow(context.Background(),
		`SELECT data FROM edits WHERE id = $1`, edit.ID).Scan(&storedPayload)
	require.NoError(t, err)

	var stored models.SceneEditData
	require.NoError(t, json.Unmarshal(storedPayload, &stored))
	require.NotNil(t, stored.New)
	assert.Nil(t, stored.New.ProposedStudio,
		"the STORED payload must reference the studio, not propose it: an applied edit that still reads "+
			"as a proposal misreports what happened to whoever reviews it afterwards")
	require.NotNil(t, stored.New.StudioID,
		"the studio id must be written into the payload, so the scene change and the creation stay linked")
	assert.Equal(t, studioID, *stored.New.StudioID)
}

// PROPERTY 4: REUSE. An entity that appeared between submit and apply is attached, not duplicated.
func TestAProposalReusesAnEntityThatAppearedInTheMeantime(t *testing.T) {
	s := newProposalRunner(t)

	const studioName = "Studio Someone Else Created First"

	// Another edit created it in the window between this author staging their proposal and it applying.
	existing, err := s.admin.createTestStudio(&models.StudioCreateInput{Name: studioName})
	require.NoError(t, err)
	existingStudioUUID, err := uuid.FromString(existing.ID)
	require.NoError(t, err)

	edit, err := s.stage(models.SceneEditDetailsInput{
		ProposedStudio: &models.StudioProposalInput{Name: studioName},
	})
	require.NoError(t, err)

	_, err = s.approve(edit)
	require.NoError(t, err)

	var count int
	err = testutil.DB().QueryRow(context.Background(),
		`SELECT count(*) FROM studios WHERE name = $1`, studioName).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count,
		"two studios with the same name is a defect the duplicate tooling exists to prevent, and an "+
			"author whose edit lands a week later must not be the one who creates it")
	assert.Equal(t, existingStudioUUID, studioIDOf(t, s.sceneID),
		"the scene must attach the studio that already existed")
}

// PROPERTY 5: an ambiguous studio slot is refused rather than resolved in favour of one branch. Silently
// picking one would let a client believe it set a value it did not.
func TestAStudioIDAndAProposalTogetherAreRefused(t *testing.T) {
	s := newProposalRunner(t)

	studio, err := s.admin.createTestStudio(nil)
	require.NoError(t, err)
	studioUUID, err := uuid.FromString(studio.ID)
	require.NoError(t, err)

	_, err = s.stage(models.SceneEditDetailsInput{
		StudioID:       &studioUUID,
		ProposedStudio: &models.StudioProposalInput{Name: "Ambiguous Studio"},
	})
	require.Error(t, err,
		"a scene edit proposes ONE studio: silently preferring either the id or the proposal would let a "+
			"client believe it had set a value it had not")
}

// PROPERTY 6: a blank name is refused at submit, where the author can see which field is wrong.
func TestAProposalWithABlankNameIsRefused(t *testing.T) {
	s := newProposalRunner(t)

	// `name` is NOT NULL on studios, tags and performers alike, so a blank proposal is an entity with no
	// way for any client to refer to it. Catching it now names the field; catching it at apply does not.
	_, err := s.stage(models.SceneEditDetailsInput{
		ProposedStudio: &models.StudioProposalInput{Name: "   "},
	})
	require.Error(t, err)
}

// Tags and performers are LISTS on a scene, so a proposal is ADDITIVE with the ids — unlike a studio,
// which is a single slot. A scene may name several tags and only one of them be new.
func TestProposedTagsAndPerformersAreAdditiveWithIDs(t *testing.T) {
	s := newProposalRunner(t)

	existingTag, err := s.admin.createTestTag(nil)
	require.NoError(t, err)
	existingTagUUID, err := uuid.FromString(existingTag.ID)
	require.NoError(t, err)

	const newTagName = "Tag Created By An Applied Proposal"
	edit, err := s.stage(models.SceneEditDetailsInput{
		TagIds:       []uuid.UUID{existingTagUUID},
		ProposedTags: []models.TagProposalInput{{Name: newTagName}},
	})
	require.NoError(t, err)

	_, err = s.approve(edit)
	require.NoError(t, err)

	// The pre-existing tag is still attached.
	var stillAttached bool
	err = testutil.DB().QueryRow(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM scene_tags WHERE scene_id = $1 AND tag_id = $2)`,
		s.sceneID, existingTagUUID).Scan(&stillAttached)
	require.NoError(t, err)
	assert.True(t, stillAttached,
		"a proposal is ADDITIVE with the ids: submitting one must not drop the tags already on the scene")

	// And the new one exists.
	var count int
	err = testutil.DB().QueryRow(context.Background(),
		`SELECT count(*) FROM tags WHERE name = $1`, newTagName).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}

// A BLANK NAME IS REFUSED FOR TAGS AND PERFORMERS TOO, not just for studios. `applyProposals` validates
// all three with the same ErrProposalNeedsName, and a copy-paste slip in one loop would ship an entity
// with a blank name — which `tags.name` / `performers.name` NOT NULL turns into a failure at APPLY time,
// on a different person's watch.
//
// Found by the mutation gate: a mutation removing the tag loop's validation left the suite green,
// because only the studio case was tested.
func TestAProposalWithABlankTagNameIsRefused(t *testing.T) {
	s := newProposalRunner(t)

	_, err := s.stage(models.SceneEditDetailsInput{
		ProposedTags: []models.TagProposalInput{{Name: "  "}},
	})
	require.Error(t, err,
		"a tag with a blank name cannot be referred to by any client, and tags.name is NOT NULL: "+
			"catching it here names the field, catching it at apply does not")
}

func TestAProposalWithABlankPerformerNameIsRefused(t *testing.T) {
	s := newProposalRunner(t)

	_, err := s.stage(models.SceneEditDetailsInput{
		ProposedPerformers: []models.PerformerProposalInput{{Name: ""}},
	})
	require.Error(t, err,
		"performers.name is NOT NULL for the same reason as tags.name, and the validation is the same "+
			"guard -- so it has to be tested for all three or it is only tested for one")
}

// An EDIT-role author must be able to submit a proposal. This is the property that would break first if
// the staging path picked up a MODIFY check somewhere.
func TestAnEditRoleUserCanSubmitAProposal(t *testing.T) {
	s := newProposalRunner(t)

	// asEdit gives the EDIT role, so this call succeeding IS the assertion.
	edit, err := s.stage(models.SceneEditDetailsInput{
		ProposedStudio: &models.StudioProposalInput{Name: "Studio From An Edit Role User"},
	})
	require.NoError(t, err)
	require.NotNil(t, edit)
	assert.Equal(t, models.VoteStatusEnumPending.String(), string(edit.Status),
		"the proposal is a normal pending edit: it goes through review like anything else")
}

func studioIDOf(t *testing.T, sceneID uuid.UUID) uuid.UUID {
	t.Helper()
	var studioID uuid.UUID
	require.NoError(t, testutil.DB().QueryRow(context.Background(),
		`SELECT studio_id FROM scenes WHERE id = $1`, sceneID).Scan(&studioID))
	return studioID
}

// auth and context are used by the runner's ctx; referenced so the imports are honest.
var _ = auth.ContextUser
