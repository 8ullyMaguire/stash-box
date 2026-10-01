-- Peer relationships and peering tiers. Phase 4 Step 2 (SPEC §7.17.3).
--
-- DEVIATION FROM THE PLAN, recorded here because the plan's version cannot be
-- built as written.
--
-- The plan says:
--
--   CREATE TABLE peers (
--       local_instance_id  UUID NOT NULL REFERENCES instances (id) ON DELETE CASCADE,
--       remote_instance_id UUID NOT NULL REFERENCES instances (id) ON DELETE CASCADE,
--       ...
--
-- Both columns point at `instances`, whose row for ANY instance carries
-- `private_key_encrypted TEXT NOT NULL`. We hold exactly one keypair: our own
-- (migration 96's header states that `instances` is THIS side of the mesh).
-- Inserting a row for a remote peer therefore demands a private key we do not
-- have and must never acquire, so satisfying the constraint would mean writing a
-- sentinel into a NOT NULL security column. The plan's shape also duplicates
-- remote identity, base_url and trust_weight, all of which migration 89's
-- `federation_peers` already owns.
--
-- So `remote_instance_id` references `federation_peers(id)` instead. That table is
-- already the operator-configured registry of instances we know, already carries
-- instance_id (UNIQUE), base_url, trust_weight and freshness, and is already what
-- the broadcast and discovery paths read. The relationship row overlays "what we
-- agreed" on "who we know", which is exactly the distinction SPEC §7.17.3 draws:
-- tier is a property of the SIGNED RELATIONSHIP, not of the peer's registry row.
--
-- Table named `peer_relationships`, not `peers`: `federation_peers` and the Go
-- type `federation.Peer` both already use the bare word, and two meanings of
-- "peer" in one package is how a query ends up reading the wrong one.
CREATE TABLE "peer_relationships" (
    "id" UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    -- Us. FK to instances, and there is exactly one such row.
    "local_instance_id" UUID NOT NULL
        REFERENCES "instances" ("id") ON DELETE CASCADE,

    -- Them. The registry row, not an `instances` row -- see the header.
    "remote_instance_id" UUID NOT NULL
        REFERENCES "federation_peers" ("id") ON DELETE CASCADE,

    -- Tier per SPEC §7.17.3, as a CHECK rather than a Postgres ENUM: the tier
    -- vocabulary is negotiated between instances, and an ENUM makes adding a tier
    -- a migration plus a code change, while a CHECK plus a Go type makes it one
    -- code change. Every CHECK in this repo that guards a value set is written
    -- this way (elo_votes_valid_side, site_alternatives_no_self).
    --
    -- The four names are the SPEC's, in its order. Ordering matters for the
    -- capability mapping in peer/tier.go, which is derived from the SPEC §7.17.3
    -- table rather than invented.
    "tier" TEXT NOT NULL
        CONSTRAINT "peer_relationships_tier_valid"
            CHECK ("tier" IN ('full', 'metadata', 'discovery', 'relay')),

    -- The signed handshake that established the tier. NOT NULL because a tier
    -- without the agreement that produced it is a label a third instance could
    -- have written: §7.17.3 requires that "a peer cannot be re-classified by a
    -- third instance", and an unsigned tier has no attestant at all.
    --
    -- CHECK (length > 0) as well as NOT NULL, which is the gap this column had:
    -- NOT NULL alone accepts '' , so a psql session could write a tier with an
    -- EMPTY signature -- exactly the thing the constraint exists to prevent, and
    -- invisible to every test that goes through the service because the service
    -- refuses it in Go first. Enforcing a "must be present" rule in Go only
    -- leaves every non-Go writer free to violate it, which is the same argument
    -- that put the taste-vector length check in the schema rather than in Go
    -- (see 96_instance_identity.up.sql).
    "agreement_signature" TEXT NOT NULL
        CONSTRAINT "peer_relationships_signature_not_empty"
            CHECK (length("agreement_signature") > 0),
    "established_at" TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    -- Revocation by EITHER side, so it is a column on the shared row and not two
    -- per-side columns: the row IS the agreement, so one side ending it is one
    -- fact. NULL means live. This is the column every read must filter -- see
    -- TestEveryPeerQueryExcludesRevokedRelationships, which scans the SQL text
    -- rather than trusting one Go test to have remembered.
    "revoked_at" TIMESTAMPTZ,

    -- Established by the handshake, so it cannot predate the agreement. Kept as a
    -- column rather than derived because a re-signed agreement can carry a NEW
    -- signature without re-establishing the relationship, and then the two dates
    -- genuinely differ.
    "agreement_expires_at" TIMESTAMPTZ,

    -- A revoked relationship is retained, never deleted: §7.17.3 makes peer
    -- relationships "signed and revocable by either side at any time", and an
    -- audit of who was ever peered needs the revoked rows to still exist. Hard
    -- delete is reserved for the registry row going away (CASCADE above).
    CONSTRAINT "peer_relationships_pair_unique" UNIQUE ("local_instance_id", "remote_instance_id"),

    -- A relationship with itself is not a downgrade, it is a bug: it would make
    -- the instance a peer of itself in every capability query.
    CONSTRAINT "peer_relationships_not_self"
        CHECK ("local_instance_id" <> "remote_instance_id")
);

-- The read path is "our live relationships, tier at least X" (tier ordering
-- full > metadata > discovery > relay, per SPEC §7.17.3's capability table), and
-- that is a composite of exactly these two columns. Revocation is deliberately
-- NOT in this index: a partial index on `revoked_at IS NULL` would be smaller,
-- but it silently excludes revoked rows from a query that forgot the filter,
-- turning a visible bug into an invisible wrong answer.
CREATE INDEX "peer_relationships_local_tier_idx"
    ON "peer_relationships" ("local_instance_id", "tier");

-- The other direction: "who peers with us", used when deciding whether an
-- inbound request is from an established partner. Same reasoning on revoked_at.
CREATE INDEX "peer_relationships_remote_idx"
    ON "peer_relationships" ("remote_instance_id");

-- Expiry is not a trigger. An attestation expiring at a timestamp is a fact the
-- reader evaluates at read time, and materialising expiry into a column would
-- mean a background job whose absence silently turns expired relationships back
-- into live ones -- the same class of bug as R074's hardcoded schemaVersion,
-- where nothing is applied and nothing reports an error.
