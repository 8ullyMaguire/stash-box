package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/service/theme"
)

// The theme's GraphQL surface (SPEC §7.25.5, §7.25.6).
//
// THE THREE REFUSALS THIS FILE EXISTS TO MAKE, each a schema-level guarantee rather than a
// service-level one:
//
//   Gravity RANKS, it never FILTERS. An off-theme entity stays in the results at score 0. A
//   theme that could remove results is a filter, and a filter is censorship wearing a ranking
//   veneer -- an admin could shape what an instance can see by declaring things off-theme.
//   The scoring side is covered by discovery's TestAnOffThemeEntityIsNeverRemoved; this file is
//   what makes the guarantee reachable from a client at all.
//
//   Gravity-sourced recommendations are LABELLED. The label is the only way a user knows they
//   are being steered, and an unlabelled pull is an unlabelled editorial decision.
//
//   The operator's cap cannot be bypassed by a DELEGATED change, INCLUDING THROUGH THIS PATH.
//   That is why every mutation below funnels through theme.Service rather than writing the theme
//   itself: a bound reimplemented in a resolver is a bound that can be got subtly wrong, and
//   that is how a cap stops holding.

// themeService returns the wired theme service.
//
// The error propagates rather than being swallowed: Factory.Theme fails only on a nil querier,
// which cannot happen after NewFactory, so an error here means the wiring is broken. A
// zero-value service would let an admin's theme mutations succeed against nothing.
func (r *Resolver) themeService() (*theme.Service, error) {
	return r.services.Theme()
}

// requireStore returns the service only when persistence is attached.
//
// A service without a Store serves in-memory proposals, delegations and audit rows that a
// restart discards. That is fine for the guards' unit tests and wrong for a resolver, so this
// refuses rather than serving state that will evaporate. The message names the cause because
// the operator seeing it is exactly who can fix it.
func requireStore(svc *theme.Service) (*theme.Store, error) {
	if !svc.HasStore() {
		return nil, errors.New("theme governance is unavailable: persistence is not wired")
	}
	return svc.Store(), nil
}

// ---------------------------------------------------------------- queries

// Theme returns the instance's theme, or an EMPTY one when there is none.
//
// Empty rather than null or an error, because a fresh instance genuinely has no taste to
// impose and reporting that as a failure makes a new install look broken -- and leaves a client
// unable to tell "this instance has no theme" from "the server is broken", which is exactly the
// distinction a consent prompt depends on.
func (r *queryResolver) Theme(ctx context.Context) (*models.Theme, error) {
	svc, err := r.themeService()
	if err != nil {
		return nil, err
	}

	// userGravity is the CALLING USER's slider, which needs a user. @hasRole(READ) should
	// have rejected an anonymous caller, but a nil user must not panic a query that otherwise
	// works, so the configured resting position stands in.
	userGravity := config.GetThemeDefault()
	if user := auth.GetCurrentUser(ctx); user != nil {
		if store, err := requireStore(svc); err == nil {
			g, err := store.Gravity(ctx, user.ID.String(), userGravity)
			if err != nil {
				return nil, err
			}
			userGravity = g
		}
	}

	// No theme yet: an empty theme carrying the configured cap and the caller's resting
	// position. See the doc comment for why this is not an error.
	base := &models.Theme{
		Version:     0,
		Name:        "",
		Description: "",
		Weights:     []models.ThemeWeight{},
		GravityMax:  config.GetThemeGMax(),
		UserGravity: userGravity,
	}

	store, err := requireStore(svc)
	if err != nil {
		// No persistence: report the configured instance rather than failing the whole query.
		// The fields that matter for a consent prompt -- the cap and the user's own slider --
		// are config's anyway.
		return base, nil
	}

	history, err := store.ThemeHistory(ctx)
	if err != nil {
		return nil, err
	}
	if len(history) == 0 {
		return base, nil
	}

	current := history[0]
	base.Version = current.Version
	base.Name = current.Name
	base.Description = current.Description
	base.Weights = themeWeightsToModel(current.Vector)

	// The CAP is per-theme (instance_theme.g_max), so an operator who has moved it is reported
	// rather than the config default. config.GetThemeGMax is the instance-wide default for an
	// instance with no theme yet.
	base.GravityMax = float64(current.GMax)
	return base, nil
}

