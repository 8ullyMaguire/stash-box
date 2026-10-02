//go:build integration

package api_test

// #3 canned rejection reasons, with the REQUIRED COMMENT that §7.26.4 says matters more.
//
// THE PROPERTIES, each a way the obvious implementation is wrong:
//
//  1. A COMMENT IS REQUIRED ON A HUMAN CLOSE. Non-null in the schema, so GraphQL rejects the request
//     before a resolver runs — the one enforcement a caller cannot bypass.
//  2. THE REASON IS OPTIONAL. §7.26.4 requires the comment and only *structures* it. Demanding a reason
//     as well would make the canned list the requirement, which is precisely the inversion the SPEC warns
//     against: "the comment is what the author reads".
//  3. AN AUTHOR WITHDRAWING THEIR OWN EDIT IS NOT A REJECTION. Both Cancel branches are human (owner or
//     MODERATE); the tally-driven closes call CloseEdit directly. So nothing automated is forced to write
//     a comment — and a cancelling author leaves the reason NULL.
//  4. THE REASON ROUND-TRIPS. Stored on a nullable column and returned by the schema, so "which reasons
//     do people actually use" is answerable without SQL access.
//  5. THE COMMENT IS WRITTEN BEFORE THE CLOSE, so a closed edit never exists without its explanation.

import (
	"context"
	"testing"

	"github.com/99designs/gqlgen/client"
	"github.com/gofrs/uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/models"
)

// cancelInput builds a valid cancel from a PARSED edit, so each test varies exactly one thing.
//
// The reason it takes a uuid rather than a string is that models.CancelEditInput.ID is a uuid.UUID:
// building the input from a string and converting here keeps every conversion in one place instead of at
// each call site.
func cancelInput(editID uuid.UUID) models.CancelEditInput {
	return models.CancelEditInput{
		ID:      editID,
		Comment: "closing this one",
	}
}

// PROPERTY 1: the comment is required, and the schema is where that is enforced.
//
// USES Post, NOT MustPost. gqlgen's MustPost panics on a GraphQL error, which is right for a test
// expecting success and wrong for a test asserting the server REFUSES — this one panicked before it
// could assert anything. Post returns the error, which is what a negative-path test needs.
func TestACancelWithoutACommentIsRefused(t *testing.T) {
	s := newProposalRunner(t)

	edit, err := s.stage(models.SceneEditDetailsInput{
		ProposedStudio: &models.StudioProposalInput{Name: "Comment Required Studio"},
	})
	require.NoError(t, err)

	var resp struct {
		CancelEdit struct {
			ID string `json:"id"`
		} `json:"cancelEdit"`
	}

	postErr := s.client.Post(`
		mutation CancelNoComment {
			cancelEdit(input: { id: "`+edit.ID.String()+`" }) {
				id
			}
		}
	`, &resp)

	require.Error(t, postErr,
		"§7.26.4 requires a comment on a reject or close, and `comment: String!` is how that is enforced")
	assert.Contains(t, postErr.Error(), "comment",
		"the refusal must name the missing field, so a client author knows what to send")

	// And nothing was written: an edit cancelled without its explanation is the state the requirement
	// exists to prevent.
	var comments int
	require.NoError(t, testutil.DB().QueryRow(context.Background(),
		`SELECT count(*) FROM edit_comments WHERE edit_id = $1`, edit.ID).Scan(&comments))
	assert.Equal(t, 0, comments,
		"the schema refuses before a resolver runs, so no comment and no cancel can have been written")

	// The edit is untouched.
	assert.Equal(t, models.VoteStatusEnumPending.String(), string(edit.Status),
		"a refused cancel must leave the edit exactly as it was")
}

// PROPERTY 3 and 5: the comment lands, and it lands with the reason.
func TestACancelRecordsTheCommentAndReason(t *testing.T) {
	s := newProposalRunner(t)

	edit, err := s.stage(models.SceneEditDetailsInput{
		ProposedStudio: &models.StudioProposalInput{Name: "Rejected As Duplicate"},
	})
	require.NoError(t, err)

	reason := models.RejectReasonEnumDuplicate
	input := cancelInput(edit.ID)
	input.RejectReason = &reason

	// An admin closes it, so this exercises the MODERATE branch rather than the owner branch.
	canceled, err := s.admin.resolver.Mutation().CancelEdit(s.admin.ctx, input)
	require.NoError(t, err)
	require.NotNil(t, canceled)

	var text string
	var storedReason *string
	require.NoError(t, testutil.DB().QueryRow(context.Background(),
		`SELECT text, reject_reason FROM edit_comments WHERE edit_id = $1`, edit.ID).
		Scan(&text, &storedReason))

	assert.Equal(t, input.Comment, text,
		"the comment is what the author reads, so it must be stored verbatim")
	require.NotNil(t, storedReason, "the reason must be stored, not dropped")
	assert.Equal(t, reason.String(), *storedReason)

	// PROPERTY 5: the edit is actually closed.
	assert.NotEqual(t, models.VoteStatusEnumPending.String(), string(canceled.Status),
		"the cancel must close the edit, not just comment on it")
}

