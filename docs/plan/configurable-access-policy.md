# PLAN — configurable access policy

Date: 2026-11-28. Spec: `docs/SPEC-configurable-access-policy.md`.
Repo: `~/code-local/go/stash-box`. Do not write into `docs/spec/` (generated tree).

Plan-only artifact: symbols were checked against the tree before writing; code is compiled and tested
during implementation, not in this step.

## Phase 0 — RED baseline already measured

```
$ grep -rn 'GuestWritesAllowed' internal --include='*.go' | grep -v _test.go
  -> definition only (0 enforcement callers)
$ grep -rn 'VoteMinLevel' internal --include='*.go' | grep -v _test.go | head
  -> struct field + three literal rows; no comparison, no refusal
$ go test ./internal/service/access/ ./internal/config/ -count=1
  -> ok (today's fixed ladder is green; that is the baseline to break and restore)
```

## Phase 1 — config types, defaults, getters, validation

File `internal/config/config.go`.

Add `strings` to imports (viper is already imported). Add near the other nested config structs:

```go
// AccessConfig is the single authority for how tiers are computed. The flat
// access_tier_*_at keys were removed: one list of boundaries, one source of truth.
type AccessConfig struct {
	Enabled        bool   `mapstructure:"enabled"`
	ForcedTier     int    `mapstructure:"forced_tier"` // -1 = compute
	ActivitySignal string `mapstructure:"activity_signal"`
	WindowDays     int    `mapstructure:"window_days"`
	DwellDays      int    `mapstructure:"dwell_days"`
}

// AccessTierConfig is one row of the published ladder. The JSON tags make it the
// exact shape /dna.json publishes; there is no second policy struct in access.
type AccessTierConfig struct {
	Name                  string `json:"name" mapstructure:"name"`
	UpAt                  int    `json:"up_at" mapstructure:"up_at"`
	DownAt                int    `json:"down_at" mapstructure:"down_at"`
	AnonymousRead         bool   `json:"anonymous_read" mapstructure:"anonymous_read"`
	Registration          string `json:"registration" mapstructure:"registration"`
	GuestWrites           bool   `json:"guest_writes" mapstructure:"guest_writes"`
	VoteMinLevel          int    `json:"vote_min_level" mapstructure:"vote_min_level"`
	EditMinLevel          int    `json:"edit_min_level" mapstructure:"edit_min_level"`
	UploadMinLevel        int    `json:"upload_min_level" mapstructure:"upload_min_level"`
	APIKeyMinLevel        int    `json:"api_key_min_level" mapstructure:"api_key_min_level"`
	Moderation            string `json:"moderation" mapstructure:"moderation"`
	GuestUploadQuarantine bool   `json:"guest_upload_quarantine" mapstructure:"guest_upload_quarantine"`
}
```

Add to the `config` struct beside `PublicAccess`:

```go
	AgeGate    string           `mapstructure:"age_gate"`
	Access     AccessConfig     `mapstructure:"access"`
	AccessTiers []AccessTierConfig `mapstructure:"access_tiers"`
```

Add the compiled default before `var C`:

```go
func defaultAccessTiers() []AccessTierConfig {
	return []AccessTierConfig{
		{Name: "open", UpAt: 0, DownAt: 0, AnonymousRead: true, Registration: "open",
			GuestWrites: true, VoteMinLevel: 0, EditMinLevel: 0, UploadMinLevel: 0,
			APIKeyMinLevel: 0, Moderation: "owner+trusted", GuestUploadQuarantine: true},
		{Name: "accounted", UpAt: 50, DownAt: 40, AnonymousRead: true, Registration: "account",
			GuestWrites: false, VoteMinLevel: 1, EditMinLevel: 1, UploadMinLevel: 1,
			APIKeyMinLevel: 2, Moderation: "owner+trusted", GuestUploadQuarantine: true},
		{Name: "trusted", UpAt: 200, DownAt: 180, AnonymousRead: true, Registration: "invite",
			GuestWrites: false, VoteMinLevel: 2, EditMinLevel: 2, UploadMinLevel: 2,
			APIKeyMinLevel: 3, Moderation: "jury", GuestUploadQuarantine: false},
	}
}
```