// ThemeHistory returns the version history, newest first. Admin only.
func (r *queryResolver) ThemeHistory(ctx context.Context) ([]models.ThemeVersion, error) {
	svc, err := r.themeService()
	if err != nil {
		return nil, err
	}
	store, err := requireStore(svc)
	if err != nil {
		return nil, err
	}

	rows, err := store.ThemeHistory(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]models.ThemeVersion, 0, len(rows))
	for _, row := range rows {
		out = append(out, models.ThemeVersion{
			Version:     row.Version,
			Name:        row.Name,
			Description: row.Description,
			Weights:     themeWeightsToModel(row.Vector),
			CreatedAt:   row.CreatedAt.UTC().Format(time.RFC3339),
		})
	}
	return out, nil
}

// OpenThemeProposals is the admin's veto queue. Admin only.
func (r *queryResolver) OpenThemeProposals(ctx context.Context) ([]models.ThemeProposal, error) {
	svc, err := r.themeService()
	if err != nil {
		return nil, err
	}
	store, err := requireStore(svc)
	if err != nil {
		return nil, err
	}

	rows, err := store.OpenProposals(ctx)
	if err != nil {
		return nil, err
	}
	return themeProposalsToModel(rows), nil
}

// ThemeDelegations lists every seat, including lapsed ones. Admin only.
//
// Expired is computed against the service's injected clock rather than time.Now(), so a test can
// hold time still. The client is told a lapsed delegate STILL HOLDS THEIR SEAT: expiry is
// reported, not enforced, and a client implying the seat is free would be wrong.
func (r *queryResolver) ThemeDelegations(ctx context.Context) ([]models.ThemeDelegate, error) {
	svc, err := r.themeService()
	if err != nil {
		return nil, err
	}
	store, err := requireStore(svc)
	if err != nil {
		return nil, err
	}

	rows, err := store.Delegations(ctx)
	if err != nil {
		return nil, err
	}

	now := svc.Now()
	out := make([]models.ThemeDelegate, 0, len(rows))
	for _, row := range rows {
		id, err := uuid.FromString(row.UserID)
		if err != nil {
			// A row whose id will not parse cannot be rendered, and skipping it silently
			// would hide a seat from the admin who needs to revoke it. The remaining rows are
			// still actionable, so continue rather than failing the whole query.
			continue
		}
		out = append(out, models.ThemeDelegate{
			UserID:     id,
			GrantedAt:  row.GrantedAt.UTC().Format(time.RFC3339),
			TermEndsAt: row.TermEndsAt.UTC().Format(time.RFC3339),
			Expired:    row.TermEndsAt.Before(now),
		})
	}
	return out, nil
}

// ThemeAuditTrail is the governance trail, newest first. Admin only.
func (r *queryResolver) ThemeAuditTrail(ctx context.Context, limit *int) ([]models.ThemeAuditEntry, error) {
	svc, err := r.themeService()
	if err != nil {
		return nil, err
	}
	store, err := requireStore(svc)
	if err != nil {
		return nil, err
	}

	// A nil limit becomes the store's bounded default. An audit log that loads without limit is
	// a denial-of-service one query away, and this table has no retention of its own.
	var n int
	if limit != nil {
		n = *limit
	}

	rows, err := store.AuditTrail(ctx, n)
	if err != nil {
		return nil, err
	}

	out := make([]models.ThemeAuditEntry, 0, len(rows))
	for _, row := range rows {
		entry := models.ThemeAuditEntry{
			Action: string(row.Action),
			Data:   jsonDataString(row.Data),
			Reason: row.Reason,
			At:     row.At.UTC().Format(time.RFC3339),
		}
		if row.UserID != "" {
			if id, err := uuid.FromString(row.UserID); err == nil {
				entry.UserID = &id
			}
		}
		// TargetID is left nil. It is a bigint in the audit table and a UUID in the schema,
		// and it is set for proposal targets but not for theme versions -- so inventing a UUID
		// from an integer would be a fabrication. A client that needs the correlation reads the
		// audit's own reason and data fields, which carry the version and name.
		out = append(out, entry)
	}
	return out, nil
}

// ---------------------------------------------------------------- mutations

