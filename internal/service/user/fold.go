package user

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/gates"
	"github.com/stashapp/stash-box/internal/queries"
)

func init() {
	gates.MarkEnforced("guest_upload_quarantine", "edit.countVotes + user.ActivateNewUser")
}

// The only table this build folds. Anything else carrying guest_id is a
// schema change the fold has not been taught about, and must refuse rather
// than silently leave someone's history behind.
var handledGuestTables = map[string]bool{"edit_votes": true}

func validateGuestColumns(rows []queries.ListGuestIdentityColumnsRow) error {
	unhandled := make([]string, 0)
	for _, row := range rows {
		if row.ColumnName == "guest_id" && !handledGuestTables[row.TableName] {
			unhandled = append(unhandled, row.TableName)
		}
	}
	if len(unhandled) == 0 {
		return nil
	}
	sort.Strings(unhandled)
	return fmt.Errorf("guest fold cannot handle guest_id on: %s", strings.Join(unhandled, ", "))
}

// FoldGuestVotes re-parents a guest's quarantined votes to a real account.
// It is called in the same transaction that creates the account, never from
// the trust service: tenure yes, score no.
func FoldGuestVotes(ctx context.Context, tx *queries.Queries, guestID string, userID uuid.UUID) error {
	if guestID == "" {
		return fmt.Errorf("guest fold needs a guest ID")
	}
	cols, err := tx.ListGuestIdentityColumns(ctx)
	if err != nil {
		return err
	}
	if err := validateGuestColumns(cols); err != nil {
		return err
	}

	// A user who already voted on the same edit keeps their own vote. Dropping
	// the guest duplicate satisfies both unique indexes and avoids inventing a
	// second opinion for one person.
	if err := tx.DeleteGuestVoteWhenUserAlreadyVoted(ctx, queries.DeleteGuestVoteWhenUserAlreadyVotedParams{
		GuestID: &guestID, UserID: uuid.NullUUID{UUID: userID, Valid: true},
	}); err != nil {
		return err
	}
	return tx.FoldGuestVotesToUser(ctx, queries.FoldGuestVotesToUserParams{
		GuestID: &guestID, UserID: uuid.NullUUID{UUID: userID, Valid: true},
	})
}
