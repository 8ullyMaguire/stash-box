-- Phase 3a §7.24.1. The per-type target row for a VERIFY edit.
--
-- A VERIFY edit does not modify its target, but it still needs the join row: the edit
-- machinery resolves "what is this edit about" by reading the four per-type tables
-- (performer_edits, scene_edits, studio_edits, tag_edits), and `GetEditTargetID`
-- returns NULL from its CASE when none of them matches. Without this the APPLY fails
-- AFTER the voters have spent their vote -- the worst moment to discover a missing row.
--
-- One query rather than four, because the target type is data and the four tables are
-- the same shape. The INSERT picks the table with a CASE, which is what the existing
-- reader already does in the other direction.

-- name: CreateVerifiedEditTarget :exec
-- Routes to the correct per-type table from the edit's own target_type.
--
-- The sub-select reads target_type from the edits row rather than taking it as a
-- parameter, so the table chosen and the type recorded can never disagree: they are
-- the same value read once. A caller passing a mismatched pair would write a performer
-- row for a scene edit, and GetEditTargetID would then return it under the wrong type.

-- name: CreateVerifiedEditTarget :exec
INSERT INTO performer_edits (edit_id, performer_id)
SELECT e.id, $2 FROM edits e WHERE e.id = $1 AND e.target_type = 'PERFORMER'
ON CONFLICT DO NOTHING;

-- name: CreateVerifiedEditTargetScene :exec
INSERT INTO scene_edits (edit_id, scene_id)
SELECT e.id, $2 FROM edits e WHERE e.id = $1 AND e.target_type = 'SCENE'
ON CONFLICT DO NOTHING;

-- name: CreateVerifiedEditTargetStudio :exec
INSERT INTO studio_edits (edit_id, studio_id)
SELECT e.id, $2 FROM edits e WHERE e.id = $1 AND e.target_type = 'STUDIO'
ON CONFLICT DO NOTHING;

-- name: CreateVerifiedEditTargetTag :exec
INSERT INTO tag_edits (edit_id, tag_id)
SELECT e.id, $2 FROM edits e WHERE e.id = $1 AND e.target_type = 'TAG'
ON CONFLICT DO NOTHING;
