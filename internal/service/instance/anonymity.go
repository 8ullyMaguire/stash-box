// Personal nodes and anonymity levels. Phase 4 Step 8 (SPEC §7.18.5).
//
//	"A user may run a personal node with a full metadata database, a local
//	 library, and optional federation, and may contribute storage to the mesh
//	 for reputation. Users choose an anonymity level -- fully anonymous
//	 (onion-routed metadata, no account), pseudonymous (account plus signed
//	 reputation key), or open. THE DEFAULT FOR A NEW USER IS PSEUDONYMOUS WITH
//	 NO CONTENT SHARING UNTIL OPT-IN."
//
// The last sentence is a SAFETY property, and this file's job is to make it one.

package instance

import (
	"context"
	"errors"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/stashapp/stash-box/internal/queries"
)

// AnonymityLevel is one of §7.18.5's three levels.
type AnonymityLevel string

const (
	// LevelAnonymous: "fully anonymous (onion-routed metadata, no account)".
	LevelAnonymous AnonymityLevel = "anonymous"
	// LevelPseudonymous: "pseudonymous (account plus signed reputation key)".
	// §7.18.5's default for a new user.
	LevelPseudonymous AnonymityLevel = "pseudonymous"
	// LevelOpen: "open". Identifiable and discoverable.
	LevelOpen AnonymityLevel = "open"
)

// DefaultAnonymityLevel is §7.18.5's stated default: pseudonymous.
//
// Named as a constant rather than only living in the schema's absence of a
// DEFAULT, because there are two places a new user's settings can come from --
// the schema and this function -- and a test that checked only one of them would
// pass while the other said something different.
const DefaultAnonymityLevel = LevelPseudonymous

// DefaultContentSharing is §7.18.5's "no content sharing": false, until opt-in.
//
// The DEFAULT in the schema is also false, and both must agree. A schema default of
// false with a service that wrote true would be safe in the schema and unsafe in
// practice, which is the failure the named test exists to catch.
const DefaultContentSharing = false

var (
	ErrAnonymityLevelUnknown = errors.New("instance: anonymity level is not one of " +
		"anonymous, pseudonymous, open (7.18.5 defines exactly these three)")
	ErrNoAnonymitySettings = errors.New("instance: user has no anonymity settings")
)

// Valid reports whether a level is one §7.18.5 defines.
//
// An allow-list, not a "not empty" check, for the reason every other allow-list in
// this phase is: an unrecognised level string would otherwise be stored and then
// interpreted by whichever read site happened to see it, and the levels have
// different trust consequences, so an unknown one is not a safe default.
func (l AnonymityLevel) Valid() bool {
	switch l {
	case LevelAnonymous, LevelPseudonymous, LevelOpen:
		return true
	}
	return false
}

// Discoverable reports whether peers may find a user at this level.
//
// "open" and "pseudonymous" are; "fully anonymous" is not -- that is what
// onion-routed metadata means. Returned as a METHOD rather than read inline at
// call sites, because a caller comparing level strings to decide discoverability
// is one typo away from making anonymous users discoverable.
func (l AnonymityLevel) Discoverable() bool {
	return l == LevelOpen || l == LevelPseudonymous
}

// PublishesByDefault reports whether a level's users publish their reputation key
// without asking.
//
// False for all three, deliberately. §7.18.5 describes pseudonymous as "account
// plus signed reputation key" -- the user HAS a key, and may sign with it locally,
// without publishing where to find it. Publishing is a separate act with a
// different consequence, so no level implies it.
func (l AnonymityLevel) PublishesByDefault() bool { return false }

// AnonymitySettings is a user's stored choice.
type AnonymitySettings = queries.AnonymitySetting

// DefaultSettings returns §7.18.5's default, for a user who has chosen nothing.
//
// This is the function the named test pins. It is what a user gets who has not
// been asked and has not answered: pseudonymous, sharing nothing, key unpublished.
func DefaultSettings(user uuid.UUID) AnonymitySettings {
	return AnonymitySettings{
		UserID:               user,
		AnonymityLevel:       string(DefaultAnonymityLevel),
		ContentSharing:       DefaultContentSharing,
		PublishReputationKey: false,
	}
}

