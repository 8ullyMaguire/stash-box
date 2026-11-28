#!/usr/bin/env bash
# Dry-run by default. Given a PostgreSQL DSN, print the deterministic plan for
# merging performer aliases that differ only by case. With --apply, perform the
# merge in ONE transaction and abort if any collision remains afterward.
#
#   scripts/merge-case-variant-aliases.sh "$POSTGRES_DB"
#   scripts/merge-case-variant-aliases.sh "$POSTGRES_DB" --apply
#
# The keeper is the lexicographically smallest spelling under the C collation.
# This is deterministic, but it is still a data decision: read the dry-run first.
set -euo pipefail

DSN=${1:-}
MODE=${2:---dry-run}
if [[ -z "$DSN" ]]; then
    echo "usage: $0 <postgres-dsn> [--apply]" >&2
    exit 2
fi
if [[ "$MODE" != "--dry-run" && "$MODE" != "--apply" ]]; then
    echo "unknown mode: $MODE (use --dry-run or --apply)" >&2
    exit 2
fi

read -r -d '' PLAN <<'SQL' || true
WITH groups AS (
    SELECT performer_id,
           lower(alias) AS folded,
           min(alias COLLATE "C") AS keeper,
           string_agg(alias, ' ; ' ORDER BY alias COLLATE "C") AS variants,
           count(*) AS n
    FROM performer_aliases
    GROUP BY performer_id, lower(alias)
    HAVING count(*) > 1
)
SELECT performer_id, folded, keeper, variants, n - 1 AS rows_to_delete
FROM groups
ORDER BY performer_id, folded;
SQL

if [[ "$MODE" == "--dry-run" ]]; then
    echo "-- DRY RUN: no writes. Plan below."
    psql "$DSN" -v ON_ERROR_STOP=1 -F ' | ' -Atc "$PLAN"
    echo "-- end of plan"
    exit 0
fi

psql "$DSN" -v ON_ERROR_STOP=1 <<'SQL'
BEGIN;

CREATE TEMP TABLE alias_merge_plan ON COMMIT DROP AS
WITH groups AS (
    SELECT performer_id,
           lower(alias) AS folded,
           min(alias COLLATE "C") AS keeper
    FROM performer_aliases
    GROUP BY performer_id, lower(alias)
    HAVING count(*) > 1
)
SELECT performer_id, folded, keeper FROM groups;

DELETE FROM performer_aliases a
USING alias_merge_plan p
WHERE a.performer_id = p.performer_id
  AND lower(a.alias) = p.folded
  AND a.alias COLLATE "C" <> p.keeper COLLATE "C";

DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM performer_aliases
        GROUP BY performer_id, lower(alias)
        HAVING count(*) > 1
    ) THEN
        RAISE EXCEPTION 'case-variant aliases still exist after merge; rolling back';
    END IF;
END $$;

COMMIT;
SQL
