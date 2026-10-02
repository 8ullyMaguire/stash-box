-- Reverse of 113_theme_version_unique.
--
-- Drops only the constraint this migration added. The unique INDEX it created goes with the
-- constraint, and instance_theme_version_desc_idx from migration 111 is untouched -- so the
-- ORDER BY version DESC that GetCurrentTheme and ListThemeVersions rely on is still served.
--
-- Note what is NOT here: no DROP TABLE. The constraint lives on instance_theme, which migration
-- 111 created and owns. A down migration that dropped the table would destroy the theme's entire
-- version history to remove one constraint, and an earlier draft of this file did exactly that
-- with a stray `DROP INDEX IF EXISTS instance_theme`.
ALTER TABLE instance_theme
    DROP CONSTRAINT IF EXISTS instance_theme_version_unique;