// SetAnonymity records a user's choice.
//
// Every write goes through here rather than straight to the query, because this is
// where the level is validated -- and an unvalidated level is a row that later
// reads cannot interpret.
func (s *Service) SetAnonymity(ctx context.Context, user uuid.UUID, level AnonymityLevel,
	contentSharing, publishKey bool) (*AnonymitySettings, error) {

	if !level.Valid() {
		return nil, ErrAnonymityLevelUnknown
	}

	// Refusing sharing at the anonymous level, rather than silently accepting it.
	//
	// §7.18.5's anonymous level is "fully anonymous (onion-routed metadata, no
	// account)" -- sharing content means publishing it in the clear, with an account
	// attached, which is the opposite of the level. A user at this level asking to
	// share has either misunderstood the level or is asking for something the level
	// does not permit, and BOTH are better answered by a refusal than by a row that
	// says "anonymous, and sharing".
	//
	// The alternative -- accepting it and letting the level mean whatever the last
	// writer said -- is the same class of bug as EffectiveWeight returning 1.0 for
	// an empty attestation: the value contradicts the field it is stored in.
	if level == LevelAnonymous && contentSharing {
		return nil, ErrAnonymityLevelUnknown
	}

	row, err := s.queries.UpsertAnonymitySettings(ctx, queries.UpsertAnonymitySettingsParams{
		UserID:               user,
		AnonymityLevel:       string(level),
		ContentSharing:       contentSharing,
		PublishReputationKey: publishKey,
	})
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// SetDefaultAnonymity records §7.18.5's default for a user who has chosen
// nothing.
//
// A distinct function from SetAnonymity with level=DefaultAnonymityLevel, because
// "the user chose pseudonymous" and "the user was given pseudonymous because we
// ask everyone" are different facts, and only the second may be overwritten without
// an explicit request. This one exists so the default has exactly ONE path.
func (s *Service) SetDefaultAnonymity(ctx context.Context, user uuid.UUID) (*AnonymitySettings, error) {
	return s.SetAnonymity(ctx, user, DefaultAnonymityLevel, DefaultContentSharing, false)
}

// Anonymity returns a user's settings.
//
// A user with NO row gets §7.18.5's default rather than an error. The reasoning:
// the row is absent because the user has not chosen, and §7.18.5 says what an
// unchosen user gets. Returning an error would push every read site into the same
// "if ErrNoAnonymitySettings, use the default" dance, and one that forgot would
// treat a user who never chose as having chosen nothing at all -- the opposite of
// pseudonymous-with-no-sharing.
func (s *Service) Anonymity(ctx context.Context, user uuid.UUID) (*AnonymitySettings, error) {
	row, err := s.queries.GetAnonymitySettings(ctx, user)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// No row means the user has CHOSEN NOTHING, and §7.18.5 says what an
			// unchosen user gets. Returning the default rather than an error is the
			// safe direction for the same reason it matters on the write path: a
			// caller that treated "no settings" as an error and fell back to
			// something permissive would leak, and one that fell back to nothing
			// would deny the user the reputation and contribution features §7.18.5
			// gives them at the pseudonymous level.
			def := DefaultSettings(user)
			return &def, nil
		}
		return nil, err
	}
	return &row, nil
}

// FederatingUsers lists the users who are federating, i.e. NOT at the fully
// anonymous level.
//
// This exists so ListFederatingUsers has a CALLER. The query was written, generated
// and correct, and a mutation removing its `anonymity_level <> 'anonymous'` filter
// SURVIVED -- because the integration test that claimed to cover the exclusion
// wrote its own inline copy of the SQL instead of calling the query, so it tested
// its own SQL rather than the query's. A query with no caller and no honest test is
// dead code: the exclusion was documented in three places and verified in none.
func (s *Service) FederatingUsers(ctx context.Context) ([]AnonymitySettings, error) {
	return s.queries.ListFederatingUsers(ctx)
}

// Discoverable reports whether a user may be found by peers.
//
// Reads the stored level and defers to Level.Discoverable, rather than comparing
// strings here. The point of the method is that this decision has ONE home.
func (s *Service) Discoverable(ctx context.Context, user uuid.UUID) (bool, error) {
	row, err := s.Anonymity(ctx, user)
	if err != nil {
		return false, err
	}
	return AnonymityLevel(row.AnonymityLevel).Discoverable(), nil
}

