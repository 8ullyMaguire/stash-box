package user

import (
	"strings"
	"testing"

	"github.com/stashapp/stash-box/internal/queries"
)

func TestGuestFoldRefusesAnUnhandledColumn(t *testing.T) {
	cols := []queries.ListGuestIdentityColumnsRow{
		{TableName: "edit_votes", ColumnName: "guest_id"},
		{TableName: "future_table", ColumnName: "guest_id"},
	}
	err := validateGuestColumns(cols)
	if err == nil {
		t.Fatal("unhandled guest_id column was accepted")
	}
	if !strings.Contains(err.Error(), "future_table") {
		t.Fatalf("error did not name the unhandled table: %v", err)
	}
}

func TestGuestFoldAcceptsTheHandledColumn(t *testing.T) {
	cols := []queries.ListGuestIdentityColumnsRow{
		{TableName: "edit_votes", ColumnName: "guest_id"},
	}
	if err := validateGuestColumns(cols); err != nil {
		t.Fatalf("handled column was refused: %v", err)
	}
}
