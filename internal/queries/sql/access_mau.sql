-- name: GetAccessTierState :one
SELECT tier, mau, streak, observed_on, computed_at
FROM access_tier_state WHERE singleton;

-- name: UpsertAccessTierState :exec
INSERT INTO access_tier_state (singleton, tier, mau, streak, observed_on, computed_at)
VALUES (TRUE, @tier, @mau, @streak, @observed_on, @computed_at)
ON CONFLICT (singleton) DO UPDATE SET
  tier = EXCLUDED.tier,
  mau = EXCLUDED.mau,
  streak = EXCLUDED.streak,
  observed_on = EXCLUDED.observed_on,
  computed_at = EXCLUDED.computed_at;

-- name: AccessMAUWrites :one
-- Distinct non-bot accounts with at least one WRITE in the window. A read, an API
-- poll, a guest row and a bot do not count. The three tables are the ones that
-- already record human contribution; no counter is kept at a mutation site.
SELECT COUNT(*)::bigint AS mau
FROM (
  SELECT user_id FROM edits
    WHERE created_at >= @since::timestamp AND user_id IS NOT NULL
  UNION
  SELECT user_id FROM edit_votes
    WHERE created_at >= @since::timestamp
  UNION
  SELECT user_id FROM trust_events
    WHERE created_at >= @since
) AS writers
JOIN users u ON u.id = writers.user_id
WHERE u.name <> '[deleted user]'
  AND NOT EXISTS (SELECT 1 FROM user_roles r
                    WHERE r.user_id = u.id AND r.role = 'BOT');

-- name: AccessMAUApiActivity :one
-- The same activity signal the instance-metrics snapshot uses: a member who
-- called the API in the window. Distinct accounts, bots and the deleted-user row excluded.
SELECT COUNT(*)::bigint AS mau
FROM users u
WHERE u.name <> '[deleted user]'
  AND NOT EXISTS (SELECT 1 FROM user_roles r WHERE r.user_id = u.id AND r.role = 'BOT')
  AND u.last_api_call >= @since::timestamp;

-- name: AccessMAUSignups :one
-- Accounts CREATED in the window. A returning writer is deliberately not counted:
-- this signal answers "how many people joined here recently", not "who is active".
SELECT COUNT(*)::bigint AS mau
FROM users u
WHERE u.name <> '[deleted user]'
  AND NOT EXISTS (SELECT 1 FROM user_roles r WHERE r.user_id = u.id AND r.role = 'BOT')
  AND u.created_at >= @since::timestamp;