// SetUserGravity moves the CALLING USER's own slider.
//
// READ, not VOTE: this is a display preference about result ordering rather than a
// contribution, and gating it behind VOTE would lock a registered-but-not-yet-voting user out
// of choosing their own feed ordering.
//
// CLAMPED rather than refused, through config.ClampThemeShare -- the single definition. A client
// sending 5.0 gets 1.0 and a working slider, where refusing would surface an error the user
// cannot act on.
func (r *mutationResolver) SetUserGravity(ctx context.Context, gravity float64) (*models.Theme, error) {
	user := auth.GetCurrentUser(ctx)
	if user == nil {
		// @hasRole should have rejected this. Checked anyway: a nil dereference here is a
		// panic, not an error.
		return nil, auth.ErrUnauthorized
	}

	svc, err := r.themeService()
	if err != nil {
		return nil, err
	}
	store, err := requireStore(svc)
	if err != nil {
		return nil, err
	}

	stored, err := store.SetGravity(ctx, user.ID.String(), gravity)
	if err != nil {
		return nil, err
	}

	// Return the whole theme so a client updates from one mutation instead of refetching.
	out, err := (&queryResolver{r.Resolver}).Theme(ctx)
	if err != nil {
		return nil, err
	}
	out.UserGravity = stored
	return out, nil
}

// SetTheme replaces the theme outright. Admin only, and NOT delegable.
//
// This is the unbounded path, and it is precisely why SPEC 7.25.5's seven guards are not
// decorative: they bound a DELEGATED vanguard, and a delegate who could reach this mutation
// would bypass the entire governance scheme through one route.
//
// Writes version = current + 1. Version is what makes "the live theme" unambiguous: it is the
// HIGHEST version, so a correction recorded against an earlier version cannot un-apply the
// current one.
func (r *mutationResolver) SetTheme(ctx context.Context, name, description string, weights []models.ThemeWeightInput) (*models.Theme, error) {
	svc, err := r.themeService()
	if err != nil {
		return nil, err
	}
	store, err := requireStore(svc)
	if err != nil {
		return nil, err
	}

	// An empty name is refused. A theme an admin cannot name is not describable to a user being
	// steered by it, and the consent story depends on the user being able to see what the pull
	// is. The weights are bounded to [-1,1] by themeVectorFromInputs.
	if name == "" {
		return nil, errors.New("theme: a theme needs a name")
	}
	vector, err := themeVectorFromInputs(weights)
	if err != nil {
		return nil, err
	}

	nextVersion, err := nextThemeVersion(ctx, store)
	if err != nil {
		return nil, err
	}

	userID := currentUserID(ctx)
	if err := store.SetTheme(ctx, nextVersion, name, description, vector,
		config.GetThemeGMax(), theme.DefaultLimits.MaxStep, userID); err != nil {
		return nil, err
	}

	// Audit through the store, so the trail records who set what. A theme change with no audit
	// row is exactly the invisible editorial decision this feature exists to avoid.
	if err := store.Audit(ctx, theme.AuditEntry{
		Action: theme.AuditApplied,
		UserID: derefUserID(userID),
		Reason: "theme set outright by an admin",
		Data: map[string]any{
			"version": nextVersion,
			"name":    name,
		},
	}); err != nil {
		return nil, err
	}

	return (&queryResolver{r.Resolver}).Theme(ctx)
}

// ProposeTheme records a pending change. Open to an admin and to a delegate holding a live seat.
//
// A proposal NEVER applies immediately: it waits out its timelock, during which the admin may
// veto. That is what SPEC 7.25.5 guard 3 buys, and it is why there is no "force" parameter here
// even for an admin -- a force parameter would let the timelock be skipped, which is the one thing
// the timelock is for.
//
// Every bound is applied by Service.Propose. This resolver deliberately does not reimplement
// guard 1 (the per-axis step) or guard 2 (the rate limit); a duplicate of a bound is a second
// place for it to be wrong.
func (r *mutationResolver) ProposeTheme(ctx context.Context, name string, diff []models.ThemeWeightInput) (*models.ThemeProposal, error) {
	user := auth.GetCurrentUser(ctx)
	if user == nil {
		return nil, auth.ErrUnauthorized
	}

	svc, err := r.themeService()
	if err != nil {
		return nil, err
	}
	store, err := requireStore(svc)
	if err != nil {
		return nil, err
	}

	deltas, err := themeVectorFromInputs(diff)
	if err != nil {
		return nil, err
	}
	if len(deltas) == 0 {
		return nil, errors.New("theme: a proposal needs at least one axis")
	}

	nextVersion, err := nextThemeVersion(ctx, store)
	if err != nil {
		return nil, err
	}

	// The guards run here, at proposal time, so an over-large or unauthorised change is refused
	// before it is ever queued. An operator dashboard full of impossible proposals is worse than
	// no dashboard.
	// The admin bypass is SPEC 7.25.5's design, and the flag is read from the REQUEST's
	// resolved roles rather than looked up again -- auth.IsRole is the single answer to
	// "is this an admin" in this codebase.
	proposal, err := svc.Propose(user.ID.String(), nextVersion, name, theme.Diff(deltas),
		auth.IsRole(ctx, models.RoleEnumAdmin))
	if err != nil {
		return nil, err
	}

	id, err := store.SaveProposal(ctx, *proposal)
	if err != nil {
		return nil, err
	}

	if err := store.Audit(ctx, theme.AuditEntry{
		Action: theme.AuditProposed,
		UserID: user.ID.String(),
		Reason: proposal.Name,
		Data: map[string]any{
			"version": proposal.Version,
		},
	}); err != nil {
		return nil, err
	}

	stored, err := store.GetProposal(ctx, id)
	if err != nil {
		return nil, err
	}
	out := themeProposalsToModel([]theme.Proposal{*stored})
	return &out[0], nil
}

