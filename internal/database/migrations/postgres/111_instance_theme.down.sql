-- Reverse of 111_instance_theme.up.sql.
--
-- DROP TABLE rather than DELETE FROM: the table holds only the theme's version history, so
-- removing the table removes the whole feature state. A DELETE would leave an empty shell
-- that every query still has to special-case, which is the worse outcome for a down
-- migration whose purpose is to return the schema to its prior shape.

DROP INDEX IF EXISTS instance_theme_version_desc_idx;

DROP TABLE IF EXISTS instance_theme;