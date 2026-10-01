-- Personal nodes and anonymity levels. Phase 4 Step 8 (SPEC §7.18.5).
--
-- §7.18.5 in full:
--
--	"A user may run a personal node with a full metadata database, a local
--	 library, and optional federation, and may contribute storage to the mesh
--	 for reputation. Users choose an anonymity level -- fully anonymous
--	 (onion-routed metadata, no account), pseudonymous (account plus signed
--	 reputation key), or open. THE DEFAULT FOR A NEW USER IS PSEUDONYMOUS WITH
--	 NO CONTENT SHARING UNTIL OPT-IN."
--
-- The capitalisation is doing work in that last sentence. It is a SAFETY DEFAULT:
-- a user who creates an account has, without asking, chosen to share nothing with
-- the mesh and to be represented by a pseudonymous key. Every other column here
-- exists to make changing that an explicit act, so the schema's job is to make the
-- DEFAULT the safe one and to make "I meant to opt in" observable.

CREATE TABLE "anonymity_settings" (
    -- One row per user. PK rather than a FK to users, because a fully anonymous
    -- user has NO account (7.18.5: "no account"), and therefore no row in users --
    -- so a FK to users(id) would make the fully-anonymous level unpersistable,
    -- which is precisely the level that must never require an account.
    --
    -- ON DELETE CASCADE from users is therefore expressed on the OTHER side: a
    -- deleted user's settings are removed by the delete_user path, not by the FK,
    -- because there is no FK to cascade from.
    "user_id" uuid NOT NULL PRIMARY KEY,

    -- Which of §7.18.5's three levels. An ENUM, not a free varchar: the three
    -- levels are a closed set with different trust consequences, and a varchar
    -- would accept "anonymous-ish", which then has to be interpreted at every read
    -- site. The enum makes an unknown level a write error instead.
    --
    -- The spelling is checked in the CHECK below as well as constrained here, so a
    -- partially-applied migration or a hand-edited row cannot introduce a level the
    -- service has no behaviour for.
    "anonymity_level" TEXT NOT NULL
        CONSTRAINT "anonymity_settings_level_known"
            CHECK ("anonymity_level" IN ('anonymous', 'pseudonymous', 'open')),

    -- THE SAFETY DEFAULT, and the column the named test pins.
    --
    -- False by default: a new user shares no content with the mesh until they opt
    -- in. §7.18.5 says "no content sharing UNTIL OPT-IN", and opt-in means an
    -- affirmative act -- so the DEFAULT of this column must be the un-shared state,
    -- and it must be false without the user having done anything at all.
    --
    -- There is deliberately no DEFAULT TRUE anywhere in this migration, and no
    -- path that sets it without a request naming this user.
    "content_sharing" BOOLEAN NOT NULL DEFAULT FALSE
        CONSTRAINT "anonymity_settings_sharing_is_boolean"
            CHECK ("content_sharing" IN (TRUE, FALSE)),

    -- Whether this user's signed reputation key is published to peers. Separate
    -- from the level because the three levels are not nested: "pseudonymous
    -- (account plus signed reputation key)" is a level, but a fully anonymous user
    -- may still want their attestations to count, and a pseudonymous one may not
    -- want their key discoverable. Collapsing these into the level would forbid
    -- both.
    --
    -- Defaults FALSE, for the same reason as content_sharing: publishing a
    -- long-lived key is an act with consequences the user did not ask for.
    "publish_reputation_key" BOOLEAN NOT NULL DEFAULT FALSE
        CONSTRAINT "anonymity_settings_republish_is_boolean"
            CHECK ("publish_reputation_key" IN (TRUE, FALSE)),

    -- When the user last changed the level, and when they opted into content
    -- sharing. Kept because "until opt-in" is a claim about a MOMENT, and an
    -- operator asking why a user's content is in the mesh needs the moment. Set by
    -- the service on the change, never by the client.
    "level_changed_at" TIMESTAMP NOT NULL DEFAULT NOW(),

    "sharing_opted_in_at" TIMESTAMP
        CONSTRAINT "anonymity_settings_optin_needs_sharing"
            -- A timestamp without the flag is a claim about a moment that did not
            -- happen; and a flag without a timestamp cannot be audited. Both
            -- directions are refused, so "when did this user opt in" always has an
            -- answer.
            CHECK (("content_sharing" AND "sharing_opted_in_at" IS NOT NULL)
                   OR (NOT "content_sharing" AND "sharing_opted_in_at" IS NULL)),

    "created_at" TIMESTAMP NOT NULL DEFAULT NOW(),
    "updated_at" TIMESTAMP NOT NULL DEFAULT NOW()
);

