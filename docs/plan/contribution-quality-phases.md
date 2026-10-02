# Plan — Contribution quality and discovery ergonomics (SPEC §7.26)

Spec: `docs/SPEC.md` §7.26 · Written: 2026-10-02
Status: specified, not started — phases A-J

**This plan exists because SPEC §0 requires it.** §7.25 dispositioned the owner's ranked
list of 100 items in its intake review and adopted none of them. Dispositioning is not
adoption: a feature needs a spec section to be in scope, so all 100 were out of scope. §7.26
adopts 99 of them, and this plan is the `docs/plan/` row that makes them buildable.

**One item is declined: #100 "undo merge".** It needs redirect-table surgery and an audited
inverse of a decision the spec treats as final. SPEC §7.26.13 gives the reason; §7.26.16 is
the full 100-row ledger with a phase and a verdict for each.

## The constraint that shapes every phase

SPEC §3.3: **`decideEdit` is shared with upstream and must not diverge.** No phase in this
plan may change it, or the vote tally with it. That is why #35 (request changes), #36 (vote
reminders) and #81 (grouped review) are written as comments and notifications rather than as
new voting mechanics — not as a stylistic preference, but because the alternative is a fork.

**Gate P0, run before every phase:** `decideEdit`'s signature and a golden set of outcomes
across the edit pipeline must be unchanged. A phase that reaches into it fails loudly here.

## Migration numbering: 112 upward

`111_instance_theme` is §7.25's. Most phases need **no migration at all** — they are read
paths, UI, and queries over tables that already exist. The exceptions are named per phase, and
each takes the next free number at the time it is built rather than reserving a block.

## Phase A — diff legibility and stale-edit safety (#11, #40, #41, #94)

**STATUS: COMPLETE** (commits `4e2dc025`, `7e8eea78`, `6a5efc65`). All four items built
and reachable from GraphQL as `Edit.diff`, `Edit.stale`, `Edit.rebase`, `Edit.image_diff`.
No migration, as predicted.

**First, because a stale pending edit is the failure that loses an author's work silently.**
Every later phase here adds more concurrent editors, which makes it more likely.

- **Plain-language diff summary** at the top of every edit: which fields changed and in which
  direction. Read from the existing edit diff, not recomputed.
- **Three-way view** for a pending edit that has gone stale — original, proposed, current.
  The failure this prevents is an edit that is *correct about a value that has since changed*.
- **Auto-rebase**, and this is the one with a governance edge: an auto-rebase is a
  **proposal**, never an automatic application. Any overlap between the rebased edit's fields
  and another applied change falls back to the three-way view. An auto-merge that resolves a
  conflict silently is worse than no auto-rebase.
- **Image before/after diff**, reading the existing image history.

No migration. Verification: a test that a stale edit's three-way view shows all three values,
and that a non-overlapping edit rebases while an overlapping one does not.

**Both stated verifications exist** in `internal/service/edit/editdiff_test.go`:
`TestAnEditWhoseFieldMovedSinceIsStale` asserts all three values (original / proposed / current),
`TestANonOverlappingStaleEditMayBeRebased` and `TestAnEditOverlappingAnAppliedChangeIsNotRebased`
cover the two rebase cases. A mutation that redefines staleness on the proposal instead of the base
turns 3 tests red, so the distinction is guarded rather than merely documented.

**TWO THINGS THAT ARE NOT WHAT THE NAMES SUGGEST, and cost real time to establish:**

- **The image diff is a MEMBERSHIP diff, not a picture diff.** The item asks to read "the existing
  image history". There is none of replacements: `images` has no versioning column, and
  `image_audit` records only `CATEGORIZE`/`ORGANIZE` — its action CHECK constraint admits exactly
  two values and its only writer is `internal/service/image/service.go:618`. Adding real history
  would mean a migration that starts recording today, so the feature would work only for edits made
  after the deploy. What is built instead reports which image ids enter and leave, and whether that
  plan still holds. The schema says this in three places rather than letting the name imply
  otherwise.
- **Relationship staleness is implemented ONLY for image sets.** The scalar pass skips
  `added_*`/`removed_*` because there is no "current added_urls" to compare — but an image SET's
  current value genuinely exists (the entity has image ids now), which is the one relationship where
  the three-way comparison is well defined. So `internal/api/edit_live_adapters.go`'s
  `isEntityStateField` excludes the rest by name, with the reason, and
  `TestRelationshipFieldsAreNotClaimed` holds the line so the gap stays visible.

