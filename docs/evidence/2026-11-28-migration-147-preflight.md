# Evidence — migration 147 preflight (2026-11-28)

Question: which feature owns migration version 100, and can the alias migration be applied live?

Commands were run on `thinkcentre` against the deployed DB (port 15432) using the password from
`~/stash-box-deploy/db.env`; no credential is recorded here.

## Claim

```
$ psql ... -tAc "SELECT version, dirty FROM schema_migrations ORDER BY version DESC LIMIT 3"
145|f

$ psql ... -tAc "SELECT to_regclass('public.bounty_pricing_audit'), to_regclass('public.performer_aliases')"
bounty_pricing_audit|performer_aliases

$ psql ... -tAc "SELECT indexname FROM pg_indexes WHERE tablename='performer_aliases' ORDER BY indexname"
index_performer_aliases_on_lower_alias
index_performers_on_alias
performer_aliases_performer_id_alias_key
```

Verdict: the deployed chain applied the **bounty pricing audit** as version 100. The
case-insensitive alias constraint has never been applied — the case-sensitive constraint from
migration 01 is still present. The alias migration is therefore renumbered to 147. This is a
renumbering of a migration the live DB has never seen; it is not a history rewrite.

## Blocker

```
$ psql ... -tAc "SELECT count(*) FROM (SELECT performer_id, lower(alias), count(*) c
                  FROM performer_aliases GROUP BY 1,2 HAVING count(*)>1) d"
22
```

Sample (performer_id | lower alias | variants):

```
01a1a794-9dcd-72cd-8217-ca7c1126bbdf | melisabunnny | Melisabunnny ; MelisaBunnny
01a1a794-b1c2-7fdb-a0b1-1ed4dd4d9a25 | lilahanne    | lilahanne ; Lilahanne
01a1a795-46ab-7cfd-aed2-d1f50221211f | submiss ann  | Submiss Ann ; SubMiss Ann
01a1a796-dbe0-71df-9485-4a712517b942 | lex laflamee | Lex Laflamee ; Lex LaFlamee
01a1a7b7-eacc-7f59-a762-eb2e328a5f9c | missy blue   | Missy Blue ; MIssy Blue
```

Migration 147 aborts by design on these rows; it does not guess a canonical spelling.

## Disposition

Owner decision (clarify, 2026-11-28): renumber to 147, prepare a dry-run cleanup script and
evidence, **leave live data untouched**. The script `scripts/merge-case-variant-aliases.sh` prints
the deterministic plan by default and writes only with explicit `--apply`. It was not run with
`--apply`. Until the owner merges the 22 rows, migration 147 — and therefore a new binary deploy —
is blocked.

## Dry-run result (after renumbering)

The script was copied to the host and run with only `--dry-run` semantics:

```
$ ~/merge-case-variant-aliases.sh "$DSN" | tail -n +2 | grep -c ' | '
22
```

Sample plan rows (`performer_id | folded | keeper | variants | rows_to_delete`):

```
01a1a794-9dcd-72cd-8217-ca7c1126bbdf | melisabunnny | MelisaBunnny | MelisaBunnny ; Melisabunnny | 1
01a1a794-b1c2-7fdb-a0b1-1ed4dd4d9a25 | lilahanne    | Lilahanne    | Lilahanne ; lilahanne        | 1
01a1a795-46ab-7cfd-aed2-d1f50221211f | submiss ann  | SubMiss Ann  | SubMiss Ann ; SubMiss Ann    | 1
```

No live rows were deleted. The DSN was assembled in-process and never written to a file or log.