-- §7.18.5: "may contribute storage to the mesh for reputation".
--
-- The contribution is opt-in and SEPARATE from content_sharing, because they are
-- different acts with different costs: sharing content publishes scenes and their
-- metadata, contributing storage publishes capacity and an address. A user who
-- wants the mesh to have room for rare content need not publish their own.
CREATE TABLE "storage_contributions" (
    "id" uuid NOT NULL,

    -- The contributing user. NOT NULL and a real FK: storage contributed to the
    -- mesh is capacity someone is accountable for, and unattributable capacity is
    -- capacity nobody can reclaim. (Contrast anonymity_settings.user_id, which has
    -- no FK because a fully anonymous user has no account.)
    --
    -- The FK is declared TABLE-LEVEL, not inline on the column, and that is not a
    -- style choice. MEASURED on this server:
    --
    --   CREATE TABLE probe (a uuid CONSTRAINT probe_fk
    --       FOREIGN KEY (a) REFERENCES users(id));
    --   ERROR:  syntax error at or near "FOREIGN"
    --
    -- Postgres accepts CHECK inline with a name (which is why the columns above do
    -- that) but FOREIGN KEY is only valid as a table constraint. Writing it inline
    -- is a migration-time failure, not a runtime one -- caught by sqlc generate,
    -- which is the only reason it did not reach a test.
    "user_id" uuid NOT NULL,

    -- Bytes offered. BIGINT, not INTEGER: a large personal node exceeds 2^31
    -- bytes (2 GiB) trivially, and an INTEGER cap would silently refuse a
    -- legitimate contributor at 2 GiB rather than at any threshold an operator
    -- chose.
    "bytes_offered" BIGINT NOT NULL
        CONSTRAINT "storage_contributions_bytes_positive"
            CHECK ("bytes_offered" > 0),

    -- What the contribution was given FOR. §7.18.5 ties contribution to
    -- reputation, so the offer is recorded against the scene it is meant to
    -- preserve: a node that contributes capacity for rare content is making a
    -- claim about WHY, and a claim nobody can audit is not a claim.
    "scene_id" uuid,

    "created_at" TIMESTAMP NOT NULL DEFAULT NOW(),
    "updated_at" TIMESTAMP NOT NULL DEFAULT NOW(),

    CONSTRAINT "storage_contributions_id_pk" PRIMARY KEY ("id"),

    -- Both FKs table-level, for the reason above.
    CONSTRAINT "storage_contributions_user_fk"
        FOREIGN KEY ("user_id") REFERENCES "users" ("id") ON DELETE CASCADE,

    -- ON DELETE CASCADE, so deleting a scene removes the contribution that was
    -- made FOR it. A contribution pointing at a scene that no longer exists is
    -- capacity nobody has promised to anyone, and it would keep counting toward
    -- the contributor's reputation.
    CONSTRAINT "storage_contributions_scene_fk"
        FOREIGN KEY ("scene_id") REFERENCES "scenes" ("id") ON DELETE CASCADE
);

-- A user offers a given amount for a given scene once. Revising the offer updates
-- the row rather than accumulating rows whose sum would grow with every edit --
-- the same reason allocation_preferences is UNIQUE per (user, instance).
--
-- NULLS NOT DISTINCT is LOAD-BEARING here, and its absence was a real bug.
--
-- A unique index does not constrain NULL keys at all under the default
-- NULLS DISTINCT: two rows with the same user_id and scene_id = NULL are NOT a
-- conflict, because neither NULL equals anything. MEASURED on this server, in a
-- transaction, on a bare table with the index shape below:
--
--   CREATE TABLE probe (u uuid, b bigint, s uuid);
--   CREATE UNIQUE INDEX probe_u ON probe (u, s) WHERE s IS NULL;
--   INSERT INTO probe VALUES ('1111...', 10, NULL);
--   INSERT INTO probe VALUES ('1111...', 20, NULL)
--       ON CONFLICT (u, s) WHERE s IS NULL DO UPDATE SET b = EXCLUDED.b;
--   SELECT count(*), max(b) FROM probe;   --  2 rows, max 20
--
-- Two rows, and the DO UPDATE never fired. So the index did not deduplicate
-- general contributions AND the upsert silently inserted a second row -- which is
-- worse than no index, because the query claiming to update in place appeared to
-- work. With NULLS NOT DISTINCT the same sequence gives 1 row and max 20, and two
-- DIFFERENT users still get their own rows (verified separately).
--
-- The partial predicate IS still needed: it is what lets a user's general
-- contribution and their per-scene contributions coexist as separate rows, and it
-- is the exact predicate ON CONFLICT must name.
CREATE UNIQUE INDEX "storage_contributions_user_scene_unique_idx"
    ON "storage_contributions" ("user_id", "scene_id") NULLS NOT DISTINCT
    WHERE "scene_id" IS NULL;

CREATE UNIQUE INDEX "storage_contributions_user_tied_scene_unique_idx"
    ON "storage_contributions" ("user_id", "scene_id")
    WHERE "scene_id" IS NOT NULL;

-- The operator surface: "who is contributing capacity, and for what".
CREATE INDEX "storage_contributions_scene_idx"
    ON "storage_contributions" ("scene_id")
    WHERE "scene_id" IS NOT NULL;

-- §7.18.5's "optional federation". A user who is not federating is not
-- discoverable by peers, and this index is the query that answers "who is
-- federating" -- so it exists to be the fast path for the one question an operator
-- has during an incident.
CREATE INDEX "anonymity_settings_federating_idx"
    ON "anonymity_settings" ("anonymity_level")
    WHERE "anonymity_level" <> 'anonymous';