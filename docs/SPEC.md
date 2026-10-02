# stash-box fork — SPEC

**Status:** draft v0.4 — foundation, direction resolved (§6.1), vision amended (§7.17–§7.22, §7.24, §7.25)
**Repo:** `~/code-local/go/stash-box` (clone of `github.com/stashapp/stash-box`)
**Pinned upstream:** `b4b8aef2` ("Use setup-go native cache (#1250)", 2026-09-09)
**Written:** 2026-09-28 · **Amended:** 2026-09-29 (§7.17–§7.22, mesh architecture) · 2026-10-01 (§7.24, curation completeness and preservation) · 2026-10-02 (§7.25, discovery, instance theme and the instance finder) · 2026-10-02 (§7.26, contribution quality and discovery ergonomics)

Every fact in §2 was measured on this host on the clone, not taken from the
README or `CLAUDE.md`. Where those two disagree with measurement, measurement
wins and the disagreement is recorded — two of their claims are false (§2.5).

---

## 0. Scope policy — what this fork takes from upstream, and what it does not

**Recorded 2026-09-30, and it should have been here from the start.**

`docs/ISSUES.md` dispositioned 138 upstream issues as `feature-request`, every one
of them with the same reason:

> upstream feature request; the fork's policy is upstream bug fixes and
> spec-driven work, and no spec row asks for this

That policy was true, and it was asserted 138 times without appearing in a single
document. A rule that exists only inside the reason column is not a rule a reader
can check their disagreement against — and the goal-checker caught exactly that:
its `C2 reasons present` clause fails when more than a dozen rows share one
identical reason, because bulk reclassification produces exactly that signature and
138 real decisions do not. The clause was right and the document was missing.

### The policy

This fork takes from upstream:

1. **Upstream bug fixes.** A PR that fixes something upstream considers broken is
   in scope, because the bug is real regardless of who discovered it.
2. **Upstream security fixes.** Non-negotiable, and they skip the normal gates:
   take them even when the patch is invasive.
3. **Work this fork's own spec asks for.** If `docs/plan/` names it, it is in scope
   whatever upstream thinks of it — that is what a spec is for.

And does not take:

4. **Upstream feature requests.** These are product decisions belonging to the
   upstream maintainers. Taking them would make this fork track upstream's roadmap
   rather than its own, at the cost of every merge conflict those features create.
   Where a feature request overlaps something this fork is already building, the
   fork's own spec wins and the upstream PR is ported on the fork's terms.

### What this means for a reader

If you think a `feature-request` row above was mis-dispositioned, the question to
ask is whether **your** spec row asks for it. If you want it, add the spec row
first — that is the whole point of the ordering, and it turns a policy dispute
into a one-line change. Do not add the feature by way of the issue ledger.

## 1. What this document is

The owner asked to work on a fork of stash-box but did not state the product
direction. Rather than invent one, this spec does the part that is valuable
under any direction: it establishes the verified baseline, maps the
architecture, and names the decisions a fork has to make.

**§6 is the open question and it needs the owner's answer before code is
written.** Everything below it is settled.

---

## 2. Verified baseline (measured, not documented)

### 2.1 Clone and shape

| Fact | Value |
|---|---|
| Tracked files | 943 |
| Go | 249 files |
| TSX / TS | 231 / 153 |
| `.graphql` | **17** (not 133 — see note) |
| SQL files | 94 total; **78** of them migrations (75 `.up.sql`, 3 `.down.sql`) |
| SQL query sources | 16 files in `internal/queries/sql/` |
| GraphQL schema | 2044 lines across 17 files |
| gqlgen resolvers | 46 (`internal/api/resolver_*.go`) |
| License | MIT (21 lines) |
| History | long-lived, actively developed, 2026-09-09 tip |

Non-uniform by design: `internal/models/generated_exec.go` alone is 47 149 lines
(1.5 MB) of gqlgen output. **Hand-written production Go is ~30 000 lines**
(excluding `generated_*`, `*.sql.go`, `converter/`, `dataloader/`,
`queries/`); raw counts dominated by generated code overstate the project's size
by 2-3x.

### 2.2 The build DOES NOT WORK on a clean clone

This is the single most important practical fact in this spec, and it is not
mentioned in either the README or `CLAUDE.md`.

```
$ go build ./...
frontend/embed.go:5:12: pattern build: no matching files found
```

`frontend/embed.go` is:

```go
//go:embed build
var FS embed.FS
```

`frontend/build/` does not exist until the frontend is built. A
`//go:embed` on a missing directory is a **module-load** error, not a package
compile error, so the consequences cascade further than a normal failure:

- `go build ./...` fails
- `go test ./...` fails with `[setup failed]`
- **`go list ./...` returns ZERO packages** (41 with `-e`)

That last one is the sharp edge. Anything script-driven against `go list` sees
an empty package set, and `make generate` cannot bootstrap. Verified directly:

```
$ go list ./...   | wc -l
0
$ go list -e ./... | wc -l
41
```

**Workaround, verified:** create a real (non-dotfile) file —
`go:embed` ignores `.`-prefixed entries, so `touch .gitkeep` is *not*
sufficient — and the module loads:

```bash
mkdir -p frontend/build && echo placeholder > frontend/build/index.html
go list ./... | wc -l   # -> 41
```

**The placeholder moves the failure, it does not fix it.** With it in place the
embed error is gone (verified: zero occurrences of `pattern build: no matching
files`) and `go build ./...` proceeds past module load — only to fail at the cgo
link stage on the libvips/OpenEXR skew in §2.4. Still no binary, still exit 1.
The two blockers are sequential, not alternatives: the placeholder exists so
`go list`, `go test`, and codegen can run against a real package set while the
system-library problem is unresolved.

### 2.3 Unit tests pass with that one line

```
$ go test $(go list ./... | grep -vE 'internal/image$')
ok  github.com/stashapp/stash-box/internal/auth
ok  github.com/stashapp/stash-box/internal/models
ok  github.com/stashapp/stash-box/internal/service/edit
ok  github.com/stashapp/stash-box/internal/service/fingerprint
ok  github.com/stashapp/stash-box/internal/service/loadutil
ok  github.com/stashapp/stash-box/internal/service/query
ok  github.com/stashapp/stash-box/pkg/utils
```

### 2.4 The integration suite — the real gate — does NOT link

All 29 integration-tagged files live in `internal/api` alone. They fail to
link, on a host library conflict:

```
/usr/bin/ld: warning: libOpenEXR-3_5.so.34, needed by /usr/lib/libvips.so, not found
/usr/bin/ld: /usr/lib/libvips.so: undefined reference to `ImfCloseTiledInputFile'
   ... 14 more undefined Imf* references ...
```

Root cause, confirmed by inspection:

| | |
|---|---|
| Installed `openexr` | **3.4.15-1.1**, from repo `cachyos-extra-v3` |
| Available `openexr` | **3.5.0-2**, from repo `extra` |
| Installed `libvips` | 8.18.6-2 |
| `libvips.so.42.20.6` `NEEDED` | `libOpenEXR-3_5.so.34` |
| `/usr/lib/libOpenEXR-3_5*` | **absent** (only `3_4` present) |

CachyOS shipped `libvips` from `extra` (linked against OpenEXR 3.5) while
resolving `openexr` to `cachyos-extra-v3`'s 3.4. A packaging skew, not a
project defect. The fix is to install `extra`'s `openexr` 3.5.0-2.

**This has deliberately NOT been applied.** It replaces a system library
`appstream` also depends on, and changing the host's package set is a
costly, non-repo decision that belongs to the owner. Until it is resolved:

- the integration suite cannot run
- no image-processing code can be tested or run
- **a working local instance of the app cannot be started** (§2.6)

### 2.5 The project's own documentation is wrong in two places

Both errors are the kind that cost an implementer an hour:

1. **README** claims *"the integration tests run against a temporary sqlite3
   database by default."* **False.** `internal/database/testutil/testutil.go` is
   Postgres-only — it imports `github.com/jackc/pgx/v5/pgxpool` and connects with
   `pgxpool.New(ctx, "postgres://"+connString)`. There is no sqlite path in the
   tree. `CLAUDE.md` states the Postgres truth correctly; the README is stale.

2. **The integration database does not exist on this host.** No
   `stash-box-test` database, and `bktree` / `pg_search` are **not** in
   `pg_available_extensions` (only `pg_trgm` and `unaccent` are). Created for
   this investigation:

   ```bash
   PGPASSWORD=... psql -h 127.0.0.1 -U postgres -c 'CREATE DATABASE "stash-box-test";'
   ```

   Migration 56 (`56_paradedb_search.up.sql`) issues an **unguarded**
   `CREATE EXTENSION IF NOT EXISTS pg_search;` — unlike migrations 14/22/34/52,
   which guard with `IF EXISTS (SELECT 1 FROM pg_extension ...)` and so degrade
   gracefully. With `pg_search` unavailable, migration 56 will fail and take the
   whole migration chain with it. **Verify this against a real run before
   assuming the schema builds.**

### 2.6 No running instance is possible yet

Three independent blockers stack, and all three must clear before anyone can
click through a fork:

1. libvips/OpenEXR link failure (§2.4) — no cgo binary links
2. `pg_search` unavailable (§2.5) — schema migration chain likely fails
3. `frontend/build/` missing (§2.2) — `go:embed` fails module load

`pg_search` is only worth solving if the fork actually needs ParadeDB full-text
search; otherwise a local-only migration strategy is enough (see §5.2).

### 2.7 Codegen works, and is reproducible

All five generators are pinned as Go module tools — **no separate install, and
the `sqlc` / `golangci-lint` binaries being absent from `PATH` is a non-issue for
the first four**:

```
$ go tool
gqlgen, introspection, goverter, sqlc, dataloaden
```

Verified end to end:

```bash
go tool sqlc generate   # exit 0
go tool gqlgen generate # exit 0
git status --porcelain  # EMPTY — regeneration is byte-identical
```

**The generated code is committed and regeneration is a no-op.** An earlier
reading in this session guessed `internal/queries/queries.go` and
`internal/api/generated.go` were missing and uncommitted; that was wrong. sqlc
emits per-query files (`internal/queries/edit.sql.go`, 40 992 bytes, etc.) and
gqlgen writes to `internal/models/generated_*.go` — all tracked, all
reproducible. Codegen is therefore a *safe* operation in a fork, and
"did regeneration change anything?" is answerable with `git status`.

`make generate` additionally calls `cd frontend && pnpm generate`
(graphql-codegen), which is **not** covered by the above — frontend deps are not
installed on this host.

### 2.8 Toolchain status

| Tool | Status |
|---|---|
| go | 1.27.1 (repo needs 1.27.0) — OK |
| make | 4.4.1 — OK |
| node | v26.7.0 (needs `>=24`) — OK |
| pnpm | 12.4.1 (repo pins `pnpm@11.21.0`) — drift |
| libvips | 8.18.6 present but **unlinkable** (§2.4) |
| psql | 18.6 — OK |
| `golangci-lint` | **missing** — `make lint` cannot run |
| `sqlc` / `gqlgen` | missing from PATH, **available as `go tool`** (§2.7) |

---

## 3. Architecture

### 3.1 Request path

```
HTTP /graphql
  -> internal/api/          resolvers (46 files), directives, dataloader wiring
     -> internal/auth/      role checks, cached user projection
     -> internal/service/   business logic, one package per entity
        -> internal/queries/ sqlc-generated, pgx/v5
           -> Postgres
  <- internal/converter/    goverter: row structs <-> models
  <- internal/dataloader/   generated, prevents N+1
