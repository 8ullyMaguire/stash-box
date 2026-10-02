-- The reverse of 115, in the reverse order: the indexes and the column depend on the function, so
-- they go first, then the function.
DROP INDEX IF EXISTS scene_urls_scene_site_normalized_url_uniq;
DROP INDEX IF EXISTS scene_urls_normalized_url_idx;
ALTER TABLE scene_urls DROP COLUMN IF EXISTS normalized_url;
DROP FUNCTION IF EXISTS normalize_url(TEXT);
