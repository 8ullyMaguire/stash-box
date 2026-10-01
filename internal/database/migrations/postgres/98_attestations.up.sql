-- Reputation attestations and per-receiver attestation policy. Phase 4 Step 3
-- (SPEC §7.17.2).
--
-- THE ONE PROPERTY THIS MECHANISM EXISTS TO KEEP, from §7.17.2:
--
--   "The attested level is a claim, never a copy -- and the distinction is the
--    whole safety property of the mechanism."
--
-- An attestation says "I believe this user is level 4", not "this user is level
-- 4". A receiver that treats it as authoritative is running someone else's trust
-- model with someone else's thresholds, and a compromised or merely wrong home
-- instance becomes a privilege-escalation vector against every peer that believed
-- it. Same rule §3.3 states for edit votes -- recomputed from rows, never tallied
-- into a column -- applied to a value that crosses an instance boundary.
--
-- So `claim` carries the asserted numbers and `supporting_event_ids` carries the
-- rows needed to re-derive them. A receiver that stores the claim without the
-- events has adopted a second source of truth it cannot audit, which §7.17.2
-- forbids explicitly. The empty-array CHECK below is that rule's teeth: an
-- attestation citing nothing is not a weak attestation, it is an unverifiable one,
-- and it is refused at the schema so no non-Go writer can produce one.
--
-- CORRECTION TO THE PLAN: the plan writes `supporting_event_ids UUID[]`, but
-- trust_events.id (migration 76) is BIGSERIAL, not UUID. A UUID[] cannot
-- reference BIGINT rows, so the plan's column could never cite the events it
-- exists to cite -- it would be an array of ids matching no row in any table.
-- BIGINT[] below, which does.
CREATE TABLE "reputation_attestations" (
    "id" UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    -- Who is making the claim. An instances row, because only an instance signs.
    "attesting_instance_id" UUID NOT NULL
        REFERENCES "instances" ("id") ON DELETE CASCADE,

    -- Who is being described.
    --
    -- DELIBERATELY NOT A FOREIGN KEY, and this is the one place in this
    -- migration where a missing REFERENCES is the correct schema. The subject is
    -- usually NOT a local user: instance A attests about a user who lives on A,
    -- and the receiver has never seen them. A FK to users(id) would make the
    -- attestation unstorable for exactly the case it exists to serve, and a
    -- receiver that pre-creates a shadow user row to satisfy it has adopted a
    -- local identity for someone it has never authenticated.
    --
    -- What the receiver DOES hold is the home instance's own id for the user, and
    -- that is what this column is: an opaque identifier in the ATTESTING
    -- instance's namespace. It is not a local user id and must never be joined to
    -- one.
    "subject_user_id" UUID NOT NULL,

    -- The subject's HOME instance, which is what makes subject_user_id
    -- interpretable. Without it the pair (subject_user_id) is meaningless across
    -- instances: two instances can mint the same UUID for different people.
    "subject_instance_id" UUID NOT NULL
        REFERENCES "instances" ("id") ON DELETE CASCADE,

    -- The claim itself: {"level":4,"contribution_score":12340,"vanguard":true}.
    -- An OBJECT, checked, because a claim is a set of named assertions and a bare
    -- scalar would be a claim about an unnamed thing.
    "claim" JSONB NOT NULL
        CONSTRAINT "reputation_attestations_claim_is_object"
            CHECK (jsonb_typeof("claim") = 'object'),

    -- The events the claim was computed from, in the ATTESTING instance. See the
    -- header: BIGINT[] because trust_events.id is BIGSERIAL.
    --
    -- CHECK (cardinality > 0) is the hard rule of §7.17.2 and it belongs HERE
    -- rather than in the service, for the same reason migration 96's dimension
    -- check is in the schema: a Go-only check leaves every psql session and every
    -- future service free to write an attestation citing nothing, and an
    -- unverifiable attestation is precisely what the mechanism refuses to accept.
    -- Measured: cardinality('{}') is 0, so an empty array is refused by the
    -- CHECK rather than passing as "no constraint violated". A NULL array is
    -- caught by NOT NULL instead (a NULL CHECK result is not false), and a
    -- non-array cannot reach a bigint[] column at all.
    "supporting_event_ids" BIGINT[] NOT NULL
        CONSTRAINT "reputation_attestations_must_cite_events"
            CHECK (cardinality("supporting_event_ids") > 0),

    "issued_at" TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    -- Expiry is NOT NULL and must be after issue: §7.17.2 requires that
    -- "attestation weight decays and requires re-signing, so a lapsed
    -- contributor's standing does not persist indefinitely". A NULL expiry would
    -- be an attestation that never lapses, which is the failure the column
    -- prevents -- and it would be indistinguishable from "not yet decided".
    "expires_at" TIMESTAMPTZ NOT NULL
        CONSTRAINT "reputation_attestations_expires_after_issue"
            CHECK ("expires_at" > "issued_at"),

    -- The attesting instance's signature over (subject, claim, events, window).
    -- NOT NULL and non-empty for the same reason peer_relationships' signature is:
    -- an unsigned attestation has no attestant, and §7.17.2 makes disagreement a
    -- first-class outcome that a steward arbitrates, which requires knowing WHO
    -- said it.
    "signature" TEXT NOT NULL
        CONSTRAINT "reputation_attestations_signature_not_empty"
            CHECK (length("signature") > 0),

    -- Revoked by the ATTESTOR. Distinct from expired: an expired attestation
    -- aged out, a revoked one was withdrawn, and §7.17.2's disagreement case needs
    -- to tell those apart. Retained, never deleted, so "what did instance A claim
    -- about user U, and when did it stop" is answerable.
    "revoked_at" TIMESTAMPTZ
);

