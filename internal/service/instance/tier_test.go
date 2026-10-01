package instance

import (
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Phase 4 Step 2 unit tests: the pure tier rules of SPEC §7.17.3.
//
// The DB-backed half (relationships.go) is covered by
// relationships_integration_test.go; nothing here needs a database, which is the
// point of the split.

// The SPEC's table, transcribed independently of tier.go's map, so this is a
// check of the transcription rather than a restatement of it. Written out as a
// literal here rather than derived, because deriving it would make the test pass
// by construction -- it would compare tier.go against tier.go.
func specTable() map[Tier][]Capability {
	return map[Tier][]Capability{
		TierFull:      {CapMetadata, CapSnapshots, CapContent, CapQuests, CapRankedDiscovery},
		TierMetadata:  {CapMetadata, CapSnapshots, CapQuests, CapRankedDiscovery},
		TierDiscovery: {CapMetadataReadOnly, CapRankedDiscovery},
		TierRelay:     {},
	}
}

func TestTierCapabilitiesMatchTheSpecTable(t *testing.T) {
	for tier, want := range specTable() {
		got := tier.Capabilities()
		sort.Slice(got, func(i, j int) bool { return got[i] < got[j] })
		sort.Slice(want, func(i, j int) bool { return want[i] < want[j] })
		assert.ElementsMatch(t, want, got,
			"tier %q permits the wrong capabilities per SPEC 7.17.3", tier)
	}
}

// Content is the single most consequential difference between full and metadata,
// because it is the content plane SPEC §7.17 separates from the metadata plane.
// A regression that lets a metadata peer serve content is the failure this test
// exists to catch, so it is asserted directly rather than through the table above.
func TestContentIsPermittedOnlyAtFullTier(t *testing.T) {
	for _, tier := range AllTiers {
		want := tier == TierFull
		assert.Equal(t, want, tier.Allows(CapContent),
			"tier %q content permission: only full peers may carry content "+
				"(SPEC 7.17.3, and the two-plane split in 7.17)", tier)
	}
}

// A relay peer is granted nothing. Asserted as an EMPTY list rather than a
// negative, because "no capabilities" is the SPEC's stated outcome for relay and
// a bitmask that accidentally had a bit set would still pass a check that only
// tested the absence of one known capability.
func TestARelayPeerIsGrantedNothing(t *testing.T) {
	assert.Empty(t, TierRelay.Capabilities(),
		"SPEC 7.17.3 gives a relay peer metadata=no, snapshots=no, content=no, "+
			"quests=no, discovery=no: it routes and syncs, it does not read")
}

// Rank ordering, with the string comparison called out because the tier NAMES sort
// differently from their capabilities. "discovery" < "full" < "metadata" < "relay"
// alphabetically, so any implementation comparing tier strings ranks a relay peer
// above a full peer.
func TestTierRankFollowsCapabilityNotAlphabeticalOrder(t *testing.T) {
	assert.Greater(t, TierRank(TierFull), TierRank(TierMetadata))
	assert.Greater(t, TierRank(TierMetadata), TierRank(TierDiscovery))
	assert.Greater(t, TierRank(TierDiscovery), TierRank(TierRelay))

	// And the trap itself, stated as a fact about the names.
	names := TierVocabulary()
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	require.NotEqual(t, names, sorted,
		"the tier NAMES are not in capability order, which is why TierRank "+
			"exists and why AtLeast must not compare strings")

	assert.True(t, AtLeast(TierFull, TierMetadata))
	assert.True(t, AtLeast(TierMetadata, TierMetadata), "a tier is at least itself")
	assert.False(t, AtLeast(TierRelay, TierDiscovery))
	assert.False(t, AtLeast(TierDiscovery, TierMetadata))
}

// An unknown tier must rank BELOW every known tier. This is the one place where
// the permissive answer and the correct answer differ: map[Tier]int would return
// 0 for a miss, which happens to be correct, but a "default to full" tier lookup
// would hand a peer full content access because nobody had classified it.
func TestAnUnknownTierIsRankedLowestAndGrantsNothing(t *testing.T) {
	const bogus Tier = "everything"

	assert.Equal(t, 0, TierRank(bogus), "an unclassified tier must not rank above relay")
	assert.False(t, KnownTier(bogus))
	assert.Nil(t, bogus.Capabilities(), "an unclassified tier must grant nothing")
	assert.False(t, bogus.Allows(CapContent))
	assert.False(t, bogus.Allows(CapMetadata))
	// And the direction that matters: it must not satisfy any "at least" bar.
	for _, known := range AllTiers {
		assert.False(t, AtLeast(bogus, known),
			"an unclassified tier must never satisfy AtLeast(%q)", known)
	}
}

// Capabilities returns a copy. The map is package-level, so a caller appending to
// the returned slice would corrupt it for every later caller -- a bug that only
// appears under concurrency, which is the worst time to find one.
func TestCapabilitiesReturnsACopyNotTheSharedSlice(t *testing.T) {
	first := TierFull.Capabilities()
	require.NotEmpty(t, first)

	first[0] = "tampered"

	second := TierFull.Capabilities()
	assert.NotContains(t, second, Capability("tampered"),
		"mutating a returned slice must not affect the next caller")
	assert.Len(t, second, 5, "the full tier still permits five capabilities")
}

// Live: revocation and expiry are independent, and both must be honoured. Expiry
// is not revocation (a lapsed handshake is not a cut peer), so the two are
// exercised separately rather than through one fixture.
func TestRelationshipLiveHonoursRevocationAndExpirySeparately(t *testing.T) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Hour)
	future := now.Add(time.Hour)

	base := Relationship{ID: uuid.Must(uuid.NewV7()), Tier: TierFull}

	t.Run("neither set is live", func(t *testing.T) {
		r := base
		assert.True(t, r.Live(now))
	})

	t.Run("revoked is not live", func(t *testing.T) {
		r := base
		r.RevokedAt = &past
		assert.False(t, r.Live(now))
	})

	t.Run("expired is not live", func(t *testing.T) {
		r := base
		r.AgreementExpiresAt = &past
		assert.False(t, r.Live(now))
	})

	t.Run("expiring in the future is still live", func(t *testing.T) {
		r := base
		r.AgreementExpiresAt = &future
		assert.True(t, r.Live(now),
			"an agreement expiring later today is in force now")
	})

	// The boundary. now == expiry is NOT live: an agreement is in force for the
	// instant before it expires, and treating the boundary as live would make an
	// expired agreement usable for exactly one instant.
	t.Run("the expiry boundary itself is not live", func(t *testing.T) {
		r := base
		r.AgreementExpiresAt = &now
		assert.False(t, r.Live(now),
			"expiry is inclusive: at the expiry instant the agreement has ended")
	})

	// A nil expiry means "no expiry", NOT "expired at the zero time". A zero
	// time.Time read as an expiry in 1 AD, turning every non-expiring relationship
	// into an expired one -- and doing it silently, because every row would
	// agree with every other row.
	t.Run("a nil expiry means perpetual, not expired", func(t *testing.T) {
		r := base
		require.Nil(t, r.AgreementExpiresAt)
		assert.True(t, r.Live(now))
	})
}