In `var C = &config{...}` replace the five flat threshold defaults with:

```go
	AgeGate: "interstitial",
	Access: AccessConfig{
		Enabled: true, ForcedTier: -1, ActivitySignal: "writes",
		WindowDays: 30, DwellDays: 7,
	},
	AccessTiers: defaultAccessTiers(),
```

Remove `GetAccessTier1At`, `GetAccessTier2At`, `GetAccessTier1ExitAt`, `GetAccessTier2ExitAt`,
`GetAccessTierDwellDays`. Add:

```go
func GetAgeGate() string                 { return C.AgeGate }
func GetAccessConfig() AccessConfig      { return C.Access }
func GetAccessTiers() []AccessTierConfig { return C.AccessTiers }
```

Add validation at the end of the file:

```go
// ValidateAccess refuses a policy that cannot be interpreted. Every refusal names
// the key, because a silent fallback to a compiled default is how a typo becomes
// a posture nobody chose.
func ValidateAccess() error {
	if len(C.AccessTiers) == 0 || len(C.AccessTiers) > 16 {
		return fmt.Errorf("access_tiers must have 1..16 rows, got %d", len(C.AccessTiers))
	}
	seen := map[string]bool{}
	prev := 0
	for i, tier := range C.AccessTiers {
		if tier.Name == "" || seen[tier.Name] {
			return fmt.Errorf("access_tiers[%d].name must be non-empty and unique: %q", i, tier.Name)
		}
		seen[tier.Name] = true
		if i == 0 && tier.UpAt != 0 {
			return fmt.Errorf("access_tiers[0].up_at must be 0, got %d", tier.UpAt)
		}
		if i > 0 && tier.UpAt <= prev {
			return fmt.Errorf("access_tiers[%d].up_at must exceed the previous up_at (%d), got %d", i, prev, tier.UpAt)
		}
		if i > 0 && tier.DownAt >= tier.UpAt {
			return fmt.Errorf("access_tiers[%d].down_at must be below up_at (%d), got %d", i, tier.UpAt, tier.DownAt)
		}
		prev = tier.UpAt
		switch tier.Registration {
		case "open", "account", "invite":
		default:
			return fmt.Errorf("access_tiers[%d].registration = %q; want open|account|invite", i, tier.Registration)
		}
		switch tier.Moderation {
		case "owner", "owner+trusted", "jury":
		default:
			return fmt.Errorf("access_tiers[%d].moderation = %q; want owner|owner+trusted|jury", i, tier.Moderation)
		}
		for key, level := range map[string]int{
			"vote_min_level": tier.VoteMinLevel, "edit_min_level": tier.EditMinLevel,
			"upload_min_level": tier.UploadMinLevel, "api_key_min_level": tier.APIKeyMinLevel,
		} {
			if level < 0 || level > 4 {
				return fmt.Errorf("access_tiers[%d].%s = %d; want 0..4", i, key, level)
			}
		}
	}
	a := C.Access
	if a.WindowDays <= 0 {
		return fmt.Errorf("access.window_days must be > 0, got %d", a.WindowDays)
	}
	if a.DwellDays <= 0 {
		return fmt.Errorf("access.dwell_days must be > 0, got %d", a.DwellDays)
	}
	if a.ForcedTier < -1 || a.ForcedTier >= len(C.AccessTiers) {
		return fmt.Errorf("access.forced_tier = %d; want -1 or 0..%d", a.ForcedTier, len(C.AccessTiers)-1)
	}
	switch a.ActivitySignal {
	case "writes", "api_activity", "signups":
	default:
		return fmt.Errorf("access.activity_signal = %q; want writes|api_activity|signups", a.ActivitySignal)
	}
	switch C.AgeGate {
	case "interstitial", "sign_in", "none":
	default:
		return fmt.Errorf("age_gate = %q; want interstitial|sign_in|none", C.AgeGate)
	}
	allowed := map[string]bool{
		"access.enabled": true, "access.forced_tier": true, "access.activity_signal": true,
		"access.window_days": true, "access.dwell_days": true,
	}
	for _, key := range viper.AllKeys() {
		key = strings.ToLower(key)
		if strings.HasPrefix(key, "access.") && !allowed[key] {
			return fmt.Errorf("unknown config key %q; access has no such setting", key)
		}
	}
	return nil
}
```