-- At most one LIVE attestation per (attestor, subject). A second claim about the
-- same subject by the same instance is a REPLACEMENT (revoke, then issue), not a
-- second voice: two live attestations would mean the receiver picks one, and
-- which one is a policy question §7.17.2 reserves for the receiver.
--
-- A PARTIAL UNIQUE INDEX, and the alternative was measured and rejected rather
-- than assumed:
--
--   CONSTRAINT ... UNIQUE (attestor, subject) DEFERRABLE INITIALLY DEFERRED
--     -- insert live row      -> INSERT 0 1
--     -- insert revoked row   -> ERROR: duplicate key ... already exists
--     -- insert replacement   -> ERROR: duplicate key ... already exists
--
-- A table UNIQUE is UNCONDITIONAL, so the deferral that makes "one live"
-- expressible inside a transaction also forbids keeping any HISTORY for the
-- pair -- and history is the point. §7.17.2 makes a withdrawn claim
-- distinguishable from one that was never made, so a receiver must be able to see
-- that instance A once claimed level 4 and later revoked it. With the deferrable
-- constraint that second row is unstorable.
--
-- The partial index keeps it:
--
--   -- insert live row      -> INSERT 0 1
--   -- insert revoked row   -> INSERT 0 1
--   -- insert replacement   -> INSERT 0 1     (history_rows_kept = 2)
--   -- insert second LIVE   -> ERROR: duplicate key ... already exists
--
-- They cannot be combined -- `CREATE UNIQUE INDEX ... WHERE ... DEFERRABLE` is a
-- syntax error -- so this is a genuine either/or and the measurements above are
-- the reason for the choice.
--
-- KNOWN LIMIT, recorded rather than papered over: this constrains the REVOKED
-- case only. An expired-but-unrevoked attestation still occupies the live slot,
-- because a partial index predicate cannot ask about the current time in a way
-- that stays true as time passes. Re-attesting after expiry therefore means
-- revoking the lapsed row first, which the service does (see
-- Attestation.Honoured in attestation.go). Making expiry participate here would
-- need a status column maintained by a job, and a job whose absence silently
-- turns expired attestations back into live ones is the same shape as R074's
-- hardcoded schemaVersion: nothing is applied and nothing reports an error.
CREATE UNIQUE INDEX "reputation_attestations_one_live_per_subject"
    ON "reputation_attestations" ("attesting_instance_id", "subject_instance_id")
    WHERE "revoked_at" IS NULL;

