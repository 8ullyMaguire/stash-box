# SPEC — full two-source import with source-qualified identity

Status: accepted, implementation in progress (2026-11-28). Supersedes the "no images" and
"image only where records already exist" posture recorded in
`docs/SPEC-no-image-first-frontend.md`: the owner has now explicitly asked for the full
upstream corpus **with all attached images**, from StashDB and FansDB. The no-image-first
*frontend* decision stays: image support is kept, but an entity with no pictures still renders
as a designed monogram tile.

## Problem

The instance has 31,743 performers, 0 scenes, 0 studios, 0 tags and 0 images. Two upstream
stash-box endpoints are reachable with working API keys:

| Source | Endpoint | Performers | Scenes | Studios | Tags | Sites |
|---|---|---:|---:|---:|---:|---:|
| StashDB | `https://stashdb.org/graphql` | 116,846 | 1,134,248 | 15,097 | 2,942 | 113 |
| FansDB | `https://fansdb.cc/graphql` | 18,179 | 104,830 | 395,057 | 1,598 | 175 |

The existing importer can walk these endpoints, but it cannot safely perform this job:

1. It authenticates with a form login and user/password; both endpoints here are API-key
   authenticated (`ApiKey` header, verified with `me { name }`).
2. Every entity is one service-layer create; there is no bulk mutation. That is the right write
   path (fingerprints, aliases, relations and dedupe must go through the service), but it makes
   "all records" a long campaign, not a button.
3. `ImportScenes` is blind-create: a repeated walk duplicates every scene. A repeatable full
   import cannot have that property.
4. Natural-key dedupe is source-agnostic. With two upstreams, the same person/film on both
   sources would collapse into one local row unless identity carries a source namespace.
5. The image path fetches only the FIRST image of only performers. The owner asked for all
   images attached to the imported records.
6. The deployed `sdbimport` binary is stale: the six-hourly timer has been failing since
   2026-11-27 with `no migration found for version 145/148`. The weekly FULL timer last ran
   2026-11-22. Neither can be trusted until the binary is rebuilt.

## Owner decisions (clarify, 2026-11-28)

- **D1 — Repeatability.** Add a source-qualified import identity table first; run a repeatable
  full import. Rejected: blind-create re-runs that duplicate scenes; metadata-only import.
- **D2 — Cross-source identity.** Separate local rows per source, linked by the source-qualified
  identity table. Rejected: one merged row per natural key (first-wins or field-merge), which
  would invent a claim that two registries describe the same person or the same release.
- **D3 — Images.** Import ALL images attached to the records being imported. Rejected: one
  primary image, metadata-only, performers-only.
- **D4 — Scheduling.** Rebuild/install the current binary, mask the weekly FULL timer, and run a
  bounded pilot before the full campaign. Rejected: enabling both timers immediately; manual-only
  forever.

## Measured scale

Image density was sampled with 500 records per entity type on FansDB and, earlier in this
session, 10,099 records per entity type on StashDB. Byte sizes came from real image fetches
(FansDB: 60 images; StashDB: 400 images via range requests).

| Source | Images (est.) | Median | Mean |
|---|---:|---:|---:|
| StashDB | ~1.53M | ~190 GB | ~268 GB |
| FansDB | ~149k | ~31 GB | ~89 GB |
| Combined | ~1.68M | ~221 GB | ~357 GB |

Before filesystem overhead, generated thumbnails and backups. Host free disk was 941 GB. Metadata
is ~1.67M service-level writes; images are ~1.68M HTTP fetches at the instance's configured
per-host interval (currently 2 s). A single-threaded image pass is therefore days, not minutes;
the campaign must be resumable and detached from the shell.

## Goals

- Both endpoints authenticate by API key from `0600` env files; no key in `ps`, flags, logs or repo.
- A source-qualified identity table maps `(source, entity, source_id)` to the local row for tags,
  sites, studios, performers and scenes. A second identical walk creates nothing.
- Each source gets its own local rows. A legacy performer imported before this work is claimed
  only by StashDB (the source it came from), never by FansDB.
- Every image attached to an imported performer, scene or studio is fetched, validated, stored
  through `internal/service/image`, and linked. A re-run skips images already linked.
- The importer accepts a per-source endpoint/key and writes per-source reports and watermarks.
- Per-source incremental timers exist and are enabled only after the pilot; per-source FULL timers
  are installed and masked until the full campaign is complete.
- Rebuilding/installing the binary fixes the stale-migration timer failure.
- The no-image-first frontend remains intact; imported images enhance cards where present.

## Non-goals

- No replica semantics: upstream deletions are not applied locally; local curator edits are not
  overwritten by a background sync unless the existing reconcile already decides to.
- No fingerprints are imported. Upstream fingerprints point at files this instance does not hold.
- No jury/moderator machinery, no per-community policy, no rule DSL.
- No rotation of the StashDB/FansDB API keys as part of this change; both are now in the transcript
  and should be rotated by the owner when convenient. Rotation invalidates sessions/keys, so it is
  not done unilaterally.
- No change to the no-image-first UI's behaviour when an entity has no picture.