**The hard part was not the diff; it was the third side.** A pending edit stores `old_data` (what
the author saw) and `new_data` (their proposal). Comparing the live entity requires speaking the
PAYLOAD's field names, and the models do not: `Performer.BirthDate` marshals as `birth_date`,
`Studio.ParentStudioID` as `parent_studio_id`, `Tag.CategoryID` has no tag at all. Marshalling a live
entity directly makes every field look moved, so every pending edit reports itself stale — and it
looks plausible while doing it. `TestEveryPayloadScalarHasAnAdapter` derives the field list by
reflection so a new scalar cannot be added without an adapter line; it found `code` missing on
`SceneEdit` on its first run.

## Phase B — form ergonomics and duplicate prevention (#1, #2, #8, #16, #17, #18, #25, #90, #91)

The cluster is one problem: an author spends effort on an edit that decides nothing, or loses
the effort entirely.

- **Pre-submit duplicate check** — same title + studio + date, or a shared URL.
- **"N pending edits" banner** on the entity page *and* inside the form.
- **Local autosave**, **remaining update quota**, **field help with examples**, **partial-date
  input with consistent validation**, **live alias-conflict warning** (#90 — §7.24.4 covers
  quests, not inline warnings), **URL normalisation before storing** (strip tracking params,
  http → https), **inline creation of a missing performer/studio/tag**.

Partial-date input may need a migration: "year, or year-month, with consistent validation" is
a data-shape question, and if the existing column cannot hold a partial date the honest
answer is a separate precision column rather than a sentinel value. **Measure before
assuming** — check whether the existing date columns already carry a precision.

No migration unless the partial-date measurement demands one.

## Phase C — queue, deciding, and the no-tally rules (#3, #9, #10, #35, #36, #81)

- **Canned rejection reasons, with a required comment on reject or close.** The required
  comment matters more than the canned list: the comment is what the author reads.
- **Vote queue** sorted by "closing soonest" and "one vote from passing" — both are the edits
  a moderator can still act on. **Keyboard shortcuts** in that queue.
- **Request changes** as a comment ping. **Vote reminders** as notifications. **Grouped review
  for batch tag edits**, each still voted on separately.

No migration, and **no change to `decideEdit`** — that is Gate P0's whole point.

## Phase D — search ergonomics and identifier search (#4, #5, #6, #7, #24, #53, #97, #98)

- **Which alias matched**, plus disambiguation by birth year and country. Without it a user
  searching a common name cannot tell two results apart and concludes search is broken.
- **Typo tolerance**: the trigram indexes exist (migrations 22, 75) and BM25 backs search, so
  this makes an existing asset reachable rather than adding indexing. **Measure which engine
  answers first** — §7.25.0 established BM25 backs four entity types, and a trigram index
  nothing queries is a §7.25.0-style dead asset.
- **Identifier search**: a pasted fingerprint hash or URL finds the entity, reusing existing
  tables.
- **Merge preview**, **recently added/updated feed**, **sort and filter by completion score**
  (the score is already built — this surfaces a computed value).

#4's data dependency: the redirect must resolve to a named target, and the redirect table's
provenance is not something this plan delivers. **Named in SPEC §7.26.16 note (a)** so this
phase does not discover it mid-build.

No migration.

## Phase E — history, provenance, and moderator tools (#38, #39, #42, #43, #44, #45, #46)

- **Entity history timeline** with per-field "who set this value". **Restore this version as a
  new edit** — never an in-place write, because the alternative rewrites the archive's own
  provenance.