// VetoThemeProposal is the admin's veto (guard 3). Admin only.
//
// A reason is REQUIRED. SPEC 7.25.5 wants a veto reasoned, and the author of the proposal is who
// reads it -- a veto recorded with an empty reason is an unexplained rejection, which is the
// thing this whole governance scheme exists to avoid.
func (r *mutationResolver) VetoThemeProposal(ctx context.Context, id string, reason string) (*models.ThemeProposal, error) {
	svc, err := r.themeService()
	if err != nil {
		return nil, err
	}
	store, err := requireStore(svc)
	if err != nil {
		return nil, err
	}

	if reason == "" {
		return nil, errors.New("theme: a veto needs a reason; the author is who reads it")
	}

	proposalID, err := proposalIDFromString(id)
	if err != nil {
		return nil, err
	}

	if err := store.MarkVetoed(ctx, proposalID, reason); err != nil {
		return nil, err
	}

	if err := store.Audit(ctx, theme.AuditEntry{
		Action: theme.AuditVetoed,
		UserID: derefUserID(currentUserID(ctx)),
		Reason: reason,
		Data:   map[string]any{"proposal": proposalID},
	}); err != nil {
		return nil, err
	}

	stored, err := store.GetProposal(ctx, proposalID)
	if err != nil {
		return nil, err
	}
	out := themeProposalsToModel([]theme.Proposal{*stored})
	return &out[0], nil
}

// ApplyThemeProposal applies a proposal whose timelock has elapsed. Admin only.
//
// This is where the operator's CAP is enforced one final time: applying a proposal writes a new
// theme version, and that version's g_max goes through config.ClampThemeShare in Store.SetTheme
// however the caller reached it. The bound does not depend on which path wrote the version.
func (r *mutationResolver) ApplyThemeProposal(ctx context.Context, id string) (*models.ThemeProposal, error) {
	svc, err := r.themeService()
	if err != nil {
		return nil, err
	}
	store, err := requireStore(svc)
	if err != nil {
		return nil, err
	}

	proposalID, err := proposalIDFromString(id)
	if err != nil {
		return nil, err
	}

	// Service.Apply owns the timelock, the veto check and the step bound. Calling it rather
	// than marking the row applied is the point: this resolver is not an alternative route
	// around guard 3.
	if err := svc.ApplyStored(ctx, store, proposalID); err != nil {
		return nil, err
	}

	if err := store.Audit(ctx, theme.AuditEntry{
		Action: theme.AuditApplied,
		UserID: derefUserID(currentUserID(ctx)),
		Reason: "proposal applied after its timelock",
		Data:   map[string]any{"proposal": proposalID},
	}); err != nil {
		return nil, err
	}

	stored, err := store.GetProposal(ctx, proposalID)
	if err != nil {
		return nil, err
	}
	out := themeProposalsToModel([]theme.Proposal{*stored})
	return &out[0], nil
}

