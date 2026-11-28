# PLAN — full two-source import with source-qualified identity

Companion to `docs/SPEC-full-two-source-import.md`. Order is forced: identity must exist before a
repeatable full write, API-key auth must work before any walk, and the pilot must pass before the
full campaign. This plan is living: if a step's command reveals a different symbol or number, fix
the plan in the same commit that fixes the code.

## Step 0 — record the decision (DONE before code)

Command:

```bash
cd /home/alvaro/code-local/go/stash-box
git add docs/SPEC-full-two-source-import.md docs/SPEC.md docs/plan/full-two-source-import.md
git commit -m "docs: spec and plan for full two-source import"
```

Expected: one commit, tree clean.

## Step 1 — migration 149 and read/write queries

Files:

- NEW `internal/database/migrations/postgres/149_import_identities.up.sql`
- NEW `internal/database/migrations/postgres/149_import_identities.down.sql`
- NEW `internal/queries/sql/import_identity.sql`
- REGENERATED `internal/queries/import_identity.sql.go`, `internal/queries/models.go`,
  `internal/queries/querier.go`, and the generated copyfrom file if new `:copyfrom` queries are added.

Migration body (exact):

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
COMMENT ON TABLE import_identities IS
    'Maps a source-qualified upstream id to the local row created for it by sdbimport.';
COMMENT ON TABLE import_image_identities IS
    'Maps a source-qualified upstream image URL to the local image row stored for it.';
```

Down migration drops both tables. Add one `:one` query and one `:exec` query per table:

```sql
-- name: FindImportIdentity :one
SELECT local_id FROM import_identities
WHERE source = $1 AND entity = $2 AND source_id = $3;

-- name: InsertImportIdentity :exec
INSERT INTO import_identities (source, entity, source_id, local_id)
VALUES ($1, $2, $3, $4)
ON CONFLICT (source, entity, source_id) DO NOTHING;

-- name: FindImageIdentity :one
SELECT image_id FROM import_image_identities
WHERE source = $1 AND source_url = $2;

