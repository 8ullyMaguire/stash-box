-- Source-qualified identity lookups for the two-source importer.
-- Every key includes `source`: a StashDB id and a FansDB id are different things even when the strings match.

-- name: FindImportIdentity :one
SELECT local_id FROM import_identities
WHERE source = $1 AND entity = $2 AND source_id = $3;

-- name: InsertImportIdentity :exec
INSERT INTO import_identities (source, entity, source_id, local_id)
VALUES ($1, $2, $3, $4)
ON CONFLICT (source, entity, source_id) DO NOTHING;

-- name: FindImageIdentity :one
SELECT image_id FROM import_image_identities
WHERE source = $1 AND source_url = $2;

-- name: InsertImageIdentity :exec
INSERT INTO import_image_identities (source, source_url, image_id)
VALUES ($1, $2, $3)
ON CONFLICT (source, source_url) DO NOTHING;

-- name: CountImportIdentitiesBySource :many
SELECT source, entity, count(*)::bigint AS total
FROM import_identities
GROUP BY source, entity
ORDER BY source, entity;
