-- Diminishing returns per (entity, field) and the bounty pricing audit (SPEC §7.24.3).


-- name: FieldCompletions :one
--
-- COALESCE, and that is the load-bearing word. A field nobody has completed has NO ROW, and
-- an unfilled field is zero completions -- the ordinary, overwhelmingly common case. Without
-- the coalesce this returns ErrNoRows for every virgin field, and every caller has to treat
-- "no history" as an error, which is a distinction with no content: a field with no
-- completions and a field whose row is missing mean exactly the same thing.
--
-- Read this as "how many people have done this", never as "does this field have a row".
-- The ::int CAST is load-bearing, and it is there because of what COALESCE does to a type.
-- coalesce(int, 0) is still an int, but sqlc widens a COALESCE over a subquery to
-- interface{} (measured: "cannot convert n (variable of type interface{}) to type int"),
-- because a subquery's nullability is not something it can prove. Casting in SQL keeps the
-- generated Go type concrete, which is better than an asInt() helper at every call site --
-- and this query has exactly one.
SELECT COALESCE((
    SELECT completions FROM field_completion_tiers
    WHERE entity_type = $1 AND entity_id = $2 AND field = $3
), 0)::int AS completions;


-- name: RecordFieldCompletion :one
--
-- THE GATE, IN THE ON CONFLICT CLAUSE. completions is advanced ONLY when this curator has
-- not completed this field before:
--
--     DO UPDATE SET completions = t.completions + 1, tier = ..., updated_at = now()
--      WHERE t.last_curator <> $5
--
-- Without that WHERE, counting completions instead of contributors means one person
-- completes the same field from two accounts -- or re-fills it after an edit is reverted --
-- and walks the curve to the zero tier, which defeats the entire mechanism. The guard is on
-- the UPDATE rather than in Go because it has to be atomic with the increment: a read-then-
-- write in the service would let two concurrent claims by the same curator both pass the
-- check.
--
-- A repeat completion by the same curator therefore returns the row UNCHANGED (tier
-- unchanged), and the caller awards nothing. That is the behaviour, not an error: a curator
-- who legitimately re-supplies a reverted field did the work, and the answer is that the
-- field's bounty has already been paid down.
--
-- last_curator is a convenience column rather than a join to trust_events: the question is
-- "has THIS curator done this field", and storing the answer is a constant-time read. It
-- only tracks the most recent curator, which is sufficient BECAUSE the WHERE clause refuses
-- the increment whenever the stored curator matches -- so the column is not a history, it is
-- the guard.
INSERT INTO field_completion_tiers (id, entity_type, entity_id, field, completions, tier, last_curator)
VALUES ($1, $2, $3, $4, 1, 1, $5)
ON CONFLICT (entity_type, entity_id, field) DO UPDATE
   SET completions = field_completion_tiers.completions + 1,
       tier        = LEAST(field_completion_tiers.completions + 1, 5),
       last_curator = EXCLUDED.last_curator,
       updated_at   = now()
 WHERE field_completion_tiers.last_curator IS DISTINCT FROM EXCLUDED.last_curator
RETURNING *;


-- name: GetFieldCompletionTier :one
--
-- For the audit question "what tier is this field at, and has it been paid down?" -- the
-- question a moderator asks when a curator's payout looks wrong.
SELECT * FROM field_completion_tiers
WHERE entity_type = $1 AND entity_id = $2 AND field = $3;


-- name: ListPaidDownFields :many
--
-- "Which fields on this entity are already well covered?" -- the authoring surface's reason
-- to suggest a LOW price, and the reason a curator is told before they claim a quest that
-- the bounty is smaller than it looks.
--
-- Ordered by tier descending so the most-covered field is first: it is the one most likely
-- to be a bad quest to author.
SELECT * FROM field_completion_tiers
WHERE entity_type = $1 AND entity_id = $2
ORDER BY tier DESC, field;


-- name: CreateBountyPricingAudit :one
--
-- Records the formula's suggestion AND what was actually offered, in one row.
--
-- Both numbers, and that is the feature: §7.24.3's re-route is that an author "may
-- override" the suggestion, so the interesting fact is not the price but the DISTANCE
-- between what the formula said and what a person decided. A table that stored only the
-- final price would make every override invisible, and an override nobody can see is an
-- override nobody can review.
--
-- final_price is what the curator was shown and is therefore what award.go pays -- it
-- refuses to re-read the bounty at payment time, so this row is the historical truth rather
-- than a cache of it.
INSERT INTO bounty_pricing_audit (id, quest_id, suggested_price, final_price, authored_by)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;


-- name: GetBountyPricingAudit :one
SELECT * FROM bounty_pricing_audit WHERE quest_id = $1;


-- name: ListBountyPricingByAuthor :many
--
-- "What has this curator been pricing?" -- the review question, and the one that catches
-- an author who overrides every suggestion upward. Ordered newest first because the
-- question is about a recent pattern.
SELECT a.*, q.entity_type, q.field, q.target
  FROM bounty_pricing_audit a
  JOIN authored_quests q ON q.id = a.quest_id
 WHERE a.authored_by = $1
 ORDER BY a.created_at DESC, a.id;