-- name: InsertImageIdentity :exec
INSERT INTO import_image_identities (source, source_url, image_id)
VALUES ($1, $2, $3)
ON CONFLICT (source, source_url) DO NOTHING;
```

Verification:

```bash
bash scripts/gen-sqlc-schema-list.sh && sqlc generate
go build ./...
```

Expected: no errors; `grep -n "FindImportIdentity" internal/queries/import_identity.sql.go` prints the generated method. The migration list's last line is `149_import_identities.up.sql`.

## Step 2 — API-key auth (RED → GREEN)

Files:

- EDIT `internal/sdbimport/client.go`: add `apiKey string` to `Client`; add
  `AuthenticateAPIKey(ctx, key)` which issues `query { me { name } }` with header `ApiKey: <key>`
  through the existing `Query` path. Do not add a flag. Do not log the key.
- EDIT `cmd/sdbimport/main.go`: read `SDBSRC_API_KEY`; if set, call
  `client.AuthenticateAPIKey(ctx, key)` and skip form login; keep the existing
  `SDBSRC_USER`/`SDBSRC_PASS` branch as a fallback. Print only `authenticated to <host> as <name>`.

RED test first — NEW `internal/sdbimport/client_apikey_test.go`:

```go
func TestAuthenticateAPIKeySendsHeaderAndVerifiesIdentity(t *testing.T) {
    // httptest server asserts r.Header.Get("ApiKey") == testKey,
    // answers `{"data":{"me":{"name":"RelicBeckwelf"}}}` and fails the test on a missing header.
    // A second case answers `{"errors":[{"message":"not authorized"}]}` and must return an error.
}
```

Run `go test ./internal/sdbimport -run TestAuthenticateAPIKey` — expected RED:
`undefined: AuthenticateAPIKey`. Then implement; expected `ok`.

Live probe after implementation but before any write:

```bash
set -a; . /home/alvaro/.hermes/profiles/coding/.env; set +a
python3 /home/alvaro/.hermes/profiles/coding/cache/scratch/probe_upstreams.py
```

Expected: both endpoints HTTP 200, `me.name` `RelicBeckwelf` and `cyb3rn3xus`.

## Step 3 — identity resolver (RED → GREEN)

Files:

- NEW `internal/sdbimport/identity.go` with a new `IdentityStore` wrapping `*queries.Queries`.
  Methods: `Find(ctx, source, entity, sourceID) (uuid.UUID, bool, error)`,
  `Bind(ctx, source, entity, sourceID, localID) error`.
- EDIT `internal/sdbimport/importer.go`: add `Source string` and `Identity *IdentityStore` fields;
  set `Source` from the endpoint host in `NewImporter`/main.
- EDIT each `Import*` in `internal/sdbimport/entities.go` to consult the identity before creating:
  `Find` → use bound row; `Find` miss + StashDB-performer legacy fallback → bind; otherwise create
  and `Bind`. Scene identity is the one that matters most: no `Scene().Create` without a prior
  `Find` miss.

RED test — NEW `internal/sdbimport/identity_integration_test.go` (uses the existing integration
harness that provides a real Postgres and runs migrations):

1. `Bind("stashdb.org","scene",srcID,localID)`, then `Find` returns that id.
2. `Bind` the same pair twice → no error, one row.
3. `Find("fansdb.cc","scene",srcID,...)` → not found (source namespace).
4. Two `Bind` calls with different `source_id` but the same `local_id` in one source → the unique
   index refuses the second.

Run with the same DB harness used by `watermark_store_integration_test.go`; expected RED before the
table exists, GREEN after sqlc regeneration.

## Step 4 — all images attached to imported records

Files:

- EDIT `internal/sdbimport/queries.go`: add `images { url width height }` to `sceneQuery` and
  `studioQuery`; add `Images []SourceImage` to the `Scene` and `Studio` structs.
- EDIT `internal/sdbimport/runner.go`: replace `syncImagesFor` (currently first image only,
  performers only) with a generic `syncImagesForEntity(ctx, source, entity, sourceID, localID, images, er)`
  that loops EVERY image, checks `FindImageIdentity`, fetches, creates through
  `Factory.Image().Create`, links using the existing `CreatePerformerImages` /
  `CreateSceneImages` / `CreateStudioImages` copyfrom queries, then `InsertImageIdentity`.
- EDIT `internal/sdbimport/importer.go` / `entities.go`: call the same helper from the import path,
  not only the sync path, so a first-time full import stores images too.

Verification unit tests in `internal/sdbimport/images_test.go`:

- A record with three images produces three fetch/link calls, not one.
- A URL already in `import_image_identities` produces zero fetches.
- A refused image increments `ImagesRefused` and the loop continues to the next image.

Then a live pilot (Step 6) is the only proof that the remote field list accepts the extended queries.

## Step 5 — rebuild/install current binary and per-source units

Files:

- EDIT `scripts/sync-thinkcentre.sh`: add `--source stashdb|fansdb`, source the matching
  `~/stash-box-deploy/config/<source>-sync.env`, pass `-source` to `sdbimport` (new flag or derive
  from `SDBSRC_ENDPOINT`, whichever is already available), and write status JSON to
  `import-logs/<source>-*.json`.
- NEW `deploy/stash-box-sync-{stashdb,fansdb}.{service,timer}` and
  `deploy/stash-box-sync-{stashdb,fansdb}-full.{service,timer}`.
- EDIT `deploy/` install section used by the deploy script to install the four new units.

Build on the host from the real checkout (never from the stale `~/stash-box-build-merge`):

```bash
ssh thinkcentre 'set -e; cd ~/stash-box-build-ui; GOTOOLCHAIN=auto go build -trimpath -o ~/stash-box-deploy/bin/sdbimport.new ./cmd/sdbimport; go version -m ~/stash-box-deploy/bin/sdbimport.new | grep -E "vcs.revision|vcs.modified"'
```

Expected: `vcs.modified=false` and a revision at or after this work's commit. Install to
`~/stash-box-deploy/bin/sdbimport`, preserving the old binary as
`bin/sdbimport.pre-twosource-<shortsha>`.

Mask the full timers before anything else:

```bash
ssh thinkcentre 'systemctl --user mask stash-box-sync-stashdb-full.timer stash-box-sync-fansdb-full.timer; systemctl --user stop stash-box-sync.service stash-box-sync-full.service; systemctl --user disable stash-box-sync.service stash-box-sync-full.service'
```

Expected: `systemctl --user is-enabled ...` reports `masked` for the full timers.

## Step 6 — bounded pilot on both sources

Before the pilot: backup the live DB.

```bash
scp /home/alvaro/.hermes/profiles/coding/cache/scratch/pg_backup_stashbox.py thinkcentre:~/
ssh thinkcentre 'python3 ~/pg_backup_stashbox.py'
```

Expected: a dump under `~/stash-box-deploy/backups/pre-twosource-pilot-*.dump` with a non-zero
byte count.

Run each pilot detached, with images on and bounded limits:

```bash
ssh thinkcentre 'setsid nohup ~/stash-box-deploy/scripts/sync-thinkcentre.sh --source stashdb --full --images --limit-performer 20 --limit-scene 20 > ~/stash-box-deploy/import-logs/pilot-stashdb.log 2>&1 < /dev/null &'
# repeat for fansdb with its own log
```

Poll the logs/counts; do not sleep in the foreground for hours. Verify after each:

```bash
ssh thinkcentre 'docker exec stashbox-pg psql -U stashbox -d "stash-box" -tAc "
select (select count(*) from import_identities where source='"'"'stashdb.org'"'"'),
       (select count(*) from import_identities where source='"'"'fansdb.cc'"'"'),
       (select count(*) from import_image_identities where source='"'"'stashdb.org'"'"'),
       (select count(*) from import_image_identities where source='"'"'fansdb.cc'"'"')"'
```

A second identical pilot must report `created 0`, `images stored 0`, `fetched 0` and leave all four
counts unchanged. That is the convergence gate; if it fails, no full campaign starts.

Serve one imported image through the running instance and compare bytes to the row's checksum:

```bash
ssh thinkcentre 'curl -s -o /tmp/probe.img -w "%{http_code} %{size_download}\n" https://stashdb.polarisocial.xyz/images/<id>; md5sum /tmp/probe.img'
```

## Step 7 — full campaign and recurring jobs

After the pilot's convergence gate passes:

1. Unmask the per-source FULL timers only for the campaign launch (or run the same script detached
   with `--full --images` and leave them masked; the detached run is preferred so the weekly timer
   cannot restart a finished campaign).
2. Enable the two incremental timers:
   `systemctl --user enable --now stash-box-sync-stashdb.timer stash-box-sync-fansdb.timer`.
3. Verify `list-timers` shows a NEXT for both, force one run of each with
   `systemctl --user start <unit>.service`, and read the status artefact's freshness.
4. Record per-source counts, elapsed time, failures and the measured per-record cost in
   `docs/evidence/2026-11-28-full-two-source-import.md`.

Completion gate: two consecutive incremental runs report `created 0` for both sources; the full
walk's JSON report has zero unresolved failures; the frontend still renders no-image entities as
monogram tiles.

## Deferred / not in this plan

- Rotating the two API keys (owner action).
- Parallel image workers. The first full run measures per-image cost; adding workers is a decision
  after that measurement, not a default.
- Importing upstream fingerprints.
