# SPEC — access policy export and import (2026-11-28)

Status: **adopted and implemented** (2026-11-28), verified with a read-only run against a copy of
the live config. No live config was changed and no redeploy was needed: this is an operator command.
Plan: `docs/plan/access-policy-export-import.md`.

## Problem

The effective access policy is already one file plus a published DNA digest, but an operator cannot
review it as a standalone artefact, check it into git, or restore it without hand-copying keys.
That makes config drift hard to see and rollback manual.

## Goals

1. `stash-box access export` writes a canonical, versioned policy document to stdout or a file.
   It contains ONLY `instance_id`, `public_access`, `age_gate`, `access`, `access_tiers` and a digest.
2. The digest covers the policy fields, not the digest field itself, and is stable under YAML key
   order. It lets two instances be compared without sharing secrets.
3. `stash-box access import --policy FILE --dry-run` validates the document, verifies its digest,
   prints the current and candidate canonical documents, and writes nothing.
4. `stash-box access import --policy FILE --apply` validates first, backs up the config file, then
   writes only policy keys. Every other key — especially `jwt_secret_key`,
   `session_store_key`, database and email settings — is byte-for-byte unchanged in value.
5. Unknown fields, unknown version, bad digest and policy that fails the existing validation are
   all refused before any backup or write.

## Non-goals

- No hot reload. Applying a policy does not restart or signal the running server.
- No remote fetch, no federation transport, no signing key.
- No migration of tiers or trust data.
- No printing of secret config values anywhere in export/dry-run output.

## Constraints

- Reuse `ValidateAccess`'s rules; do not write a second validator that can drift.
- Export must be safe to run on a live host: no DB, no config rewrite.
- Import must be transactional in effect: validate → backup → write, never write then validate.
- The digest is not a security signature. It is a drift check only.

## Success criteria

- RED tests for unknown fields, bad digest, invalid policy, and secret preservation on apply.
- `go test ./cmd/stash-box/ ./internal/config/ -count=1` green; full integration suite green.
- On a temp config, export → import dry-run → apply keeps a secret unchanged and changes only the
  intended policy keys.