// ClearAnonymity removes a user's settings, returning them to the default.
//
// NOT a delete of what they chose in general: a user who wants the DEFAULT back
// gets it, and the row's absence is what "back to the default" means. There is no
// FK from anonymity_settings to users (a fully anonymous user has no account), so
// account deletion calls this explicitly rather than relying on a cascade.
func (s *Service) ClearAnonymity(ctx context.Context, user uuid.UUID) error {
	return s.queries.DeleteAnonymitySettings(ctx, user)
}

// StorageContribution is one offer of capacity to the mesh (§7.18.5).
type StorageContribution = queries.StorageContribution

// ContributeStorage records a user's offer of capacity, optionally tied to a scene.
//
// §7.18.5: "may contribute storage to the mesh for reputation".
//
// The scene is OPTIONAL and the two cases are not merged. A contribution tied to a
// scene is a claim about WHY the capacity was offered -- rare content, an
// endangered scene -- and one that is not tied is a general contribution to mesh
// capacity. Collapsing them would lose the claim, which is the half an operator
// reads.
//
// Passing uuid.Nil for scene records a general contribution. Not a sentinel string
// and not a second function: one function with a nil-able parameter, because the
// two cases write the same row shape.
func (s *Service) ContributeStorage(ctx context.Context, user uuid.UUID,
	bytes int64, scene uuid.UUID) (*StorageContribution, error) {

	// Refused here as well as by the CHECK, for the same reason as every other
	// guard in this phase: a check that is only in the schema is invisible to a
	// reader of the Go code, and a check that is only in the Go code is invisible
	// to a SQL writer.
	if bytes <= 0 {
		return nil, ErrInvalidRelationship
	}

	id := uuid.Must(uuid.NewV7())

	var (
		row StorageContribution
		err error
	)
	if scene == uuid.Nil {
		row, err = s.queries.UpsertStorageContribution(ctx, queries.UpsertStorageContributionParams{
			ID:           id,
			UserID:       user,
			BytesOffered: bytes,
			SceneID:      uuid.NullUUID{},
		})
	} else {
		row, err = s.queries.UpsertTiedStorageContribution(ctx, queries.UpsertTiedStorageContributionParams{
			ID:           id,
			UserID:       user,
			BytesOffered: bytes,
			SceneID:      uuid.NullUUID{UUID: scene, Valid: true},
		})
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// WithdrawStorage removes a contribution.
//
// The scene argument is nil-able for the same reason ContributeStorage's is: a
// general contribution has no scene, and the lookup uses IS NOT DISTINCT FROM so
// that asking for the general contribution actually finds it.
func (s *Service) WithdrawStorage(ctx context.Context, user, scene uuid.UUID) error {
	null := uuid.NullUUID{}
	if scene != uuid.Nil {
		null = uuid.NullUUID{UUID: scene, Valid: true}
	}
	return s.queries.DeleteStorageContribution(ctx, queries.DeleteStorageContributionParams{
		UserID:  user,
		SceneID: null,
	})
}

// ContributionFor returns a user's contribution for a scene, or for the mesh in
// general when scene is nil.
func (s *Service) ContributionFor(ctx context.Context, user, scene uuid.UUID) (*StorageContribution, error) {
	null := uuid.NullUUID{}
	if scene != uuid.Nil {
		null = uuid.NullUUID{UUID: scene, Valid: true}
	}
	row, err := s.queries.GetStorageContribution(ctx, queries.GetStorageContributionParams{
		UserID:  user,
		SceneID: null,
	})
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// ContributionsForScene answers §7.18.2's preservation question: which users are
// backing this endangered scene, and with how much.
func (s *Service) ContributionsForScene(ctx context.Context, scene uuid.UUID) ([]StorageContribution, error) {
	// A valid NullUUID, because the query's predicate is scene_id = $1 and this
	// function is only ever called for a specific scene -- never for the mesh in
	// general. Passing uuid.NullUUID{} here would match no rows, which is the
	// correct SQL behaviour for =NULL but the wrong behaviour for this function:
	// asking "who backs this scene" must never silently answer "nobody".
	rows, err := s.queries.ListStorageContributionsForScene(ctx,
		uuid.NullUUID{UUID: scene, Valid: true})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// TotalStorageContributed is the reputation input from §7.18.5.
func (s *Service) TotalStorageContributed(ctx context.Context) (int64, error) {
	// A bare int64: sqlc returns the scalar directly when a query has one column and
	// no FROM-dependency on a row type, so there is no .Total to read.
	total, err := s.queries.TotalStorageContributed(ctx)
	if err != nil {
		return 0, err
	}
	return total, nil
}