func TestRelationshipCapabilitiesComeFromItsTier(t *testing.T) {
	r := Relationship{Tier: TierDiscovery}
	assert.Equal(t, TierDiscovery.Capabilities(), r.Capabilities())
	assert.True(t, r.AllowsTiers(TierDiscovery), "a relationship is at least its own tier")
}

// AllowsTiers exists as a method so a caller with a relationship in hand does not
// have to reach for AtLeast with the arguments in the order that is easy to swap.
func (r Relationship) AllowsTiers(t Tier) bool { return AtLeast(r.Tier, t) }

// validateRelationship refuses what SPEC §7.17.3 makes impossible. Each case is a
// real way the invariant breaks, not a restatement of the happy path.
func TestValidateRelationshipRefusesWhatMustNotExist(t *testing.T) {
	local := uuid.Must(uuid.NewV7())
	remote := uuid.Must(uuid.NewV7())

	t.Run("a relationship with itself", func(t *testing.T) {
		err := validateRelationship(local, local, TierFull, "sig")
		require.ErrorIs(t, err, ErrInvalidRelationship)
	})

	t.Run("an unsigned tier", func(t *testing.T) {
		err := validateRelationship(local, remote, TierFull, "")
		require.ErrorIs(t, err, ErrInvalidRelationship,
			"SPEC 7.17.3: a peer cannot be re-classified by a third instance, "+
				"which an unsigned tier cannot enforce")
	})

	t.Run("an unclassified tier", func(t *testing.T) {
		err := validateRelationship(local, remote, Tier("everything"), "sig")
		require.ErrorIs(t, err, ErrInvalidRelationship)
	})

	t.Run("a valid relationship passes", func(t *testing.T) {
		require.NoError(t, validateRelationship(local, remote, TierFull, "sig"))
	})
}

// The Go vocabulary and the schema's CHECK are the same list, enforced. This is
// the drift guard: a tier added to tier.go and not to migration 97 would apply to
// a state no peer row can hold, and a tier added to the CHECK and not to tier.go
// would be storable but unclassifiable -- granting nothing, silently.
//
// The CHECK is read from the migration SOURCE, not from a live database, so the
// test holds on a fresh checkout with no database running. A database-backed
// version of this assertion would pass on CI and fail on a laptop, which is the
// worse failure.
func TestTierVocabularyMatchesTheSchemaConstraint(t *testing.T) {
	const migPath = "../../database/migrations/postgres/97_peer_relationships.up.sql"

	body := readFile(t, migPath)

	// Pull the tier CHECK's IN list out of the migration text.
	const marker = `CHECK ("tier" IN (`
	idx := strings.Index(body, marker)
	require.NotEqual(t, -1, idx,
		"migration 97 must carry a CHECK on peer_relationships.tier; if the "+
			"constraint was renamed, fix this test rather than deleting it")

	rest := body[idx+len(marker):]
	end := strings.Index(rest, ")")
	require.NotEqual(t, -1, end, "unterminated CHECK IN list in migration 97")

	var fromSchema []string
	for _, part := range strings.Split(rest[:end], ",") {
		fromSchema = append(fromSchema, strings.Trim(strings.TrimSpace(part), "'"))
	}

	fromGo := TierVocabulary()
	sort.Strings(fromSchema)
	sorted := append([]string(nil), fromGo...)
	sort.Strings(sorted)

	assert.Equal(t, fromSchema, sorted,
		"the tier names in migration 97's CHECK and in tier.go must be the same "+
			"set; one added to only one side is storable-but-unclassifiable or "+
			"classifiable-but-unstorable")

	// AllTiers must also carry no duplicates, since it is what TierVocabulary
	// reports and a duplicate would make the count wrong while the set matched.
	assert.Len(t, sorted, len(AllTiers),
		"AllTiers contains a duplicate tier")
}

func TestKnownTierAcceptsExactlyTheVocabulary(t *testing.T) {
	for _, tier := range AllTiers {
		assert.True(t, KnownTier(tier), "%q must be a known tier", tier)
	}
	for _, bogus := range []Tier{"", "FULL", "Full", "everything", "mirror"} {
		assert.False(t, KnownTier(bogus), "%q must not be a known tier", bogus)
	}
}