`fmt` may need adding to imports; check before editing.

File `cmd/stash-box/init.go`: after `config.Initialize()` succeeds / at the end of the validation block:

```go
	if err := config.ValidateAccess(); err != nil {
		fmt.Printf("Invalid access policy: %s\n", err)
		os.Exit(1)
	}
```

File `internal/config/validate_email_test.go`: replace the old default-threshold assertions with
`TestAccessDefaults` checking `GetAccessConfig()` and `len(GetAccessTiers()) == 3`, plus the tier
names and boundaries. The old `GetAccessTier*At` getters are gone; the test must not reference them.

New `internal/config/access_file_test.go`:

```go
package config

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

func TestAccessPolicyIsFileBacked(t *testing.T) {
	old := *C
	defer func() { *C = old; viper.Reset() }()
	viper.Reset()
	viper.SetConfigType("yaml")
	doc := `
age_gate: none
access:
  window_days: 9
  activity_signal: signups
  forced_tier: 1
access_tiers:
  - name: only
    up_at: 0
    down_at: 0
    anonymous_read: true
    registration: open
    guest_writes: false
    vote_min_level: 0
    edit_min_level: 0
    upload_min_level: 0
    api_key_min_level: 0
    moderation: owner
    guest_upload_quarantine: false
`
	if err := viper.ReadConfig(bytes.NewBufferString(doc)); err != nil {
		t.Fatal(err)
	}
	if err := Initialize(); err != nil {
		t.Fatal(err)
	}
	if GetAgeGate() != "none" || GetAccessConfig().WindowDays != 9 ||
		GetAccessConfig().ForcedTier != 1 || len(GetAccessTiers()) != 1 ||
		GetAccessTiers()[0].Name != "only" {
		t.Fatalf("file values did not reach runtime: %+v %+v", GetAccessConfig(), GetAccessTiers())
	}
}

func TestAccessTypoIsRefusedAtLoad(t *testing.T) {
	old := *C
	defer func() { *C = old; viper.Reset() }()
	viper.Reset()
	viper.SetConfigType("yaml")
	if err := viper.ReadConfig(bytes.NewBufferString("access:\n  windowdays: 9\n")); err != nil {
		t.Fatal(err)
	}
	if err := Initialize(); err != nil {
		t.Fatal(err)
	}
	err := ValidateAccess()
	if err == nil || !strings.Contains(err.Error(), "access.windowdays") {
		t.Fatalf("typo was not refused with its own key: %v", err)
	}
}
```

Verification:

```
$ go test ./internal/config/ -count=1
ok  github.com/stashapp/stash-box/internal/config  <time>s
```

## Phase 2 — activity-signal queries

Replace `internal/queries/sql/access_mau.sql` content:

```sql
-- name: AccessMAUWrites :one
SELECT COUNT(*)::bigint AS mau
FROM (
  SELECT user_id FROM edits
    WHERE created_at >= @since::timestamp AND user_id IS NOT NULL
  UNION
  SELECT user_id FROM edit_votes
    WHERE created_at >= @since::timestamp
  UNION
  SELECT user_id FROM trust_events
    WHERE created_at >= @since
) AS writers
JOIN users u ON u.id = writers.user_id
WHERE u.name <> '[deleted user]'
  AND NOT EXISTS (SELECT 1 FROM user_roles r
                    WHERE r.user_id = u.id AND r.role = 'BOT');

-- name: AccessMAUApiActivity :one
SELECT COUNT(*)::bigint AS mau
FROM users u
WHERE u.name <> '[deleted user]'
  AND NOT EXISTS (SELECT 1 FROM user_roles r WHERE r.user_id = u.id AND r.role = 'BOT')
  AND u.last_api_call >= @since::timestamp;

-- name: AccessMAUSignups :one
SELECT COUNT(*)::bigint AS mau
FROM users u
WHERE u.name <> '[deleted user]'
  AND NOT EXISTS (SELECT 1 FROM user_roles r WHERE r.user_id = u.id AND r.role = 'BOT')
  AND u.created_at >= @since::timestamp;
```