-- Reading "what does the mesh believe about user U" is by subject, and that is
-- the receiver's hot path. NOT filtered on revoked_at: the receiver must be able
-- to see a WITHDRAWN claim next to the live one, or a revocation is invisible to
-- the very audit that would catch a lying attestor.
CREATE INDEX "reputation_attestations_subject_idx"
    ON "reputation_attestations" ("subject_instance_id", "subject_user_id");

-- Reading "what has instance A attested" is by attestor, for the sybil audit:
-- one instance minting attestations for users it does not host.
CREATE INDEX "reputation_attestations_attestor_idx"
    ON "reputation_attestations" ("attesting_instance_id");

-- PER-RECEIVER POLICY. §7.17.2 makes honouring an attestation a decision, not a
-- default:
--
--   "An instance may accept, weight, or reject an attestation according to its
--    trust in the attesting instance. Weighting is the mesh's only
--    trust-inheritance mechanism, and it is per-instance policy."
--
--   "Sybil resistance: an attestation chain is only as strong as the weakest link
--    the receiving instance chooses to honour, which is why honouring is policy,
--    per-receiver, and never automatic."
--
-- So the same attestation yields different weights at different receivers, and
-- TestAttestationWeightIsPerReceiverPolicy asserts exactly that from two rows
-- differing only in this table.
CREATE TABLE "attestation_policies" (
    "id" UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    -- The RECEIVER. This instance's own row, and there is exactly one.
    "receiver_instance_id" UUID NOT NULL
        REFERENCES "instances" ("id") ON DELETE CASCADE,

    -- The instance whose attestations this policy governs.
    "attestor_instance_id" UUID NOT NULL
        REFERENCES "instances" ("id") ON DELETE CASCADE,

    -- accept | weight | reject.
    --
    -- Three states, not two, and not one nullable weight. "reject" and "weight
    -- 0.0" are the same arithmetic and different facts: the first is a decision
    -- somebody made, the second is a number that decayed to nothing. §7.17.2
    -- requires rejection to be expressible as a stance, and an operator reading
    -- the policy table should be able to see who chose to reject an attestor.
    "decision" TEXT NOT NULL
        CONSTRAINT "attestation_policies_decision_valid"
            CHECK ("decision" IN ('accept', 'weight', 'reject')),

    -- Multiplier applied to a `weight` decision. Bounded above at 1 so a remote
    -- attestation can NEVER outrank a local vote -- the same bound
    -- federation_peers.trust_weight carries, for the same reason. Bounded below
    -- away from 0 so "effectively rejected" is expressed by the decision, not by
    -- a weight that silently becomes 0 and makes the arithmetic ambiguous.
    --
    -- NULL when the decision is accept or reject, which the CHECK enforces: a
    -- weight beside `accept` would be a number nothing reads, and a weight beside
    -- `reject` would be a number that contradicts the decision.
    "weight" DOUBLE PRECISION
        CONSTRAINT "attestation_policies_weight_in_range"
            CHECK ("weight" IS NULL OR ("weight" > 0 AND "weight" <= 1))
        CONSTRAINT "attestation_policies_weight_only_when_weighting"
            CHECK (
                ("decision" = 'weight' AND "weight" IS NOT NULL)
                OR ("decision" <> 'weight' AND "weight" IS NULL)
            ),

    -- Why this policy, in the operator's words. NOT NULL because §7.17.2 makes
    -- honouring a policy decision, and a policy nobody can explain is a policy
    -- nobody can audit -- which is the failure mode the whole per-receiver
    -- mechanism exists to prevent.
    "rationale" TEXT NOT NULL
        CONSTRAINT "attestation_policies_rationale_not_empty"
            CHECK (length("rationale") > 0),

    "updated_at" TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT "attestation_policies_receiver_attestor_unique"
        UNIQUE ("receiver_instance_id", "attestor_instance_id"),

    -- A policy about ourselves is meaningless: we do not need permission to honour
    -- our own attestations, and a row allowing it would be a way to express "I
    -- decide to reject myself", which has no meaning.
    CONSTRAINT "attestation_policies_not_self"
        CHECK ("receiver_instance_id" <> "attestor_instance_id")
);

-- No index on attestor_instance_id beyond the UNIQUE above: the composite
-- (receiver, attestor) unique IS the lookup key for every policy read, since a
-- receiver reads its own policies and never another receiver's.