- **Moderator user-history side panel**, **per-user edit-creation rate limit**, **spam-domain
  blocklist**, **CSV export of `mod_audit`** (an audit log that cannot leave the database is
  not an audit log), **single-edit revert as a new edit** (bulk rollback stays §7.24.7's).

Likely one migration: per-field provenance and a blocklist table do not exist. **Rate limiting
belongs in the existing trust/limiting layer**, not a new mechanism — measure where the other
per-user limits live before adding one.

## Phase F — sync and the client contract (#22, #23, #62, #73, #74)

- **`updated_since` filters** and a **batch report** (matched/unmatched/ambiguous), both
  additive, both aimed at Stash clients. The entity `Changelog(since, afterID)` keyset cursors
  already exist and are the thing to build on.
- **Bulk draft endpoint** so Stash submits unmatched files as drafts.
- **Client-facing schema changelog page** — §4 constraint 3 makes the schema a public
  compatibility surface, and a client author needs to know what changed without reading git.
- **Persisted queries and query-cost limits**, so one client's heavy query cannot degrade the
  instance for everyone.

No migration; all additive queries.

## Phase G — ecosystem and community (#19, #20, #21, #37, #50, #51, #64, #99)

**Follow** a performer/studio/tag · **RSS/Atom feeds** · **@mentions** with notifications ·
**webhook templates** for Discord and Slack (the webhook infrastructure is already built and
wired) · **public contributor profile** · **"my contributions" with acceptance rate** ·
**guidelines changelog with a banner**, so nobody is judged by a rule they never saw.

Follows and mentions need a subscription table — likely one migration. **Feeds can reuse the
webhook delivery machinery** already in `internal/service/webhook`.

## Phase H — operations (#30, #31, #32, #33, #34, #71, #75, #76, #77, #78, #79, #80)

Docker Compose with the required extensions · **`doctor` preflight** · **startup config
validation** · **announcement banner** · **maintenance/read-only toggle** · **seed dataset**
(§2.6 notes there is no local data, so onboarding a contributor means inventing one) ·
**health/sync status page** · **Prometheus metrics** · **invite quotas and expiry** ·
**export my data** · **account deletion with edit anonymisation** · **optional TOTP or
passkey, account-level only** (§7.11 W3 puts identity binding in the auth provider; an
instance-level identity control would be exactly the control keyed on a client-supplied value
this spec forbids).

The three extension-dependent items (#30, #31, #71) must check what extensions this host
actually has before writing them — `pg_trgm`, `unaccent` and `pg_search` are known;
**measure rather than assume**.

## Phase I — UI, a11y, i18n, PWA, pickers, charts (37 items)

The largest phase and the least structurally risky: pickers, uploads, charts, theming, a11y,
i18n, PWA, permalinks, hover cards, markdown preview, saved filters, tag hierarchy.

Two of them are worth pulling forward because they have a correctness edge rather than a UI
edge: **#91 URL normalisation** (already in B) and **#29 duplicate-image detection at upload**
(a duplicate image wastes storage and hides a data problem). Everything else can ship in
whatever order a designer and a reviewer agree on.

**i18n (#68) is the one with a real architectural decision** — it determines whether string
extraction happens now or retrofits badly later. Worth deciding explicitly at the start of
this phase rather than discovering the cost in phase I's last week.

## Phase J — upstream-adjacent defects (#12, #13, #14)

Last, despite being the cheapest, because they are not discovery work.

- **#12 `go:embed` degrading gracefully** so a clean clone loads (§2.2). The
  `frontend/build/` placeholder currently fails at module load; the fix moves that to a
  build that succeeds and warns.
- **#13 README** — the false sqlite claim, the role list, the pnpm pin (§8.2/§8.3/§8.5).
- **#14 permission matrix generated from the role enum**, so it cannot drift from the enum.
  There is precedent for a generated-from-source doc in this repo (`completion_weight_parity`
  asserts Go vocabulary against a migration CHECK) — follow it.

## Definition of done — per phase, not per project

Every gate names a test or a command. A phase with no gate is a wish.

- **Gate P0 (every phase):** `decideEdit` signature and golden outcomes unchanged.
- **Per phase:** `go build ./... && go vet ./... && gofmt -l internal/ cmd/` silent ·
  `go test $(go list ./... | grep -vE 'internal/image$')` all ok ·
  `go run github.com/99designs/gqlgen generate && go run github.com/sqlc-dev/sqlc/cmd/sqlc generate`
  with `git status --porcelain` empty ·
  `go test -tags=integration -count=1 -p 1 ./...` all ok ·
  `python3 docs/goal-check.py` ALL CLAUSES PASS.
- **Gate P-lint:** `golangci-lint run` clean.
- **Phase A additionally:** a stale edit's three-way view shows all three values; a
  non-overlapping edit rebases and an overlapping one does not.
- **Phase J additionally:** a clean clone builds without the `frontend/build/` placeholder,
  asserted by a test that does not depend on a working clone existing.

## SPEC §9's gates, unchanged and still binding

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

- **A `grep` hit count is not a feature.** Seven items in this list look implemented and are
  not: #45 is `image.RevertCategorization`, #57 is `strings.Compare`, #40 is `assign.StringPtr`'s
  three-way logic, #6's trigram indexes exist but BM25 answers search. Full table in §7.26.0.
- **Adopting a GraphQL union is not additive.** §7.25's first attempt passed build, vet,
  gofmt, codegen and the entire unit suite, and broke every existing client. Only the
  integration suite caught it. Add fields; never widen an existing one.
- **The theme is a new table and it exists** (migration 111). Phases B–F have a theme to rank
  against, which is why §7.26 can say "sort by relevance" and mean it.
- **`users.id` is a UUID** and `REAL` is float4. Both were wrong on the first attempt at
  migration 111 and only running the migrator caught them.
- **`stash-box-test` has no schema** until `internal/database.Initialize` runs it. Applying a
  migration by hand proves nothing and the errors look like real failures.
- **Test time-dependent policy by holding time still**, not by stepping forward. Every failed
  attempt at §7.25's rate-limit test came from advancing the clock past the window under test.