Regenerate:

```
$ bash scripts/gen-sqlc-schema-list.sh && sqlc generate
```

Expected: `internal/queries/access_mau.sql.go` has all three methods; `go build ./...` fails until
Phase 3 updates the caller (that is the intended RED).

## Phase 3 — access package over the ordered list

File `internal/service/access/tiers.go` — replace the compiled `Policies` slice and flat thresholds:

```go
package access

import (
	"sync/atomic"

	"github.com/stashapp/stash-box/internal/config"
)

// Policy is the config row itself. One struct, read by the gates and published by DNA.
type Policy = config.AccessTierConfig

func Policies() []Policy { return config.GetAccessTiers() }

func PolicyFor(tier int) Policy {
	rows := Policies()
	if tier < 0 || tier >= len(rows) {
		return rows[0]
	}
	return rows[tier]
}

func TierName(tier int) string { return PolicyFor(tier).Name }

type Boundary struct {
	Up   int `json:"up_at"`
	Down int `json:"down_at"`
}

func Boundaries() []Boundary {
	rows := Policies()
	out := make([]Boundary, 0, max(0, len(rows)-1))
	for i := 1; i < len(rows); i++ {
		out = append(out, Boundary{Up: rows[i].UpAt, Down: rows[i].DownAt})
	}
	return out
}

type Rules struct {
	Enabled    bool
	ForcedTier int
	WindowDays int
	DwellDays  int
	Signal     string
	AgeGate    string
	Boundaries []Boundary
	Source     string // computed | forced | frozen
}

func CurrentRules() Rules {
	a := config.GetAccessConfig()
	source := "computed"
	if a.ForcedTier >= 0 {
		source = "forced"
	} else if !a.Enabled {
		source = "frozen"
	}
	return Rules{
		Enabled: a.Enabled, ForcedTier: a.ForcedTier,
		WindowDays: a.WindowDays, DwellDays: a.DwellDays,
		Signal: a.ActivitySignal, AgeGate: config.GetAgeGate(),
		Boundaries: Boundaries(), Source: source,
	}
}

// CandidateTier walks any number of boundaries. Upward uses Up, downward uses
// Down, and a large drop reaches the correct tier in one pass.
func CandidateTier(current, mau int, boundaries []Boundary) int {
	next := current
	if next < 0 {
		next = 0
	}
	if next > len(boundaries) {
		next = len(boundaries)
	}
	for next < len(boundaries) && mau >= boundaries[next].Up {
		next++
	}
	for next > 0 && mau <= boundaries[next-1].Down {
		next--
	}
	return next
}

func Current() int { return int(currentTier.Load()) }

// The last configured tier is the admission-closed tier, whatever its name.
func RegistrationClosed() bool { return Current() >= len(Policies())-1 }

func GuestWritesAllowed() bool {
	return PolicyFor(Current()).GuestWrites && config.GetPublicAccess()
}

// MAUDefinition is the ONE sentence describing the configured signal. The
// measurement dispatcher and the DNA document both call it.
func MAUDefinition(signal string, windowDays int) string {
	switch signal {
	case "api_activity":
		return "Distinct non-bot accounts whose last authenticated API call (users.last_api_call) " +
			"falls in the trailing " + itoa(windowDays) + " days; writes and signups excluded."
	case "signups":
		return "Distinct non-bot accounts created in the trailing " + itoa(windowDays) +
			" days; returning writers excluded."
	default:
		return "Distinct non-bot accounts with at least one row in edits, edit_votes or trust_events " +
			"in the trailing " + itoa(windowDays) + " days; guest writes, reads and bots excluded."
	}
}

func itoa(n int) string { // strconv.Itoa without another import in this small file
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

var currentTier atomic.Int32
```

Use `strconv.Itoa` instead of the local `itoa` if preferred; do not hand-write a second definition.

File `internal/service/access/state.go`:

```go
// State gains Source and Signal:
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
```

`CurrentState()` fallback becomes `&State{WindowDays: config.GetAccessConfig().WindowDays,
Signal: config.GetAccessConfig().ActivitySignal, Source: "computed"}`.

Replace the measurement part of `Refresh`:

```go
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
	tier := candidate
	streak := int(row.Streak)
	if rules.ForcedTier >= 0 {
		tier = rules.ForcedTier
		streak = 0
	} else if !rules.Enabled {
		tier = int(row.Tier)
		streak = 0
	} else {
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
			tier = candidate
			streak = 0
		}
	}
	// upsert and store the same State as before, adding Signal and Source.
```

Add:

```go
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
```

`Load` fills `Signal` and `Source` from `CurrentRules()`, and `GrantAnonymousRead` is unchanged.

File `internal/service/access/dna.go`: replace the hardcoded document fields:

```go
type Enforcement struct {
	AnonymousRead         bool `json:"anonymous_read"`
	Registration          bool `json:"registration"`
	GuestWrites           bool `json:"guest_writes"`
	VoteMinLevel          bool `json:"vote_min_level"`
	EditMinLevel          bool `json:"edit_min_level"`
	UploadMinLevel        bool `json:"upload_min_level"`
	APIKeyMinLevel        bool `json:"api_key_min_level"`
	Moderation            bool `json:"moderation"`
	GuestUploadQuarantine bool `json:"guest_upload_quarantine"`
}

var enforcement = Enforcement{
	AnonymousRead: true, Registration: true,
	// These are PUBLISHED, not yet ENFORCED. DNA says so.
	GuestWrites: false, VoteMinLevel: false, EditMinLevel: false,
	UploadMinLevel: false, APIKeyMinLevel: false, Moderation: false,
	GuestUploadQuarantine: false,
}
```

Add to both `document` and the public `StateView`/fingerprint: `activity_signal`, `window_days`,
`boundaries`, `source`, `age_gate`, `enforcement`, and `tiers: Policies()`.
`MAUDefinition` replaces the old `mauDefinition` constant.

Verification:

```
$ go build ./...
(no output)
$ go test ./internal/service/access/ ./internal/config/ -count=1
ok ...
```

## Phase 4 — age gate mechanism

File `internal/api/routes_age.go`: import `internal/auth`; replace `ageGate`:

```go
func ageGate(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch config.GetAgeGate() {
		case "none":
			next(w, r)
			return
		case "sign_in":
			if auth.GetCurrentUser(r.Context()) == nil {
				http.Redirect(w, r, "/login?redirect="+url.QueryEscape(r.URL.Path),
					http.StatusSeeOther)
				return
			}
			next(w, r)
			return
		default: // interstitial
			if ageConfirmed(r) {
				next(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, `<!doctype html><title>Age confirmation</title>`+
				`<h1>Adults only</h1><p>This catalogue contains adult material. Confirm you are of legal age.</p>`+
				`<form method="post" action="/age-confirm"><button type="submit">I am of legal age</button></form>`)
		}
	}
}
```

Add `net/url` to imports.

New `internal/api/routes_age_mechanism_test.go`:

```go
package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/models"
)

func TestAgeGateMechanisms(t *testing.T) {
	old := *config.C
	defer func() { *config.C = old }()
	config.C.SessionStoreKey = "test-key"

	nextCalled := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	call := func(mech string, ctx context.Context) *httptest.ResponseRecorder {
		config.C.AgeGate = mech
		req := httptest.NewRequest(http.MethodGet, "/performers", nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		ageGate(nextCalled)(rec, req)
		return rec
	}

	if rec := call("none", context.Background()); rec.Code != http.StatusNoContent {
		t.Fatalf("none: status %d, want 204", rec.Code)
	}
	if rec := call("interstitial", context.Background()); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "Adults only") {
		t.Fatalf("interstitial: %d %q", rec.Code, rec.Body.String())
	}
	if rec := call("sign_in", context.Background()); rec.Code != http.StatusSeeOther ||
		!strings.Contains(rec.Header().Get("Location"), "/login") {
		t.Fatalf("sign_in anonymous: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	user := &auth.AuthUser{ID: uuid.Must(uuid.NewV4())}
	ctx := context.WithValue(context.Background(), auth.ContextUser, user)
	if rec := call("sign_in", ctx); rec.Code != http.StatusNoContent {
		t.Fatalf("sign_in with user: %d, want 204", rec.Code)
	}
}
```

