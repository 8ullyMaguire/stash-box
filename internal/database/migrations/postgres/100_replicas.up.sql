-- Content plane: replicas, preservation policy, and preservation alerts.
-- Phase 4 Step 5 (SPEC §7.18.2, §7.3, §7.18.4).
--
-- TWO HASHES, and that is not redundancy:
--
--   "A replica carries a manifest hash and a content hash. Peers verify each
--    other's replicas by random challenge; a failed verification triggers
--    re-download from a healthy peer."  (§7.18.2)
--
-- The manifest hash covers the FILE LIST, the content hash covers the BYTES. One
-- hash cannot tell "a file changed" from "the set of files changed", and repair
-- needs to tell them apart: the first is a re-download of one file, the second
-- is a different replica set entirely. A single-column implementation would make
-- the most expensive repair path indistinguishable from the cheapest.
CREATE TABLE "content_replicas" (
    "id" UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    "scene_id" UUID NOT NULL
        REFERENCES "scenes" ("id") ON DELETE CASCADE,
    "hosting_instance_id" UUID NOT NULL
        REFERENCES "instances" ("id") ON DELETE CASCADE,

    -- Covers the file list: which files, in what order. See the header.
    --
    -- NOT NULL and non-empty for the same reason peer_relationships' signature is:
    -- a replica with no manifest is not a replica, it is a claim that something
    -- exists, and "verify by random challenge" (§7.18.2) has nothing to challenge.
    "manifest_hash" TEXT NOT NULL
        CONSTRAINT "content_replicas_manifest_hash_not_empty"
            CHECK (length("manifest_hash") > 0),

    -- Covers the bytes. Also non-empty, and SEPARATELY constrained: a replica
    -- whose content hash is empty while its manifest hash is present is the exact
    -- half-implementation this pair of columns exists to prevent, and the schema
    -- should refuse it rather than leaving it to a reader to notice.
    "content_hash" TEXT NOT NULL
        CONSTRAINT "content_replicas_content_hash_not_empty"
            CHECK (length("content_hash") > 0),

    -- Verification is by RANDOM CHALLENGE (§7.18.2), so the last result is
    -- recorded and the NEXT challenge is DERIVED from it rather than stored.
    -- Storing the pending challenge would mean a challenge could be predicted by
    -- anyone who could read the row, which defeats the random-challenge mechanism
    -- it implements.
    --
    -- NULL last_verified_at means "never verified", which is NOT the same as
    -- "verified and healthy" -- so verified_ok below is a separate column and does
    -- not stand in for the timestamp.
    "last_verified_at" TIMESTAMPTZ,

    -- TRUE by DEFAULT, deliberately, and the reason needs stating because it looks
    -- wrong: an unverified replica is not a failed one. §7.18.2's alert fires when
    -- replicas are MISSING, and a replica that has never been checked has not been
    -- found absent. Defaulting this to FALSE would make every fresh replica look
    -- broken and fire a preservation alert on every scene in the mesh.
    --
    -- Consequence, recorded rather than papered over: a never-verified replica
    -- reads as healthy. That is a real gap, and it belongs to a verification job
    -- (derive a challenge from last_verified_at and check), not to this schema.
    "verified_ok" BOOLEAN NOT NULL DEFAULT TRUE,

    "created_at" TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    -- One replica per (scene, hosting instance). UNIQUE, not a primary key on the
    -- pair, because the row also carries the two hashes and the verification
    -- state, which change over the replica's life.
    CONSTRAINT "content_replicas_scene_host_unique"
        UNIQUE ("scene_id", "hosting_instance_id")
);

-- The hot query is "which instances host this scene", answered per scene very
-- often by the preservation and repair paths.
CREATE INDEX "content_replicas_scene_idx"
    ON "content_replicas" ("scene_id");

-- "What does this instance host", for the capacity and budget paths.
CREATE INDEX "content_replicas_host_idx"
    ON "content_replicas" ("hosting_instance_id");

-- The repair path's query: replicas of this scene that are NOT verified ok. A
-- partial index, because the overwhelmingly common case is a healthy replica and
-- an index over those is dead weight on the table preservation logic reads most.
CREATE INDEX "content_replicas_unverified_idx"
    ON "content_replicas" ("scene_id")
    WHERE "verified_ok" = FALSE;

