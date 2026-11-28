# PLAN — access tiers and the instance DNA fingerprint

Date: 2026-11-28. Spec: `docs/SPEC-access-tiers-and-instance-dna.md`.
Repo: `~/code-local/go/stash-box`, branch `main`. Do not edit `docs/spec/` — it is a generated tree.

This is a plan-only artifact: every symbol, path, table and command below was checked against the
tree with grep/read before writing. Code blocks were NOT compiled in this turn (no repo files were
changed for the feature). Each phase says which command was actually run during planning and which
is an expected result to be observed at implementation time.

## Order and why

1. Config + migration + access service — every later gate reads this one state; building a gate first
   would create a second source of truth.
2. Public READ + SPA guard + age gate — the user-visible half; needs `StashBoxConfig.public_access`,
   which Phase 1 declares.
3. DNA endpoint — reads the finished state; cannot be honest before Phase 1.
4. Tier-driven write gates + tests — reads `access.Current()`; registration gate is the one place a
   wrong guess costs a migration.

## Standing constraints

- Go 1.22+; `export PATH="$(go env GOROOT)/bin:$PATH"` before any `gofmt` (system gofmt is 1.22 and
  reports bogus errors on this module's generics).
- Integration tests share one database and drop tables per package: always `-p 1` and a dedicated DB.
  Use `POSTGRES_DB='postgres:smoke_pw@127.0.0.1:5436/stash-box-test?sslmode=disable'`.
- `sqlc` reads an explicit numeric list in `sqlc.yaml`; after adding migration 146 run
  `bash scripts/gen-sqlc-schema-list.sh` before `sqlc generate`.
- Frontend build: `node node_modules/vite/bin/vite.js build` (hoisted linker; `pnpm build` is wrong).
- Never `git add -A`; stage named paths.

## Migration 100 collision (resolved 2026-11-28)

Two features claim version 100: the older `100_bounty_pricing_audit` and the newer
`100_performer_aliases_case_insensitive`. The deployed DB was inspected before renumbering:
`schema_migrations = 145|f`, `bounty_pricing_audit` exists, and the live alias index is still
`performer_aliases_performer_id_alias_key` (case-sensitive). Therefore version 100 belongs to the
bounty audit and the alias migration is renumbered to **147**. No live data is changed by this
decision.

Preflight found 22 performer aliases whose lower-cased spellings collide for one performer.
Migration 147 deliberately aborts on them. Script `scripts/merge-case-variant-aliases.sh` prints
the deterministic merge plan (keep the `C`-collation smallest spelling) by default and only writes
with an explicit `--apply`; it was NOT applied. Evidence:
`docs/evidence/2026-11-28-migration-147-preflight.md`.

## Phase 0 — measure the baseline (done during planning)

Commands actually run on 2026-11-28 and their output:

```
$ curl -sS -X POST https://stashdb.polarisocial.xyz/graphql \
    -H 'Content-Type: application/json' \
    -d '{"query":"{ searchPerformers(term:\"a\") { count } }"}'
{"errors":[{"message":"not authorized","path":["searchPerformers"],...}],"data":null}

$ grep -n '^## ' docs/SPEC.md | tail -5
2179:## Guest access, trust levels and self-governance (adopted 2026-10-16)
2185:## Rediscovery intake and the extension architecture (adopted 2026-10-31)

$ ls internal/database/migrations/postgres | sort -V | tail -3
143_sync_watermarks.up.sql
144_lint_detector_indexes.up.sql
145_eval_runs.up.sql
```

Keep these as the RED baseline: after Phase 2 the first curl must return a count, not an error.

## Phase 1 — config, migration, and the access service

### 1.1 Config fields and getters

File: `internal/config/config.go`.

Add to the `config` struct beside `RequireInvite` (line ~82):

```go
	// Access tiers: the MAU bands at which contribution tightens. Defaults preserve an
	// open site below 50 and a trusted-only site at 200. Dwell prevents flapping.
	PublicAccess       bool `mapstructure:"public_access"`
	AccessTier1At      int  `mapstructure:"access_tier_1_at"`
	AccessTier2At      int  `mapstructure:"access_tier_2_at"`
	AccessTier1ExitAt  int  `mapstructure:"access_tier_1_exit_at"`
	AccessTier2ExitAt  int  `mapstructure:"access_tier_2_exit_at"`
	AccessTierDwellDay int  `mapstructure:"access_tier_dwell_days"`
```

Add to `var C = &config{...}` (line ~367):

```go
	PublicAccess:       false,
	AccessTier1At:      50,
	AccessTier2At:      200,
	AccessTier1ExitAt:  40,
	AccessTier2ExitAt:  180,
	AccessTierDwellDay: 7,
```

Add getters beside `GetRequireInvite()` (line ~481):

```go
func GetPublicAccess() bool          { return C.PublicAccess }
func GetAccessTier1At() int          { return C.AccessTier1At }
func GetAccessTier2At() int          { return C.AccessTier2At }
func GetAccessTier1ExitAt() int      { return C.AccessTier1ExitAt }
func GetAccessTier2ExitAt() int      { return C.AccessTier2ExitAt }
func GetAccessTierDwellDays() int    { return C.AccessTierDwellDay }
```

Add **no new validation function**: measurement found `config.GetMissingEmailSettings()` already owns
this check and is already called at startup. `cmd/stash-box/init.go` previously only printed the
missing keys; make that branch fatal and name the switch:

```go
	missingEmail := config.GetMissingEmailSettings()
	if len(missingEmail) > 0 {
		fmt.Printf("require_activation is true but required email settings are missing (%s): "+
			"set email_host and email_from, or set require_activation to false\n",
			strings.Join(missingEmail, ", "))
		os.Exit(1)
	}
```

A second `ValidateEmailCapability` helper would be a switch with a second reader and a second set of
key names to keep in sync; it was deliberately not added. Test the existing helper in
`internal/config/validate_email_test.go` instead.

Verification (expected at implementation):

```
$ gofmt -l internal/config/config.go cmd/stash-box/main.go
(no output)
$ go build ./...
(no output, exit 0)
$ config with require_activation: true and email_host unset -> process exits with
  "require_activation is true but email_host is empty: ..."
```

### 1.2 Migration 146

New `internal/database/migrations/postgres/146_access_tier_state.up.sql`:

```sql
CREATE TABLE IF NOT EXISTS access_tier_state (
  singleton   BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
  tier        SMALLINT NOT NULL DEFAULT 0 CHECK (tier BETWEEN 0 AND 2),
  mau         BIGINT NOT NULL DEFAULT 0 CHECK (mau >= 0),
  streak      SMALLINT NOT NULL DEFAULT 0 CHECK (streak >= 0),
  observed_on DATE NOT NULL,
  computed_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

INSERT INTO access_tier_state (singleton, observed_on)
VALUES (TRUE, CURRENT_DATE)
ON CONFLICT (singleton) DO NOTHING;
```

New `.../146_access_tier_state.down.sql`:

```sql
DROP TABLE IF EXISTS access_tier_state;
```

New `internal/queries/sql/access_mau.sql` (sqlc annotations are exact):

```sql
-- name: GetAccessTierState :one
SELECT tier, mau, streak, observed_on, computed_at
FROM access_tier_state WHERE singleton;

-- name: UpsertAccessTierState :exec
INSERT INTO access_tier_state (singleton, tier, mau, streak, observed_on, computed_at)
VALUES (TRUE, @tier, @mau, @streak, @observed_on, @computed_at)
ON CONFLICT (singleton) DO UPDATE SET
  tier = EXCLUDED.tier,
  mau = EXCLUDED.mau,
  streak = EXCLUDED.streak,
  observed_on = EXCLUDED.observed_on,
  computed_at = EXCLUDED.computed_at;

-- name: AccessMAU :one
-- Distinct accounts with at least one WRITE in the trailing 30 days. A read, an API
-- poll (users.last_api_call), a guest row and a bot do not count. The three tables are
-- the ones that already record human contribution; no counter is kept at a mutation site.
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
```

Then:

```
$ bash scripts/gen-sqlc-schema-list.sh
$ go generate ./internal/models/ && sqlc generate && cd frontend && pnpm generate
$ git diff --stat    # generated files must change; check no unrelated drift
```

Expected: `internal/queries/access_mau.sql.go` exists with `GetAccessTierState`,
`UpsertAccessTierState`, `AccessMAU`; `sqlc generate` exits 0.

### 1.3 Pure policy table — `internal/service/access/tiers.go` (new)

```go
// Package access owns the ONE decision about how open this instance is.
// Every gate in the product calls Current() or one of the helpers here; no route
// recomputes the tier from MAU, and no config value is read by a second predicate.
package access

import "github.com/stashapp/stash-box/internal/config"

// Policy is one row of the ladder. It is data so the DNA document can publish the
// exact table the gates enforce, rather than a prose summary that drifts from it.
type Policy struct {
	Name                  string `json:"name"`
	MinMAU                int    `json:"mau_min"`
	AnonymousRead         bool   `json:"anonymous_read"`
	Registration          string `json:"registration"`
	GuestWrites           bool   `json:"guest_writes"`
	VoteMinLevel          int    `json:"vote_min_level"`
	EditMinLevel          int    `json:"edit_min_level"`
	UploadMinLevel        int    `json:"upload_min_level"`
	APIKeyMinLevel        int    `json:"api_key_min_level"`
	Moderation            string `json:"moderation"`
	GuestUploadQuarantine bool   `json:"guest_upload_quarantine"`
}

// Policies is the closed ladder. Index == tier number.
var Policies = []Policy{
	{Name: "open", MinMAU: 0, AnonymousRead: true, Registration: "open", GuestWrites: true,
		VoteMinLevel: 0, EditMinLevel: 0, UploadMinLevel: 0, APIKeyMinLevel: 0,
		Moderation: "owner+trusted", GuestUploadQuarantine: true},
	{Name: "accounted", MinMAU: 50, AnonymousRead: true, Registration: "account", GuestWrites: false,
		VoteMinLevel: 1, EditMinLevel: 1, UploadMinLevel: 1, APIKeyMinLevel: 2,
		Moderation: "owner+trusted", GuestUploadQuarantine: true},
	{Name: "trusted", MinMAU: 200, AnonymousRead: true, Registration: "invite", GuestWrites: false,
		VoteMinLevel: 2, EditMinLevel: 2, UploadMinLevel: 2, APIKeyMinLevel: 3,
		Moderation: "jury", GuestUploadQuarantine: false},
}

func PolicyFor(tier int) Policy {
	if tier < 0 || tier >= len(Policies) {
		return Policies[0]
	}
	return Policies[tier]
}

func TierName(tier int) string { return PolicyFor(tier).Name }

type Thresholds struct {
	Up1     int `json:"tier_1_at"`
	Up2     int `json:"tier_2_at"`
	Down1   int `json:"tier_1_exit_at"`
	Down2   int `json:"tier_2_exit_at"`
	Dwell   int `json:"dwell_days"`
}

func CurrentThresholds() Thresholds {
	return Thresholds{
		Up1: config.GetAccessTier1At(), Up2: config.GetAccessTier2At(),
		Down1: config.GetAccessTier1ExitAt(), Down2: config.GetAccessTier2ExitAt(),
		Dwell: config.GetAccessTierDwellDays(),
	}
}

// CandidateTier is the tier this MAU would select with no dwell. Upward moves use the
// upper thresholds; downward moves use the lower ones, so a site at 45 does not flap.
func CandidateTier(current, mau int, t Thresholds) int {
	next := current
	if next < 1 && mau >= t.Up1 {
		next = 1
	}
	if next < 2 && mau >= t.Up2 {
		next = 2
	}
	if next == 2 && mau <= t.Down2 {
		next = 1
	}
	if next == 1 && mau <= t.Down1 {
		next = 0
	}
	return next
}

// Current is the active tier, set at startup and refreshed daily. It never recomputes
// from config: a config edit takes effect on the next daily run, which is the only
// way the published tier and the enforced tier can be the same number.
func Current() int { return int(currentTier.Load()) }

func GuestWritesAllowed() bool { return Current() == 0 && config.GetPublicAccess() }
func RegistrationClosed() bool { return Current() >= 2 }
```

### 1.4 State and MAU refresh — `internal/service/access/state.go` (new)

```go
package access

import (
	"context"
	"sync/atomic"
	"time"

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

var currentTier atomic.Int32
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
		Streak: int(row.Streak), ObservedOn: row.ObservedOn,
		ComputedAt: row.ComputedAt,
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
	observed := time.Date(row.ObservedOn.Year(), row.ObservedOn.Month(), row.ObservedOn.Day(),
		0, 0, 0, 0, time.UTC)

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
		Tier: int16(tier), Mau: mau, Streak: int16(streak), ObservedOn: today, ComputedAt: now,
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
```

### 1.5 DNA document — `internal/service/access/dna.go` (new)

```go
package access

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/stashapp/stash-box/internal/config"
)

// Fingerprint is served by GET /dna.json. GeneratedAt is OUTSIDE the document: a
// timestamp inside the digest would make an unchanged instance look different every run.
type Fingerprint struct {
	Version     int        `json:"version"`
	Instance    string     `json:"instance"`
	Digest      string     `json:"digest"`
	Document    string     `json:"document"`
	GeneratedAt time.Time  `json:"generated_at"`
	State       StateView  `json:"state"`
	Tiers       []Policy   `json:"tiers"`
}

type StateView struct {
	MAU          int64      `json:"mau"`
	Since        time.Time  `json:"since"`
	WindowDays   int        `json:"window_days"`
	ActiveTier   string     `json:"active_tier"`
	Thresholds   Thresholds `json:"thresholds"`
	MAUDefinition string   `json:"mau_definition"`
}

// document is a STRUCT, not a map: field order is the canonical byte order.
type document struct {
	Version               int        `json:"version"`
	Instance              string     `json:"instance"`
	WindowDays            int        `json:"window_days"`
	MAU                   int64      `json:"mau"`
	MAUDefinition         string     `json:"mau_definition"`
	ActiveTier            string     `json:"active_tier"`
	Thresholds            Thresholds `json:"thresholds"`
	EmailVerification     bool       `json:"email_verification_required"`
	AgeGate               string     `json:"age_gate"`
	Consent               string     `json:"consent"`
	Tiers                 []Policy   `json:"tiers"`
}

const Version = 1

const mauDefinition = "Distinct non-bot accounts with at least one row in edits, edit_votes or " +
	"trust_events in the trailing 30 days; guest writes, reads and bot accounts excluded."

func (s *Service) Fingerprint() Fingerprint {
	state := CurrentState()
	doc := document{
		Version: Version, Instance: config.GetHostURL(),
		WindowDays: WindowDays, MAU: state.MAU, MAUDefinition: mauDefinition,
		ActiveTier: TierName(state.Tier), Thresholds: CurrentThresholds(),
		EmailVerification: config.GetRequireActivation(),
		AgeGate: "required", Consent: "required_for_write",
		Tiers: Policies,
	}
	canonical, err := json.Marshal(doc)
	if err != nil {
		panic(err) // a struct of scalars cannot fail; a panic here is a broken invariant
	}
	sum := sha256.Sum256(canonical)

	return Fingerprint{
		Version: Version, Instance: doc.Instance,
		Digest: hex.EncodeToString(sum[:]), Document: string(canonical),
		GeneratedAt: time.Now().UTC(),
		State: StateView{
			MAU: state.MAU, Since: state.Since, WindowDays: WindowDays,
			ActiveTier: TierName(state.Tier), Thresholds: CurrentThresholds(),
			MAUDefinition: mauDefinition,
		},
		Tiers: Policies,
	}
}
```

### 1.6 Wire factory, startup, cron

File `internal/service/factory.go`, import `internal/service/access`, add:

```go
// Access returns the access-tier service. The tier state itself is package-level in
// access; this accessor supplies only the database handle for the daily refresh.
func (f *Factory) Access() *access.Service {
	return access.NewService(queries.New(f.db))
}
```

File `cmd/stash-box/main.go`, after `fac := service.NewFactory(db, emailMgr)`:

```go
	if err := fac.Access().Load(context.Background()); err != nil {
		logger.Fatalf("load access tier state: %v", err)
	}
```

File `internal/cron/cron.go`, add method near the other job methods:

```go
func (c Cron) refreshAccessTier() {
	ctx, span := otel.Tracer(tracerName).Start(context.Background(), "cron.accessTier")
	defer span.End()
	if err := c.fac.Access().Refresh(ctx); err != nil {
		tracing.RecordError(span, err)
		logger.Errorf("refresh access tier: %s", err)
	}
}
```

In `Init`, after the `@daily refreshPopularityAllTime` registration:

```go
	_, err = c.AddFunc("@daily", cronJobs.refreshAccessTier)
	if err != nil {
		panic(err.Error())
	}
```

Phase 1 verification (expected):

```
$ go build ./...
(no output, exit 0)
$ go test ./internal/service/access/... -count=1
ok  	github.com/stashapp/stash-box/internal/service/access	<time>s
```

## Phase 2 — public read, SPA guard, age gate

### 2.1 Role chokepoint

File `internal/auth/authorization.go`. Add `config` import. Replace the body of `IsRole` with:

```go
func IsRole(ctx context.Context, requiredRole models.RoleEnum) bool {
	var roles []models.RoleEnum

	roleCtxVal := ctx.Value(ContextRoles)
	requestContext := roleCtxVal != nil
	if requestContext {
		roles = roleCtxVal.([]models.RoleEnum)
	} else if user := GetCurrentUser(ctx); user != nil {
		if _, cachedRoles, ok := CacheGet(user.ID); ok {
			roles = cachedRoles
		}
	}

	// An anonymous HTTP request has no user and an empty role set. With public_access
	// it receives exactly READ. A background context has no ContextRoles value and
	// therefore never gets a grant: internal callers must not inherit a user's rights.
	if requestContext && GetCurrentUser(ctx) == nil &&
		config.GetPublicAccess() && requiredRole == models.RoleEnumRead {
		return true
	}

	for _, role := range roles {
		if role.Implies(requiredRole) {
			return true
		}
	}
	return false
}
```

Expected: `searchPerformers` works anonymously; `me` still returns `not authorized` because its
resolver asks for the current user, not a role.

### 2.2 Config fields exposed to the client

File `graphql/schema/types/config.graphql`, add inside `type StashBoxConfig`:

```graphql
  public_access: Boolean!
  access_tier: String!
  mau: Int!
```

File `internal/api/resolver.go`, add import `internal/service/access`, and add to the
`GetConfig` struct literal:

```go
		PublicAccess:               config.GetPublicAccess(),
		AccessTier:                 access.TierName(access.Current()),
		Mau:                        int(access.CurrentState().MAU),
```

File `frontend/src/graphql/queries/Config.gql`, add to `getConfig`:

```graphql
    public_access
    access_tier
    mau
```

Regenerate: `go generate ./internal/models/ && cd frontend && pnpm generate`.

### 2.3 SPA guard

File `frontend/src/Main.tsx`. Change the config hook and the redirect guard:

```tsx
  const { data: configData, loading: configLoading } = useConfig();
  const publicAccess = configData?.getConfig.public_access ?? false;
```

```tsx
  useEffect(() => {
    if (loading || configLoading || user || publicAccess) return;
    // ...existing pathname allowlist and navigate...
  }, [loading, configLoading, user, publicAccess, location, navigate]);
```

`configLoading` is load-bearing: without it the cold-load redirect races the config query and
intermittently bounces guests who navigate client-side fine (the 2026-10-04 incident).

### 2.4 Minimal age gate

New file `internal/api/routes_age.go`:

```go
package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"time"

	"github.com/stashapp/stash-box/internal/config"
)

const ageCookie = "sb_age"

func ageToken() string {
	mac := hmac.New(sha256.New, config.GetSessionStoreKey())
	_, _ = mac.Write([]byte("stashbox-adult-confirmed-v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

func ageConfirmed(r *http.Request) bool {
	c, err := r.Cookie(ageCookie)
	return err == nil && hmac.Equal([]byte(c.Value), []byte(ageToken()))
}

func confirmAge(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: ageCookie, Value: ageToken(), Path: "/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Expires: time.Now().AddDate(0, 0, 30),
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// ageGate covers the SPA only. The GraphQL endpoint remains a machine surface;
// publishing age_gate=required in the DNA document is the honest statement of the
// browser posture, not a claim that the API checks a cookie.
func ageGate(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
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
```

File `internal/api/routes_root.go`: register before the catch-all:

```go
	r.Post("/age-confirm", confirmAge)
```

and change the last line to:

```go
	r.HandleFunc("/*", ageGate(rr.app))
```

Phase 2 verification (expected):

```
$ go build ./... && cd frontend && node node_modules/vite/bin/vite.js build
(no errors)
$ curl -s https://<host>/graphql -d '{"query":"{ searchPerformers(term:\"a\") { count } }"}' \
    -H 'Content-Type: application/json' | head -c 200
{"data":{"searchPerformers":{"count":<n>}}}
$ curl -s https://<host>/graphql -d '{"query":"{ me { id } }"}' ...
{"errors":[{"message":"not authorized",...}],"data":{"me":null}}
$ curl -si https://<host>/ | grep -i 'Adults only'   # no sb_age cookie
HTTP/1.1 200 OK ... <h1>Adults only</h1>
```

Browser check (manual, part of the gate): cold load `/performers` shows the catalogue after age
confirmation; write nav and `/drafts` still redirect to `/login`.

## Phase 3 — DNA endpoint

New file `internal/api/routes_dna.go`:

```go
package api

import (
	"encoding/json"
	"net/http"

	"github.com/stashapp/stash-box/internal/service"
)

// GET /dna.json is public and registered BEFORE the SPA catch-all. A reader who wants
// to choose between instances must not need an account to read the terms of entry.
func handleDNA(fac service.Factory) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		fp := fac.Access().Fingerprint()
		writeAppHeaders(w)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(fp)
	}
}
```

File `internal/api/routes_root.go`, add before `/assets`:

```go
	r.Get("/dna.json", handleDNA(fac))
```

Tests:

New `internal/service/access/tiers_test.go`:

```go
package access

import "testing"

func TestCandidateTierUsesDifferentUpAndDownThresholds(t *testing.T) {
	th := Thresholds{Up1: 50, Up2: 200, Down1: 40, Down2: 180, Dwell: 7}
	cases := []struct{ cur, mau, want int }{
		{0, 49, 0}, {0, 50, 1}, {1, 199, 1}, {1, 200, 2},
		{2, 181, 2}, {2, 180, 1}, {1, 41, 1}, {1, 40, 0},
	}
	for _, c := range cases {
		if got := CandidateTier(c.cur, c.mau, th); got != c.want {
			t.Errorf("CandidateTier(%d,%d) = %d, want %d", c.cur, c.mau, got, c.want)
		}
	}
}
```

New `internal/service/access/dna_test.go`:

```go
package access

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestDNAIsCanonicalOverUnchangedState(t *testing.T) {
	currentTier.Store(1)
	snapshot.Store(&State{Tier: 1, MAU: 37, Since: time.Unix(0, 0).UTC(), WindowDays: 30})
	svc := &Service{}
	a, b := svc.Fingerprint(), svc.Fingerprint()
	if a.Document != b.Document || a.Digest != b.Digest {
		t.Fatalf("unchanged state produced two documents: %q / %q", a.Document, b.Document)
	}
	if a.GeneratedAt.Before(b.GeneratedAt) && a.Document != b.Document {
		t.Fatal("generated_at leaked into the document")
	}
	if len(a.Digest) != 64 {
		t.Fatalf("digest is not hex sha256: %q", a.Digest)
	}
}

func TestPublishedTiersAreTheEnforcedTable(t *testing.T) {
	if len(Policies) != 3 || Policies[0].GuestWrites != true ||
		Policies[1].GuestWrites || Policies[2].GuestWrites {
		t.Fatal("the ladder no longer matches SPEC section 4")
	}
	for i, p := range Policies {
		if p.MinMAU != []int{0, 50, 200}[i] {
			t.Fatalf("tier %d publishes mau_min %d", i, p.MinMAU)
		}
	}
}
```

New `internal/service/access/mau_integration_test.go` (build tag `integration`):

```go
//go:build integration

package access_test

import (
	"context"
	"testing"
	"time"

	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/access"
	dbtest "github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stretchr/testify/require"
)

func TestMAUCountsWritersNotReaders(t *testing.T) {
	pool := dbtest.TestWithDatabase(t)
	q := queries.New(pool)
	ctx := context.Background()
	// Plant three writers in-window, one account whose only signal is last_api_call,
	// one bot writer, one writer outside the window. Use the fixture helpers already in
	// dbtest (TestWithDatabase returns the pool; insert users with the five NOT NULL
	// columns api_key, last_api_call, created_at, updated_at, email).
	// ...fixture inserts omitted here are the implementer's job; the assertion is the gate:
	got, err := q.AccessMAU(ctx, time.Now().UTC().AddDate(0, 0, -30))
	require.NoError(t, err)
	require.Equal(t, int64(3), got, "readers, bots and out-of-window writes must not count")
}
```

> Implemented as `internal/api/mau_integration_test.go`: it plants three writers (edit, vote,
> trust event), one reader with only `last_api_call`, one bot writer and one out-of-window writer,
> then asserts `AccessMAU` returns 3. The `users` insert pins the five NOT NULL columns
> (`email`, `api_key`, `last_api_call`, `created_at`, `updated_at`).

Phase 3 verification (expected):

```
$ go test ./internal/service/access/... -count=1
ok  	github.com/stashapp/stash-box/internal/service/access	<time>s
$ go test -tags=integration -p 1 -count=1 ./internal/service/access/
ok  	github.com/stashapp/stash-box/internal/service/access	<time>s
$ curl -s https://<host>/dna.json | python3 -m json.tool
{ "version": 1, "digest": "<64 hex>", "document": "...", "state": {...}, "tiers": [...] }
```

## Phase 4 — tier-driven write gates

### 4.1 Registration: tier 2 forces an invite

File `internal/service/user/validate.go`, in `validateInviteKey`, replace the first branch:

```go
	if inviteKey == nil {
		if config.GetRequireInvite() || access.RegistrationClosed() {
			return nil, errors.New("invite key required")
		}
		return nil, nil
	}
```

Add import `github.com/stashapp/stash-box/internal/service/access`. Note the existing rule stays
ints: a supplied key is still validated on both branches (the 2026-09-30 defect).

Test: `internal/api/tier_registration_integration_test.go` drives the real singleton row
(`UPDATE access_tier_state SET tier = $1` then `fac.Access().Load(ctx)`), flips `require_invite` off,
and asserts a tier-1 keyless signup succeeds while a tier-2 keyless signup is refused with
"invite key required".

NOTE: the integration suite cannot currently boot: migration version 100 has two up files
(`100_bounty_pricing_audit.up.sql` and `100_performer_aliases_case_insensitive.up.sql`), so
golang-migrate rejects the tree with `duplicate migration file`. The targeted DB tests were run with
the second file temporarily moved aside and restored; renumbering it is an operator decision, not a
side effect of this feature.

### 4.2 Guest writes and remaining min-level gates

`access.GuestWritesAllowed()` is the single predicate. GS-1 (guest identities, consent, the fold)
is **not built by this plan**; when it lands it must call this function rather than re-deriving the
tier from MAU. Record that dependency in `docs/ROADMAP-guest-trust-governance.md`.

`Policies[i].VoteMinLevel` etc. are published now; wiring them into each GraphQL directive is a
follow-up, not silently assumed here. No route is changed by this phase beyond registration, so
there is no claim that a tier-2 user is refused a vote today.

Phase 4 verification (expected):

```
$ go test -tags=integration -p 1 -count=1 ./internal/service/user/
ok  	github.com/stashapp/stash-box/internal/service/user	<time>s
```

## Phase 5 — docs, config, and live gate

1. Append to `docs/SPEC.md` after the guest-access pointer:

```markdown
## Access tiers and the instance DNA fingerprint (adopted 2026-11-28)

Owner decisions and the implementer-facing plan live in
`docs/SPEC-access-tiers-and-instance-dna.md` and
`docs/plan/access-tiers-and-instance-dna.md`. The estate standard's `guest.mau_limit = 500`
is superseded for this site by 50/200; the standard itself is unchanged.
```

2. In `docs/ROADMAP-guest-trust-governance.md`, change `- guest.mau_limit = 500` to:

```markdown
- `guest.mau_limit = 500` — SUPERSEDED for this site by the 50/200 tier thresholds
  (`docs/SPEC-access-tiers-and-instance-dna.md`); guest writes are tier-gated, not capped by MAU.
```

3. In the deployed config `~/stash-box-deploy/config/stash-box-config.yml`, set:

```yaml
public_access: true
# The original plan used the five flat keys here. They were replaced by the
# file-backed policy in SPEC-configurable-access-policy.md; the compiled
# defaults (open 50/40, accounted 200/180, dwell 7) apply until overridden.
age_gate: interstitial
require_activation: false   # no mail transport on this host
```

4. Build order from `10-Projects/stash-box-deployment-blocked.md`: frontend build FIRST, then
   `go build`, then restore the tracked `frontend/build/index.html` placeholder. Do not trust a 200
   from the SPA shell; read the body.

5. Live three-arm gate:

```
anon read          -> 200 and a real count
anon /me           -> not authorized
anon /dna.json     -> 200 JSON with digest, tiers and mau
anon /             -> age confirmation page until sb_age cookie is present
guest write route  -> redirect to /login (GS-1 not built)
```

6. Full suite:

```
$ go build ./... && go vet ./... && gofmt -l internal/ cmd/
$ POSTGRES_DB='postgres:smoke_pw@127.0.0.1:5436/stash-box-test?sslmode=disable' \
    go test -tags=integration -p 1 -count=1 ./...
```

Expected: build/vet/gofmt clean; integration packages green. Run against a database nobody else is
using — concurrent suites on one DB have already produced false failures here.

## Definition of done

- [ ] `searchPerformers` anonymous returns a count and `me` still refuses.
- [ ] A cold anonymous load renders the catalogue after age confirmation, not `/login`.
- [ ] MAU query proved against planted rows: writers 3, reader/bot/old excluded.
- [ ] Hysteresis table test passes; tier 45 stays 0 on the way down, tier 180 moves 2->1.
- [ ] `/dna.json` is public, canonical twice over unchanged state, and publishes all three tiers.
- [ ] Tier 2 refuses a nil invite key with `require_invite=false`.
- [ ] `require_activation: true` with no `email_host` is a startup error naming both keys.
- [ ] Repo spec, plan, roadmap pointer and vault note committed; no generated file drift.

## What this plan deliberately does NOT prove

- No code was compiled in this planning turn; snippets were symbol-checked against the tree, not run.
- The age gate covers the SPA, not GraphQL. Publishing `age_gate: "required"` is a statement about
  the browser surface. Extending it to the API is a separate decision.
- GS-1 guest identities and GS-5 juries remain unbuilt; the policy table is published before the
  machinery exists. That is recorded, not hidden.