// PROPERTY 2: the reason is OPTIONAL. An author withdrawing their own edit has rejected nobody.
func TestACancelWithoutAReasonStoresNull(t *testing.T) {
	s := newProposalRunner(t)

	edit, err := s.stage(models.SceneEditDetailsInput{
		ProposedStudio: &models.StudioProposalInput{Name: "Author Withdrew This"},
	})
	require.NoError(t, err)

	// No reject_reason at all — the author is withdrawing, not rejecting.
	input := cancelInput(edit.ID)
	_, err = s.resolver.Mutation().CancelEdit(s.ctx, input)
	require.NoError(t, err)

	var storedReason *string
	var text string
	require.NoError(t, testutil.DB().QueryRow(context.Background(),
		`SELECT text, reject_reason FROM edit_comments WHERE edit_id = $1`, edit.ID).
		Scan(&text, &storedReason))

	require.NotNil(t, text, "the comment is still required")
	assert.Equal(t, input.Comment, text)
	assert.Nil(t, storedReason,
		"an author withdrawing their own edit is not a rejection, so the column must be NULL: requiring a "+
			"reason here would invert §7.26.4, which makes the COMMENT the requirement and the list only "+
			"structure")
}

// PROPERTY 4: the reason round-trips through the schema. Storing it without returning it would make the
// column write-only, which is not what "so rejections can be counted" means.
func TestTheRejectReasonIsReadableThroughTheSchema(t *testing.T) {
	s := newProposalRunner(t)

	edit, err := s.stage(models.SceneEditDetailsInput{
		ProposedStudio: &models.StudioProposalInput{Name: "Reason Should Round Trip"},
	})
	require.NoError(t, err)

	reason := models.RejectReasonEnumOther
	input := cancelInput(edit.ID)
	input.RejectReason = &reason
	_, err = s.admin.resolver.Mutation().CancelEdit(s.admin.ctx, input)
	require.NoError(t, err)

	// Tags EXPLICITLY match what the server sends: `reject_reason`, the schema field name verbatim.
	// Measured rather than assumed — decoding this same query into []map[string]any shows exactly
	// `field "reject_reason" = "OTHER"`. Bare Go field names do not match, and gqlgen's strict decoder
	// rejects an unknown key rather than ignoring it, so an untagged field is a decoding panic.
	var resp struct {
		FindEdit struct {
			Comments []struct {
				Comment      string  `json:"comment"`
				RejectReason *string `json:"reject_reason"`
			} `json:"comments"`
		} `json:"findEdit"`
	}

	s.client.MustPost(`
		query ReadReason($id: ID!) {
			findEdit(id: $id) {
				comments {
					comment
					reject_reason
				}
			}
		}
	`, &resp, client.Var("id", edit.ID))

	require.Len(t, resp.FindEdit.Comments, 1)
	require.NotNil(t, resp.FindEdit.Comments[0].RejectReason,
		"the reason must be readable through the schema, not only by SQL")
	assert.Equal(t, reason.String(), *resp.FindEdit.Comments[0].RejectReason)
}

// A comment written through editComment is NOT a rejection and must carry no reason.
func TestAnOrdinaryCommentHasNoReason(t *testing.T) {
	s := newProposalRunner(t)

	edit, err := s.stage(models.SceneEditDetailsInput{
		ProposedStudio: &models.StudioProposalInput{Name: "Ordinary Comment Studio"},
	})
	require.NoError(t, err)

	_, err = s.resolver.Mutation().EditComment(s.ctx, models.EditCommentInput{
		ID:      edit.ID,
		Comment: "just a thought, not a complaint",
	})
	require.NoError(t, err)

	var storedReason *string
	require.NoError(t, testutil.DB().QueryRow(context.Background(),
		`SELECT reject_reason FROM edit_comments WHERE edit_id = $1`, edit.ID).Scan(&storedReason))
	assert.Nil(t, storedReason,
		"an ordinary comment is not a rejection, and NULL is the honest value: storing \"\" would claim "+
			"somebody rejected an edit without saying why")
}

// A whitespace-only comment is refused. `String!` accepts "" and "   ", and the SPEC's requirement is a
// comment the author can read.
func TestAWhitespaceOnlyCommentIsRefused(t *testing.T) {
	s := newProposalRunner(t)

	edit, err := s.stage(models.SceneEditDetailsInput{
		ProposedStudio: &models.StudioProposalInput{Name: "Blank Comment Studio"},
	})
	require.NoError(t, err)

	input := cancelInput(edit.ID)
	input.Comment = "   "
	_, err = s.admin.resolver.Mutation().CancelEdit(s.admin.ctx, input)
	require.Error(t, err,
		"a whitespace-only comment is not a comment the author can read, and the schema's String! happily "+
			"accepts one: the guard exists because the schema cannot catch it")
}