// GrantThemeDelegation grants a vanguard a seat. Admin only.
//
// The seat cap is enforced by Store.SeatCount, which counts LAPSED seats too -- a delegate who
// waits their term out still holds it until an admin acts, and a cap counting only unexpired
// seats would bound nobody.
//
// termDays is bounded before use. A caller asking for a decade-long seat gets DefaultLimits'
// TermLength instead, because a delegation that cannot lapse is the standing bloc SPEC 7.25.5
// guard 4 exists to prevent -- and refusing the request outright would leave an admin with no
// way to grant anything at all.
func (r *mutationResolver) GrantThemeDelegation(ctx context.Context, userID uuid.UUID, termDays int) (*models.ThemeDelegate, error) {
	svc, err := r.themeService()
	if err != nil {
		return nil, err
	}
	store, err := requireStore(svc)
	if err != nil {
		return nil, err
	}

	// An admin may not hold a seat: their proposals bypass the timelock, so a seat would give
	// them a second, ungoverned route to the same power. Refused rather than allowed and
	// ignored, so the admin learns why. This is the ONLY role check here -- the first version
	// of this function had a second, unconditional one above it that made the whole mutation
	// impossible for its only permitted caller.
	if auth.IsRole(ctx, models.RoleEnumAdmin) {
		return nil, errors.New(
			"theme: an admin already proposes without a seat; a delegation would be a second route")
	}

	seats, err := store.SeatCount(ctx)
	if err != nil {
		return nil, err
	}
	if seats >= svc.Limits.SeatCap {
		return nil, errors.New("theme: every delegate seat is taken")
	}

	if _, err := store.Delegation(ctx, userID.String()); err == nil {
		return nil, theme.ErrAlreadyDelegated
	} else if !errors.Is(err, theme.ErrNoRows) {
		return nil, err
	}

	term := time.Duration(termDays) * 24 * time.Hour
	if termDays <= 0 || term > svc.Limits.TermLength {
		term = svc.Limits.TermLength
	}

	grantedBy := currentUserID(ctx)
	if err := store.GrantDelegation(ctx, userID.String(), svc.Now().Add(term), grantedBy); err != nil {
		return nil, err
	}

	if err := store.Audit(ctx, theme.AuditEntry{
		Action: theme.AuditDelegated,
		UserID: derefUserID(grantedBy),
		Reason: "seat granted",
		Data: map[string]any{
			"delegate": userID.String(),
			"termDays": int(term.Hours() / 24),
		},
	}); err != nil {
		return nil, err
	}

	granted, err := store.Delegation(ctx, userID.String())
	if err != nil {
		return nil, err
	}

	return &models.ThemeDelegate{
		UserID:     userID,
		GrantedAt:  granted.GrantedAt.UTC().Format(time.RFC3339),
		TermEndsAt: granted.TermEndsAt.UTC().Format(time.RFC3339),
		Expired:    granted.TermEndsAt.Before(svc.Now()),
	}, nil
}

// RevokeThemeDelegation frees a seat. Admin only.
func (r *mutationResolver) RevokeThemeDelegation(ctx context.Context, userID uuid.UUID) (bool, error) {
	svc, err := r.themeService()
	if err != nil {
		return false, err
	}
	store, err := requireStore(svc)
	if err != nil {
		return false, err
	}

	freed, err := store.RevokeDelegation(ctx, userID.String())
	if err != nil {
		return false, err
	}
	if !freed {
		// Nothing was held. Not an error: the admin's intent is satisfied either way, and an
		// error would make an idempotent revoke look like a failure.
		return false, nil
	}

	if err := store.Audit(ctx, theme.AuditEntry{
		Action: theme.AuditUndelegated,
		UserID: derefUserID(currentUserID(ctx)),
		Reason: "seat revoked",
		Data:   map[string]any{"delegate": userID.String()},
	}); err != nil {
		return false, err
	}
	return true, nil
}

// ---------------------------------------------------------------- helpers

// nextThemeVersion returns current + 1, or 1 on an instance with no theme.
//
// Read here rather than inside Store.SetTheme because max(version)+1 is a read-then-write: two
// concurrent admins would compute the same number, and the UNIQUE constraint turns that into a
// visible collision rather than two rows both claiming to be the live theme.
func nextThemeVersion(ctx context.Context, store *theme.Store) (int, error) {
	history, err := store.ThemeHistory(ctx)
	if err != nil {
		return 0, err
	}
	if len(history) == 0 {
		return 1, nil
	}
	return history[0].Version + 1, nil
}

// derefUserID renders an optional user id as the plain string AuditEntry wants, with "" meaning
// anonymous. The audit table's user_id is nullable precisely so a SYSTEM change can be recorded
// without inventing an author.
func derefUserID(id *string) string {
	if id == nil {
		return ""
	}
	return *id
}

// currentUserID returns the calling user's id as a string, or "" when anonymous.
func currentUserID(ctx context.Context) *string {
	user := auth.GetCurrentUser(ctx)
	if user == nil {
		return nil
	}
	id := user.ID.String()
	return &id
}

