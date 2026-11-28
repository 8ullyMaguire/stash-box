package edit

import (
	"testing"

	"github.com/stashapp/stash-box/internal/models"
)

func TestCountVotesIgnoresQuarantinedGuestVotes(t *testing.T) {
	guest := "guest-1"
	votes := []models.EditVote{
		{Vote: models.VoteTypeEnumAccept.String()},
		{Vote: models.VoteTypeEnumAccept.String(), GuestID: &guest},
	}
	accept, reject := countVotes(votes)
	if accept != 1 || reject != 0 {
		t.Fatalf("quarantined guest vote was counted: accept=%d reject=%d, want 1/0", accept, reject)
	}
}
