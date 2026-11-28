# Deploy config diff and build order (prepared 2026-11-28, NOT applied)

Status: **blocked**. The owner chose to leave the 22 case-variant performer aliases untouched, so
migration 147 will abort and a new binary cannot start. Do not paste this into the live config yet.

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
third is JSON with `instance_id`, `identity_declared`, `enforcement`, `boundaries` and the full tier
list. Follow with a real browser walk of `/` to prove the SPA no longer redirects anonymous visitors
to `/login`; a curl walk cannot see that JS-only failure.
