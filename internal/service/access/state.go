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
	Streak     int
	ObservedOn time.Time
	ComputedAt time.Time
}

const WindowDays = 30

var snapshot atomic.Value // stores *State

func CurrentState() *State {
	if s, ok := snapshot.Load().(*State); ok {
		return s
	}
	return &State{WindowDays: WindowDays}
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
	currentTier.Store(int32(row.Tier))
	snapshot.Store(&State{
		Tier: int(row.Tier), MAU: row.Mau, WindowDays: WindowDays,
		Streak: int(row.Streak), ObservedOn: row.ObservedOn.Time,
		ComputedAt: row.ComputedAt.Time,
	})
	return nil
}

// Refresh measures MAU, applies the dwell rule, and writes ONE row. Called @daily.
func (s *Service) Refresh(ctx context.Context) error {
	now := time.Now().UTC()
	since := now.AddDate(0, 0, -WindowDays)

	mau, err := s.queries.AccessMAU(ctx, since)
	if err != nil {
		return err
	}
	row, err := s.queries.GetAccessTierState(ctx)
	if err != nil {
		return err
	}

	t := CurrentThresholds()
	candidate := CandidateTier(int(row.Tier), int(mau), t)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	observed := time.Date(row.ObservedOn.Time.Year(), row.ObservedOn.Time.Month(),
		row.ObservedOn.Time.Day(), 0, 0, 0, 0, time.UTC)

	streak := int(row.Streak)
	if !observed.Equal(today) {
		if candidate != int(row.Tier) {
			streak++
		} else {
			streak = 0
		}
	}
	tier := int(row.Tier)
	if streak >= t.Dwell {
		tier = candidate
		streak = 0
	}

	if err := s.queries.UpsertAccessTierState(ctx, queries.UpsertAccessTierStateParams{
		Tier: int16(tier), Mau: mau, Streak: int16(streak),
		ObservedOn: pgtype.Date{Time: today, Valid: true},
		ComputedAt: pgtype.Timestamptz{Time: now, Valid: true},
	}); err != nil {
		return err
	}
	currentTier.Store(int32(tier))
	snapshot.Store(&State{
		Tier: tier, MAU: mau, Since: since, WindowDays: WindowDays,
		Streak: streak, ObservedOn: today, ComputedAt: now,
	})
	return nil
}

// GrantAnonymousRead is called by auth.IsRole. It grants ONLY READ, and ONLY to an
// HTTP request context (ContextRoles is set by the server middleware), never to a
// background context used by internal services.
func GrantAnonymousRead(requiredRole models.RoleEnum) bool {
	return config.GetPublicAccess() && requiredRole == models.RoleEnumRead
}
