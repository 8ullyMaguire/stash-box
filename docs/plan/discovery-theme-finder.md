# Plan — Discovery, theme and the instance finder (SPEC §7.25)

Spec: `docs/SPEC.md` §7.25 · Draft reviewed: `docs/track/INTAKE-2026-10-02-discovery-theme-finder.md`
Written: 2026-10-02
Status: specified, not started — steps 0-6, gates in Definition of done

## MIGRATION NUMBERS: 111 and up, NOT 109.

`109_field_completion_tiers` exists. `110_trust_held_points` is reserved by phase-3a for
§7.24.16's escrow column, and that plan is unbuilt, so taking 110 would collide with a plan
someone will implement from. This phase starts at **111**.

## STEP 0 — measure what already exists, and write it down

**Every claim in this plan about the existing tree was measured on 2026-10-02.** The draft
this implements was written from the SPEC document rather than from the tree, and it guessed
wrong in three places that matter. Those guesses are recorded here so nobody re-derives them.

| The draft says | Measured | Consequence |
|---|---|---|
| "**verify** which engine backs current search" | ParadeDB BM25 (`paradedb.match`) backs performer, scene, studio and tag search. Site search is plain SQL. | No engine decision. No migration. §7.25 does not touch search's backing engine. |
| "no vector extension was measured" | none needed, and none will be. Taste is sparse `map` keys in Postgres, not an embedding. | Open decision 2 is CLOSED: no pgvector, no embedding pipeline. |
| "gravity is a vector over tags, studios, eras" | `internal/service/elo/gravity.go` computes a **four-factor product** (peer, personal, instance, trust), and `taste.go` keys taste by entity prefix. | The theme becomes a **set of taste keys with weights**, not a new vector space. §7.25.4. |
| "Elo on every entity" | `AllEntityTypes` already has 7 types and `EloVote` works per type. | Elo is DONE. Not a step in this plan. |
| "trending / recommended-for-you" | 38 mentions of "trending", but **no top-level GraphQL query** for any of it. | This is the real gap, and it is bigger than it looks. |
| "instance finder", "theme", "vanguard theme tuning" | `theme` = **0 hits** in migrations, code and schema. | Genuinely new. The whole of §7.25.4 and §7.25.5. |

### The two gaps that define this phase

1. **`EloMatchup` returns `Performer` on both sides** (`graphql/schema/types/elo.graphql`),
   while `EloEntityType` has seven values. The enum promises seven entities and the type
   system can express one. A scene or tag matchup is *unrepresentable*, not unimplemented.
   This is the concrete form of "every entity, not just scenes".
2. **There is no recommendation surface at all.** Gravity exists as a pure function, taste
   exists as stored keys, Glicko exists as ratings — and nothing joins them into an answer a
   user can read. `Query` has no `recommend`, `trending`, `similar` or `discover` field.

### What is deliberately NOT in this plan, and why

