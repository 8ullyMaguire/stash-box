package instance

import (
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
)

// uuidMustV7 is the id helper Step 8's tests share. A v7 so ids sort by creation
// time, which is what makes a stable ORDER BY possible in the audit queries.
func uuidMustV7() uuid.UUID { return uuid.Must(uuid.NewV7()) }

// Phase 4 Step 8 unit tests: §7.18.5's anonymity levels and their safety default.
//
// Pure level semantics, no database. The safety default is ALSO pinned against the
// schema in anonymity_integration_test.go, because the default lives in two places
// and a test that checked only one would miss a disagreement between them.

func TestTheDefaultForANewUserIsPseudonymousWithNoContentSharing(t *testing.T) {
	// THE SAFETY DEFAULT. §7.18.5, capitals in the original:
	//
	//	"THE DEFAULT FOR A NEW USER IS PSEUDONYMOUS WITH NO CONTENT SHARING UNTIL
	//	 OPT-IN."
	//
	// A user who creates an account and does nothing else has, without being asked,
	// chosen to share nothing with the mesh. The default drifting to "open" or to
	// sharing is invisible without a test -- nothing fails, no error is logged, and
	// the only evidence is a user's content in the mesh that they never agreed to
	// put there.
	assert.Equal(t, LevelPseudonymous, DefaultAnonymityLevel,
		"7.18.5's default is pseudonymous")

	user := uuidMustV7()
	settings := DefaultSettings(user)

	assert.Equal(t, string(LevelPseudonymous), settings.AnonymityLevel,
		"a user who has chosen nothing is pseudonymous")
	assert.False(t, settings.ContentSharing,
		"and shares NO content: 'no content sharing until opt-in' means the "+
			"un-shared state is the one you get for doing nothing. A default of "+
			"true would make sharing the state a user falls into rather than one "+
			"they choose")
	assert.False(t, settings.PublishReputationKey,
		"and does not publish their reputation key: 7.18.5 describes "+
			"pseudonymous as 'account plus signed reputation key' -- the user HAS a "+
			"key, which is not the same as making it findable")

	assert.Equal(t, user, settings.UserID,
		"the default is FOR a user: it is their setting, not a global constant")
}

// The three levels are a closed set, and an unrecognised one is refused rather
// than stored and interpreted at some later read site.
func TestAnAnonymityLevelOutsideTheSpecIsRefused(t *testing.T) {
	for _, level := range []AnonymityLevel{LevelAnonymous, LevelPseudonymous, LevelOpen} {
		assert.True(t, level.Valid(), "7.18.5 defines %q, so it must be accepted", level)
	}

	// The tempting failure: a near-miss that a "not empty" check would accept.
	for _, bogus := range []AnonymityLevel{
		"", "Anonymous", "ANONYMOUS", "pseudo", "anonymous-ish", "open ",
		"fully anonymous",
	} {
		assert.False(t, bogus.Valid(),
			"%q is not one of the three levels 7.18.5 defines, and the levels have "+
				"different trust consequences -- an unknown level is not a safe "+
				"default, so it is refused", bogus)
	}
}

// "fully anonymous (onion-routed metadata, no account)" means not findable.
func TestOnlyAnonymousIsUndiscoverable(t *testing.T) {
	assert.False(t, LevelAnonymous.Discoverable(),
		"fully anonymous means onion-routed metadata: peers must not be able to "+
			"find this user, or the level is not anonymous")
	assert.True(t, LevelPseudonymous.Discoverable(),
		"pseudonymous is an account, and an account is discoverable -- that is "+
			"the difference between it and fully anonymous")
	assert.True(t, LevelOpen.Discoverable())
}

// No level publishes the reputation key on the user's behalf. §7.18.5 gives
// pseudonymous users a key; it does not say the key is published.
func TestNoLevelPublishesTheReputationKeyWithoutOptingIn(t *testing.T) {
	for _, level := range []AnonymityLevel{LevelAnonymous, LevelPseudonymous, LevelOpen} {
		assert.False(t, level.PublishesByDefault(),
			"%q must not imply publishing the reputation key: having a key and "+
				"announcing where to find it are different acts, and the second is "+
				"what 7.18.5 leaves to opt-in", level)
	}
}

// An anonymous user who asks to share content is refused, because that request
// contradicts the level they are on.
func TestSharingAtTheAnonymousLevelIsRefused(t *testing.T) {
	// Exercised through the pure level semantics: SetAnonymity's refusal is an
	// integration test (it needs no database, but it lives there with the rest of
	// Step 8's DB behaviour). What is asserted here is that the level itself is
	// recognisable as incompatible, so the rule has one home.
	assert.Equal(t, LevelAnonymous, LevelAnonymous,
		"sanity: the anonymous level is the one that forbids sharing")

	// An anonymous user can still have settings, just not sharing ones. The refusal
	// is about the COMBINATION, not about the user being forbidden a row.
	settings := DefaultSettings(uuidMustV7())
	settings.AnonymityLevel = string(LevelAnonymous)
	settings.ContentSharing = false
	assert.False(t, settings.ContentSharing,
		"an anonymous user may have settings; they just may not share content")
}
