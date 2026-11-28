package access

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/queries"
)

type State struct {
	Tier       int
	MAU        int64
	Since      time.Time
	WindowDays int
	Signal     string
	Source     string
	Streak     int
	ObservedOn time.Time
	ComputedAt time.Time
}

var snapshot atomic.Value // stores *State

func CurrentState() *State {
	if s, ok := snapshot.Load().(*State); ok {
		return s
	}
	rules := CurrentRules()
	return &State{
		WindowDays: rules.WindowDays, Signal: rules.Signal,
		Source: rules.Source,
	}
}

// Service is the only DB-aware half of this package.
type Service struct{ queries *queries.Queries }

func NewService(q *queries.Queries) *Service { return &Service{queries: q} }

// Load seeds the in-memory tier from the singleton row. Called once at startup.
func (s *Service) Load(ctx context.Context) error {
	row, err := s.queries.GetAccessTierState(ctx)
	if err != nil {
		return err
	}
	rules := CurrentRules()
	currentTier.Store(int32(row.Tier))
	snapshot.Store(&State{
		Tier: int(row.Tier), MAU: row.Mau, WindowDays: rules.WindowDays,
		Signal: rules.Signal, Source: rules.Source,
		Streak: int(row.Streak), ObservedOn: row.ObservedOn.Time,
		ComputedAt: row.ComputedAt.Time,
	})
	return nil
}

func (s *Service) measure(ctx context.Context, since time.Time, signal string) (int64, error) {
	switch signal {
	case "api_activity":
		return s.queries.AccessMAUApiActivity(ctx, since)
	case "signups":
		return s.queries.AccessMAUSignups(ctx, since)
	default:
		return s.queries.AccessMAUWrites(ctx, since)
	}
}

// Refresh measures MAU, applies dwell unless the operator pinned or froze the
// tier, and writes ONE row. Called @daily.
func (s *Service) Refresh(ctx context.Context) error {
	rules := CurrentRules()
	now := time.Now().UTC()
	since := now.AddDate(0, 0, -rules.WindowDays)

	mau, err := s.measure(ctx, since, rules.Signal)
	if err != nil {
		return err
	}
	row, err := s.queries.GetAccessTierState(ctx)
	if err != nil {
		return err
	}

	candidate := CandidateTier(int(row.Tier), int(mau), rules.Boundaries)
	tier, streak := candidate, int(row.Streak)
	switch {
	case rules.ForcedTier >= 0:
		tier, streak = rules.ForcedTier, 0
	case !rules.Enabled:
		tier, streak = int(row.Tier), 0
	default:
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		observed := time.Date(row.ObservedOn.Time.Year(), row.ObservedOn.Time.Month(),
			row.ObservedOn.Time.Day(), 0, 0, 0, 0, time.UTC)
		if !observed.Equal(today) {
			if candidate != int(row.Tier) {
				streak++
			} else {
				streak = 0
			}
		}
		if streak >= rules.DwellDays {
			tier, streak = candidate, 0
		}
	}

	if err := s.queries.UpsertAccessTierState(ctx, queries.UpsertAccessTierStateParams{
		Tier: int16(tier), Mau: mau, Streak: int16(streak),
		ObservedOn: pgtype.Date{Time: now.Truncate(24 * time.Hour), Valid: true},
		ComputedAt: pgtype.Timestamptz{Time: now, Valid: true},
	}); err != nil {
		return err
	}
	currentTier.Store(int32(tier))
	snapshot.Store(&State{
		Tier: tier, MAU: mau, Since: since, WindowDays: rules.WindowDays,
		Signal: rules.Signal, Source: rules.Source,
		Streak: streak, ObservedOn: now.Truncate(24 * time.Hour), ComputedAt: now,
	})
	return nil
}

// GrantAnonymousRead is called by auth.IsRole. It grants ONLY READ, and ONLY to an
// HTTP request context (ContextRoles is set by the server middleware), never to a
// background context used by internal services.
func GrantAnonymousRead(requiredRole models.RoleEnum) bool {
	return config.GetPublicAccess() && requiredRole == models.RoleEnumRead
}
