-- UNIQUE on instance_theme.version (SPEC 7.25.5).
--
-- This exists as its own migration because 112 was ALREADY APPLIED when the constraint was
-- thought of, and an applied migration is immutable. The first attempt added the constraint by
-- ALTERing 112, on the reasoning that it "landed minutes ago in this same change set". That was
-- wrong: golang-migrate had already recorded 112's checksum and run it, so amending the file
-- made it re-execute from the top against a database where its earlier statements were in
-- place. Fourteen integration packages failed with
--
--   migration failed: relation "instance_theme_version_unique" already exists
--
-- The rule this restates: an applied migration is immutable. It was in my own notes and I wrote
-- a comment asserting the opposite because the change felt recent.
--
-- WHY THE CONSTRAINT IS NEEDED. CreateThemeVersion takes its version from the caller, which
-- reads max(version)+1 -- a read-then-write. Two admins applying changes concurrently compute the
-- same number, and without a unique constraint both rows insert. Every query that resolves "the
-- theme in force" takes the highest version, so "the live theme" would then have no single
-- answer, and a correction recorded against an earlier version could un-apply the current one.
-- The ordering index migration 111 created is on version DESC and is NOT unique, so it does not
-- prevent this.
--
-- The constraint name is explicit rather than the column-list default, so the down migration can
-- drop exactly this and nothing else.
--
-- Guarded by a DO block rather than IF NOT EXISTS, because Postgres has no IF NOT EXISTS for
-- ADD CONSTRAINT -- it is a CREATE INDEX option, and applying it here is a syntax error at or
-- near "IF". An earlier draft of this migration tried exactly that.
--
-- The guard is not defensive decoration. golang-migrate marks a migration DIRTY when it fails
-- partway and then refuses to run anything further until an operator forces the version by hand.
-- A real instance can therefore reach the state where this constraint exists but the bookkeeping
-- does not record 113 as applied -- which is precisely what happened here, and an unguarded
-- ADD CONSTRAINT then fails forever with the operator's only recourse being to edit
-- schema_migrations directly.
--
-- The check is on conname AND conrelid together. A constraint name is unique per SCHEMA, not per
-- table, so matching on conname alone could be satisfied by an unrelated table's constraint and
-- silently skip adding the one that is wanted.
--
-- No NOT VALID. Postgres rejects it outright on a UNIQUE constraint ("UNIQUE constraints cannot
-- be marked NOT VALID") -- it is only legal for CHECK and FOREIGN KEY. And it would buy nothing
-- here: NOT VALID skips a table scan when indexing a LARGE table, and instance_theme holds one
-- row per theme version, which is tens. An earlier draft of this migration carried the pair
-- anyway; running it is what caught that it was both illegal and pointless.
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint
        WHERE conname = 'instance_theme_version_unique'
          AND conrelid = 'instance_theme'::regclass
    ) THEN
        ALTER TABLE instance_theme
            ADD CONSTRAINT instance_theme_version_unique UNIQUE (version);
    END IF;
END
$$;