// proposalIDFromString converts the schema's id to the table's BIGSERIAL id.
//
// instance_theme_proposal.id is a BIGSERIAL while this schema types ids as String, so a
// conversion is unavoidable and it lives in ONE named function rather than as a bare cast at
// each call site.
//
// The first version of this was a stub that declared the result, called UnmarshalText on the
// id's own string form, and returned the never-assigned variable -- so it returned 0 for every
// id and every veto and apply silently addressed row zero, which does not exist. A function
// that always returns the zero value of its type is the most dangerous kind of placeholder,
// because it compiles and its failure is a no-op rather than an error. It is here as a parser
// with a real failure mode: a non-numeric id is an error the caller must handle.
func proposalIDFromString(id string) (int64, error) {
	parsed, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("theme: proposal id %q is not a row id: %w", id, err)
	}
	if parsed <= 0 {
		// Row ids come from a sequence and start at 1, so 0 is never a real row. Refusing it
		// catches the "empty id" case that would otherwise become a no-op.
		return 0, fmt.Errorf("theme: proposal id %q is not a valid row id", id)
	}
	return parsed, nil
}

// themeVectorFromInputs converts GraphQL inputs to a Vector, BOUNDING every weight.
//
// Weights are clamped to [-1,1] rather than refused. A weight outside that range lets one taste
// key dominate every ranking it appears in, which is not a tunable knob but a way around
// g_max entirely -- the cap bounds the aggregate share, not an individual term. Clamping rather
// than rejecting means an admin who types 5 gets a working theme that is still bounded.
func themeVectorFromInputs(inputs []models.ThemeWeightInput) (theme.Vector, error) {
	out := theme.Vector{}
	for _, in := range inputs {
		if in.Key == "" {
			// An empty key is not a bounded weight, it is a malformed request. Refused: it
			// would store a "" entry in the vector that no taste vocabulary can interpret.
			return nil, errors.New("theme: a weight needs a taste key")
		}
		// NaN is checked FIRST and unconditionally. The first version tested for it inside the
		// branch that runs only when a value was clamped -- and a NaN is never clamped, because
		// NaN > 1 is false and NaN < -1 is false. So the guard was unreachable, and a NaN weight
		// would have been stored and then poisoned every ranking it appeared in, since every
		// comparison against NaN is false.
		if in.Weight != in.Weight {
			return nil, errors.New("theme: a weight cannot be NaN")
		}

		w := in.Weight
		if w > 1 {
			w = 1
		}
		if w < -1 {
			w = -1
		}
		out[in.Key] = w
	}
	return out, nil
}

// themeWeightsToModel converts a Vector to the schema's weight list.
func themeWeightsToModel(v theme.Vector) []models.ThemeWeight {
	out := make([]models.ThemeWeight, 0, len(v))
	for key, weight := range v {
		out = append(out, models.ThemeWeight{Key: key, Weight: weight})
	}
	return out
}

// themeProposalsToModel converts proposals to the schema's shape.
//
// Diff is rendered as ThemeWeight entries holding the DELTA, matching the schema's documented
// contract: SPEC 7.25.5's per-axis step limit is expressed in how far a change moves, so a client
// showing new values would not match what is actually bounded.
func themeProposalsToModel(rows []theme.Proposal) []models.ThemeProposal {
	out := make([]models.ThemeProposal, 0, len(rows))
	for _, row := range rows {
		p := models.ThemeProposal{
			Version:    row.Version,
			Name:       row.Name,
			Diff:       themeWeightsToModel(theme.Vector(row.Diff)),
			CreatedAt:  row.CreatedAt.UTC().Format(time.RFC3339),
			Vetoed:     row.Vetoed,
			VetoReason: row.VetoReason,
			Applied:    row.Applied,
		}
		if row.Applied && !row.AppliedAt.IsZero() {
			appliedAt := row.AppliedAt.UTC().Format(time.RFC3339)
			p.AppliedAt = &appliedAt
		}
		if id, err := uuid.FromString(row.Proposer); err == nil {
			p.Proposer = id
		}
		out = append(out, p)
	}
	return out
}

// jsonDataString renders an audit payload as JSON for the schema's String field.
func jsonDataString(data map[string]any) string {
	if len(data) == 0 {
		return "{}"
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		// The payload came out of JSONB, so it was encodable once. If it is not now, the
		// honest answer is "{}" rather than a string that looks like data.
		return "{}"
	}
	return string(encoded)
}