```

The layering is clean and worth preserving: resolvers hold no business logic,
services hold no SQL, and `internal/queries` is entirely generated.

### 3.2 Generated vs hand-written — know which is which

| Path | Nature |
|---|---|
| `internal/models/generated_exec.go` | gqlgen, 47 149 lines |
| `internal/models/generated_models.go` | gqlgen, 2 989 lines |
| `internal/queries/*.sql.go`, `querier.go`, `models.go` | sqlc |
| `internal/converter/*.go` | goverter |
| `internal/dataloader/*.go` | dataloaden |
| `internal/models/model_*.go`, `model_edit.go` | **hand-written** |

**`internal/models` is predominantly generated.** Do not hand-edit
`generated_*.go`; edit the source (`.graphql`, `sqlc.yaml`, SQL) and regenerate.
`model_edit.go` and `model_*.go` beside them are the real, editable surface.

### 3.3 The edit/voting core — the domain heart

`internal/service/edit` is the largest and most interesting service (4 480
lines; `service.go` alone 1 519). It is a MusicBrainz-style wiki: **no
contributor writes an entity directly — every change is an edit that must be
voted on.**

Roles, from `internal/models/generated_models.go:2262`:

```
READ, VOTE, EDIT, MODIFY, MODERATE, ADMIN, INVITE, MANAGE_INVITES
```

Note this is **eight** roles, not the five the README/CLAUDE.md list
(`READ, VOTE, EDIT, MODIFY, ADMIN`).

Lifecycle, from `internal/service/edit/service.go`:

| Stage | Entry point |
|---|---|
| propose (scene/studio/tag/performer) | `Create*Edit` — lines 684-953 |
| revise by creator | `Update*Edit` — lines 737-983, capped by `edit_update_limit` |
| vote | `CreateVote` — line 985 |
| apply (manual) | `Apply` 1097 / `ApplyEdit` 1142 |
| close | `CloseEdit` 1228, `CloseCompleted` 1409 (cron sweep) |
| amend (closed only) | `AmendEdit` 182, audit via `createAmendAudit` 259 |

**The decision function is a pure, shared function** — this is the best code in
the repo and the thing any fork must not fork-divergence:

```go
// Shared by vote casting and the cron sweep so the two can't disagree.
func decideEdit(tally editTally) models.VoteStatusEnum {
    threshold := config.GetVoteApplicationThreshold()
    if threshold > 0 && (tally.MinPeriodElapsed || !tally.Destructive) {
        if tally.Accept >= threshold && tally.Reject == 0 { return Accepted }
        if tally.Reject >= threshold && tally.Accept == 0 { return Rejected }
    }
    if tally.FullPeriodElapsed {
        if tally.Accept-tally.Reject >= netVoteThreshold(tally.Destructive) { return Accepted }
        return Rejected
    }
    return Pending
}
```

Governance invariants a fork inherits and must respect:

- **Destructive edits** (`Destroy`, `Merge`, and performer rename without
  `SetModifyAliases` — `model_edit.go:163`) face a minimum voting period
  *however* the votes fall, and need net `+1` to pass.
- **Votes are recomputed from rows, never tallied into a column.** `countVotes`
  (line 1320) reads `edit_votes` on every decision. The `Edit.VoteCount` field
  exists but `Passing()` consults it *alongside* the threshold — there is a
  latent drift hazard here worth auditing.
- **Amending restarts the voting period** — `editOpenedAt` (line 1334) returns
  `UpdatedAt` when set, else `CreatedAt`.
- **Error sentinels are declared at the top of `service.go`** (lines 25-35) and
  are part of the contract.

### 3.4 Configuration surface

YAML `stash-box-config.yml` + env overrides, documented in README. The
governance-relevant keys: `vote_application_threshold` (default 3),
`voting_period` (4 days), `min_destructive_voting_period` (2 days),
`vote_promotion_threshold`, `edit_update_limit`, `mod_audit_retention_days`.

---

## 4. Constraints a fork inherits

1. **Postgres-only.** No sqlite fallback exists. `bktree` (pHash distance) and
   `pg_search` (ParadeDB FTS) are optional *by comment* but migration 56's
   `CREATE EXTENSION` is unguarded.
2. **MIT, not copyleft** — forking, modifying, and self-hosting are all
   unencumbered. Contrast `~/code-local/go/stash`, which is AGPL-3.0.
3. **Downstream consumer is the Stash desktop app.** The GraphQL schema is a
   public compatibility surface; the client at `stashdb.org` is a separate
   deployment. A fork that changes query semantics silently can break a
   desktop app that cannot be updated in lockstep.
4. **Generated code is committed and reproducible** — good news. A fork can
   regenerate freely and use `git status` to detect drift.
5. **The 4-day voting period and 3-vote auto-apply are product decisions**, not
   implementation details. A fork that wants different governance should change
   *config*, not fork the code — the constants are all externalised.

---

## 5. Decisions already made in this spec

### 5.1 Clone location — settled

`~/code-local/go/stash` was already occupied by `github.com/stashapp/stash`
(the desktop app) with 7 uncommitted changes and a live worktree at
`~/code-local/worktrees/m6`. The owner chose to leave it untouched. stash-box
is at **`~/code-local/go/stash-box`**, full clone, `origin` =
`https://github.com/stashapp/stash-box.git` (the owner's own GitHub fork
should be added as a second remote — not done yet).

### 5.2 Placeholder over install, for now

The `frontend/build/` placeholder (§2.2) is a stopgap, not a solution: it makes
the Go module load but serves a broken UI. The real fix is `make pre-ui && make
ui`. The placeholder is recorded here only so the next session does not
rediscover the `go list` failure. **Decide per-milestone:** if work is
backend-only, keep it; if any UI is involved, build the frontend properly.

### 5.3 `docs/` as the spec home

`docs/` is **empty** in upstream stash-box. `CLAUDE.md` and `README.md` are the
only prose. So there is no established doc convention to conflict with, and
`docs/SPEC.md` is the natural entry point. A `docs/PLAN.md` should follow,
per the standing spec-before-code workflow, once §6 is answered.

---

## 6. The open question — fork direction

**No product direction has been specified.** This is the one thing §1 cannot
supply from measurement, and it determines everything downstream.

The relevant precedent: the sibling repo `~/code-local/go/stash` carries
**StashForge** work — a governance layer (proposals, ballots, reputation,
libraries, consent) built *on top of* stash's own models, motivated by
keeping the governance out of the upstream-mandated surface. stash-box *is* the
community database that StashForge's rules would apply to, and it already has
native voting that StashForge reimplemented. The plausible readings:

| Direction | What it means |
|---|---|
| **A. Port StashForge governance here** | Port the proposal/ballot/reputation model onto native `edit`/`edit_votes` instead of running a parallel system |
| **B. Fix/extend the fork's own behaviour** | Contributions back toward upstream: the `modbot.go` race (§7), the README's sqlite claim, the pnpm version pin |
| **C. Private/self-hosted instance** | Operational: clear the §2.6 blockers, harden config, run it |
| **D. Something else** | — |

A and C are the plausible pair: A is a large multi-milestone build, C is a
day of environment work plus a real design decision about data.

**Recommendation: C first, then A.** A fork cannot be designed against an
instance that does not start, and C produces the local dataset and the working
integration gate that A's plan would need. It also resolves §2.4/§2.5 as
prerequisites rather than leaving them as ambient risk.

### 6.1 Decision — taken 2026-09-29, by delegation

**The fork's direction is the federated discovery mesh (§7).** The owner
delegated this call rather than answering it directly, so here is the
reasoning, and here is what it rules out.

Direction A (port StashForge governance) is **rejected as the destination**.
StashForge reimplemented voting, reputation and proposals on top of stash's
models; stash-box already has native consensus (`edit` / `edit_votes`, 4 480
lines in `internal/service/edit`). Porting a parallel governance system onto
an archive that already has one would be the fork of a different product, and
it is not what the brief asks for.

Direction B (contributions back upstream) is **adopted as a standing practice,
not as the destination**. It costs nothing to keep upstreamable — small diffs,
generated code regenerated rather than hand-edited, and a bug fix that upstream
would accept is worth more than one that would not. Every issue fix in this
tracker is deliberately shaped that way. It is a constraint on how work is
done, not a goal.

Direction C (private/self-hosted instance) is **adopted as the prerequisite
the spec already recommended** — build, harden, run. It is now largely done:
the `vips`/`openexr`/`openjph` chain, the `pg_search` migration, the
`go:embed` frontend build, and a working integration gate are all resolved.

So: **C is a prerequisite, B is a constraint, and the destination is §7.** The
spec's own ordering ("C first, then A") was right about sequencing and wrong
about the endpoint, because at the time A and the mesh looked like
alternatives. They are not: the mesh needs the *capability* of StashForge's
governance, but it needs it federated and reputation-aware, which is what §7.6
(trust levels) and §7.12 (gamification) describe, and what A would deliver as
a single-instance system.

**Consequence for sequencing:** the remaining `help wanted` backlog still gets
finished first. It is cheap (bounded defects, each provable by a test), it
leaves the tree in a state worth building on, and it is the part most likely
to be upstreamed. §7 does not start until the bar is met.

**One decision deliberately left open:** whether the mesh's Phase 1 ships as
one instance or as a protocol. That is a genuine technical fork with real
cost either way, and it should be decided against the code rather than in
advance. It is recorded in `docs/PLAN.md` when Phase 1 is specced.

---

## 7. Product vision — the federated discovery mesh

The owner's premise, recorded here in full because it is the destination this
fork is being built toward. Nothing below is implemented yet; §6 (direction) is
still open and no code is written against this until it is answered.

**Tagline:** *Catalog everything. Curate together. Discover everywhere.
Preserve forever.*

Stash Box is a federated mesh of independently operated instances that together
form the world's most complete, community-curated archive and discovery engine
for adult content. It is metadata-first, discovery-first, and
preservation-first. Every instance is its own portal, community, and archive —
but instances see each other, peer with each other based on taste-profile
similarity, and automatically help each other preserve content.

### 7.1 Core vision

Each instance has its own operator, theme, community, trust thresholds,
content-access rules, storage budget, and replication policy. The mesh shares
metadata, Elo rankings, reviews, snapshots, identification boards, curation
quests, and preservation coordination.

Discovery is first-class: every performer, scene, studio, site, tag, list, and
instance gets recommendations, similar entities, and "because you liked…"
surfaces. Gravity pulls toward the instance theme — operators or a high-trust
subset of users set the instance's taste gravity, and recommendations, trending
lists, curation priorities, and preservation preferences bend toward it while
still respecting each user's personal taste.

Preservation is automatic by default: a scene should exist on at least three
instances unless configured otherwise. Each instance can opt out, set
minimum/maximum replication counts, and define which peers it trusts for
storage. Trust unlocks content: low-trust users see metadata and collages,
high-trust users who opt in can watch, stream, and manage content.

The result is a self-reinforcing archive — discovery brings users, users bring
curation, curation completes metadata, metadata improves discovery, trust unlocks
content, and federation keeps everything alive.

### 7.2 Federated mesh and taste-based peering

Every instance publishes a **taste profile** (from Elo votes, reviews, tags,
curation history, opt-in viewing signals, search behaviour, instance gravity)
and a **capability profile** (storage, bandwidth, uptime, content policies,
replication limits, trust thresholds, supported federation features).

Instances peer more closely with instances whose taste profiles are similar;
those peers share recommendations, cross-instance trending, joint curation
quests, and preservation priorities. Cross-mesh discovery ranks by **local
gravity + peer similarity + personal taste**, so a vintage-focused instance and
a VR-focused instance can both federate yet each see the mesh through its own
lens. Users may join multiple instances and carry a portable taste fingerprint.
Trust and reputation can be attested across instances while each operator keeps
local permissions.

### 7.3 Preservation by default

Every content object — scene, snapshot set, collage, metadata record — has a
preservation policy. The default is **a scene is hosted on at least three
instances**. Each instance configures minimum/maximum replicas it will host,
which scenes/studios/tags/performers it opts out of, preferred peers, and
storage/bandwidth/retention budgets.

The mesh schedules replication to trusted peers with capacity and similar taste
profiles. Health checks, manifest verification, and automatic repair keep
replicas alive; if an instance goes offline, peers detect missing replicas and
restore them. **Metadata is always replicated; content replication follows
per-instance policy.** Operators set global defaults, per-scene overrides, and
emergency rules. Users earn badges and reputation for contributing storage,
bandwidth, or curation that keeps rare content alive.

### 7.4 First-class discovery

Discovery is the default experience, not a search box. Recommendations for
everything; a personal taste fingerprint; an instance **gravity slider** that
lets a user bias results toward local theme or toward personal/mesh results; a
home feed of personalized recommendations, mesh trending, instance spotlight, new
curation quests, identification highlights, and awards.

Every entity page gains "similar to", "users like you also liked", "appears in",
"curated by", and "preservation status". Community-made discovery boards carry
lists, rankings, collections, and guides, and a **recommendation API** lets
developers build their own experiences on top.

### 7.5 Identification board — "Which Was That…?"

A dedicated community board for identifying actors, scenes, studios, sites, or
tags from half-remembered context. Users post a query with a description,
collage, snapshot, frame, quote, or context; the community suggests matches,
votes on candidates, and links solved queries to metadata. Solved
identifications become canonical links that improve search and recommendations.

Gamification: "Detective" reputation, solve streaks, badges, leaderboards, and
bounties for hard cases. It integrates with Elo, the directory, curation quests,
and preservation — identifying an orphan scene can trigger metadata creation
and replication. The board turns collective memory into structured archive data.

### 7.6 Trust and access model

Stash Box separates **metadata** from **media** across six levels:

|| Level | Grants |
||---|---|
|| 0 — Public / Anonymous | Browse directory, rankings, reviews, basic metadata, snapshot collages |
|| 1 — Registered | Vote in Elo matchups, submit edits, write reviews, flag duplicates, post on the identification board |
|| 2 — Contributor | Trusted edits auto-approve; expanded collages and storyboards; XP and badges |
|| 3 — Curator | Merge duplicates, approve edits, manage tags, claim curation quests, full snapshot sets |
|| 4 — Archivist | Opt-in content viewing, streaming, download, upload; host replicas for the mesh |
|| 5 — Steward | Governance, API keys, awards voting, instance gravity tuning, preservation policy input |

Trust is earned through approved edits, peer verification, voting consistency,
identification solves, curation quests, and preservation contributions.
High-trust users **explicitly opt in** to view content. Low-trust users still get
enough visual context — collages, storyboards, snapshots — to identify and
curate accurately.

**Mapping onto the existing role enum** (`internal/models`, eight roles: `READ`,
`VOTE`, `EDIT`, `MODIFY`, `MODERATE`, `ADMIN`, `INVITE`, `MANAGE_INVITES`): the
fork's trust ladder must be layered **on top of** these rather than replacing
them, or it breaks the public GraphQL compatibility surface the Stash desktop
app depends on (constraint 3 in §4). Concretely: Level 0 = anonymous + `READ`; Level 1 =
`READ`+`VOTE`+`EDIT`; Levels 2–3 = `MODIFY`/`MODERATE`; Levels 4–5 = new
capabilities gated on an opt-in flag, not on new roles.

### 7.7 Curation engine and completion

Every entity gets a **completion score** from missing metadata, snapshot
coverage, performer links, studio links, tag coverage, source links, review
coverage, and duplicate confidence.

- **Curation quests:** "Add missing birthdates for 5 performers", "Link 10
  unlinked scenes", "Verify studio catalog", "Resolve duplicate suspicion".
- **Bounties:** high-impact gaps earn bonus XP; rare performers, lost studios,
  and obscure scenes become community missions.
- **Federated quests:** instances with similar taste run joint campaigns.
- **Duplicate detection and merge:** perceptual hashing, metadata similarity, and
  community voting together.
- **Multi-user verification:** important edits need several trusted confirmations.
- **Progress bars everywhere:** every entity shows completion and missing fields.
- **Preservation quests:** "This scene has only 2 replicas. Help it reach 3."

### 7.8 Snapshot collages and scene identification

Every scene generates a **snapshot collage** — a storyboard of 12–24 evenly
spaced frames, hover-scrubbable, with optional silent previews.

Low-trust users see collages to identify scenes, match metadata, detect
duplicates, and curate accurately; high-trust users who opt in unlock playback,
streaming, and download. Collages power curation: vote "match"/"mismatch", flag
wrong covers, add tags, link performers, suggest merges. **Collages are
replicated across the mesh even when full content is not**, so identification and
curation work everywhere. Every collage interaction feeds the completion engine
and earns XP.

### 7.9 Elo ranking and taste profiles

Pairwise Elo voting — Glicko-2 or TrueSkill — ranks performers, scenes, studios,
sites, tags, lists, and even instances.

Performer battles present two performers side by side ("who do you prefer?").
Leaderboards exist overall and by genre, era, studio, country, instance, and
personal taste. Each user's votes form a taste fingerprint; each instance has a
taste vector shaped by its community and gravity. Rankings decay so they reflect
current relevance, and federated rankings show local, peer-mesh, and global
views. Gamification adds streaks, badges, "Taste Maker" reputation, daily
matchups, weekly tournaments, and bracket challenges, feeding annual Stash Box
Awards determined by community votes plus Elo plus reviews.

### 7.10 Directory, sites, studios and reviews

A community-curated directory in the spirit of ThePornDude, but open,
scalable, federated, and integrated with metadata: site and network profiles
(URL, description, categories, pricing, payment methods, features, pros/cons,
alternatives), studio profiles (history, owned sites, roster, notable scenes,
completion score), performer profiles (bio, aliases, scene credits, official
links, Elo rank, reviews), and structured user reviews with verified-usage flags.
Studios and performers can claim and confirm profiles to earn verified badges.
Search and filters cover niche, price, rating, features, ethical labels, and
payment methods; users publish lists. An **SEO engine** emits public pages for
every site, performer, studio, scene, and tag to bring mainstream traffic into
the mesh.

### 7.11 Ecosystem

Stash App integration (two-way sync: pull metadata, push edits, see rankings,
launch playback, contribute to preservation), a public API (GraphQL and REST,
SDKs for Python/JavaScript/Go, webhooks), a browser extension (overlay scores
and reviews on any site, one-click "Add to Stash Box", vote without leaving the
page), a mobile app (vote, quests, reviews, identification, notifications), a
developer sandbox, and a published **federation protocol** covering instance
peering, taste sharing, replication coordination, and cross-instance discovery.

### 7.12 Gamification and community

XP, levels, badges, and streaks for every contribution; leaderboards for top
curators, voters, reviewers, identifiers, and preservationists (local, mesh, and
global); guilds for niche- or studio-specific teams; "adopt a site/performer"
stewardship; mentorship; a public roadmap voted on by the community; annual
awards; and preservation badges for hosting replicas and seeding rare content.

### 7.13 Governance and operator controls

Each operator controls instance theme and gravity, trust thresholds for content
access, replication policy (minimum replicas, opt-outs, preferred peers, storage
budgets), federation agreements (which instances to peer with, which taste
profiles to trust), content access rules and opt-in requirements, local
moderation and curation priorities, and delegation of gravity tuning and policy
input to a high-trust subset. Users can move their taste fingerprint between
instances and see the mesh through different lenses.

### 7.14 The flywheel

More discovery → more users → more curation → better metadata → better
recommendations → more trust → more content access → more preservation → more
availability → more discovery. The mesh makes the archive resilient, personal,
and alive; every instance contributes to the whole and every user helps complete
the archive.

### 7.15 MVP roadmap

|| Phase | Scope |
||---|---|
|| 1 | Single-instance public metadata portal + snapshot collages + Elo voting + identification board |
|| 2 | Trust levels + opt-in content viewing + gamification + curation quests + completion scores |
|| 3 | Directory for sites/studios + user reviews + Stash app integration + public API + browser extension |
|| 4 | Federation protocol + taste-based peering + preservation replication + cross-instance discovery |
|| 5 | Mobile app + annual awards + advanced recommendation engine + mesh-wide curation campaigns |

### 7.17 Mesh architecture — roles, attestations, and peering (amended 2026-09-29)

Added from the owner's rewritten specification. §7.1–§7.16 are the earlier
revision of this vision and are unchanged; this section and §7.18 add to them
rather than restating them. The intake review, including every rejection and the
reason for it, is `docs/track/INTAKE-2026-09-29-federated-mesh-v2.md`.

**Two planes, and the draft's own text is what separates them.** Section 4.5 of
the *proposal* (not of this spec — this spec has no such section) says metadata syncs
over onion routing and that "full content never moves over onion routing — it
moves over the P2P layer." That is the proposal telling us
the two planes are separable, so the spec separates them: a **metadata plane**
(signed records, attestations, capability and taste profiles) and a **content
plane** (replication, storage, transfer). They have different trust models, different
anonymity properties, and different failure modes, and one implementation of each.

#### 7.17.1 Instance roles

A node may hold several roles. Roles are **capabilities this node offers**, not
permissions it claims, and a node's role never changes what it may read from the
metadata plane.

| Role | Offers | Notes |
|---|---|---|
| Hub | high uptime, large storage | operator- or community-funded |
| Community | themed archive (vintage, VR, indie) | moderate storage |
| Personal | a user's own node | contributes when it chooses |
| Read-only mirror | replicates metadata and snapshots | **never** accepts writes, never hosts content |
| Relay | metadata only | routing and sync, no content |

The read-only distinction is enforced by capability, not by trust: a mirror holds
no write credential, so "accepts no writes" is a property of its key rather than a
policy it could be asked to break.

#### 7.17.2 Peer reputation keys and signed attestations

Every user holds a **reputation keypair** signed by their home instance. Reputation
travels as a signed attestation: *"instance A attests that user U is level 4, has
contribution score 12,340, and holds active vanguard status."*

- An instance may **accept, weight, or reject** an attestation according to its
  trust in the attesting instance. Weighting is the mesh's only trust-inheritance
  mechanism, and it is per-instance policy.
- **Attestation weight decays** and requires re-signing, so a lapsed contributor's
  standing does not persist indefinitely.
- **Disagreement is a first-class outcome.** When instances disagree about an
  attestation, it is arbitrated by a steward — the same re-route §7.18 uses for
  metadata conflicts. The proposal does not specify this case and it is the case
  that decides whether the mechanism is safe, so the spec does.
- Sybil resistance: an attestation chain is only as strong as the weakest link the
  receiving instance chooses to honour, which is why honouring is **policy,
  per-receiver, and never automatic**.

**The attested level is a claim, never a copy — and the distinction is the whole
safety property of the mechanism.** An attestation says *"I believe this user is
level 4"*, not *"this user is level 4"*. A receiving instance that treats an
attestation as authoritative is running someone else's trust model with someone
else's thresholds, and a compromised or merely wrong home instance becomes a
privilege-escalation vector against every peer that believed it.

This is the same rule §3.3 already states for edit votes — **recomputed from rows,
never tallied into a column** — applied to a value that crosses an instance
boundary. Migration 76's `user_trust.level` is already a *cache with a defined
rebuild path* (`RebuildLevels`), not a source of truth, and an attestation carries
the recomputed claim plus the rows needed to re-derive it. A peer that stores the
level without the events has adopted a second source of truth it cannot audit.

#### 7.17.3 Peering and peering tiers

Instances peer on taste-vector similarity (cosine above an operator-set threshold),
capability compatibility, and mutual attestation. Operators may whitelist,
blacklist, or re-weight. Peer relationships are **signed and revocable by either
side at any time**.

| Tier | Metadata | Snapshots | Content | Quests | Ranked discovery |
|---|---|---|---|---|---|
| Full peer | yes | yes | yes | yes | yes |
| Metadata peer | yes | yes | no | yes | yes |
| Discovery peer | read | no | no | no | yes |
| Relay peer | no | no | no | no | no |

Tier is a property of the **signed relationship**, negotiated and recorded, not a
per-request decision — so a downgrade takes effect once and is auditable, and a
peer cannot be re-classified by a third instance.

#### 7.17.4 Onion-routed metadata sync

Metadata snapshots sync between peers over onion routing (Tor, I2P, or a
mesh-specific onion protocol) so peers do not learn each other's addresses. What
crosses the wire is **only**: signed metadata records, snapshot collage hashes,
reputation attestations, and peer capability/taste profiles. **Full content never
traverses this path** — it uses the content plane.

Cadence is configurable: hourly diffs by default, daily full reconciliation. An
instance may be **air-gapped**, syncing via signed export/import bundles instead;
an air-gapped instance is a supported topology, not a degraded one.

### 7.18 Federated curation, conflict resolution, and storage allocation (amended 2026-09-29)

#### 7.18.1 Change propagation and conflict resolution

Metadata changes are signed by the originating user's reputation key and then by
the instance. Peers apply them by rule:

- From a **high-trust user on a trusted peer** — applied immediately.
- From a **new user or an untrusted peer** — held in a **quorum queue** until a
  per-instance rule is satisfied (e.g. three trusted peers confirm).

Conflicts resolve in this order, and the order is the specification: **recency plus
trust weight**, then **community vote**, then **steward arbitration**, then
**fork**. Forking is legitimate and permanent: if two versions of truth are needed,
both are kept and shown with a **divergence marker**, and users can see which
instances hold which version. A fork is not a failure to be resolved later; it is
the outcome when resolution is genuinely ambiguous, and hiding it behind a last
write wins is the thing this ordering exists to prevent.

#### 7.18.2 Preservation alerts

A replica carries a **manifest hash** and a content hash. Peers verify each
other's replicas by random challenge; a failed verification triggers re-download
from a healthy peer. **If every replica of a scene disappears, the mesh raises a
preservation alert** and promotes that scene to the top of every matching
instance's allocation queue. This is the same scene §7.3 promises to restore — the
alert is what makes "if an instance goes offline" cover the stronger case of *all*
of them going offline.

#### 7.18.3 Storage allocation

When an instance has free storage it fills it with content its users would enjoy
most, scored by: instance taste vector, vanguard taste vectors (weighted highest),
high-trust user vectors (medium), general user vector (low), peer demand signals,
preservation urgency (rare content, endangered replicas), and curation completion
score — **more complete metadata is preferred, because an archived scene nobody
can search for has been preserved in the least useful sense.**

An **allocation log** is kept so operators can audit and tune what was placed and
why. Users may submit allocation preferences, which enter the scoring as an input
rather than an override.

#### 7.18.4 Auto-archiving by cross-instance enjoyment

Content that draws enjoyment signals on **at least two instances** becomes eligible
for auto-archiving by any peer with capacity and matching taste gravity. Signals
are: opt-in viewing sessions above a threshold, high vanguard/high-trust review
scores, Elo percentile, curation intensity, and repeated peer requests. Operators
may raise or lower the threshold or exclude tags.

Auto-archived content is **replicated, verified, and manifest-registered, never
silently mutated.** The threshold is an *instance default overridable in both
directions* — this is a starting policy, not a floor.

#### 7.18.5 Local-first and anonymity

A user may run a personal node with a full metadata database, a local library, and
optional federation, and may contribute storage to the mesh for reputation. Users
choose an anonymity level — **fully anonymous** (onion-routed metadata, no account),
**pseudonymous** (account plus signed reputation key), or **open**. The default for
a new user is pseudonymous with no content sharing until opt-in.

### 7.19 The P2P content layer — REJECTED, with the mechanism re-routed

Recorded as a rejection because a future draft will re-propose it, and because the
reasoning is the load-bearing part.

The proposal's §5.1 asks for BitTorrent, WebTorrent, DHT (mainline and custom),
eDonkey2000, Kad, IPFS, and a custom swarm protocol. **Not adopted as a product
surface.** Three independent grounds:

1. **It is a different product.** A swarm client has no metadata, no GraphQL, and
   none of the curation or trust machinery that is this repository's entire point.
   The proposal itself draws the seam (its section 4.5), and adopting its section 5 wholesale
   would build a filesharing daemon that a GraphQL server has to babysit.
2. **Licence exposure is unresolved.** The eMule-lineage reference implementations
   are GPL. This fork is MIT (constraint 2 in §4), and linking or embedding them is
   a distribution event. Adopting the vocabulary now puts a known-unanswered
   question inside the spec where it is inherited silently.
3. **It adds no GraphQL surface at all** — the first proposed subsystem with none.
   Constraint 3 in §4 ("Constraints a fork inherits") makes the GraphQL schema a
   public compatibility surface for the Stash desktop app, and a subsystem
   invisible to it cannot be governed by it.

**What is adopted instead:** the content plane is a single **instance-to-instance**
replication protocol (§7.18.2, §7.18.3), spec-agnostic and replacing whatever
transport is configured. If a public swarm protocol is ever wanted, it plugs in
behind the content plane's interface and adds no spec change — which is the test
for whether that addition was the right shape.

### 7.20 Vanguard — the draft's influence grant, corrected

The proposal grants vanguards "weighted influence on gravity tuning." **Adopted
except that clause**, and the correction is deliberate.

A vanguard is a user whose taste vector has high **resonance** with the instance's
gravity, who holds high trust, and who has a high contribution score. Resonance is
continuous and adoption-weighted, and **vanguard status is dynamic** — earned, lost,
and regained. Operators may appoint manually or let the algorithm decide (default:
algorithm, with manual override).

Vanguards receive early feature access, priority in curation quests, storage
allocation influence, awards nomination rights, and a visible badge. **They do not
get a weighted vote on instance gravity.** Gravity is an operator control, listed as
one in §7.13, and the proposal's own §2.2 provides the sanctioned influence path
when it says operators may appoint vanguards manually. Weighting gravity by user
resonance would let a small high-trust group steer every user's recommendations for
the whole instance — a governance change wearing a gamification costume. Priority
and nomination are influence; a vote on the theme is control.

### 7.21 Ecosystem delta

The only ecosystem change is a widened SDK list: **Rust** joins Python, JavaScript,
and Go (§7.11). Developer sandbox, webhooks, browser extension, and mobile app are
already specified in §7.11 and are unchanged.

### 7.22 §7.16 corrected — four of its five "No" rows are now stale

§7.16 was accurate when written and is **wrong now**, because this fork has since
built four of the five capabilities it declared absent. Correcting it here rather
than editing §7.16 in place, so the correction and its date are both visible.

|| Vision item | §7.16 said | Now |
||---|---|---|
|| Elo / Glicko ranking | No | **built** — `internal/service/elo`, Glicko-2 |
|| Snapshot collages | No | **built** — `internal/service/collage` |
|| Identification board | No | **built** — migration 79, `internal/service/identification` |
|| Completion scores | No | **built** — `internal/service/completion`, GraphQL-exposed |
|| Federation / replication | No | **still no** — and §7.17/§7.18 now say what it takes |

§7.16's reasoning about the existing `edit`/`edit_votes` machinery still holds and
is worth keeping: consensus on facts is a different problem from pairwise
preference ranking, and the Elo implementation is deliberately not built on the
edit system.

> The following block is §7.23, inserted before the §7.16 that follows it. It
> sits here rather than at end-of-file because §7.16 through §7.22 form one
> contiguous amendment series and §7.23 amends that series; §7.16's position
> after §7.22 is pre-existing and is not reordered.

---

### 7.23 Second intake amendment — what the 2026-09-29 rewrite adds (amended 2026-09-29)

The owner's specification was re-pasted in fuller form. Most of it is the
revision already captured in §7.17–§7.22; this section records only the
**eight deltas that are new**, and the four places where the draft would be
**wrong as written** if implemented literally.

Verified against the tree rather than assumed; each "already present" claim
below was checked by search on 2026-09-29.

#### 7.23.1 Adopted — genuinely new

| # | Delta | Note |
|---|---|---|
| D1 | **Vanguard trust-weighted voting.** Elo votes weight by voter trust, vanguard status, and contribution score. | Not a new mechanism — a weight column on a vote row. Fits `elo`. |
| D2 | **Identification board federates.** A query broadcasts to peers with matching taste vectors. | Metadata plane only (§7.17.1). Content never broadcasts. |
| D3 | **Gravity slider ranks by an explicit formula**: local gravity × peer similarity × personal taste × trust weight. | The product from §7.4 becomes a computable expression. |
| D4 | **Content access is a conjunction of five conditions**, not a level check. | The one that changes how the gate is written — see §7.23.3. |
| D5 | **Access can be restricted by tag, studio, performer, region, time window, device class.** | A denylist evaluated after the five conditions, never instead of them. |
| D6 | **Guilds, mentorship, adoption, public roadmap, voting.** | Community layer. No ranking effect on the mesh. |
| D7 | **Mobile app and browser extension are named first-class deliverables.** | Already in §7.11; promoted from implied to explicit. |
| D8 | **Sync cadence and air-gap bundles are operator-configurable.** | Already in §7.17.4; this paste states it more firmly. |

#### 7.23.1a Implementation status, re-measured 2026-09-30 22:10

**D2 IS COMPLETE and is marked implemented.** All six steps are in one branch,
mutation-tested, with build/vet/gofmt clean and the suite green at the commit that
records it.

The condition that held this open for two sessions — "step 5's client is an
untracked file in another session's worktree" — was **never a real dependency.**
The file compiles clean in this branch, so it was brought over (`9e794f9c`). The
authoring session turned out to have been idle for seven hours: the "blocked on
another session" was inferred from a file's mtime and never tested against
`/proc`. Recorded here because SPEC is what the next session reads first, and a
false blocker in it is expensive.

**Start at `docs/track/HANDOFF-R074.md`.** It carries the environment block, every
gate with its output, the four things to know before touching this code, what was
deliberately *not* done and why, and the traps paid for as rules. The mutation
obligation is committed beside it at `docs/track/mutations/` — 85 mutations across
ten specs, runnable — so the claims here can be re-verified rather than trusted.

**D2 is on `master`, green and pushed** (2026-09-30 23:05, `422a2f28`): 28 commits
fast-forwarded from `d3934900`, then `make it` run **in `master` itself** rather
than in the worktree it was built in — 30 packages, no failures. The one line still
outstanding in that handoff is `git stash drop`, which is optional.

The verdict sat unreadable while the blocker was real, which was the right call
then and is worth recording now: a row saying "done" against a half-landed branch
is the kind of claim this repo keeps retracting. What changed is that the branch
is no longer half-landed.

| D2 step | State | Commit |
|---|---|---|
| 1 — peer registry + foreign evidence tables | done | `c4f8fcdc` |
| 2 — freshness rule | done | `1d64e70a` |
| 3 — taste-based peer selection | done | `f5601107` |
| 4 — broadcast payload + F1 content guard | done | `7704600c` |
| 5 — client + local storage of answers | **DONE** — store `d3934900`, F2 test `f07cc48d`, client + dial-time guard `9e794f9c` | see commits |
| 6 — wiring to a resolution + operator surface | **DONE, both halves** — write path `e2ee78b1`/`8338a797`, read path `federation_foreign_candidates` | see commits |

**D2 IS NOW COMPLETE, and the blocker that held it for two sessions is gone.**

The blocker was always described as "step 5's `client.go` is an untracked file in
another session's worktree, so the branch cannot be merged". That was half the
truth. The file **compiles clean in this branch**, so it could simply be brought
over — `9e794f9c` — which resolves the ordering instead of waiting on it. The
shared tree was never touched; the work moved.

That move immediately exposed a defect that could not have been found before,
because the file had never been compiled by anything:

```go
if err := error(nil); err != nil {   // always false
```

**The F1 content guard had never run.** Any question carrying a path, a URL or an
internal hostname was broadcast to every askable peer. Its own regression test
lived in the same untracked file, so the defect and the test that catches it were
in one place and neither was in the build.

*An untracked file in another worktree is unreachable from any import — so a test
that has never been compiled cannot catch anything, and neither can the guard it
was written for.*

### Against D2's own definition of done

Six items, checked rather than asserted:

| Requirement | State |
|---|---|
| `go build ./...`, `go vet ./...` clean | **met** |
| `go test ./...` green, no test deleted or weakened | **met** — 30 packages. 21 full-suite runs; runs 15–16 were the notification failures described below, fixed rather than retried away |
| Every mutation in the plan killed, or the missing test written | **met** — **89 killed across ten harnesses** (13 guard, 7 wiring, 11 #708, 11 surface, 8 F2, 7 dial-time, 9 image url, 8 foreign-candidates, 3 issue-9, 8 client). Every survivor was a TEST defect or DEAD CODE, never an unfixed hole — see the records below, and the two survivors in `9e794f9c` that were real gaps in the tests |
| Broadcast payload has no field capable of holding media, proven by reflection | **met** — `TestWireFieldTypesAreClosed`, `TestWireHasNoURLOrPathField` (`7704600c`) |
| A foreign candidate provably cannot reach the local vote path, **proven by a test that attempts it and expects a rejection** | **met, and it was NOT before** — see below |
| SPEC §7.23 D2 marked implemented; D6's deferral recorded | **MET** — this section is that marking, and D6's deferral is recorded below. All six steps are in ONE branch, build/vet/gofmt clean, suite green |

### Two survivor records, because both point the same way

Across nine mutation harnesses this branch has produced **28 survivors**, and not
one of them was a hole in the shipped code. Every one was a defect in a test or in
the guard's own shape. Three are worth naming because they are the kind of mistake
that produces a green suite and no protection:

**1. A test of a copy.** The dial-time tests originally called `ValidateBaseURL`
through a local helper that reimplemented the rule, so two mutations that gutted
`DialGuard` itself were invisible. The function the client actually calls was
untested. Fixed by making the rule take an injected resolver and pointing the tests
at the real entry point.

**2. A resolver fake that quietly disables the rule under test.** The fake returned
one fixed *public* address for every host, so `http://127.0.0.1` resolved to a
public address and the guard allowed it — three subtests passed a loopback,
link-local and private-range URL. A fake that ignores the host is worse than no
fake. The existing `baseurl_test.go` fake was already sound because it has a
`perHost` map.

**3. A guard that reused the wrong predicate.** The image-url guard called
`IsSuspiciousValue`, the F1 *question-text* predicate, which rejects any value
containing `http://`. An image url is a url, so the guard refused
`https://cdn.example.com/pic.jpg` and every ordinary image on the column. The
marker LIST is shared; the PREDICATE is not.

And the inverse case, which is the rule the survivors keep teaching: when a
mutation survives because the guarded line is **redundant**, delete the line rather
than write a test to pin it. The image guard had three checks where one was doing
the job — `url.Parse` gives both an empty string and a relative url an empty
scheme, and the allowlist refuses it. Nine mutations now, and the three
over-strict ones (must not refuse a dotted host, must not use the question
predicate, must not reject a host that looks unreachable from here) are the ones
that protect existing user data.

**The F2 item was unmet until this session, and the reason is worth recording.**
`store.go` — the F2 boundary itself — was committed as `d3934900` with **no test
at all**. The two things that stood in for one both fall short of "attempts it
and expects a rejection": `TestRegistryCannotWriteForeignEvidence` asserts the
registry exposes no `Suggest`/`Vote`/`Resolve` method, which is a claim about
names and a rename would defeat it; and migration 89's comments argue the case,
which is a claim about the schema and not the schema.

`f2_boundary_integration_test.go` now attempts the crossing for real: a peer's id
is spelled as an existing local performer's uuid, recorded as an answer, and the
test shows no local performer was created or attached, that
`identification_foreign_candidates` has no column capable of pointing at a local
entity, and that the peer's 500 suggestions bought no local weight. 8 mutations,
8 killed, including adding the `entity_id` column and resolving a remote id
against a real performer.

Two of those 8 survived the first version of the test, and both were the test's
fault: `assert.Error` was satisfied by the **foreign key** rejecting `uuid.Nil`
once the guard was removed, so the test passed while the guard was gone. The
assertion is now on the guard's own error message, which is what distinguishes
"refused deliberately" from "refused by the database by accident".

**D6 is deferred, with its reason.** Guilds, mentorship, adoption, a public
roadmap and voting are a community layer, and nothing in the identification
federation work needs them. Deferring D6 costs D2 nothing, and building D6 before
D2's read path exists would mean a ranking and gamification surface over evidence
no operator can yet query. It stays deferred until D2 step 6 is closed.

**R074's receiving guard is built, wired and REACHABLE** (`r074-receiving-guard`).
`internal/service/federation/baseurl.go` validates `federation_peers.base_url`,
`service.go` calls it from both `Create` and `Update`, `schema_scan.go` watches
the seven address-shaped columns, and the operator surface calls those
(`e2ee78b1`, `8338a797`). An integration test asserts the rule in operator terms:
an ADMIN cannot register or repoint a peer at `169.254.169.254`. Full note:
`docs/track/HANDOFF-R074.md`.

#### 7.23.2 Already present — recorded so the plan does not rebuild them

The draft re-proposes these as if new. They exist; building them again would
be a fork's first real mistake.

| Draft item | Reality in this tree |
|---|---|
| Perceptual hashing, duplicate clustering | **built** — `internal/service/fingerprint`, `cluster.go`, oshash |
| Duplicate detection, multi-user merge | **built** — `internal/service/fingerprint/cluster.go`; issue #943 merge/redirect path already works |
| Merge history for audit | **built** — `mod_audit` table + `internal/service/mod_audit`; `performer_redirects` retains the mapping |
| Trust levels, opt-in content flags | **built** — `internal/service/trust`; `user_trust.level` is a rebuildable cache (§7.17.2) |
| Directory, site profiles, reviews | **built** — `internal/service/site`, `internal/service/review` |
| Completion scores, curation quests | **built** — `internal/service/completion`, `internal/service/quest` |
| Identification board | **built** — `internal/service/identification` |
| Collages | **built** — `internal/service/collage` |
| Elo / Glicko | **built** — `internal/service/elo` |

#### 7.23.3 The draft is wrong in four places

**W1 — "Trust level ≥ 4 **or** vanguard **or** selected by admin" makes the
gate a disjunction.** The draft's own §2.3 lists five conditions and then opens
with an *or*, so a vanguard passes the trust check regardless of their
contribution score or whether they accepted the content terms. A disjunction
means the weakest of five controls is the actual control. **Adopted as a
conjunction**: all five must hold, and the vanguard exemption exists only as an
alternative to the *level* check, never as a bypass of the opt-in flag, the
contribution threshold, or the terms acceptance. Every extra exemption the draft
adds after the list is a hole, and each is recorded below with the reason it
would be a hole.

**W2 — "Restrict access by geographic region" is untestable as written.** A
box has no reliable client geography; every HTTP client presents whatever its
proxy says, so a region rule keyed on IP or `X-Forwarded-For` is trivially
spoofed and gives the appearance of a control. **Adopted as a policy input to
be passed to the CDN/proxy in front of the instance**, where it is enforceable,
rather than an application-level check. If the instance has no such proxy, the
rule is reported as unenforced rather than silently ignored.

**W3 — "Require multi-factor identity binding" is specified at the wrong
layer.** Binding an identity to a person is not something a metadata server
does; it is what the instance's authentication provider does. **Adopted as a
requirement on the instance's auth configuration**, recorded and displayed, not
implemented as a code path in this repository.

**W4 — "Device class" is a client claim, not a server fact.** Same failure as
W2: a header the client sets. **Adopted as a soft signal** — a factor in an
anomaly score, never a hard gate on its own, because a hard gate on a
client-supplied value is a check the client controls.

The common thread in W2–W4: **a control keyed on a value the client supplies
is not a control.** That is the review rule for every access rule this fork
accepts, and it is why the content plane (§7.19) does not trust client-supplied
provenance either.

#### 7.23.4 What did not change

§7.19's rejection of the P2P content layer **stands and is now firmer**, because
this paste re-proposes it at greater length (its §5.1, §5.2, §5.3, §5.4) and the
additional grounds are the same: no GraphQL surface, unresolved licence
exposure, and a different product. The re-proposal is recorded as a
re-proposal, not as a new decision, and §7.19's re-routed content plane is
unchanged.

§7.20's rejection of the vanguard gravity vote **stands.** This paste grants
vanguards "weighted influence on gravity tuning" again, verbatim. The reason in
§7.20 is unchanged and is not a reading of the draft: gravity is an operator
control, priority and nomination are influence, a vote on the theme is control.


### 7.24 Third intake amendment — curation completeness, archival, preservation (amended 2026-10-01)

An AI-generated ranking of 31 completeness/archival/preservation ideas arrived
titled "ranked by impact ÷ effort", self-described as unverified against the tree.
It was verified here. Verdicts, adaptations and rejections with reasons are in
`docs/track/INTAKE-2026-10-01-curation-completeness.md`; this section is what
adopted.

**Two findings reframed the whole paste before any of it was adopted.**

**F1 — the premise is stale.** The draft ranks a bounty board #4 on the grounds
that "the spec has them only as a one-liner". `80_add_authored_quests` and
`81_add_bonus_points` already exist: `authored_quests` carries a bounded
`bounty_points` (`0..10000`) plus a `reason` and an `authored_by`, and quest
completion pays bonus XP. The pricing layer is largely present.

**F2 — the top-ranked new idea is forbidden by the code's own comment.** The
draft proposes auto-generating bounties from completion gaps, priced by marginal
gain × rarity × age. `80_add_authored_quests` says, in the schema comment:

> A BOUNTY is an operator decision -- "this gap is worth triple" -- and a promise
> made by a person. A generated quest must not be able to manufacture one, so a
> bounty lives only on an AUTHORED quest, and the generator never reads this
> table.

That is a decision with a stated reason — **a bounty is a promise, so it needs a
promisor** — and the draft's version deletes the promisor. Rejected as written;
the formula is adopted in 7.24.3 as a *suggested price shown to the author*.

#### 7.24.1 Verified-unknown markers — the prerequisite for everything else here

**The highest-value item in the paste, and adopted as the prerequisite it is.**
Nothing in 95 migrations can express "this field is confirmed-absent", so
completion can never legitimately reach 100%, gaps that are unanswerable get
bountied forever, and quests recycle.

Adapted deliberately:

- **It is an edit, not a moderator field.** It attaches to the existing
  edit/consensus machinery (`internal/service/edit`), not a parallel write path.
  A curator with trust earns auto-approval; "not publicly knowable" is a low-risk,
  high-value edit that should be earnable by exactly that logic. Making it a
  moderator-only field would hollow out §7.6's trust levels and §7.7's reputation.
- **It carries a reason code, not free text.** "Birthdate is not publicly
  knowable" and "birthdate exists but nobody has looked" are different facts, and
  the second must stay farmable. A free-text reason collapses them.
- **No XP for asserting one on an entity you just edited.** Otherwise
  verified-unknown becomes the cheapest XP-per-minute farm in the system — the
  same shape §7.20 refused for vanguards, applied here for the same reason.

#### 7.24.2 Expected-total denominators

Adopted. §7.7 computes a completion score from missing metadata; a score without a
denominator is a ratio with no meaning, and "the studio's site lists 412 scenes"
is the only thing that turns "catalog the studio" into a countable target.

**Sourced, trusted-contributor-or-moderator only.** A denominator is a claim about
the world, so it carries `source_id`. An unsourced total is a rumour that silently
deflates every completion score on the instance — worse than having no total,
because the damage is invisible.

#### 7.24.3 Bounty pricing — re-routed to the authored model

The draft's five pricing traps are adopted; four of the five are already satisfied
by migration 80 and are verified rather than re-adopted.

| Trap | State | Evidence |
|---|---|---|
| Pay on edit applied, not on submit | already true | 80: the item leaves the quest "when the underlying field is actually filled, not when the claim expires" |
| Claw back if later reverted | partly true | `KindQuestCompleted` bonus is the mechanism; explicit claw-back is not |
| No payout for confirming your own edit | **new rule** | absent today |
| Diminishing returns per entity | **new rule** | absent today |
| XP/reputation only, never money | already true | `bounty_points` is `INTEGER`; no currency column exists anywhere |

**The re-route:** an operator — or a curator whose trust level permits authoring —
authors the quest, and the formula computes a *suggested* price the author may
override. The generator never reads `authored_quests`. 7.24.3 therefore adds
pricing assistance to the authoring surface and **does not** add a bounty
generator.

#### 7.24.4 Data-lint quests — the cheapest real work-item generator

Adopted, and it needs no new subsystem. §7.7 already promises these in spirit
("Resolve duplicate suspicion", "Link 10 unlinked scenes"); this names the source.

Each detector is a **named SQL query emitting quest candidates**, against tables
that already exist: `scene_urls` / `performer_urls` / `sites.url` for the duplicate
-URL detector; `studios` + `scenes` for scene-dated-before-studio; alias
collisions against the performer alias table; conflicting tags; covers below a
minimum resolution.

**Alias collisions emit quests and never auto-merge.** The merge path is the
existing consensus flow in `internal/service/edit`, which already writes all four
redirect tables (7.24.1's sibling — see the audit row below).

The same SQL doubles as a **validation pass over imports**, which is the more
valuable half of this item and is recorded in the plan phase.

#### 7.24.5 Unmatched-fingerprint demand board, and the holder lower bound

Adopted. `18_fingerprint_user` gives `scene_fingerprints.user_id` `NOT NULL` with
an index on `(user_id, algorithm, hash)`, so the aggregation exists;
`89_identification_federation` already provides the board to seed.

**The boundary, now load-bearing:** aggregate by **hash and count only** — never
store or expose the path, the user, or the scene. A miss is evidence that a copy
exists somewhere; the miss record must not become a pointer to it. This is §7A's
rule applied to a table that would otherwise be a quiet cross-instance locator.

**Holder count is a lower bound, never a count.** Distinct fingerprint submitters
bounds replicas from below, because one user holding three copies contributes the
same as one holding one. It is exposed **thresholded**, and the endangered-copy
notice (7.24.11, deferred) is built on it.

#### 7.24.6 Fingerprint corroboration as a completion factor

Adopted, and it is nearly free: a scene with one submission, or only one hash
algorithm, gets a "needs a second independent submission" flag. The data is already
there (`algorithm`, `user_id`, and the unique constraint on
`(scene_id, fingerprint_id, user_id)`). This is a query plus one factor in §7.7's
existing completion score — not a subsystem.

#### 7.24.7 Bulk vandalism rollback

Adopted. `mod_audit` exists and §7.13's operator surface already reads it, so this
is one audited action: revert every edit by one user, or since one checkpoint, in a
single transaction.

**The revert must write the same audit shape as a normal edit**, or the audit
trail acquires two formats and neither is readable.

#### 7.24.8 Completion-delta preview

Adopted. The edit form shows "this edit takes the scene from 62% to 71%", then
suggests the next-highest-value missing field for that entity. It is a read of
§7.7's existing completion score plus a ranking of missing fields by marginal
gain — not a second, competing definition of completion.

#### 7.24.9 Webhook events for bounties and preservation notices

Adopted as wiring. `84_add_webhooks` already has `webhook_endpoints` and
`webhook_deliveries` with `event_type` and a JSONB payload; this adds two event
types and nothing else.

#### 7.24.10 Review-queue bounties and easy-tier onboarding — one loop

Adopted together, because they are one loop: pending edits nobody votes on block
the multi-user verification §7.7 depends on. XP is paid for voting on the oldest
pending items, and the same board is the source of a "first five edits" funnel.

**The payout is for the vote, never for its outcome.** A reward keyed to the
outcome is a reward for a position, which is §7.20's refusal — the same rule, the
same reason, a third section.

#### 7.24.16 The decaying balance — one pool for standing and for spending

Adopted 2026-10-01, replacing the flat-forever accumulation in §7.12 and the
per-kind weighting in `internal/service/trust`. A contributor's balance is now a
function of what they did AND how recently, and it is the same number that
funds a bounty.

**Why replace rather than extend.** The flat score has one property and it is
the wrong one: it is unbounded in time. A balance earned in a burst three
years ago and never touched still outranks a curator who worked this month,
and the only way to express "this person is gone" is to remove the row.
Decay makes absence legible without deleting anyone's history.

**The rule, in one line.** Idle for `TrustDecayGraceDays` (default 30) and the
balance begins to fall; at `TrustDecayFullDays` (default 120) it is zero. The
curve is linear in between, because a curve with a knee is a curve nobody can
reason about when a moderator asks why someone's number moved.

| | default | meaning |
|---|---|---|
| `TrustDecayGraceDays` | 30 | idle time before decay starts |
| `TrustDecayFullDays` | 120 | idle time at which the balance is zero |

Both configurable, and both validated against each other: a full period at
or below the grace period is a configuration error, because the rule would
have no interval in which to decay and would silently mean "either no decay
or instant zero".

**Decay is a function of the balance, not a second number.** Level is
`LevelForBalance(balance)` — one exported curve, one place to change it. Two
stored numbers that must agree create a state where a user holds Curator
while holding Public's points, and neither row is wrong.

**Decay does not touch history.** An applied edit stays applied and stays
attributed to whoever applied it. A solved identification stays solved. A
completed quest stays completed. Decay governs what a user may do NEXT, not
what the archive already accepted; a user's history is a record of what
happened, and rewriting it would make the archive's own provenance
unreliable.

**One pool, deliberately.** The same balance that sets the level funds a
bounty, so decay shrinks the wallet as well as the standing. The alternative
— a separate non-decaying credit balance — was considered and rejected: two
currencies means two numbers for a user to hold, and the decaying one becomes
the one they are told to farm, because the non-decaying one is what pays.

The consequence is stated here rather than discovered later: **a decayed
balance cannot be spent.** An author who sets a bounty and then goes quiet
for four months has their escrowed points decay, and the bounty becomes
underfunded. Two rules follow, both required rather than optional:

- **Bounty funds are held, not drawn.** A bounty escrows into a held
  balance, and held balance is exempt from decay. Decay reaches only the
  spendable balance. So an abandoned bounty decays, but a bounty whose
  author is still here does not.
- **Unfunded bounties close rather than go negative.** A bounty whose held
  balance no longer covers its price closes, and the record says why.

Exemption-by-holding is also what makes the one-pool choice coherent: a
balance is money, and money you have set aside is not the same thing as
money you are spending.

**What a balance buys.** A bounty on an obscure field or a whole entity, and
a tip on a solved identification-board query (§7.5) — both are
contributor-to-contributor transfers, which is what makes one pool
defensible. §7.24.3's authored-bounty model already requires a promisor, so
a bounty has an author to hold funds from the moment it is created.

**Solved, not adopted as written.** The request was for something "other
than XP". The mechanism delivered is the same points with a time dimension
added, not a second currency, and the reason is that §7.20 and §7.24.3
already decided a bounty is a promise made by a person: a second currency
adds no way to be wrong about that promise, and adds a conversion rate
between two balances that both change over time.

**Carried forward, not built here.** The relation between a bounty and the
trust it buys is deliberately left open: a large bounty paid to a
newcomer raises their balance, and whether that is desirable is a policy
question this section does not settle. Recorded so it is not discovered by
accident.

#### 7.24.11 Preservation and archival — adopted, deferred to its phase

Recorded here so the ideas are not lost, and so their data dependencies are
specified before the phase starts:

- **Endangered-copy notice** — a scene with only one known holder tells that user
  "you may hold the only known copy; consider backing up". Metadata plane only;
  no path crosses the boundary (§7A). Built on 7.24.5's thresholded lower bound.
- **Wanted list** — scenes known to exist, from denominators (7.24.2) or
  fingerprint misses (7.24.5), with zero known holders. The "lost media" board.
- **Backup and restore drill** — `cmd/` contains only `sdbimport` and `stash-box`;
  **there is no backup command.** Adopted as a `backup` command producing a
  consistent DB + image-store snapshot with checksums, plus a CI job that restores
  it and runs the suite. This is the one item in the whole paste that should not
  wait for its phase: preserving the archive starts with preserving the instance,
  and the restore drill is what makes every other preservation claim testable.
- **Nightly signed metadata dump** — self-describing, versioned (JSONL + schema +
  hash list + README). The cold-storage artifact, the first draft of §7.17.4's
  air-gap bundle, and the seed for read-only mirrors.
- **Link-rot checker and archival submission** — periodically check
  `scene_urls`, `performer_urls` and `sites.url`, flag dead ones, optionally
  submit live ones to the Wayback Machine, store the archived link. Dead links
  become "find an archive" quests. **One correction to the draft:** it says to
  reuse "the webhook validator's resolve-then-check". The right thing is the
  discipline, not that function — `internal/webhook/target.go` and
  `internal/service/federation/baseurl.go` hold the SSRF resolution, and the
  checker is itself an outbound fetch, so it must resolve-then-check exactly as
  they do (§7A.3 rule 2). It is also operator-opt-in, because it submits URLs to
  an external service.
- **Release variants and reference copy** — encodes of one scene as variants, with
  the highest-quality known one marked. One addition the draft omits: the variant
  row needs a **re-checkable fingerprint set**, not a boolean, or "diverging
  hashes reveal corruption" is not actually checkable.
- **Cover and image upgrade quests** — low-resolution or hash-duplicate covers
  trigger a quest; `94_image_types` / `95_image_crops` exist and the image service
  already answers the duplicate half.

#### 7.24.12 Deferred, adopted in principle

- **Freshness and re-verification quests** — "last verified" on facts that rot
  (studio active? site alive?). One more completion factor, following §7.17.2's
  freshness pattern.
- **Per-edit source citations** — a structured source link on high-impact fields,
  so completion separates sourced from unsourced and confidence scoring has an
  input. §7.7 counts source links already; this makes one a first-class field.
- **Cross-entity inference suggestions** — co-star graph gaps, studio-network tag
  inheritance, cluster members with differing performers, emitted as **pre-filled
  draft edits for humans to vote on**. Never auto-applied, for the same reason
  alias collisions are not (7.24.4).
- **Gold-set reviewer calibration** — seed known-answer edits, measure vote
  accuracy. `85_add_vote_weight` exists, so the mechanism is present; this is the
  measurement that says whether the weights are right, which makes §7.6's "voting
  consistency" trust input objective instead of asserted.
- **Public state-of-archive page** — a completion heatmap by studio, generated from
  §7.7's scores. It must aggregate rather than expose entities, so it cannot leak
  anything a per-entity view would hide.
- **Keyboard-driven triage mode** — fast match/mismatch and merge-review on
  collages. It lowers per-contribution effort, which raises throughput against
  every other item in this amendment.
- **Campaign weekends** — time-boxed themed sprints. Thin, and §7.7 already has
  federated joint campaigns, so this is a scoped instance of an existing mechanism.
- **Early read-only metadata mirror** — §7.17.1's read-only role, fed by the
  nightly dump. Carries no trust-model risk, which is why it precedes full
  federation.
- **Bot import pipeline** — the largest single completeness lever and the most
  expensive. Batch drafts at low trust in a quorum queue (§7.18.1) so humans vote
  rather than type. **Its stated precondition is accepted without reservation:
  fix the modbot race (§8.1) first.** Importing at scale before that is fixed
  amplifies it.

#### 7.24.13 Audit row — redirect permanence needs an end-to-end test, not a feature

The paste lists redirect-permanence as new work. It is **substantially built**:
`06_deletion_and_redirects` creates all four redirect tables, and all four merge
paths write them — `internal/service/edit/scene.go:648`, `studio.go:418`,
`tag.go:310`, `performer.go:571`, each calling `Update*Redirects` — with
read-time resolution in `FindStudioWithRedirect`.

So this is not a spec row. It is **one row in the operator verification surface**:
an end-to-end assertion that a stored Stash-library ID survives merge *and*
delete. §4.3's compatibility claim depends on it and nothing tests it today, which
is the only reason it appears here at all.

#### 7.24.14 Rejected

- **Auto-generated bounties from completion gaps** (7.24.3) — rejected as
  written, on the reason quoted verbatim from `80_add_authored_quests`: a bounty
  is a human promise, so it lives only on an authored quest, and **the generator
  never reads that table**. The pricing formula is adopted as assistance to the
  author; the generator is not adopted. *(A future draft will re-propose this.
  This is the reason.)*
- **Federated bounty exchange** — deferred to Phase 4 with the rest of
  federation, and dependent on cross-instance trust machinery §7.17 does not yet
  have.
- **Holder count as an exact "how many copies exist"** — rejected as stated; it
  is a lower bound (7.24.5) and one user with three copies counts once.
- **Real-money bounties, swarm/torrent mirroring, a vanguard vote on what gets
  prioritized, and any rule keyed on client-supplied region or device** — all
  excluded by the paste itself, and all already barred: `bounty_points` is
  `INTEGER`, §7.19 refuses the content layer, §7.20 refuses the influence vote,
  and §7.23 D5 makes region/device a denylist evaluated *after* the five access
  conditions, never instead of them.

#### 7.24.15 Order of work

By dependency, not by the paste's ranking:

1. 7.24.1 verified-unknown · 7.24.2 denominators — everything below prices or
   measures a gap, and needs both
2. 7.24.4 data-lint quests · 7.24.5 fingerprint demand + holder bound
3. 7.24.6 corroboration · 7.24.3 authored bounty pricing
4. 7.24.7 rollback · 7.24.8 delta preview · 7.24.9 webhook events
5. 7.24.10 review-queue bounties + onboarding
6. 7.24.11 preservation (backup drill **first**, inside it)

The paste's own "best cheap wedge" agrees with this order, and is right for the
wrong reason: those items are cheap, but they are also *first*, because 7.24.1
and 7.24.2 are what everything downstream prices against.

---

### 7.16 What the vision needs from the existing codebase

The three capabilities the fork must *build* rather than extend, because nothing
like them exists here today — verified by search, not assumed:

|| Vision item | Present in this repo? |
||---|---|
|| Elo / Glicko / TrueSkill ranking | **No.** No rating code anywhere outside test fixtures. The existing `edit`/`edit_votes` machinery is *consensus on facts*, which is a different problem from *pairwise preference ranking*. |
|| Snapshot collages / storyboards | **No.** Images exist as opaque `width`/`height` metadata; there is no frame-extraction, scrub, or storyboard concept. |
|| Identification board | **No.** Nothing in the schema, service layer, or `frontend/src/pages/` (18 page dirs, none of them an ID board). |
|| Completion scores | **No.** No per-entity completeness notion. |
|| Federation / replication | **No.** Single-instance only. |
|| Reviews, directories, XP/badges | **No.** |
|| Edit/vote consensus | **Yes** — `internal/service/edit`, 4 480 lines. The nearest reusable primitive. |
|| Perceptual hashing / fingerprinting | **Yes** — `internal/service/fingerprint`, and pHash clusters already exist (see issues #814, #1177). The substrate for duplicate detection (§7.7). |

---

## 7.25 Discovery, instance theme, and the instance finder (v0.4; amends §7.3 and §7.5)

**Added 2026-10-02. Plan: `docs/plan/discovery-theme-finder.md`.**

### 7.25.0 What was measured before this section was written, and what it changed

The draft behind this section was written from this document rather than from the tree, and
it guessed wrong in three places that matter. The measurements below were taken on
2026-10-02 and they are the reason several parts of the draft are absent.

| The draft assumed | Measured on this host |
|---|---|
| "**verify** which engine backs current search" | ParadeDB BM25 (`paradedb.match`) backs performer, scene, studio and tag search. Site search is plain SQL. |
| "no vector extension was measured" | None is needed. Taste is sparse keyed weights in Postgres, not an embedding. |
| gravity is "a vector over tags, studios, eras" | `internal/service/elo/gravity.go` computes a **four-factor product**: peer, personal, instance, trust. `taste.go` keys taste by entity prefix. |
| Elo needs work per entity | `AllEntityTypes` already carries 7 types and votes work per type. |
| trending / recommended-for-you | 38 mentions in code, and **no top-level GraphQL query** for any of it. |
| theme, instance finder, vanguard theme tuning | `theme` has **zero** occurrences in migrations, code and schema. |

**So the two real gaps are narrower and stranger than the draft's framing.** Search is not
missing; a *recommendation surface* is. And "every entity, not just scenes" is not a
plumbing task, it is a one-line type error: `EloMatchup.left` and `.right` are `Performer!`
while `EloEntityType` has seven values, so the enum promises seven entities and the type
system can express one. A scene matchup is **unrepresentable**, not unimplemented.

### 7.25.1 Making every entity expressible, additively

`EloMatchup.left` and `.right` are `Performer` while `EloEntityType` has seven values, so a
scene, studio, site or tag matchup is **unrepresentable** rather than unimplemented. Every
entity type now carries its own pair — `leftScene`/`rightScene`, `leftStudio`/`rightStudio`,
`leftSite`/`rightSite`, `leftTag`/`rightTag` — and `left`/`right` stay `Performer` permanently.

**The obvious fix is wrong, and it is recorded here because it is the thing a later reader
will try.** Widening `left`/`right` to a `union EloSubject` compiles, binds, changes the
generated Go type to an interface, and passes every unit test — and then breaks every
existing client, because a GraphQL union has no fields of its own and `left { id }` stops
validating with a 422. Measured: `internal/api/elo_integration_test.go` sends exactly that
query. An interface is not the escape either, because the types share `id` but not `name`
(`Scene.Title` is a `*string`; the rest have `Name string`).

**The property is additive-only, and it is a test rather than a sentiment:** an existing
query cannot be broken by a new entity type. Eight new fields, zero changed.

### 7.25.2 Search is neutral, and stays that way

Gravity re-ranks **browse and recommendation** surfaces. It never touches **exact-match
retrieval**: a user who types a name gets matches, not the instance's taste. The reason is
that a theme that hides explicitly-requested results stops being a preference and becomes
censorship, and the user has no way to tell the difference.

This is a test, not a sentiment: `TestExactMatchSearchIsIdenticalWithGravityOnAndOff`.

### 7.25.3 Recommendations: a normalised sum, not a product

This **amends** §7.3 of this draft, which specified a pure product of gravity x peer x
personal x trust.

The product is kept, and the amendment is about the **ranker**, which is a normalised
weighted sum:

```
score(e,u) = relevance(e, context) x ( w_G.gravity_i(e) + w_P.personal_u(e) + w_M.mesh(e) )
             with w_G + w_P + w_M = 1, and w_G <= G_max
```

`Gravity()` stays a product for the callers that want a hard AND.

### 7.25.3a WHY, AND WHERE THE FIRST EXPLANATION WAS WRONG

**The original justification for the amendment was incorrect, and a probe corrected it.**
The first draft of this section claimed:

> a product is zero if any factor is zero, and a brand-new user always has a zero personal
> factor, so the cold start returns exactly nothing

The first half is arithmetic. **The second half is false of this code.** `elo.gravity.go`
already substitutes `minPersonalTaste = 0.1` for a zero personal taste, and documents at
length why — a zero personal taste means "no PERSONAL signal yet", not "no results", because
reading (a) hands every new user an empty feed on their first visit. So the personal factor
was never the zeroing one.

A probe run on 2026-10-02 found the factors that actually annihilate the product:

| Case | Product score |
|---|---|
| new user, everything else set | 0.1000 |
| new user, no instance theme yet | 0.0000 |
| new user, theme set, no peers | 0.0000 |
| **day one: no theme, no peers, new** | **0.0000** |
| **rated user, no theme, no peers** | **0.0000** |
| all factors set | 1.0000 |

The two zeroing factors are `LocalGravity` and `PeerSimilarity`, and **they are zero for
every user, not only new ones.** `theme` has no occurrences in migrations, code or schema,
so there is nothing to set `LocalGravity` from, and an instance with no peering neighbours
has nothing to be similar to. The fourth row is the case the amendment was invented for;
the fifth is the one that matters, because a user who has rated everything still scores
zero, and no amount of personal signal can rescue them while an instance-side factor is
zero.

So the sum is not a preference between two ranking styles. It is what makes an instance
usable before a theme object exists and before it has peers.

### 7.25.3b Properties the ranker must have, each with a named test

- **Cold start yields ranked results** — `TestAColdStartUserStillGetsRankedResults`.
- **`w_G` cannot exceed `G_max`**, enforced in **two** places — in `ClampGravity` and again
  in `Default`, because a cap enforced once is a cap one future call path erases. A cap
  arriving via a delegated theme change takes the same constructor. Test:
  `TestGravityShareCannotExceedTheOperatorCap`.
- **Gravity re-ranks and never filters** — an off-theme candidate stays in the results, and
  the theme cannot override a strong personal signal. Test:
  `TestAnOffThemeEntityIsNeverRemoved`.
- **Every result carries an explanation, and a theme-driven one says so** —
  `TestTheExplanationNamesTheDominantFactor`. A user who cannot tell they are being steered
  is not consenting, so the label is part of the feature.
- **A fallback is never worded as a personal match.** This one is subtle and worth stating:
  the ranking can be honest while the wording is not. A user with no ratings still has the
  0.1 floor substituted, so a blend can be won by "personal" on a signal that is not the
  user's — and then the explanation would say "because of what you rated". The disclosure
  fires only in that case, and **not** when the theme genuinely dominates, where the plain
  theme wording is already correct. Test: `TestAFallbackIsNotPresentedAsAPersonalMatch`.
- **Non-finite input cannot poison a ranking** — NaN fails every comparison, so a naive
  range check passes it through. `TestANonFiniteInputCannotProduceANonFiniteScore`.
- **The default blend sits BELOW the cap**, not at it — SPEC §7.25.6.

Trust weights apply to the *signals feeding* each term — a high-trust user's votes count for
more — never as a multiplier on the result, because a multiplier reintroduces the zero.

### 7.25.4 The theme object

A versioned record: name, description, a **gravity vector**, `G_max`, and a changelog. Every
change is a new version with an author, a timestamp and a diff, and the history is visible to
the instance's users.

**The vector is a set of taste keys with weights**, reusing the key space `elo.taste` already
defines — not a new vector space and not an embedding. This is the adaptation the measurement
forced, and it is a cheap one: the theme becomes a row, not a subsystem.

Stored as one versioned row per change (`111_instance_theme`), with `g_max` bounded by CHECK,
`max_step` bounded by CHECK, and **`max_step <= g_max` as a third CHECK**. That last one is a
real invariant rather than decoration: a step larger than the cap would let one delegated
change move a single axis by the full strength of the pull, which is the unbounded shift the
guard exists to prevent.

### 7.25.5 Who sets the theme — and why this reverses a recorded decision

**This reverses v0.3 §7.20.** That section recorded the owner twice refusing vanguards a
weighted say over gravity, and a third proposal that "should find a decision rather than an
argument." The owner has now asked for vanguards to help set the theme. The old rule is not
deleted; this section reconciles it.

| Actor | Power |
|---|---|
| **Admin / operator** | Full control of theme, `G_max`, and the delegation list. Final veto. |
| **Delegated vanguard** | **Proposes** and tunes changes **within bounds the admin sets**. Explicit grant, revocable, expiring. |
| Everyone else | Sees the theme and its history, and tunes their own slider. No influence on the theme. |

A vanguard is high **resonance** with the theme, high trust, **and** a high contribution
score — all three. Status is earned, lost and regained, and the operator may override.

**Delegation is not automatic influence.** Vanguards are selected for agreeing with the theme,
so unbounded power over it is a closed loop that narrows and ossifies. Delegation therefore
carries seven guards, each with a named test:

1. **Bounded step size** — `TestADelegatedChangeCannotMoveOneAxisFurtherThanMaxStep`
2. **Rate limit** — `TestDelegatedChangesAreRateLimitedPerWindow`
3. **Timelock and veto** — `TestAProposalIsAppliedOnlyAfterTheTimelockAndNotVetoed`
4. **Seat cap and term limits** — `TestTheDelegatedSeatCapAndTermLimitAreEnforced`
5. **Independence** — `TestAResonanceBuiltFromBlocVotesDoesNotQualify`. Resonance counts only
   signals from the user's own activity; votes cast inside a vanguard bloc are excluded,
   because mutual boosting would select for exactly the narrowness being guarded against.
6. **Drift report** — `TestTheDriftReportMeasuresDistanceFromTheOriginalVersion`. The
   instance publishes how far the theme has moved, who moved it, and how many feeds changed
   materially. Capture becomes a number rather than a feeling.
7. **Audit** — `TestEveryThemeProposalApplicationAndVetoIsAudited`, in the same row shape as
   `mod_audit`, so there is one trail format.

**If the owner wants vanguards to hold theme power without admin delegation, say so
explicitly.** That is a bigger change than this makes and it removes guard 3.

### 7.25.6 The pull, with consent

The pull is real, bounded and visible. A user-facing slider — *Personal ⟷ Instance ⟷ Mesh* —
whose default sits **mid-way, not at the cap**. `G_max` bounds the theme end and cannot be
bypassed. Gravity **re-ranks and never removes**: nothing is hidden for being off-theme
(`TestGravityNeverFiltersItOnlyRanks`). Gravity-sourced recommendations are labelled, because
a user who cannot tell they are being steered is not consenting. Onboarding explains the theme
exists and shows the slider. Quest priority and preservation preference bend toward the theme,
but off-theme entities are never un-curatable. A user who finds the pull wrong is routed to
the instance finder and can take their fingerprint with them.

### 7.25.7 Instance finder

A short **taste quiz** with no account: pick-what-you-like cards, pairwise preference rounds
reusing the existing matchup UI, tag toggles, and hard exclusions applied before anything is
shown. **The fingerprint is computed in the browser.** The client downloads instances'
published taste profiles and computes similarity **locally**, so the user's taste is never sent
to anyone to obtain a match — and the server has no endpoint that accepts raw quiz answers
(`TestTheServerHasNoEndpointThatAcceptsRawQuizAnswers`).

Results are ranked with a **"why it fits"** explanation and an explicit **"what doesn't fit"**
list. Filters cover language, content policy, size and activity, access model, uptime,
moderation style, and whether the instance accepts new members. A user can preview a sample
recommendation set from public metadata before joining, and joining in one flow can hand over
the fingerprint so the first feed is already personal.

**Directory rules, so the finder cannot be gamed into a monopoly funnel.** Profiles are
**signed and computed**, not self-described — an instance cannot claim a taste its data does
not show. **No pay-to-rank**: ordering is fit first, under rules that apply to every instance.
An **anti-concentration slot** surfaces "a smaller community that fits" so the largest
instance is not automatically first. Uncertainty is stated rather than hidden. A user can
re-run the finder as their taste drifts and move between instances carrying the fingerprint.

### 7.25.8 Privacy

Taste fingerprints are sparse vectors with provenance, computed locally and shared only on
opt-in, pseudonymous by default. **Only anonymised aggregates leave an instance** — a
published taste profile is a population statistic, never a user's. Identity-level aggregates
go to the commons; no per-user trace crosses the boundary. This is the §7A principle applied
to taste.

### 7.25.9 Explicitly not in this section

**Search's backing engine** — it works, on BM25, on four entity types; §7.25 does not touch
it. **A vector or embedding store** — measurement showed the sparse taste keys are the right
representation, and open decision 2 of the draft is therefore closed rather than deferred.
**The 100-item contribution-quality list** — dispositioned in the intake review, not adopted
here; bulk rollback belongs to §7.24.7 and real-money bounties remain rejected. **§7.24.16's
held points** — unbuilt, and phase-3a owns the migration number.

## 7.26 Contribution quality and discovery ergonomics (v0.4)

**Added 2026-10-02, after a challenge to §7.25.** §7.25 dispositioned a ranked list of 100
ideas in its intake review and adopted none of them. Dispositioning is not adoption: under
§0, a feature needs a section here to be in scope, so all 100 were out of scope until this
section. The list is now adopted below, in the owner's order, with the measurement that
separated the real gaps from the false positives.

### 7.26.0 What the measurement found, and why the list was mostly right

Every item was grepped against the tree on 2026-10-02 rather than trusted. Seven items the
list described as missing turned out to exist under a different name, and **every ambiguous
hit was a false positive worth recording**, because each one is a trap for the next reader:

| Item | Apparent hits | What it actually is |
|---|---|---|
| #45 single-edit revert | 38 | `image.RevertCategorization` — restores image *labels*, nothing to do with edits |
| #57 compare two performers | 90 | `strings.Compare`, "compare against" in test messages |
| #6 typo tolerance | 19 | trigram **indexes** in migrations, but BM25 backs search — the index exists and nothing queries it |
| #40 three-way view | 8 | `assign.StringPtr`'s "three-way logic" — input/old/keep, nothing to do with stale edits |
| #38 entity history | 12 | the word "provenance" in unrelated service comments |
| #35 request changes | 15 | `user.RequestChangeEmail` — an email-change flow |
| #73 schema changelog | 83 | per-entity `Changelog(since, afterID)` keyset cursors, not a client-facing schema changelog |

**A grep hit count is not a feature.** Every number in the original ranking was the owner's
judgment, and the one lesson from applying it is that a name match and a feature are
different things — #45 alone would have been adopted as a duplicate of existing work.

### 7.26.1 The shape these share

All of it sits on the existing edit machinery, and **none of it touches `decideEdit` or the
vote tally**. That is a hard constraint from §3.3, and it is why items #35, #36 and #81 are
worded the way they are: request-changes is a comment, vote reminders are notifications, and
grouped review presents edits side by side while each is still voted on separately. Anything
that would require changing the tally is **not** on this list.

### 7.26.2 Pre-submit and in-form (#1, #2, #8, #16, #17, #18, #25, #90, #91)

A **pre-submit duplicate check** on create edits — same title + studio + date, or a shared URL
— because a duplicate edit is a vote that decides nothing and an author's time spent twice. A
**"N pending edits" banner** on entity pages *and* inside the edit form, so the second and
third editors of the same field know before they type rather than after.

The edit form gains **local autosave** (a lost tab must not lose the work), a **remaining
update quota** ("7 of 10 updates left"), **field-level help with good and bad examples**,
**partial-date input** with consistent validation, **live alias-conflict warning** in the
performer form, **URL normalisation before storing** (strip tracking params, http → https),
and **inline creation of a missing performer, studio or tag** from a scene edit.

### 7.26.3 Reading a diff (#11, #40, #41, #94)

A **plain-language diff summary** at the top of every edit, because "this edit changes three
fields" is only useful if it also says which ones and in which direction. A **three-way view**
for a pending edit that went stale — original, proposed, and current — since the failure mode
is an edit that is correct about a value that has since changed underneath it. **Auto-rebase**
of a pending edit when other applied changes do not overlap its fields, which is a proposal,
not an automatic application: an overlapping field always falls back to the three-way view.
And an **image before/after diff**.

### 7.26.4 Deciding and queueing (#3, #9, #10, #35, #36, #81)

**Canned rejection reasons, with a required comment on reject or close** — a required comment
matters more than the canned list, because the comment is what the author reads. The **vote
queue sorted by "closing soonest" and "one vote from passing"**, since both are the edits a
moderator can still act on. **Keyboard shortcuts** in that queue (accept, reject, skip).

**Request changes** as a comment ping to the author, and **vote reminders** for edits near
close. Both are comment- and notification-driven and **never touch the tally**, so
`decideEdit` stays untouched and shared with upstream. **Grouped review presentation for batch
tag edits**, where each edit is still voted on separately and there is no governance change.

### 7.26.5 Moderator tools (#42, #43, #44, #46)

A **moderator user-history side panel** inside the edit view, so a pattern is visible without
leaving it. A **per-user rate limit on edit creation**. A **spam-domain blocklist** on URL
fields. **CSV export of `mod_audit`**, because an audit log that cannot leave the database is
not an audit log. Single-edit revert (#45) is **adopted as a new edit** — bulk rollback remains
§7.24.7's and is not duplicated here.

### 7.26.6 History and provenance (#38, #39)

An **entity history timeline** with per-field "who set this value", and **restore this version
as a new edit**. Restore is never an in-place write: it is a proposal, because the alternative
is a silent history rewrite.

### 7.26.7 Search ergonomics (#5, #6, #7, #24, #53, #90, #97, #98)

Search **results show which alias matched**, plus disambiguation by birth year and country —
without that, a user searching a common name cannot tell two results apart and concludes the
search is broken. **Typo tolerance**: the trigram indexes exist (migrations 22, 75) and BM25
backs search, so this is making an existing asset reachable rather than new indexing work.
**Identifier search**: paste a fingerprint hash or a URL and find the entity, both of which
reuse tables that already exist.

A **merge preview** showing what moves and what collides, because a merge that silently
collides is worse than a merge that refuses. A **recently added/updated feed** with filters.
**Sort and filter by completion score** — the score is already built (§7.24), so this is
surfacing a computed value, not computing one.

### 7.26.8 Sync and client surface (#22, #23, #62, #73, #74)

**`updated_since` filters** for incremental sync, and a **batch report** (matched / unmatched /
ambiguous counts), both additive and both aimed at Stash clients. A **bulk draft endpoint** so
Stash can submit unmatched files as drafts rather than one at a time.

A **client-facing schema changelog page**, which matters specifically because §4 constraint 3
makes the GraphQL schema a public compatibility surface: a client author needs to know what
changed without reading git. **Persisted queries and query-cost limits**, so a heavy query from
one client cannot degrade the instance for everyone.

### 7.26.9 Ecosystem and community (#19, #20, #21, #37, #50, #51, #64, #99)

**Follow a performer, studio or tag** and be notified of edits and new scenes. **RSS/Atom
feeds** for new scenes by studio, performer, tag or saved search. **@mentions** in comments
with notifications. **Webhook payload templates** for Discord and Slack. A **public contributor
profile** and a **"my contributions" page** with acceptance rate — cheap, and they are what
makes contribution visible to the people doing it. A **guidelines changelog** with a banner
when the rules change, so nobody is judged by a rule they never saw.

### 7.26.10 Operations (#30–#34, #71, #75, #76, #78, #79)

**Docker Compose** bringing up Postgres with the required extensions. A **`doctor` preflight**
checking extensions, libvips and config. **Startup config validation** with actionable errors.
An **operator announcement banner** and a **maintenance/read-only toggle**. A **public
health/sync status page** and a **Prometheus metrics endpoint**. A **seed dataset and sample
instance** for developers — §2.6 notes there is no local data, so onboarding a contributor
currently means inventing one. **Export my data** and **account deletion with edit
anonymisation**.

### 7.26.11 Upstream-adjacent defects, adopted without a feature row

These four are close enough to upstream bug fixes to be adopted here directly, and §2.2
already names the first: **make `go:embed` degrade gracefully so a clean clone loads** (#12);
**fix the README's false sqlite claim, its role list, and the pnpm pin** (#13, and §8.2/§8.3/§8.5
already list them); a **permission matrix doc generated from the role enum** (#14), generated
rather than written so it cannot drift from the enum; and the **seed dataset** (#71), which
§7.26.10 also carries.

### 7.26.12 Client and UI polish (#15, #25–#29, #52, #54–#61, #66–#70, #82–#89, #92, #95)

**OpenGraph/Twitter card metadata** on entity pages. **Tag and performer pickers** with usage
counts, descriptions, thumbnails and disambiguation. **Image upload** with paste, drag-drop
and client-side resize, plus **duplicate-image detection at upload time**. A **random entity
button**. **Career timelines and scenes-per-year charts** for performers and studios, and a
**worked-with co-star list**. **Export of search results** to CSV/JSON. **Per-studio edit
templates** and **studio-default tag suggestions**. **URL-paste scraper prefill** for drafts.
**"Matched by which fingerprint"** in the Stash app. A **Discord bot** for the edit queue.
**Dark and high-contrast themes**, a **keyboard-navigation and ARIA audit**, **UI i18n**, a
**mobile-responsive edit and vote flow**, and **PWA install**. A **resettable API sandbox**.

Scene-level and image-level polish: a **scene duration mismatch flag** against fingerprint
durations, a **reverse-image-search link** on covers, **face-centred crop suggestions**
(building on the `95_image_crops` migration), **hover cards** for entities inside edit diffs,
**short stable permalinks**, **markdown with live preview** in edit comments, **saved filters**
on list pages, a **tag hierarchy with implied tags**, **link-type and site-icon auto-detection**
from the domain, an **undo toast** after withdrawing your own edit, **resumable bulk fingerprint
submit with progress**, an optional **"reason for change" chip** (source, correction,
vandalism fix), and an **outcome digest for your own edits**.

### 7.26.13 Explicitly not adopted

**#100 "undo merge"** stays last. It needs redirect-table surgery and an audited inverse of a
decision the spec treats as final — not until the redirect table has its own reconciliation
story. **A vector/embedding store** remains rejected by measurement (§7.25.0). **Anything keyed
on client-supplied region or device** remains rejected (§7.11: a control keyed on a value the
client supplies is not a control). **Real-money bounties** remain rejected (§7.19). **A P2P
swarm content layer** remains rejected (§7.19).

### 7.26.14 Sequencing

Ordered so each phase is independently useful and the risky item is late:

| Phase | Scope | Items |
|---|---|---|
| A | Diff legibility and stale-edit safety | #11, #40, #41, #94 |
| B | Form ergonomics and duplicate prevention | #1, #2, #8, #16, #17, #18, #25, #90, #91 |
| C | Queue, deciding, and the no-tally rules | #3, #9, #10, #35, #36, #81 |
| D | Search ergonomics and identifier search | #5, #6, #7, #24, #53, #97, #98 |
| E | History, provenance, and moderator tools | #38, #39, #42, #43, #44, #45, #46 |
| F | Sync and the client contract | #22, #23, #62, #73, #74 |
| G | Ecosystem: follow, feeds, notifications, community | #19, #20, #21, #37, #50, #51, #64, #99 |
| H | Operations and preflight | #30–#34, #71, #75, #76, #78, #79 |
| I | UI, a11y, i18n, PWA, pickers, charts | #15, #26–#29, #52, #54–#61, #66–#70, #82–#89, #92, #95 |
| J | Upstream-adjacent defects | #12, #13, #14 |

**Phase A first** because a stale pending edit is the failure that loses an author's work
silently, and every later phase that adds more concurrent editors makes it more likely.
**Phase J last** despite being the cheapest, because it is not discovery work and §7.25's
phases are the ones with schedule pressure.

### 7.26.15 Verification for this section

### 7.26.16 The full ledger: all 100 items, adopted or not

**Every one of the 100 is listed here with a phase and a verdict, one row per item and no
ranges.** §7.26.2–§7.26.12 grouped items by theme, and thirty of them ended up described in
prose without their number — adopted in substance, untraceable in practice. A section that
cannot be audited is how a list becomes "planned" and then "forgotten".

`docs/plan-verify-726-ledger.py` checks this table: 100 rows, item numbers 1–100 with no gaps
and no duplicates, exactly one row marked NOT adopted, and every adopted row carrying a phase.
It exists because the first two versions of the check counted `#n` citations instead of table
rows and reported 27 items missing from a table that provably contained every one of them.

Phase letters are §7.26.14's. "defect" means adopted under §7.26.11 as an upstream-adjacent fix
rather than as a feature phase.

| # | Item | Phase | Verdict |
|---|---|---|---|
| 1 | Pre-submit duplicate check | B | adopted |
| 2 | "N pending edits" banner | B | adopted |
| 3 | Canned rejection reasons | C | adopted |
| 4 | "Merged into X" banner on a redirect | D | adopted — see note (a) |
| 5 | Search shows which alias matched | D | adopted |
| 6 | Typo-tolerant search | D | adopted |
| 7 | Fingerprint-hash search | D | adopted |
| 8 | Local autosave of edit forms | B | adopted |
| 9 | Vote queue sorted by closing / one-from-passing | C | adopted |
| 10 | Keyboard shortcuts in the vote queue | C | adopted |
| 11 | Plain-language diff summary | A | adopted |
| 12 | `go:embed` degrades gracefully | defect | adopted (§2.2 already names it) |
| 13 | README sqlite claim, role list, pnpm pin | defect | adopted (§8.2/§8.3/§8.5 already list them) |
| 14 | Permission matrix from the role enum | defect | adopted — generated, so it cannot drift |
| 15 | OpenGraph/Twitter card metadata | I | adopted |
| 16 | Remaining edit-update quota | B | adopted |
| 17 | Field-level help with examples | B | adopted |
| 18 | Partial-date input | B | adopted |
| 19 | Outcome digest for your own edits | G | adopted |
| 20 | Follow a performer/studio/tag | G | adopted |
| 21 | RSS/Atom feeds | G | adopted |
| 22 | Fingerprint batch report | F | adopted |
| 23 | `updated_since` filters | F | adopted |
| 24 | Merge preview | D | adopted |
| 25 | Inline creation of a missing entity | B | adopted |
| 26 | Tag picker with counts and suggestions | I | adopted |
| 27 | Performer picker with thumbnails | I | adopted |
| 28 | Image upload: paste, drop, client resize | I | adopted |
| 29 | Duplicate-image detection at upload | I | adopted |
| 30 | Docker Compose with required extensions | H | adopted |
| 31 | `doctor` preflight command | H | adopted |
| 32 | Startup config validation | H | adopted |
| 33 | Operator announcement banner | H | adopted |
| 34 | Maintenance / read-only toggle | H | adopted |
| 35 | Request-changes ping | C | adopted — comment only, tally untouched |
| 36 | Vote reminders | C | adopted — notification only, tally untouched |
| 37 | Comment @mentions | G | adopted |
| 38 | Entity history timeline | E | adopted |
| 39 | Restore this version as a new edit | E | adopted |
| 40 | Three-way view for stale pending edits | A | adopted |
| 41 | Auto-rebase when fields do not overlap | A | adopted |
| 42 | Spam-domain blocklist | E | adopted |
| 43 | Moderator user-history panel | E | adopted |
| 44 | Per-user edit-creation rate limit | E | adopted |
| 45 | Single-edit revert as a new edit | E | adopted — bulk rollback stays §7.24.7's |
| 46 | CSV export of `mod_audit` | E | adopted |
| 47 | API key UI with scopes and revoke | I | adopted — read-only scope for the Stash app |
| 48 | Near-duplicate (pHash) panel | I | adopted |
| 49 | "Submitted by N users" + report-wrong | I | adopted — corroboration display, not new corroboration |
| 50 | Public contributor profile stats | G | adopted |
| 51 | "My contributions" with acceptance rate | G | adopted |
| 52 | Random scene / performer button | I | adopted |
| 53 | Recently added/updated feed | D | adopted |
| 54 | Performer career timeline | I | adopted |
| 55 | Studio scenes-per-year chart | I | adopted |
| 56 | "Worked with" co-star list | I | adopted |
| 57 | Compare two performers | I | adopted |
| 58 | CSV/JSON export of search results | I | adopted |
| 59 | Per-studio edit templates | I | adopted |
| 60 | Studio-default tag suggestions | I | adopted |
| 61 | URL-paste scraper prefill | I | adopted |
| 62 | Bulk draft endpoint | F | adopted |
| 63 | "Matched by which fingerprint" explanation | I | adopted |
| 64 | Webhook templates for Discord/Slack | G | adopted |
| 65 | Discord bot for the edit queue | I | adopted |
| 66 | Dark and high-contrast themes | I | adopted |
| 67 | Keyboard navigation and ARIA audit | I | adopted |
| 68 | UI i18n | I | adopted |
| 69 | Mobile-responsive edit and vote flow | I | adopted |
| 70 | PWA install | I | adopted |
| 71 | Seed dataset and sample instance | H | adopted — §2.6 notes there is no local data |
| 72 | Resettable API sandbox | I | adopted |
| 73 | Client-facing schema changelog page | F | adopted — §4 constraint 3 makes this necessary |
| 74 | Persisted queries and query-cost limits | F | adopted |
| 75 | Public health/sync status page | H | adopted |
| 76 | Prometheus metrics endpoint | H | adopted |
| 77 | Invite quotas, expiry and tree view | H | adopted |
| 78 | Export my data | H | adopted |
| 79 | Account deletion with edit anonymisation | H | adopted |
| 80 | Optional TOTP or passkey login | H | adopted — **account-level only**; §7.11 W3 puts identity binding in the auth provider |
| 81 | Grouped review for batch tag edits | C | adopted — each edit still voted separately |
| 82 | Scene duration mismatch flag | I | adopted |
| 83 | Reverse-image-search link on covers | I | adopted |
| 84 | Face-centred crop suggestions | I | adopted — builds on migration 95 |
| 85 | Hover cards inside edit diffs | I | adopted |
| 86 | Short stable permalinks | I | adopted |
| 87 | Markdown with live preview in comments | I | adopted |
| 88 | Saved filters on list pages | I | adopted |
| 89 | Tag hierarchy / implied tags | I | adopted |
| 90 | Live alias-conflict warning | B | adopted — §7.24.4 covers quests, not inline warnings |
| 91 | URL normalisation before storing | B | adopted |
| 92 | Link type and site icon auto-detected | I | adopted |
| 93 | Undo toast after withdrawing an edit | I | adopted |
| 94 | Image diff view | A | adopted |
| 95 | Resumable bulk fingerprint submit | I | adopted |
| 96 | "Reason for change" chip | I | adopted |
| 97 | Search by pasted URL | D | adopted |
| 98 | Sort/filter by completion score | D | adopted — the score is already built |
| 99 | Guidelines changelog with banner | G | adopted |
| 100 | "Undo merge" | — | **NOT adopted** — redirect-table surgery; see §7.26.13 |

**Ninety-nine adopted, one not.** #100 is the only item in the owner's list this section
declines, and §7.26.13 gives the reason.

Notes on the three that needed a qualification rather than a plain adoption:

**(a) #4, the "merged into X" banner, is adopted but its data depends on work not in this
list.** Following a redirected ID needs the redirect to resolve to a named target, and the
redirect table's provenance is not something §7.26 changes. The banner is in scope; the
audit story behind it is a prerequisite this section does not itself deliver, and it is named
here so Phase D does not discover that in the middle of building the banner.

**(b) #80 is scoped to account-level TOTP or a passkey.** SPEC §7.11 W3 puts identity binding
in the auth provider, so an instance-level identity control would be exactly the kind of
control keyed on a value the client supplies. Account-level only.

**(c) #49 is display, not new corroboration.** Fingerprint corroboration itself is §7.24's;
this shows the count and adds a report-wrong flow.


Two properties need tests rather than review, and they are the same two §9 already requires:

- **No change here alters `decideEdit` or the vote tally.** A test asserting the function's
  signature and a golden set of outcomes across the whole edit pipeline, so a future phase
  that reaches into it fails loudly.
- **Every adopted item is traceable.** A generated table of the 100 items against their phase,
  their verdict, and the file or test that proves the ones already built — so "adopted" cannot
  quietly become "planned" and then "forgotten".

## 7A. The commons half of the cross-repo alignment

**This section is the part of `ALIGNMENT.md` that belongs to *this* repo.** The
`stash` side wrote the contract in
`~/code-local/worktrees/stashforge/docs/ALIGNMENT.md` §3–§4 and the debt it
accrued in `HANDOFF-SPLIT.md` §4; this is where those rules land on the receiving
end. Written 2026-09-30, `r074-receiving-guard`.

`ALIGNMENT.md` §3 is one sentence and one rule:

> **The commons owns identity. A node owns bytes.** No path, filename,
> hostname, IP address, or account detail crosses from a node to the commons, **in
> either direction, ever.**

**"In either direction" is the whole difficulty, and it is why this half was
missing.** `stash` enforces the **sending** half today, in its exporter's path
guard, with a positive control. A one-sided guard is half a guard: the exporter
can be perfect and the commons can still acquire a path from a peer.

### 7A.1 The one rule, as this repo implements it

| Half | Where | State |
|---|---|---|
| **Sending** — a question carries no content, no path, no address | `internal/service/federation/wire.go` `Question` + `ask.go` `Validate` | **done**, `7704600c` |
| **Receiving** — a `base_url` the box dials is validated | `baseurl.go` `ValidateBaseURL`, called from `service.go` `Create`/`Update` | **built, wired and reachable**, `23da1f6a` + `e2ee78b1` + `8338a797` |
| **Schema** — nothing that can hold an address is unguarded | `internal/service/federation/schema_scan.go` | **built, scanning only** |

**The middle row is now fully closed.** `Factory.Federation()` has a caller: the
GraphQL operator surface (`8338a797`, D2 step 6). `federation_peer_create` and
`federation_peer_update` go through `Service.Create`/`Service.Update`, so both
validate, and an integration test asserts the outcome in operator terms — an
ADMIN cannot register a peer at `169.254.169.254`, and cannot repoint an existing
one there either. 42 mutations killed across four harnesses.

Two residual notes, neither closable in code:

- A caller building its own `queries.New(f.db)` handle from the pool can still
  write `federation_peers` without the guard. That is a property of Go, not of
  this package, and the operator surface is now the intended way in.
- A `CHECK` constraint cannot encode the rule, because Postgres cannot resolve
  DNS in a constraint. The available schema-level backstop is a scheme check.

See §7A.3 and §7A.5.

### 7A.2 The seven address-shaped columns, measured

A word-bounded grep across the whole migrations tree, with the quotes optional,
returns **seven** — not one, and not six. Two of the seven are addresses the box
**dials**, which is the distinction that matters and the one a storage-only search
misses:

| Migration | Column | Direction | Guarded by |
|---|---|---|---|
| `01_initial:33` | `performer_urls.url` | stored, operator-typed | — |
| `01_initial:89` | `studio_urls.url` | stored, operator-typed | — |
| `01_initial:109` | `scene_urls.url` | stored, operator-typed | — |
| `04_image_tables:3` | `images.url` | **served** | — |
| `21_site_urls:5` | `sites.url` | stored, operator-typed | — |
| `84_add_webhooks:27` | `webhook_endpoints.target_url` | **DIALED** | `webhook.ValidateTargetURL` |
| `89_identification_federation:28` | `federation_peers.base_url` | **DIALED** | `ValidateBaseURL` (**unwired**) |

Two measurement errors are recorded because R074's own guard is a source scanner
and would have inherited both:

1. **Substring matching inflates.** `03_misc`'s `director TEXT` matches on `dir`
   ⊂ `director`. A guard written that way demands the commons stop storing a
   person's director, and the tempting response is to weaken the guard.
2. **Requiring the quotes hides the worst case.** `images.url` is written
   **unquoted** (`url VARCHAR NOT NULL`) while every other address column is
   `"url" varchar`. A quoted-name regex passes while the one column the original
   measurement found goes unwatched.

**A guard that matches zero things passes.** Every one of those controls has a
test: `TestScannerDoesNotCountSubstrings` for (1),
`TestPathScannerMatchesUnquotedColumn` for (2), and `TestScannerFindsTheSeven`
for the dial columns specifically.

### 7A.3 R074's three rules, not one rule seven times

`HANDOFF-SPLIT.md` §4 states the guard as three rules because they are **not the
same rule applied seven times**:

1. **A path, hostname or IP must not be *storable*** — not in the `*_urls.url`
   columns, not in `sites.url`.
2. **An address the box *dials*** (`target_url`, `base_url`) must be validated by
   resolve-then-check-every-address, **at write time AND at dial time** — a URL
   that validated on insert can resolve differently later, which
   `84_add_webhooks`' own comment already says.
3. **A *served* URL** (`images.url`) must not become a proxy for one: `file://`,
   `\\host\share`, and a bare `/etc/passwd` are all accepted by a string column,
   and all three are the attack.

**Rule 2's "and at dial time" is not yet satisfied.** `ValidateBaseURL` is a
write-time guard. Nothing re-checks at dial time, so the rebinding window stays
open: a peer row inserted today whose hostname resolves publicly now and privately
in a week will be dialled in a week. **This is the single most important open
item in this section.**

**Rule 3 has a scanner and no runtime guard.** `images.url` is a plain string
column and `IsSuspiciousValue` covers the three attack values, but nothing calls
it on the write path. Related: upstream PR #736 removes `images.url` entirely,
and is declined in `docs/plan/upstream-pr-port.md` partly *because* it changes
this surface.

### 7A.4 The three boundaries from `ALIGNMENT.md` §4, as this repo answers them

- **§4.1 Trust is not access.** `internal/service/elo/weight.go` derives vote
  weight from trust **level** bands (`baseWeightForLevel`) and vanguard status;
  it does not read the access store, and no file under `internal/service/elo`
  references an `AccessRule` at all — verified by search, not assumed.
  `internal/service/trust/accessrules.go` keeps the gate a conjunction and
  reports `Enforced` per rule rather than claiming enforcement it does not have:
  `region` and `device_class` are `Enforced: false` because both are
  client-supplied claims (`ALIGNMENT.md` §4.3), `mfa` is `Enforced: true` only
  when the **auth provider** actually has it configured, and
  `PerEntityRule` — the denylist by tag/studio/performer — is `Enforced: true`.
  Two of the four are enforced here, two are deliberately not, and the file says
  which and why.
- **§4.2 Gravity is an operator control, not a vote.** Recorded here because the
  owner proposed the vote twice and rejected it twice, in both specs, for the
  same reason. A third proposal should find a decision rather than an argument.
- **§4.3 A control keyed on a value the client supplies is not a control.**
  Region and device class are reported unenforced by design, per §7A.4's first
  bullet. The content-plane version of the same rule — peer-supplied filename,
  capability claim and manifest hash are **claims** — is why
  `identification_foreign_candidates` is named for a *remote* value
  (`remote_entity_id`, `remote_entity_name`, `remote_vote_count`) and carries a
  local `query_id` and `peer_id` that no remote value can select.

### 7A.5 What this repo still owes

1. ~~Wire `ValidateBaseURL` at write time~~ — **done, `e2ee78b1`**.
   ~~Make it reachable~~ — **done, `8338a797`**.
2. **Re-validate at dial time.** Rule 2's second half, and the rebinding window
   is the reason the webhook validator exists in the shape it does. **This is now
   the top open item.** It cannot be done in this branch: the dialer
   (`client.go`, D2 step 5's second half) exists only as an **untracked file in
   the shared tree**, owned by the session working on D2. Writing a dial-time
   check here would mean writing a second dialer, so this item belongs with
   whoever lands `client.go` — it should call `ValidateBaseURL` on the way out,
   not only on the way in.
3. **Decide whether the five stored-URL columns need write-time value checks.**
   An owner decision, and it interacts with PR #736.
4. **Stash side:** `HANDOFF-SPLIT.md` §4 still says the receiving half "does not
   exist". It now exists for `base_url` and is unwired. That edit is not made
   here — the stashforge worktree belongs to another profile.

Full session note: `docs/track/HANDOFF-R074.md`.

---

## 8. Defects observed while reading (candidates, not findings)

Recorded because they were seen in passing and would be expensive to rediscover.
None is diagnosed to root cause; none is fixed.

1. **`internal/service/edit/modbot.go` — unsynchronised package-level cache.**
   `var modUserID *uuid.UUID` is lazily populated by `getModBot` with a plain
   `if modUserID == nil` read/write, no mutex, no `sync.Once`. Concurrent first
   use from two goroutines is a data race. Benign in practice (both write the
   same value, and the value is derived from a system user) but it is a real
   race the Go race detector would flag, and a fork that adds concurrency
   around edit application inherits it.

2. **`README.md:183` — stale sqlite3 claim.** See §2.5. One-line fix, and a
   genuinely useful first contribution to the fork.

3. **README/CLAUDE.md role list omits MODERATE, INVITE, MANAGE_INVITES.**
   Eight roles ship; five are documented.

4. **`VoteCount` drift hazard.** `Passing()` (line 1306) reads the stored
   `edit.VoteCount` while `decideEdit` recomputes from `edit_votes`. Two sources
   for the same fact. Worth auditing whether they can disagree, and whether
   `VoteCount` is ever authoritative.

5. **pnpm version drift.** `package.json` pins `packageManager` to
   `pnpm@11.21.0`; host has 12.4.1. Low severity, but codegen and lockfile
   resolution should use the pinned version.

6. **A piped `go build` reports the exit code of the pipe's LAST command, not
   the build's.** A verification harness written as

   ```bash
   go build ./... 2>&1 | tail -20; echo "BUILD_EXIT=$?"
   ```

   prints `BUILD_EXIT=0` on a build that failed, because `$?` is `tail`'s status.
   Measured on this tree: the same build gives `0` via `$?` and `1` via
   `${PIPESTATUS[0]}`. It is easy to mistake for a passing build in a scrollback
   and conclude §2.2 is wrong. Any command here that pipes a build or test into
   a pager must use `${PIPESTATUS[0]}`, or run unpiped.

---

## 9. Verification commands

Every claim in §2 is reproducible from the clone. The two that must be re-run
after the §2.4/§2.6 blockers clear:

```bash
cd ~/code-local/go/stash-box
mkdir -p frontend/build && echo placeholder > frontend/build/index.html

# INTEGRATION suite. The password is not optional: testutil.defaultTestDB is
# `postgres@localhost/stash-box-test?sslmode=disable` with no credentials, and
# falling back to it fails as `SASL auth: password authentication failed for
# user "postgres"` -- a panic in pgDropAll before any test runs, which reads like
# a broken build rather than a missing password. The harness drops all tables and
# re-runs migrations on entry to every package, so ANY package passing is proof
# the newest migration applied; there is no separate migration check to remember.
export POSTGRES_DB='postgres:smoke_pw@127.0.0.1:5434/stash-box-test?sslmode=disable'
make it

# 1. module loads (expected: 41)
mkdir -p frontend/build && echo placeholder > frontend/build/index.html
go list ./... | wc -l

# 2. unit suite green (expected: 7x "ok")
go test $(go list ./... | grep -vE 'internal/image$')

# 3. codegen reproducible (expected: empty output)
go tool sqlc generate && go tool gqlgen generate
git status --porcelain

# 4. integration suite — BLOCKED until OpenEXR 3.5 is installed
POSTGRES_DB="postgres://postgres:<pw>@127.0.0.1:5432/stash-box-test?sslmode=disable" \
  go test -tags=integration -count=1 ./internal/api/

# 5. linter — BLOCKED, golangci-lint not installed
make lint
```

`make it` already passes `-count=1`; `-count=1` is not optional for a fork
where a cached `ok` proves nothing about a changed tree.