## Architecture

### Data model (migration 149)

```sql
CREATE TABLE import_identities (
    source     text        NOT NULL,
    entity     text        NOT NULL,
    source_id  text        NOT NULL,
    local_id   uuid        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (source, entity, source_id)
);
CREATE UNIQUE INDEX import_identities_local_unique
    ON import_identities (source, entity, local_id);
CREATE TABLE import_image_identities (
    source      text        NOT NULL,
    source_url  text        NOT NULL,
    image_id    uuid        NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (source, source_url)
);
```

`source` is the endpoint host, the same value already used for `sync_watermarks`. `entity` is the
importer's own vocabulary: `tag`, `site`, `studio`, `performer`, `scene`.

The unique `(source, entity, local_id)` index stops two upstream ids from binding to one local row
in the same source. It does not prevent the same local row being bound from both sources; the
resolver refuses that explicitly.

### Resolver behaviour

For each source record, in order:

1. Look for an existing identity row. If found, use that local row.
2. If none and `source == stashdb.org` and entity is `performer`, fall back to the existing
   natural-key lookup (`FindExistingPerformers`, already used by `internal/sdbimport`). If exactly
   one local row matches, bind it. This claims the 31,743 legacy rows for the source they actually
   came from. FansDB never takes this fallback.
3. Otherwise create through the destination service, then write the identity row in the same run.

Scenes are now idempotent because the identity row is checked before `Scene().Create`.

### Images

Extend the source queries to request `images { url width height }` on scenes and studios (performers
already do). For each image of each imported entity:

1. Skip if `import_image_identities(source, source_url)` exists and the link row exists.
2. Fetch with the existing `ImageFetcher` (per-host interval, robots, full decode, 10 MB cap).
3. Store with `Factory.Image().Create` using the existing `uploadOf` and `imageTypesFor`.
4. Link with the existing `CreatePerformerImages` / `CreateSceneImages` / `CreateStudioImages`
   copyfrom queries.
5. Write `import_image_identities`.

One refused image is counted and reported; it does not stop the walk. A whole-host robots or
refusal result is cached by `ImageFetcher` as today.

### Auth and configuration

`Client` gains an `apiKey` field and `AuthenticateAPIKey(ctx, url, key)` which calls
`me { name }` with the `ApiKey` header. The CLI keeps form login for old sources and selects API-key
auth when `SDBSRC_API_KEY` is set. `SDBSRC_ENDPOINT` and `SDBSRC_LOGIN` are already per-invocation.
Per-source env files live in `~/stash-box-deploy/config/`:

- `stashdb-sync.env`: `SDBSRC_ENDPOINT`, `SDBSRC_API_KEY`
- `fansdb-sync.env`: `SDBSRC_ENDPOINT`, `SDBSRC_API_KEY`

Both `0600`. The values already saved in `/home/alvaro/.hermes/profiles/coding/.env` are copied
once to the host into those files; the Hermes env file remains the durable source for this session.

### Scheduling

Four units replace the current two:

- `stash-box-sync-stashdb.service/timer` — 6-hourly incremental, `OnCalendar=*:0/18` with
  `RandomizedDelaySec=10min`, `Persistent=true`.
- `stash-box-sync-fansdb.service/timer` — same cadence, offset `*:12/18`.
- `stash-box-sync-stashdb-full.service/timer` — weekly, masked until the full campaign finishes.
- `stash-box-sync-fansdb-full.service/timer` — weekly, masked until the full campaign finishes.

All four call one script (`scripts/sync-thinkcentre.sh`) with a `--source <name>` argument so the
scheduled and manual paths cannot drift. The old `stash-box-sync{,-full}` units are stopped,
disabled and removed from the deploy after the new ones are verified.

## Success criteria

- `go build ./...` clean; full integration suite exit 0.
- Migration 149 applies to a fresh test database and to the live database after backup.
- Pilot on each source: bounded limits (20 performers, 20 scenes, 20 studios, all tags/sites),
  images on. Verified: identity rows equal created rows; image rows and link rows match; a second
  identical pilot run creates 0 new rows, 0 new images and 0 new fetches; one served image returns
  bytes whose checksum matches the row.
- Rebuilt `sdbimport` reports its embedded revision and starts without the 145/148 migration error.
- Both incremental timers show a NEXT elapse and a forced run writes a status artefact.
- Full timers are masked; full campaign is launched as a detached, resumable process with a JSON
  report and a log.
- Live counts after each phase are recorded in `docs/evidence/`.

## Risks

- The service-layer create path may be the bottleneck at 1.67M records. The pilot measures it;
  if it is slower than ~50 ms/record the full campaign is measured in days and is reported as such.
- FansDB studios (395,057) are mostly tag-like entities in the source; importing them as local
  studios is what the endpoint says they are, but the destination's studio pages may look sparse.
- Upstream image hosts may refuse a burst. The fetcher's per-host interval and refusal cache are
  the guard; raising concurrency is not the answer.
- API keys appeared in chat. They must be rotated by the owner when convenient; that rotation
  invalidates the saved env values.
