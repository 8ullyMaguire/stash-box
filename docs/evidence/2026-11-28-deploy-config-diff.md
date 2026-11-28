# Deploy config diff and build order (2026-11-28, applied)

Status: **applied 2026-11-28 after owner approval**. Live data was changed only by the approved
22-row alias merge; the config edit and binary install are recorded below with verification output.

## What the deployed config already has

`public_access: true` is already set (verified on the host). `age_gate` and the policy keys below are
absent. An older binary ignores unknown keys, so adding them now would be inert until the new binary
ships — keep this as a diff for the deploy window.

## Keys to add to `~/stash-box-deploy/config/stash-box-config.yml`

```yaml
# Identity: reuse the federation key. Do not invent one from the hostname.
instance_id: <declared-instance-id>   # operator decision; leave absent to publish identity_declared: false

age_gate: interstitial                # interstitial | sign_in | none (browser only; owner said NO to GraphQL gate)
access:
  enabled: true                       # false freezes the current tier
  forced_tier: -1                     # -1 computes; >=0 requires forced_tier_reason
  forced_tier_reason: ""              # e.g. "incident-2026-11-28"
  forced_tier_until: ""               # optional RFC3339; expired pin resumes computed tier
  activity_signal: writes             # writes | api_activity | signups
  window_days: 30
  dwell_days: 7

# Omit this whole block to inherit the compiled defaults. Include it to change the ladder.
access_tiers:
  - name: open
    up_at: 0
    down_at: 0
    anonymous_read: true
    registration: open
    guest_writes: true
    vote_min_level: 0
    edit_min_level: 0
    upload_min_level: 0
    api_key_min_level: 0
    moderation: owner+trusted
    guest_upload_quarantine: true
  - name: accounted
    up_at: 50
    down_at: 40
    anonymous_read: true
    registration: account
    guest_writes: false
    vote_min_level: 1
    edit_min_level: 1
    upload_min_level: 1
    api_key_min_level: 2
    moderation: owner+trusted
    guest_upload_quarantine: true
  - name: trusted
    up_at: 200
    down_at: 180
    anonymous_read: true
    registration: invite
    guest_writes: false
    vote_min_level: 2
    edit_min_level: 2
    upload_min_level: 2
    api_key_min_level: 3
    moderation: jury
    guest_upload_quarantine: false
```

Unknown keys under `access.` are refused at startup with the key named, so do not reintroduce the
old flat `access_tier_*_at` keys.

## Build order (frontend first, then Go)

```bash
cd ~/code-local/go/stash-box/frontend
node node_modules/vite/bin/vite.js build
cd ..
go build -o /tmp/stash-box-new ./cmd/stash-box
/tmp/stash-box-new access explain --config_file ~/stash-box-deploy/config/stash-box-config.yml --mau 250
```

`access explain` opens no database, validates the file without writing it, and is the cheapest
pre-deploy proof that the config loads and the ladder computes. Omitting `access_tiers` is safe:
the compiled ladder is used. Expected lines include `tier_source: computed`, `boundaries: 50/40, 200/180`, and `dry_run_mau: 250` → `candidate_tier: 2 (trusted)`.

## Required before the binary can start

1. Run `scripts/merge-case-variant-aliases.sh "$DSN"` on the host and read the 22-row plan.
2. Get owner approval to apply it, then run it with `--apply`.
3. Confirm `SELECT count(*) FROM (...) HAVING count(*) > 1` is 0.
4. Only then install the binary and restart the user unit.

## Live three-arm probe (after deploy)

```bash
BASE=https://<public-host>
curl -s "$BASE/graphql" -H 'content-type: application/json' \
  -d '{"query":"{ searchPerformers(term:\"a\") { count } }"}'
curl -s "$BASE/graphql" -H 'content-type: application/json' \
  -d '{"query":"{ me { id } }"}'
curl -s "$BASE/dna.json"
```

Expected: first answers with a count (anonymous READ), second is refused (no anonymous identity),
third is JSON with `instance_id`, `identity_declared`, `enforcement` and the full tier list;
`boundaries` lives under `state`. Follow with a real browser walk of `/` to prove the SPA no longer
redirects anonymous visitors to `/login`; a curl walk cannot see that JS-only failure.

## Actual deploy and verification (2026-11-28)

- Backup: `~/stash-box-deploy/backups/pre-deploy-20261128T124314Z.dump`, 5,745,994 bytes, 112
  table-data entries, taken with `/usr/lib/postgresql/18/bin/pg_dump -Fc -Z6`.