Use `github.com/gofrs/uuid` and `strings`; `auth.AuthUser` has `ID` (checked in authorization.go).

## Phase 5 — update access tests and DB-backed signal tests

Rewrite `internal/service/access/tiers_test.go` to use `Policies()` and `Boundaries()`:

```go
func TestCandidateTierWalksAnyNumberOfBoundaries(t *testing.T) {
	b := []Boundary{{Up: 50, Down: 40}, {Up: 200, Down: 180}, {Up: 1000, Down: 900}}
	cases := []struct{ cur, mau, want int }{
		{0, 49, 0}, {0, 50, 1}, {1, 199, 1}, {1, 200, 2},
		{2, 999, 2}, {2, 1000, 3}, {3, 901, 3}, {3, 900, 2},
		{3, 0, 0}, // a large drop walks all the way down
	}
	for _, c := range cases {
		if got := CandidateTier(c.cur, c.mau, b); got != c.want {
			t.Errorf("CandidateTier(%d,%d)=%d, want %d", c.cur, c.mau, got, c.want)
		}
	}
}

func TestRegistrationClosedIsTheLastConfiguredTier(t *testing.T) {
	old := *config.C
	defer func() { *config.C = old }()
	config.C.AccessTiers = defaultFourTiersForTest() // 4 rows in config test package or built here
	currentTier.Store(2)
	if RegistrationClosed() {
		t.Fatal("tier 2 of 4 must not close registration")
	}
	currentTier.Store(3)
	if !RegistrationClosed() {
		t.Fatal("the last configured tier must close registration")
	}
	currentTier.Store(0)
}
```

Keep an equivalent of `TestPublishedTiersAreTheEnforcedTable` but assert `enforcement` booleans
instead: only `anonymous_read` and `registration` are true.

Update `dna_test.go` to assert:
  `fp.State.Signal == "writes"`, `fp.State.Source == "computed"`,
  `fp.State.Boundaries` has two rows, `enforcement` is in the document string,
  digest stable over unchanged state, and two runs with different `AgeGate` produce different digests.

DB-backed `internal/api/mau_integration_test.go`: after the existing writes test, add one test per
signal using the same user fixture helper with different planted rows:
  api_activity — one user with `last_api_call = now()`, one with an old call and a fresh edit; expects 1 for `api_activity`.
  signups — one created now, one created 40 days ago with a fresh edit; expects 1 for `signups`.
Run with the duplicate-migration workaround recorded in `stash-box-integration-db`.

## Phase 6 — docs and commit

- Add a pointer section to `docs/SPEC.md` naming the new spec and plan.
- Add a pointer in `docs/SPEC-access-tiers-and-instance-dna.md` §11 saying the compiled table was
  replaced by the file-backed policy and that min levels remain unenforced but labelled.
- Update the vault note with the three owner decisions, the enforcement honesty rule and the open items.
- Commit repo docs + code in two commits: `docs: spec and plan for configurable access policy`,
  then `feat(access): file-backed policy, activity signals and age mechanisms`. Commit the vault note
  separately. Do not push.

## Follow-on implementation (D4–D8)

All symbols below were checked against the tree on 2026-11-28.

### Step F1 — gate registry (D4)

New package `internal/gates/gates.go` (no deps, so access/auth/user can all import it):

```go
package gates

import "sync"

type Gate struct {
	Name      string
	Enforced  bool
	EnforcedBy string
}

var (
	mu       sync.RWMutex
	registry = map[string]Gate{}
)

// MarkEnforced is called by the package that actually refuses a request.
func MarkEnforced(name, enforcedBy string) { ... }

// RegisterPlanned records a published-but-unenforced policy row.
func RegisterPlanned(name string) { ... }

func Snapshot() map[string]Gate { ... }
```

