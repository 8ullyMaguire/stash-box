-- Change propagation, quorum, and divergence. Phase 4 Step 4 (SPEC §7.18.1).
--
-- THE PROPERTY, in §7.18.1's own words:
--
--   "Conflicts resolve in this order, and the order is the specification:
--    recency plus trust weight, then community vote, then steward arbitration,
--    then fork. Forking is legitimate and permanent ... hiding it behind a
--    last-write wins is the thing this ordering exists to prevent."
--
-- Two schema decisions follow from that sentence, and both are load-bearing.
--
-- 1. 'forked' is a STATE, not an absence of one. A resolution that ends in a
--    fork is a SUCCESSFUL outcome with two retained versions, so it has to be
--    representable as a terminal state. An implementation that modelled fork as
--    "still pending, nobody decided" would make the correct outcome
--    indistinguishable from an unprocessed change -- and the pressure to resolve
--    that ambiguity by picking one is exactly last-write-wins returning through
--    the back door.
--
-- 2. Resolution stages are RECORDED, not inferred. steward_arbitrations is a
--    separate table rather than a column on metadata_changes, because arbitration
--    is the THIRD of four ordered passes. Writing it into the change's state would
--    make the order unobservable: a later, cheaper pass could overwrite what a
--    dearer one decided, and nothing would show that it had. The stage is data,
--    so the order is auditable after the fact.
CREATE TABLE "metadata_changes" (
    "id" UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    -- Who pushed the change. CASCADE, because a change pushed by an instance we
    -- no longer peer with is a change whose attestor we can no longer evaluate:
    -- keeping it would leave rows whose trust weight is permanently unresolvable.
    "origin_instance_id" UUID NOT NULL
        REFERENCES "instances" ("id") ON DELETE CASCADE,

    -- The originating USER's reputation key (§7.18.1: "signed by the originating
    -- user's reputation key and then by the instance"). TEXT and not a FK to
    -- users(id), for the same reason reputation_attestations.subject_user_id is
    -- not: the user is usually remote, and the receiver has never authenticated
    -- them. This is an opaque id in the ORIGINATING instance's namespace.
    "origin_user_key" TEXT NOT NULL
        CONSTRAINT "metadata_changes_origin_user_key_not_empty"
            CHECK (length("origin_user_key") > 0),

    -- The instance's signature, over the user's signed payload. §7.18.1 requires
    -- BOTH signatures; storing one would let a change be applied on a user's
    -- signature alone, which is the user acting without instance accountability.
    "instance_signature" TEXT NOT NULL
        CONSTRAINT "metadata_changes_instance_signature_not_empty"
            CHECK (length("instance_signature") > 0),

    -- What changed. Deliberately NOT a FK to a specific entity table: the same
    -- table records changes to scenes, performers, studios, tags, and whatever
    -- else, and a union of foreign keys cannot be expressed. The entity_type
    -- CHECK below keeps the vocabulary closed so it is not a free-text field.
    "entity_type" TEXT NOT NULL
        CONSTRAINT "metadata_changes_entity_type_valid"
            CHECK ("entity_type" IN ('scene', 'performer', 'studio', 'tag', 'instance')),

    "entity_id" UUID NOT NULL,

    -- pending | applied | rejected | forked. See the header on why 'forked' is a
    -- state rather than an absence of one.
    --
    -- 'rejected' is kept DISTINCT from 'pending' and from deletion: §7.18.1's
    -- resolution is auditable, so a rejected change must be findable afterwards
    -- ("what did instance A try to change, and what happened to it") rather than
    -- vanishing. Deleting it would make the audit unanswerable.
    "state" TEXT NOT NULL DEFAULT 'pending'
        CONSTRAINT "metadata_changes_state_valid"
            CHECK ("state" IN ('pending', 'applied', 'rejected', 'forked')),

    -- The divergence marker. Set only when a conflict was genuinely ambiguous and
    -- BOTH versions are kept (§7.18.1). Self-referential: it points at the change
    -- this one is retained alongside.
    --
    -- CHECK'd against self, and NOT NULL exactly when forked:
    --   - diverged_from IS NULL  <=>  state <> 'forked'
    -- A forked change with no marker is the last-write-wins failure in the
    -- database's own words: a resolution that decided something while looking
    -- like a fork. A marker on a non-forked change is equally wrong -- it claims
    -- divergence that the state denies.
    "diverged_from" UUID
        REFERENCES "metadata_changes" ("id") ON DELETE SET NULL
        CONSTRAINT "metadata_changes_fork_needs_divergence"
            CHECK (
                ("state" = 'forked' AND "diverged_from" IS NOT NULL)
                OR ("state" <> 'forked' AND "diverged_from" IS NULL)
            ),

        -- A change cannot diverge from ITSELF.
        --
        -- Added after the integration test found the gap: the biconditional above
        -- accepts (state='forked', diverged_from = own id), because that row satisfies
        -- "forked AND marker present" perfectly. So a self-referential marker was
        -- storable -- a change claiming to have diverged from itself, which is a fork
        -- against nothing and leaves the entity with one visible version and a marker
        -- pointing nowhere useful.
        --
        -- Separate constraint rather than folded into the biconditional, because the
        -- two properties are independently testable: one is about state/marker
        -- agreement, the other is about what the marker may point at. A single CHECK
        -- conflating them would make a self-reference failure indistinguishable from a
        -- missing-marker failure in PgError.ConstraintName.
        CONSTRAINT "metadata_changes_not_self_divergent"
            CHECK ("diverged_from" IS NULL OR "diverged_from" <> "id"),

    "created_at" TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Reading "every version held for this entity" is the hot path for conflict
-- detection, and it is read per entity very often.
CREATE INDEX "metadata_changes_entity_idx"
    ON "metadata_changes" ("entity_type", "entity_id", "created_at" DESC);

-- The quorum queue: §7.18.1's "held in a quorum queue until a per-instance rule
-- is satisfied". Partial, because only pending rows are ever in the queue, and an
-- index over applied changes would be dead weight on the hottest table in the
-- propagation path.
CREATE INDEX "metadata_changes_pending_idx"
    ON "metadata_changes" ("created_at")
    WHERE "state" = 'pending';

-- QUORUM. §7.18.1: "held in a quorum queue until a per-instance rule is
-- satisfied (e.g. three trusted peers confirm)".
CREATE TABLE "metadata_change_confirmations" (
    "metadata_change_id" UUID NOT NULL
        REFERENCES "metadata_changes" ("id") ON DELETE CASCADE,
    "confirming_instance_id" UUID NOT NULL
        REFERENCES "instances" ("id") ON DELETE CASCADE,

    -- Optional: why this peer is confirming. Not constrained non-empty because
    -- unlike a policy rationale this is a per-peer annotation, not a decision
    -- somebody must be able to account for.
    "note" TEXT,

    "confirmed_at" TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    -- One confirmation per (change, peer). §7.18.1 counts TRUSTED PEERS, so an
    -- instance that confirms ten times is one peer; CountQuorumConfirmations uses
    -- count(DISTINCT confirming_instance_id) as well, but the constraint is what
    -- makes a retry-safe INSERT impossible rather than merely ineffective.
    CONSTRAINT "metadata_change_confirmations_one_per_peer"
        UNIQUE ("metadata_change_id", "confirming_instance_id")
);

-- The receiver's own quorum rule. §7.18.1 makes it explicitly per-instance --
-- "until a PER-INSTANCE rule is satisfied" -- so it is a row, not a constant in
-- code. §7.18.1's "e.g. three" also means the number is NOT fixed by the spec.
CREATE TABLE "quorum_rules" (
    "instance_id" UUID PRIMARY KEY
        REFERENCES "instances" ("id") ON DELETE CASCADE,

    -- At least 1. Zero would be a quorum satisfied by nobody, which is a change
    -- applied on arrival with no queue at all -- reachable only by writing this
    -- column directly, and refused here rather than treated as "no rule".
    "required_confirmations" INTEGER NOT NULL
        CONSTRAINT "quorum_rules_required_at_least_one"
            CHECK ("required_confirmations" >= 1),

    "updated_at" TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- COMMUNITY VOTE: §7.18.1's second ordered pass.
CREATE TABLE "metadata_change_votes" (
    "metadata_change_id" UUID NOT NULL
        REFERENCES "metadata_changes" ("id") ON DELETE CASCADE,
    "voter_user_id" UUID NOT NULL,

    -- keep | discard, named from the VERSION's point of view: "keep" always means
    -- "keep this version", whichever side is being scored. Two sides and not a
    -- boolean, so a third opinion (abstain) is an explicit future addition rather
    -- than an overflow.
    "side" TEXT NOT NULL
        CONSTRAINT "metadata_change_votes_side_valid"
            CHECK ("side" IN ('keep', 'discard')),

    -- Trust weight SNAPSHOTTED at cast time, from attestation.go's
    -- EffectiveWeight for this voter at this receiver.
    --
    -- Snapshotted, not joined live, and the reason is auditability: a live join
    -- would silently re-weight every ballot already cast the instant this
    -- receiver changed its policy toward an attestor, so a dispute decided last
    -- week would be decided differently when re-read today. §7.18.1 weighs
    -- resolution by trust, and a tally that changes under you after the vote is not
    -- a tally. A dispute reopened after a policy change is re-voted, not
    -- re-scored.
    --
    -- NOT NULL DEFAULT 1 rather than a nullable weight: every vote carries some
    -- weight, and a voter with no attestation weighs 1 as a local user -- the
    -- "general user vector (low)" of §7.18.3's weighting, not "excluded".
    "weight" DOUBLE PRECISION NOT NULL DEFAULT 1
        CONSTRAINT "metadata_change_votes_weight_sane"
            CHECK ("weight" >= 0 AND "weight" <= 1),

    "note" TEXT,
    "cast_at" TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    -- One vote per user, and a vote can be CHANGED while the dispute is live:
    -- §7.18.1's community vote is a live tally, not a sealed ballot. Upsert
    -- (AddCommunityVote) rather than append, which is also what keeps this
    -- constraint meaningful.
    CONSTRAINT "metadata_change_votes_one_per_user"
        UNIQUE ("metadata_change_id", "voter_user_id")
);

-- STEWARD ARBITRATION: §7.18.1's third ordered pass, as its own table (see the
-- header on why the stage is recorded rather than folded into metadata_changes).
--
-- A change may be arbitrated more than once as evidence appears, and the LATEST
-- stands: taking the first would freeze a decision a steward has since revised.
CREATE TABLE "steward_arbitrations" (
    "id" UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    "metadata_change_id" UUID NOT NULL
        REFERENCES "metadata_changes" ("id") ON DELETE CASCADE,

    "steward_user_id" UUID NOT NULL,

    -- keep | discard: which version survives.
    --
    -- DELIBERATELY NO 'fork' OUTCOME HERE. Forking is what the ladder falls
    -- through TO when arbitration is absent, per §7.18.1's order. Letting a
    -- steward also express it would make the fourth pass reachable from the third
    -- and blur the order the specification is explicit about.
    "outcome" TEXT NOT NULL
        CONSTRAINT "steward_arbitrations_outcome_valid"
            CHECK ("outcome" IN ('keep', 'discard')),

    -- Why. Same reasoning as attestation_policies.rationale: an arbitration
    -- nobody can explain is an arbitration nobody can audit, and this is the
    -- DEAREST pass in the ladder -- the one that exists because the cheaper ones
    -- could not decide.
    "rationale" TEXT NOT NULL
        CONSTRAINT "steward_arbitrations_rationale_not_empty"
            CHECK (length("rationale") > 0),

    "decided_at" TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- The latest arbitration for a change is read on every resolution, and the table
-- is small, so the index is on the ordering itself.
CREATE INDEX "steward_arbitrations_change_idx"
    ON "steward_arbitrations" ("metadata_change_id", "decided_at" DESC);
