-- Reverse migration 100: restore the original case-sensitive constraint.
DROP INDEX IF EXISTS performer_aliases_performer_id_alias_lower_key;

ALTER TABLE performer_aliases
    ADD CONSTRAINT performer_aliases_performer_id_alias_key UNIQUE (performer_id, alias);
