# Intake review — discovery, theme, and the 100-item list

**Date:** 2026-10-02 · **Source:** owner-supplied draft (SPEC v0.4 rewrite + a ranked list
of 100 ideas) · **Outcome:** §7.25 adopted with adaptations; the 100 dispositioned below.

A draft is an input, not a contract. What changed between the draft and the spec is listed in
§3, because the adaptations are the auditable delta and the next intake needs to know what
was bent.

## 1. What was measured before any verdict

The draft says so itself: *"I wrote this from the document, not the tree."* Three of its
open questions are answered by measurement, and two of the answers invalidate parts of it.

| Draft's assumption | Measured 2026-10-02 | File |
|---|---|---|
| "**verify** which engine backs current search" | ParadeDB BM25 backs performer, scene, studio, tag. Site is plain SQL. | `internal/queries/sql/{performer,scene,studio,tag,site}.sql` |
| "no vector extension was measured" | none needed — taste is sparse keyed weights, not an embedding | `internal/service/elo/taste.go` |
| "gravity is a vector over tags, studios, eras" | a **four-factor product**: peer, personal, instance, trust | `internal/service/elo/gravity.go` |
| "Elo on every entity" | `AllEntityTypes` has 7 types; votes work per type | `internal/service/elo/models.go` |
| "trending / recommended-for-you" | 38 code mentions, **no top-level GraphQL query** | `graphql/schema/schema.graphql` |
| theme / finder / vanguard tuning | `theme` = **0 hits** in migrations, code, schema | — |

## 2. The two gaps that are real, and are smaller than the draft implies

**"Every entity, not just scenes" is a one-line type error, not a plumbing project.**
`EloMatchup.left` and `.right` are `Performer!` while `EloEntityType` has seven values, so
the enum promises seven entities and the type system can express one. A scene matchup is
*unrepresentable*. Widening the two fields to a union is the whole fix.

**There is no recommendation surface at all.** Gravity is a pure function, taste is stored
keys, Glicko ratings exist — and nothing joins them into an answer a user can read.

## 3. Adopted, with the adaptations made

| Draft | Spec | Adaptation and why |
|---|---|---|
| §7.1 five surfaces on every entity | §7.25.1 | Kept. Gated by the `EloSubject` union so "every entity" is representable. |
| §7.2 unified search | §7.25.2 | **Split.** Search already works; only the neutrality rule is new, and it is now a named test. |
| §7.3 product of four factors | §7.25.3 | **Amended to a normalised sum.** A product is zero if any factor is zero, and a new user always has a zero personal factor — so the draft's own cold-start section would have been unreachable. The product stays for callers wanting a hard AND. |
| §7.4 taste fingerprints, local | §7.25.8 | Kept unchanged. Already right. |
| §7.5 theme + vanguard delegation | §7.25.4, §7.25.5 | Kept, **and it reverses v0.3 §7.20** — recorded, not deleted. All seven guards kept. |
| §7.6 gravity slider, consent | §7.25.6 | Kept. Default mid-way, never at the cap. |
| §7.7 instance finder | §7.25.7 | Kept. "Profiles are signed and computed" is the load-bearing rule and survives. |
| §7.8 contribution quality | not adopted | See §4. Dispositioned, deferred. |
| §7.15 roadmap | §7.25 | Reordered; the plan sequences 6 steps, not 9 phases. |

## 4. The 100 ideas, dispositioned

Recorded so a later session does not re-derive them. Grouped by verdict, with the numbers
from the draft preserved so they can be checked against it.

**Already built, or specified in §7.24 — not adopted again:** the edit and voting machinery,
data-lint quests, the fingerprint demand board, fingerprints and corroboration, bounty
pricing assistance, completion scores and the verifier, webhook events, review-queue
bounties. These are §7.24's and phase-3a's; adopting them again would duplicate migrations.

**Genuinely missing, cheap, deferred to a later phase (not in §7.25):**
#1 pre-submit duplicate check · #2 pending-edits banner · #3 canned rejection reasons ·
#6 typo-tolerant search · #7 fingerprint-hash search · #8 local autosave · #9 vote-queue
sorting · #10 keyboard voting · #11 plain-language diff summary · #15 OpenGraph cards ·
#16 remaining-quota display · #20 follow entities · #21 RSS/Atom · #22 batch report ·
#23 `updated_since` · #25 inline entity creation · #26 tag picker with counts · #27 performer
picker with thumbnails · #30 Docker Compose · #31 `doctor` preflight · #32 startup config
validation · #33 announcement banner · #34 maintenance mode · #35 request-changes ping ·
#36 vote reminders · #37 @mentions · #38 per-field history · #39 restore-as-new-edit ·
#40 three-way view · #41 auto-rebase · #42 spam-domain blocklist · #43 moderator history
panel · #44 per-user edit rate limit · #46 CSV export of `mod_audit` · #47 API-key UI ·
#49 fingerprint corroboration display · #50 contributor profile · #51 my-contributions page ·
#52 random entity · #53 recently-added feed · #54 career timeline · #55 scenes-per-year ·
#56 worked-with list · #57 compare two performers · #58 CSV/JSON export of results ·
#59 per-studio edit templates · #60 studio-default tags · #61 URL-paste prefill ·
#62 bulk draft endpoint · #63 fingerprint-match explanation · #64 webhook templates ·
#65 Discord bot · #66 dark and high-contrast themes · #67 keyboard nav and ARIA ·
#68 i18n · #69 mobile-responsive vote flow · #70 PWA · #71 seed dataset · #72 sandbox ·
#73 schema changelog · #74 persisted queries · #75 health/status page · #76 Prometheus ·
#77 invite quotas · #78 export my data · #79 account deletion · #81 grouped review · #82
duration-mismatch flag · #83 reverse-image search · #84 face-centred crops · #85 hover cards ·
#86 short permalinks · #87 markdown preview · #88 saved filters · #89 tag hierarchy ·
#90 live alias-conflict warning · #91 URL normalisation · #92 link-type auto-detect ·
#93 undo toast · #94 image diff · #95 resumable bulk submit · #96 reason-for-change chip ·
#97 search by URL · #98 sort by completion score · #99 guidelines changelog

**Rejected with reasons, which are the load-bearing part:**

- **#100 undo-merge.** Needs redirect-table surgery and an audited inverse of a decision the
  spec treats as final. Not until the redirect table has its own reconciliation story.
- **Real-money bounties** (draft §7.12). Rejected in §7.19; unchanged.
- **Anything keyed on client-supplied region or device** (draft §7.11, W2/W4). Rejected in
  §7.11: *a control keyed on a value the client supplies is not a control.*
- **Bulk rollback as a contribution-quality feature.** Not rejected — phase-3a §7.24.7 owns
  it. Recorded here so it is not adopted twice.
- **A vector/embedding store for similarity** (draft open decision 2). Closed by
  measurement: the sparse taste keys already in `elo.taste` are the representation, and
  adding pgvector would be a dependency with no measured benefit.
- **#12 graceful `go:embed` and #13 README/role/pnpm fixes.** Close enough to upstream bug
  fixes to skip the plan row, and genuinely unfixed — but they are defects, not features, so
  they belong with the other §8 defects rather than in a discovery phase.

**Not decided here:** the default value and operator bound for `G_max` (draft open decision
3) is an operator-policy question with product consequences, and it is left to the operator
rather than picked here. The default is mid-way and the cap is 0.5, both written as the
starting values, not as findings.