`internal/service/access/dna.go`: replace the hand-written `enforcement` struct with
`enforcementFromRegistry()` that builds the same JSON keys from `gates.Snapshot()`; unknown registry
names are a startup error (`ValidateAccess` calls `gates.Validate(names)`).
`internal/auth/authorization.go` calls `gates.MarkEnforced("anonymous_read", "auth.IsRole")`.
`internal/service/user/validate.go` calls `gates.MarkEnforced("registration", "validateInviteKey")`.
Planned gates (`guest_writes`, `vote_min_level`, `edit_min_level`, `upload_min_level`,
`api_key_min_level`, `moderation`, `guest_upload_quarantine`) are registered once in
`access.init()`.

Test `internal/service/access/dna_registry_test.go`: `gates.RegisterPlanned("vote_min_level")` after
removing its enforced mark changes the published `enforcement.vote_min_level` from true to false;
restore in defer. Also assert only anonymous_read and registration are enforced by default.
Verify: `go test ./internal/service/access/ ./internal/auth/ ./internal/service/user/ -count=1`.

### Step F2 — stable instance identity (D5)

The `instance_id` key ALREADY EXISTS in `internal/config/config.go` (federation wire identity) with
an explicit no-guess decision and `GetInstanceID()`. Do not add a duplicate field or a hostname
default. DNA reuses the getter:

- `document` and `Fingerprint` gain `instance_id` (from `config.GetInstanceID()`) and
  `identity_declared` (non-empty id). Both are inside the canonical document.
- Test `TestDNAIdentityIsStableWhilePostureChanges`: with `instance_id: chooser-id`, two fingerprints
  with different MAU share the id and differ in digest; a config test asserts an unset id stays empty.

Verify: `go test ./internal/config/ ./internal/service/access/ -count=1`.

### Step F3 — full policy through GraphQL (D6)

`graphql/schema/types/config.graphql`: add to `StashBoxConfig`:

```graphql
  instance_id: String!
  age_gate: String!
  activity_signal: String!
  window_days: Int!
  tier_source: String!
  bounds: String!          # JSON array of {up_at,down_at}
  access_tiers: String!    # JSON array of the configured rows
  enforcement: String!     # JSON object of gate -> bool
```

JSON strings avoid a custom scalar and keep codegen small; the frontend parses them.
`internal/api/resolver.go` `GetConfig`: fill from `access.CurrentRules()`, `access.Policies()`,
`access.Enforcement()` and `config.GetInstanceID()` using `encoding/json.Marshal`.
Regenerate: `go generate ./internal/models/` then `(cd frontend && pnpm generate)` then `go build ./...`.
Test `internal/api/config_graphql_test.go`: introspect `StashBoxConfig` for all nine new field names
and call `GetConfig` directly, asserting `access_tiers` unmarshals to `len(Policies())` rows and
`enforcement` contains `anonymous_read: true`, `vote_min_level: false`.
Verify: `go test ./internal/api/ -run 'TestStashBoxConfigPolicy' -count=1`.

### Step F4 — `access explain` (D7)

`cmd/stash-box/main.go`: before `pflag.Parse()` dispatch:

```go
if len(os.Args) > 2 && os.Args[1] == "access" && os.Args[2] == "explain" {
	runAccessExplain(os.Args[3:])
	return
}
```

New `cmd/stash-box/access_explain.go`: a private flag set with `--config_file` and `--mau`.
Load the config READ-ONLY (`viper.SetConfigFile` + `viper.ReadInConfig` + `config.Initialize()`);
never call `config.InitializeDefaults()`, which ends in `viper.WriteConfig()` and would rewrite the
live config. Then print `instance_id`, signal, window, boundaries, current tier and
`CandidateTier(current, mau, Boundaries())` when `--mau` is supplied, plus the registry snapshot.
It must NOT open the DB and must NOT mutate tier state or the config file. A test asserts the config
file's mtime is unchanged.
Test `cmd/stash-box/access_explain_test.go` calls the formatting helper with a synthetic state and
asserts the exact lines for a four-tier policy, including the dry-run tier.
Verify: `go run ./cmd/stash-box access explain --config_file /nonexistent.yml --mau 250` prints
signal `writes`, window `30`, two boundaries and computed tier `2` without a DB connection.

