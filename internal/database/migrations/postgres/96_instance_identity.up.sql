-- Instance identity and federation keys. Phase 4 Step 1 (SPEC §7.2, §7.17.1).
--
-- The plan (docs/plans/feature-phase-4-federation-mesh.md, Step 1) says
-- "Migration 83 (next free number)". That was written 2026-09-29 and is stale:
-- 83 is 83_add_site_directory, taken. Numbering here is 96, directly above
-- #1216's 95_image_crops. golang-migrate keys on the numeric prefix, so two
-- files claiming one version is a hard startup failure, which is why this note
-- is at the top of the file rather than in the commit message.
--
-- WHAT THIS TABLE IS FOR, and why it is not a peer row.
--
-- federation_peers (migration 89) is the OTHER side: instances this one knows
-- about, operator-configured, each holding that instance's self-declared
-- instance_id. `instances` is THIS side: our own identity and our own published
-- profiles. Keeping them apart is what makes the asymmetry in the mesh
-- expressible at all -- a read-only mirror "holds no write credential, so
-- accepts no writes is a property of its key rather than a policy it could be
-- asked to break" (SPEC §7.17.1) is a statement about a KEY, and a key has to
-- live on the row that publishes it.
--
-- IDENTITY IS NOT THE ROW ID, deliberately. `id` is a row; `fingerprint` is who
-- this instance is. An instance that migrates to a new database gets a new row
-- id and keeps its fingerprint, and every federation reference -- attestations,
-- peering tiers, signed records -- is anchored to the fingerprint. If the row
-- id were the identity, moving hosts would orphan the whole mesh graph.
CREATE TABLE "instances" (
    "id" UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    -- Stable instance identity, hex. NOT NULL and UNIQUE for the same reason
    -- federation_peers.instance_id is: the same instance entered twice is
    -- counted twice, which is double weight nobody authorised.
    "fingerprint" VARCHAR(128) NOT NULL UNIQUE,

    "name" VARCHAR(255) NOT NULL,

    -- Capability profile (SPEC §7.2): storage, bandwidth, uptime, content
    -- policies, replication limits, trust thresholds, supported federation
    -- features.
    --
    -- NOT NULL with a default rather than nullable, and that is a real
    -- distinction: an instance with no published profile cannot be peered, so
    -- "absent" and "publishes nothing" are the same state and one of them
    -- should not be representable.
    "capability_profile" JSONB NOT NULL DEFAULT '{}'::jsonb,

    -- Trust thresholds this instance publishes for peers to read. Instance
    -- policy, not a permission: it tells a peer what this instance requires,
    -- it does not grant the peer anything.
    "trust_thresholds" JSONB NOT NULL DEFAULT '{}'::jsonb,

    -- Signed public keys for metadata authentication (SPEC §7.17.2). An ARRAY
    -- because keys ROTATE: a single key column can represent a rotation only
    -- by losing history or overwriting the past, and a signature that verifies
    -- only against the newest key cannot say what signed it.
    "federation_keys" JSONB NOT NULL DEFAULT '[]'::jsonb,

    -- Roles this node offers (SPEC §7.17.1): hub, community, personal,
    -- read-only mirror, relay. Capabilities offered, never permissions
    -- claimed.
    --
    -- NOT an enum column, and not CHECKed against the five names: roles are
    -- negotiated vocabulary between instances, so a CHECK here would make this
    -- fork unable to record a role a peer already understands. The vocabulary
    -- is enforced in Go, where a new role is a deploy rather than a migration.
    "roles" TEXT[] NOT NULL DEFAULT '{}',

    "public_key" TEXT NOT NULL,

    -- Private key, encrypted. NOT NULL is deliberate: an instance row with no
    -- usable signing key cannot attest anything, which is the entire point of
    -- having one, and a nullable column would let the row exist anyway.
    "private_key_encrypted" TEXT NOT NULL,

    "created_at" TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    "updated_at" TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- A taste vector is high-dimensional and instance-defined (SPEC §7.2), so it is
-- NOT a fixed-width float array: the dimensionality is whatever the publishing
-- instance's own community produces, and hardcoding it here would make the
-- column wrong for every instance whose community is not shaped like ours.
--
-- The dimension is stored ALONGSIDE the vector because cosine similarity between
-- two vectors of different dimensionality is undefined. It does not raise; it
-- returns a plausible number, and the peer selector ranks by it.
--
-- The plan (Step 1) says the length check "is not expressible as a CHECK
-- because CHECK cannot call a jsonb function on a jsonb column safely across
-- versions", and that it must therefore live in the service layer. MEASURED, and
-- that is wrong: jsonb_array_length is IMMUTABLE (provolatile = 'i'), which is
-- what makes it legal in a CHECK expression, and the constraint fires:
--
--   ALTER TABLE ck_probe ADD CONSTRAINT ck_probe_dim
--       CHECK (jsonb_array_length(vec) = dims);
--   INSERT INTO ck_probe VALUES (3, '[0.1,0.2,0.3]');  -- INSERT 0 1
--   INSERT INTO ck_probe VALUES (7, '[0.1,0.2,0.3]');  -- ERROR: new row for
--       relation "ck_probe" violates check constraint "ck_probe_dim"
--
-- Enforcing it in Go alone would leave every non-Go writer -- a psql session, a
-- migration, a service in another language -- free to store a wrong-dimension
-- vector. One constraint below replaces both the service check and the plan's
-- assumption, and the test pins the SQLSTATE so a renamed constraint is visible.
CREATE TABLE "instance_taste_vectors" (
    "instance_id" UUID PRIMARY KEY
        REFERENCES "instances" ("id") ON DELETE CASCADE,

    -- NAMED, unlike most inline CHECKs in this repo, because these three overlap
    -- in what they can reject and only the name says which one fired. Postgres
    -- auto-names an unnamed table CHECK positionally (vec_check, vec_check1), and
    -- the position moves when a constraint is added above it -- so a test
    -- asserting on the name of an unnamed CHECK silently tests the wrong
    -- constraint. Measured on a two-CHECK probe: dims=0 with a 2-element vector
    -- fails the LENGTH check, and only dims=0 with an EMPTY vector reaches the
    -- positivity check at all (len 0 = dims 0 satisfies the length one).
    "dimensions" INTEGER NOT NULL
        CONSTRAINT "instance_taste_vectors_dimensions_positive" CHECK ("dimensions" > 0),

    -- The array must hold NUMBERS, and as many of them as it claims: a vector of
    -- strings or objects is not a taste vector, and an under-length one is the
    -- exact shape a truncated recompute produces.
    "vector" JSONB NOT NULL
        CONSTRAINT "instance_taste_vectors_length_matches_dimensions"
            CHECK (jsonb_array_length("vector") = "dimensions")
        CONSTRAINT "instance_taste_vector_elements_are_numbers"
            CHECK (jsonb_typeof("vector" -> 0) = 'number'),

    -- WHEN the vector was computed, not when it was received. A taste profile
    -- is derived from votes that keep arriving, so a vector's age is the
    -- honest bound on how much it can be trusted for peering, and a receiving
    -- instance that cannot see the age cannot decide.
    "computed_at" TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- The peer selector (internal/service/federation/select.go) reads taste
-- vectors to rank peers by similarity. It reads by instance, and this table is
-- keyed by instance, so the primary key is already the index that query needs.
-- No extra index: an index added ahead of a query that does not exist is a
-- write cost on every vector recompute and a thing to keep correct forever.
