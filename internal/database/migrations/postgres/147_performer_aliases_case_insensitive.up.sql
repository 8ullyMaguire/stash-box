-- CASE-INSENSITIVE PERFORMER ALIASES AT THE CONSTRAINT LEVEL
--
-- 01_initial.up.sql declared UNIQUE (performer_id, alias), which in PostgreSQL is
-- case-sensitive: "Alice" and "alice" are two aliases on one performer. In a
-- catalogue whose value is identity resolution that is a defect at the root.
--
-- This replaces the case-sensitive constraint with an expression unique index on
-- lower(alias). It does NOT delete or rewrite data. If two rows for the same
-- performer differ only by case, the migration aborts with a named error; the
-- owner must merge them deliberately before re-running. Regenerating the index
-- over guessed canonical spellings would silently choose a winner.
--
-- SPEC source: reviews/stash-box.md C8 (live trap from migration 01).

DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM performer_aliases
        GROUP BY performer_id, lower(alias)
        HAVING count(*) > 1
    ) THEN
        RAISE EXCEPTION
            'case-variant performer aliases exist for one performer; merge them before migration 100';
    END IF;
END $$;

ALTER TABLE performer_aliases
    DROP CONSTRAINT IF EXISTS performer_aliases_performer_id_alias_key;

CREATE UNIQUE INDEX performer_aliases_performer_id_alias_lower_key
    ON performer_aliases (performer_id, lower(alias));