- **Search.** It works, on BM25, on four entity types. The draft's typo-tolerance (#6) and
  identifier search (#7) are genuinely missing and genuinely cheap — but they are additive
  to a working system and they touch no part of the theme work, so they are listed in
  §7.25.6 as deferred, not smuggled in here.
- **The 100-item list.** §7.25.6 records the disposition of all 100 so a later session does
  not re-derive it. Adopting them all would bury the two real gaps.
- **§7.24.16's held points.** Not started, and phase-3a owns the number.

## STEP 1 — the polymorphic matchup, so "every entity" is representable

`EloMatchup.left` and `.right` are `Performer!`. Change them to the union that already exists
for this problem: add `EloSubject = Performer | Scene | Studio | Site | Tag | List`, and make
both sides `EloSubject!`.

**The additive rule is the constraint that shapes the file.** `left` and `right` keep their
names, their nullability and their doc comments; only the type widens. The Stash client
reads `left` and `right` as `Performer` today and must keep working, which means the union's
members must be resolvable by the same fragment the client already sends. That is why
`EloSubject` is a `union` and not an `interface`: a union needs no resolver-side
implementing-resolvers plumbing and its `__typename` distinguishes members without the
client declaring an `on` block.

**Create `graphql/schema/types/elo.graphql`** — modify in place, append the union:

```graphql
"""
One side of a matchup, whatever kind of entity it is.

A union rather than an interface on purpose: a union discriminates on __typename alone, so
a client written against the old `left: Performer!` keeps working by asking for the same
fields, while an interface would require every client to declare which interface it
implements and would change what `left` means.
"""
union EloSubject = Performer | Scene | Studio | Site | Tag | List
```

and in `EloMatchup`, widen `left` and `right` from `Performer!` to `EloSubject!`.

**Verification** (a client that only understands `Performer` must still work):

```bash
cd ~/code-local/go/stash-box
go run github.com/99designs/gqlgen generate
git diff --stat internal/models/     # generated, must be non-empty
go build ./...
```

Then the compatibility test, which is the point of the step:

```bash
go test -tags=integration -count=1 -run TestPerformerMatchupStillResolvesForAnOldClient ./internal/service/elo/
```

## STEP 2 — the recommendation service, joining gravity and taste to entities

`internal/service/elo/gravity.go` already has `Gravity(GravityInput) GravityScore` and it is
**a product of four factors**, which matters: a product is zero if any factor is zero, and a
brand-new user always has a zero personal factor, so a pure product gives a cold-start user
nothing. This step replaces the *ranking* use with a **normalised weighted sum**, and keeps
the product available for the places that want a hard AND.

**Create `internal/service/discovery/recommend.go`** with:

```go
// Weights are the ranking blend. They sum to 1 and Gravity's share is bounded above by
// GMax, so an operator cap cannot be exceeded through any path including a delegated
// theme change.
type Weights struct {
    Gravity  float64 // w_G
    Personal float64 // w_P
    Mesh     float64 // w_M
    // Context is w_R, folded in without diluting the three above.
}

// Score returns the blended ranking score for one candidate.
//
// A SUM, NOT A PRODUCT, and the cold start is the reason. Gravity() is a four-factor
// product: any factor at zero zeroes the result. A new user has no personal taste at all,
// so a product returns exactly zero for every candidate and discovery is dead on arrival
// for the users it matters most for.
func (w Weights) Score(g GravityScore, personal, mesh float64) float64
```

The `G_max` bound is enforced in **two** places, and the test asserts both: `Weights.Score`
clamps `w_G` to the cap it is given, and the resolver that builds `Weights` from operator
config clamps again. A cap enforced once is a cap that one future call path erases.

**Cold start order**, asserted by test: personal → instance taste → mesh trending.

**Create `internal/service/discovery/recommend_test.go`** with the gates this spec requires:

- `TestAColdStartUserStillGetsRankedResults` — a user with an empty taste vector receives
  non-zero scores. This is the gate that fails if someone reverts to a product.
- `TestGravityShareCannotExceedTheOperatorCap` — including when the cap arrives via a
  delegated theme change rather than operator config.
- `TestAnOffThemeEntityIsNeverRemoved` — gravity re-ranks, never filters. A zero gravity
  score must leave the candidate present with score 0.
- `TestTheExplanationNamesTheDominantFactor` — every result carries a reason, and gravity-
  sourced items are labelled as such so a user can tell they are being steered.

## STEP 3 — the theme object

`theme` has **zero** occurrences in migrations, code and schema. This is new, and it is the
thing that makes §7.25.5 possible at all.

**Migration `111_instance_theme.up.sql` / `.down.sql`.** One table, versioned:

```sql
CREATE TABLE instance_theme (
    id           SERIAL PRIMARY KEY,
    version      INTEGER      NOT NULL,
    name         TEXT         NOT NULL,
    description  TEXT         NOT NULL DEFAULT '',
    -- The gravity vector, as the taste keys that already exist in elo.taste
    -- (prefix:tag, prefix:studio, ...) with a weight each. JSONB rather than a new
    -- table: it is one number per key, always read whole, never joined, and it has to
    -- be diffable between versions -- which is what a JSONB column is FOR.
    vector       JSONB        NOT NULL DEFAULT '{}'::JSONB,
    -- The cap on how hard the theme can pull. Enforced in code in TWO places, and
    -- asserted by a test for each.
    g_max        REAL         NOT NULL DEFAULT 0.5,
    -- Bounded step size: the largest single-axis move one delegated change may make.
    max_step     REAL         NOT NULL DEFAULT 0.1,
    created_at   TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    created_by   BIGINT       REFERENCES users(id) ON DELETE SET NULL,
    CONSTRAINT instance_theme_version_positive CHECK (version > 0),
    CONSTRAINT instance_theme_g_max_bounded CHECK (g_max >= 0 AND g_max <= 1),
    CONSTRAINT instance_theme_max_step_bounded CHECK (max_step >= 0 AND max_step <= 1),
    CONSTRAINT instance_theme_max_step_le_g_max CHECK (max_step <= g_max)
);
```

`max_step <= g_max` is a real invariant, not decoration: a step larger than the cap could
move one axis the full strength of the pull in a single delegated change, which is exactly
the unbounded shift the guard exists to prevent.

**Create `internal/service/theme/`** — `theme.go` (load current, propose, apply, veto),
`vector.go` (taste-key ↔ weight), `delegation.go` (who may propose, the seven guards).

The seven guards from SPEC §7.25.5 are enforced here and each gets a named test:

| Guard | Enforced by | Test |
|---|---|---|
| bounded step | `max_step` CHECK + `Apply` | `TestADelegatedChangeCannotMoveOneAxisFurtherThanMaxStep` |
| rate limit | `Apply` | `TestDelegatedChangesAreRateLimitedPerWindow` |
| timelock and veto | `Apply` | `TestAProposalIsAppliedOnlyAfterTheTimelockAndNotVetoed` |
| seat cap + terms | `delegation.go` | `TestTheDelegatedSeatCapAndTermLimitAreEnforced` |
| independence | resonance must exclude bloc votes | `TestAResonanceBuiltFromBlocVotesDoesNotQualify` |
| drift report | `Drift()` | `TestTheDriftReportMeasuresDistanceFromTheOriginalVersion` |
| audit | `mod_audit`-shaped rows | `TestEveryThemeProposalApplicationAndVetoIsAudited` |

**Resonance independence is the subtle one.** A vanguard's resonance counts only if built
from their own signals. If vanguards boost each other, the delegate set selects for exactly
the behaviour that makes the theme narrow, so the guard excludes votes cast inside a
vanguard bloc from the resonance computation.

## STEP 4 — the pull, and the consent affordances

`internal/service/elo/gravity.go` already has a test named
`TestZeroPersonalTasteFallsBackToInstanceTaste`, so the fallback shape is established. This
step makes it a **visible, bounded, labelled** pull rather than an invisible one.

**Config** (`internal/config/config.go`): `GetThemeGMax() float64`, `GetThemeDefault() float64`
— the slider's default position, mid-way rather than at the cap.

**GraphQL** — additive, new file `graphql/schema/types/theme.graphql`:

- `type Theme` (name, description, vector, gMax, version, createdAt)
- `type ThemeChange` (the changelog entry: version, author, diff, appliedAt)
- `Query.theme`, `Query.themeHistory`
- `Mutation.setTheme` (admin), `Mutation.proposeTheme` (delegated vanguard),
  `Mutation.vetoTheme`, `Mutation.setGravityPreference` (the user's own slider)

**The three refusals that make this trustworthy**, each with a test:

- `TestGravityNeverFiltersItOnlyRanks` — an off-theme entity stays in the results at score 0.
  A hidden entity is not a de-ranked one.
- `TestGravitySourcedRecommendationsAreLabelled` — the label is not cosmetic; it is the only
  way a user can tell they are being steered, and a user who cannot tell is not consenting.
- `TestTheOperatorCapCannotBeBypassedByADelegatedChange` — including via the GraphQL path,
  not just the service path.

## STEP 5 — the instance finder

A public, signed, aggregate taste profile plus a client-side match. **The privacy property is
the design**: the client downloads published profiles and computes similarity locally, so the
user's taste is never sent to anyone to obtain a match.

**Migration `112_instance_taste_profile.up.sql`:**

```sql
CREATE TABLE instance_taste_profile (
    id           SERIAL PRIMARY KEY,
    instance_id  BIGINT       NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    vector       JSONB        NOT NULL DEFAULT '{}'::JSONB,
    updated_at   TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    -- The profile is PUBLIC and SIGNED, and the signature is what makes it
    -- trustworthy. An instance cannot claim a taste its data does not show.
    signature    TEXT,
    sample_size  INTEGER      NOT NULL DEFAULT 0,
    CONSTRAINT instance_taste_profile_sample_positive CHECK (sample_size >= 0)
);
```

**No upload path is built.** The quiz's raw answers are computed in the browser and never
reach the server; only the coarse vector is, and only on opt-in. A test asserts the absence:
`TestTheServerHasNoEndpointThatAcceptsRawQuizAnswers`.

**Directory service** — `internal/service/directory/`: publish a signed profile, list
instances, return fit explanations. Rules that keep it from becoming a monopoly funnel:
**no pay-to-rank**, and a **"smaller community that fits" slot** so the largest instance is
not automatically first.

**GraphQL** — `Query.instanceDirectory(filters)` returning each instance with a
**"why it fits"** explanation and an explicit **"what doesn't fit"** list.

## STEP 6 — the 100-item list, dispositioned

All 100 are recorded in `docs/track/INTAKE-2026-10-02-discovery-theme-finder.md` §4 with a
verdict each, so a later session does not re-derive them. Summary of the shape of the answer:

- **Already built or partly built** (adopted into §7.24 already): the edit machinery, voting,
  fingerprints, completion scores.
- **Genuinely missing and cheap, deferred to a later phase**: typo tolerance, identifier
  search, saved searches, feeds, `doctor`, metrics, RSS/Atom, API-key UI, dark theme.
- **Rejected with reasons**: bulk rollback (phase-3a §7.24.7 owns it), real-money bounties,
  anything keyed on client-supplied region/device.

## Definition of done — behavioural gates

Every gate names a test. A gate with no test is a wish.

1. `TestPerformerMatchupStillResolvesForAnOldClient` — widening `EloMatchup` breaks no client.
2. `TestAColdStartUserStillGetsRankedResults` — a sum, not a product, or this fails.
3. `TestGravityShareCannotExceedTheOperatorCap` — both enforcement points, incl. delegation.
4. `TestGravityNeverFiltersItOnlyRanks` — nothing is ever hidden.
5. `TestAProposalIsAppliedOnlyAfterTheTimelockAndNotVetoed`
6. `TestAResonanceBuiltFromBlocVotesDoesNotQualify` — the independence guard.
7. `TestEveryThemeProposalApplicationAndVetoIsAudited`
8. `TestTheServerHasNoEndpointThatAcceptsRawQuizAnswers` — the finder's privacy property.
9. `TestExactMatchSearchIsIdenticalWithGravityOnAndOff` — "search is neutral" (SPEC §9).
10. `TestNeighboursNeverReturnsTheEntityItselfOrARedirectSource` — per entity type.

## SPEC §9's own gates, unchanged and still binding

```
cd ~/code-local/go/stash-box
export POSTGRES_DB='postgres:smoke_pw@127.0.0.1:5436/stash-box-test?sslmode=disable'
go build ./... && go vet ./... && gofmt -l internal/ cmd/     # all silent
go test $(go list ./... | grep -vE 'internal/image$')          # all ok
go run github.com/99designs/gqlgen generate && go run github.com/sqlc-dev/sqlc/cmd/sqlc generate
git status --porcelain                                          # empty
go test -tags=integration -count=1 -p 1 ./...                   # all ok
python3 docs/goal-check.py                                      # ALL CLAUSES PASS
```

## Traps paid for in advance

- **Migration 110 belongs to §7.24.16.** This phase starts at 111. Two plans claiming one
  number is how duplicate migrations happen.
- **`left`/`right` widen; they do not get renamed.** Renaming a GraphQL field the Stash
  client reads breaks the additive-only constraint in SPEC §1.
- **`git diff A B` names paths relative to A.** Read direction once, from both sides,
  before concluding a tree diff means what it appears to mean.
- **A gravity PRODUCT returns zero for a cold-start user.** The ranker must be a
  normalised sum; the product stays for the places that want a hard AND.
- **Python does not concatenate adjacent string literals across a line break inside a
  call's parentheses.** It becomes one shell word.