-- PRESERVATION POLICY. §7.3 makes this per-instance configuration, not a constant:
-- "Each instance configures minimum/maximum replicas it will host ... Operators
-- set global defaults, per-scene overrides, and emergency rules."
CREATE TABLE "preservation_policies" (
    "instance_id" UUID PRIMARY KEY
        REFERENCES "instances" ("id") ON DELETE CASCADE,

    -- §7.3: "The default is a scene is hosted on at least three instances."
    --
    -- OVERRIDABLE BELOW 3, and the CHECK is >= 1 for that reason. §7.18.4 makes the
    -- threshold "a starting policy, not a floor", so a CHECK of >= 3 anywhere in
    -- this file is a bug: it would make a small operator's deliberate choice to
    -- host one copy unrepresentable, and unrepresentable policies get worked around
    -- rather than obeyed.
    --
    -- 1 and not 0: zero replicas is not a preservation policy, it is a refusal to
    -- preserve, and a row saying so would silently exempt this instance from every
    -- preservation alert in the mesh.
    "min_replicas" INTEGER NOT NULL DEFAULT 3
        CONSTRAINT "preservation_policies_min_replicas_at_least_one"
            CHECK ("min_replicas" >= 1),

    -- NULL means no maximum, which is the default posture: an instance with free
    -- storage should take more replicas (§7.18.3's allocation is about filling it).
    "max_replicas" INTEGER
        CONSTRAINT "preservation_policies_max_above_min"
            CHECK ("max_replicas" IS NULL OR "max_replicas" >= "min_replicas"),

    -- Budgets. NULL means unbounded. Storage is the one that matters most: §7.18.3
    -- allocates into free storage, and an unbounded default with no budget means an
    -- instance can be filled to its disk limit by the mesh.
    "storage_budget_bytes" BIGINT
        CONSTRAINT "preservation_policies_storage_budget_positive"
            CHECK ("storage_budget_bytes" IS NULL OR "storage_budget_bytes" > 0),

    "bandwidth_budget_bytes" BIGINT
        CONSTRAINT "preservation_policies_bandwidth_budget_positive"
            CHECK ("bandwidth_budget_bytes" IS NULL OR "bandwidth_budget_bytes" > 0),

    -- NULL is INDEFINITE, which is the default and is deliberate: §7.3's retention
    -- is not a countdown, and a scene nobody deletes is the point of preservation.
    "retention_days" INTEGER
        CONSTRAINT "preservation_policies_retention_positive"
            CHECK ("retention_days" IS NULL OR "retention_days" > 0),

    -- Per-entity overrides. §7.18.4 makes these ALWAYS take precedence over the
    -- instance default, and "always" is why this is a column the resolver reads
    -- first rather than a table consulted only on a miss: a precedence rule that
    -- depends on lookup order is a precedence rule somebody will get wrong.
    --
    -- Shape: {"scenes": {"<uuid>": {"min_replicas": 5}}, "studios": {...}}. An
    -- object, checked, because a bare scalar override would be a policy about an
    -- unnamed thing.
    "overrides" JSONB NOT NULL DEFAULT '{}'::jsonb
        CONSTRAINT "preservation_policies_overrides_is_object"
            CHECK (jsonb_typeof("overrides") = 'object'),

    "updated_at" TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- PRESERVATION ALERTS. §7.18.2:
--
--   "If every replica of a scene disappears, the mesh raises a preservation
--    alert and promotes that scene to the top of every matching instance's
--    allocation queue. ... the alert is what makes 'if an instance goes offline'
--    cover the stronger case of ALL of them going offline."
--
-- So this is the mechanism that turns a single-instance outage into a mesh-wide
-- one, and it is a TABLE rather than a derived condition because the alert is
-- also the operator's queue: "what is endangered right now" is a question with
-- an answer that must survive the process that computed it.
CREATE TABLE "preservation_alerts" (
    "id" UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    "scene_id" UUID NOT NULL
        REFERENCES "scenes" ("id") ON DELETE CASCADE,

    -- Why the alert fired. A scene can be endangered (too few replicas) or LOST
    -- (none at all), and §7.18.2's "if every replica disappears" is the stronger
    -- case, so the two are distinguishable rather than both being "alert".
    "severity" TEXT NOT NULL DEFAULT 'endangered'
        CONSTRAINT "preservation_alerts_severity_valid"
            CHECK ("severity" IN ('endangered', 'lost')),

    -- The replica count at the moment the alert fired. Stored, not derived on read,
    -- because an alert that reports a count which has since changed is a lie an
    -- operator cannot detect: the row would look current and be about a state that
    -- no longer exists.
    "replica_count" INTEGER NOT NULL
        CONSTRAINT "preservation_alerts_replica_count_sane"
            CHECK ("replica_count" >= 0),

    -- Retained even once resolved. A resolved alert is the evidence that this scene
    -- was once at risk, which is what makes the mesh's preservation history
    -- auditable; deleting on resolution would make "how often does this instance
    -- drop content" unanswerable.
    "resolved_at" TIMESTAMPTZ,

    "created_at" TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- At most one OPEN alert per scene. A partial unique index, and the same
-- either/or measured in migration 98 applies: a table UNIQUE is unconditional, so
-- it would forbid keeping the RESOLVED alerts that make the history above
-- answerable. With the partial index, a scene that goes endangered twice keeps both
-- alerts and has at most one open.
CREATE UNIQUE INDEX "preservation_alerts_one_open_per_scene"
    ON "preservation_alerts" ("scene_id")
    WHERE "resolved_at" IS NULL;

-- The allocation queue reads OPEN alerts, oldest first: §7.18.2 promotes an
-- endangered scene to the TOP, and a partial index on the ordering keeps that read
-- off the resolved history.
CREATE INDEX "preservation_alerts_open_idx"
    ON "preservation_alerts" ("created_at")
    WHERE "resolved_at" IS NULL;