### Step F5 — pin reason and expiry (D8)

`internal/config/config.go`: add to `AccessConfig`:

```go
ForcedTierReason string `mapstructure:"forced_tier_reason"`
ForcedTierUntil  string `mapstructure:"forced_tier_until"` // RFC3339, optional
```

Validation: `forced_tier >= 0` requires non-empty reason; `forced_tier_until` must parse RFC3339
when set. Add `EffectiveForcedTier(now time.Time) int` returning -1 when the pin has expired.
`internal/service/access/tiers.go` `CurrentRules()` uses `EffectiveForcedTier(time.Now())` and
adds `ForcedReason`, `ForcedUntil` to `Rules`. `state.go` `Refresh` uses the effective value.
`dna.go` publishes `forced_tier_reason` and `forced_tier_until`.
Tests: expired pin falls back to computed; pin without reason refused naming `forced_tier_reason`;
DNA carries the reason.
Verify: `go test ./internal/config/ ./internal/service/access/ -count=1`.

### Step F6 — docs and evidence

- Update `docs/SPEC-configurable-access-policy.md` status and plan build status with commit IDs.
- Update the vault note with D4–D8 and the owner's GraphQL age-gate NO.
- Keep the live DB untouched; record that the new binary deploy is blocked by migration 147's 22
  case-variant aliases, with the dry-run script and evidence path.

## Build status (2026-11-28)

Implemented: `e6afb344` (file-backed config, loader fix, validation), `2dd0a035` (ordered ladder,
three activity signals, age mechanisms, DNA enforcement block), `1092692f` (derived enforcement
registry, reused federation `instance_id` as DNA identity). Follow-on D6–D8 (GraphQL full policy,
`access explain`, pin reason/expiry) are implemented in the next commit; `go build ./...`, `go vet`,
unit tests and the frontend build are green. The full integration suite
(`go test -tags=integration -p 1 -count=1 ./...`) is green with no migration workaround. The first
clean run exposed test pollution — the writers-only MAU test's absolute count was 89 instead of 3
because earlier API tests leave in-window writers — and it was changed to assert the delta its own
fixtures add.

Deploy-prep defects fixed before shipping:
- `Initialize()` cleared the compiled ladder and left it empty when the file omitted `access_tiers`;
  a fresh deployment would have computed zero tiers. It now snapshots the compiled defaults and
  restores them when the file supplies no list (`TestInitializeKeepsCompiledLadderWhenFileOmitsIt`).
- The first `access explain` called the server's `initConfig`, whose `InitializeDefaults()` ends in
  `viper.WriteConfig()`; a read-only diagnostic rewrote its input file. It now loads with
  `viper.ReadInConfig` + `config.Initialize` + `ValidateAccess` only, and a test proves the file's
  mtime is unchanged.

## Definition of done

- [x] `go build ./...`, `go vet` on affected packages, `gofmt -l` clean — all empty/OK.
- [x] `go test ./internal/config ./internal/service/access ./internal/api -count=1` green.
- [x] Integration tests green; the duplicate-100 workaround is gone, the alias migration is 147.
- [x] A config file with four tiers changes the algorithm and DNA without a rebuild
  (`cmd/stash-box/access_explain_test.go`, synthetic 4th tier at 1000/900).
- [x] `age_gate: none`, `sign_in`, `interstitial` each produce the predicted response
  (`TestAgeGateMechanisms`).
- [x] `/dna.json` digest changes when a policy field changes and identity stays stable when posture
  does (`TestDNAChangesWhenPolicyChanges`, `TestDNAIdentityIsStableWhilePostureChanges`).
- [x] Every new config key has a non-test reader: minimum 2 files each, printed in the handoff.
- [x] Live deploy: owner-approved alias merge, backup, frontend-then-Go build, service restart,
  three-arm curl probe and browser walk — see `docs/evidence/2026-11-28-deploy-config-diff.md`.