- Config backup: `config/stash-box-config.yml.pre-access-20261128`. Added `instance_id`, `age_gate`
  and the `access:` block; `public_access: true` was already present. No secret value was changed.
- Alias merge: `DELETE 22` then `COMMIT`; performers' aliases 61,133 → 61,111 and duplicate groups
  22 → 0.
- Build: frontend Vite build first, then Go 1.27.4 on the host (the host's Go 1.22 cannot parse
  `go.mod`; a cachyos binary links against a newer glibc). Toolchain copied to
  `~/.local/go-1.27.4`, source copied to `~/stash-box-build`; build is dynamic against host glibc.
  Binary `vcs.revision=2f75f0b5ca14f1e3e099ff65fcb0d1ecad1ce150`, containing migration 147.
- `access explain --config_file … --mau 250`: `instance_id: https://stashdb.polarisocial.xyz`,
  `tier_source: computed`, `boundaries: 50/40, 200/180`, `current_tier: 0 (open)`,
  `candidate_tier: 2 (trusted)`, `enforced: anonymous_read, registration`. Config mtime unchanged.
- Service: old binary backed up as `bin/stash-box.pre-access-20261128`, new binary installed by
  atomic rename, `systemctl --user restart stash-box`; `active`, `NRestarts=0`, `ExecMainStatus=0`.
- DB after restart: `schema_migrations` top row `147|f`; no duplicate aliases; `access_tier_state`
  `0|0|2026-11-28`.
- Three-arm curl probe against `https://stashdb.polarisocial.xyz`:
  - `{ searchPerformers(term:"a", per_page:1) { count } }` → HTTP 200, `count: 618`.
  - `{ me { id } }` → `"not authorized"`, `data.me: null`.
  - `/dna.json` → HTTP 200, declared identity, tier `open`, true enforcement `anonymous_read,
    registration`, tiers `open, accounted, trusted`.
- Browser walk in a fresh anonymous session: `/` showed the age interstitial ("Adults only"),
  no password field and no `/login` redirect. Clicking "I am of legal age" rendered
  "Recently added scenes" at `/`; a reload kept the catalogue view (signed HttpOnly cookie survives).
- Full integration suite after the loader fix: `go test -tags=integration -p 1 -count=1 ./...`,
  exit 0, 69 `ok` packages, no FAIL lines.

## Trust floors and guest identities (second deploy, 2026-11-28)

- Backup `~/stash-box-deploy/backups/pre-guest-20261128T133104Z.dump`, 5,747,265 bytes.
- Migration `148_guest_votes` added nullable `edit_votes.guest_id` and its partial unique index;
  top row `148|f`. No user row is created for guests.
- Binary `vcs.revision=3b8c4282` then `89ddc1c8` after the Elo nil-user fix; service restarted,
  active, no unexpected restarts.
- DNA enforcement is now true for `anonymous_read`, `registration`, `guest_writes`,
  `vote_min_level`, `edit_min_level`, `upload_min_level`, `api_key_min_level`; false only for
  `moderation` and `guest_upload_quarantine`.
- Live probe: `POST /guest` returns 204 with a signed HttpOnly `sb_guest` cookie; anonymous
  `searchPerformers` still returns a count; anonymous `me` remains "not authorized";
  `/dna.json` publishes the new flags. A VOTE-gated `eloMatchup` with the guest cookie returns a
  clean "not authorized" after the fix (it panicked before, which the live walk caught).
- Browser walk after the second deploy: age interstitial → confirm → "Recently added scenes",
  no login redirect, no password field.
- Full suite after the Elo fix: exit 0, 69 ok packages, no FAIL.

## GS-2 fold and quarantine (third deploy, 2026-11-28)

- No DB backup needed: no migration was added; migration top row remains `148|f`.
- Backup of the previous binary: `bin/stash-box.pre-fold-20261128`; deployed
  `vcs.revision=d114801813c0117abc576f63ca393a40c7ec82b4`; service active, `NRestarts=0`,
  `ExecMainStatus=0`.
- Guest votes are now held out of `countVotes` until activation re-parents them in the same
  transaction. The fold refuses an unhandled `guest_id` column, credits no trust and is idempotent.
- `/dna.json` enforcement now includes `guest_upload_quarantine`; `moderation` is the only false
  gate, matching GS-5's dismissal.
- Curl: anonymous search `count: 618`; `me` still "not authorized"; `POST /guest` still 204 with a
  signed cookie. Browser: age interstitial → "Recently added scenes", no password field.
- Full suite after the change: exit 0, 69 ok packages, no FAIL. Mutation check removed the
  quarantine guard and the RED test failed as expected.
