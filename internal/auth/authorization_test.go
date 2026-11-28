package auth

import (
	"context"
	"testing"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/models"
)

func TestAnonymousReadRequiresPublicAccessAndAnHTTPContext(t *testing.T) {
	old := *config.C
	defer func() { *config.C = old }()

	// This is what server.go sets for a visitor with no session: a ContextRoles
	// value holding a nil slice, distinct from a background context with no value.
	httpCtx := context.WithValue(context.Background(), ContextRoles, []models.RoleEnum(nil))

	config.C.PublicAccess = false
	if IsRole(httpCtx, models.RoleEnumRead) {
		t.Fatal("anonymous READ granted with public_access off")
	}

	config.C.PublicAccess = true
	if !IsRole(httpCtx, models.RoleEnumRead) {
		t.Fatal("anonymous READ refused with public_access on")
	}
	if IsRole(httpCtx, models.RoleEnumEdit) {
		t.Fatal("anonymous request must receive READ only, never EDIT")
	}
	if IsRole(context.Background(), models.RoleEnumRead) {
		t.Fatal("a background context must not inherit the anonymous grant")
	}
}
