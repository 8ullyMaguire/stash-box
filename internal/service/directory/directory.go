// Package directory is the instance finder (SPEC §7.25.7, §7.25.8).
//
// THE PRIVACY PROPERTY IS THE DESIGN, and everything in this file follows from it. The user's
// taste fingerprint is computed in the browser from quiz answers the server never sees, so no
// endpoint anywhere in this package accepts raw quiz answers -- and there is a test asserting that
// ABSENCE, because a refusal that is only documented is not enforced.
//
// What the server publishes is an AGGREGATE: a population taste profile, sparse, signed, computed
// from instance-wide votes. Nothing here reads a per-user taste vector. A published profile is a
// statistic about a community, never a trace of a person.
//
// WHAT THE SERVER DOES NOT DO, deliberately:
//
//   - It does not RANK. Fit is computed by the client from the published set, because a match
//     that requires sending the user's taste to a server is not private. So this package lists
//     and explains; it does not score.
//
//   - It does not take payment, and there is no column a listing could be ordered by to buy
//     position. The one ordering the SQL has is by instance_id, which is a tie-break on identity.
//
//   - It does not treat an instance as existing only if it published taste. The listing LEFT
//     JOINs the profile, so an instance that declined to opt in appears with fit UNKNOWN rather
//     than vanishing. An INNER JOIN would turn "I chose not to share my taste" into "I do not
//     exist", which is a much stronger statement than the operator made.
//
// THE ANTI-CONCENTRATION SLOT. §7.25.7 requires surfacing "a smaller community that fits" so the
// largest instance is not automatically first. Applied on the CLIENT from this listing, for the
// same reason fit is: the slot has to be computed from the user's own fingerprint. The server's
// contribution is that it reports the DENOMINATOR -- how many instances exist -- because "smaller"
// is only meaningful relative to that, and a client cannot compute it without a count query.
package directory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/security/signing"
)

var (
	// ErrNoProfile is returned when the calling instance has never computed a profile.
	//
	// Distinct from a database failure because the two need different responses from the caller:
	// one is "you have not published yet" and the other is "the server is broken". Collapsing
	// them would make an instance with no profile indistinguishable from an outage.
	ErrNoProfile = errors.New("directory: this instance has no taste profile")

	// ErrUnsignedProfile is returned when a publish is attempted over an unsigned profile.
	//
	// §7.25.7: profiles are "signed and computed, not self-described -- an instance cannot claim
	// a taste its data does not show". An unsigned profile is exactly a self-description.
	ErrUnsignedProfile = errors.New("directory: an unsigned profile cannot be published")

	// ErrSampleSizeTooSmall is returned when a profile claims more confidence than its sample
	// supports. Not enforced in the schema, because what counts as "too small" is a policy this
	// package owns rather than an invariant every writer must satisfy -- a computed-but-
	// unpublished profile legitimately has a small sample, and only PUBLICATION claims confidence.
	ErrSampleSizeTooSmall = errors.New("directory: the sample is too small to publish as evidence")
)

// MinPublishSampleSize is the smallest sample whose profile may be published as evidence of a
// population taste.
//
// The floor exists because §7.25.7 requires uncertainty to be STATED rather than hidden, and the
// cheapest way to state it is to refuse to make a claim four votes cannot support. A profile
// below the floor can still be computed and inspected by its own operator; it just cannot be
// published, which is the honest outcome for a new instance rather than a failure.
const MinPublishSampleSize = 5

// Profile is an instance's published taste profile: a sparse vector plus the evidence for it.
type Profile struct {
	InstanceID uuid.UUID
	// Vector maps a taste key to a weight in [0,1]. Sparse, using the SAME key space as
	// elo.TasteVectorFor and instance_theme.vector, so a profile, a theme and a user's own taste
	// are directly comparable with no translation table.
	Vector map[string]float64
	// SampleSize is the number of votes the vector was computed from. It is reported, not just
	// stored: a client needs it to decide whether to show a confidence band.
	SampleSize int
	// Provenance records which keys contributed, and from how many votes each. It is what
	// distinguishes "40 keys from 4 votes" (over-fitted) from "40 keys from 40,000" (a
	// population), which SampleSize alone cannot.
	Provenance map[string]int
	// Signature is set only on a signed profile.
	Signature *string
	// Published is false for a computed-but-unpublished profile, which is the opt-in default.
	Published bool
}

// Service is the directory's service layer. It holds no state beyond its querier.
type Service struct {
	querier queries.Querier
}

// New returns a Service over q.
//
// A nil querier is refused rather than tolerated, for the same reason recommend does: a finder
// that silently returned an empty directory would be indistinguishable from a directory where
// nobody has published, and those need different responses from whoever is looking.
func New(q queries.Querier) (*Service, error) {
	if q == nil {
		return nil, errors.New("directory: a querier is required")
	}
	return &Service{querier: q}, nil
}

// ---------------------------------------------------------------- publishing

// PublishOptions is what a compute-and-publish call needs.
type PublishOptions struct {
	InstanceID uuid.UUID
	// Vector is the sparse taste key -> weight map.
	Vector map[string]float64
	// Provenance is taste key -> votes behind that key.
	Provenance map[string]int
	// SampleSize is the total sample the vector was computed from.
	SampleSize int
	// Signature must cover (vector, provenance, sample_size, computed_at). The caller computes
	// it: this package deliberately does not hold a signing key, because a service that both
	// signs and publishes can vouch for its own claims, which is the thing §7.25.7 rules out.
	Signature *string
}

// Compute stores a profile WITHOUT publishing it.
//
// Separate from Publish because recomputing from fresher votes is routine and must not make a
// profile public as a side effect -- "I kept the numbers fresh" is not consent to publish.
func (s *Service) Compute(ctx context.Context, opts PublishOptions) (*Profile, error) {
	if opts.InstanceID == uuid.Nil {
		return nil, errors.New("directory: an instance id is required")
	}

	vector, err := sanitiseVector(opts.Vector)
	if err != nil {
		return nil, err
	}
	provenance, err := sanitiseProvenance(opts.Provenance)
	if err != nil {
		return nil, err
	}

	row, err := s.querier.UpsertTasteProfile(ctx, queries.UpsertTasteProfileParams{
		InstanceID: opts.InstanceID,
		Vector:     mustJSON(vector),
		Provenance: mustJSON(provenance),
		SampleSize: opts.SampleSize,
		Signature:  opts.Signature,
	})
	if err != nil {
		return nil, fmt.Errorf("directory: storing the taste profile: %w", err)
	}
	return rowToProfile(row), nil
}

// Publish makes a computed profile visible.
//
// Refuses an unsigned profile and an under-sampled one, and the refusal names WHICH rule failed
// so an operator is not left guessing. Both refusals also exist in SQL or the schema; they are
// repeated here because a caller gets a usable error instead of a constraint name, and because a
// rule enforced in only one layer is a rule one future call path erases.
func (s *Service) Publish(ctx context.Context, instanceID uuid.UUID) (*Profile, error) {
	if instanceID == uuid.Nil {
		return nil, errors.New("directory: an instance id is required")
	}

	// Read first: the publish UPDATE's own predicates would return no row for either refusal,
	// and "no row" cannot tell an operator which rule they hit.
	existing, err := s.querier.GetOwnTasteProfile(ctx, instanceID)
	if err != nil {
		if errors.Is(err, pgxNoRows) {
			return nil, ErrNoProfile
		}
		return nil, fmt.Errorf("directory: reading the profile to publish: %w", err)
	}

	if existing.Signature == nil || *existing.Signature == "" {
		return nil, ErrUnsignedProfile
	}
	if existing.SampleSize < MinPublishSampleSize {
		return nil, fmt.Errorf("%w: %d votes, %d needed",
			ErrSampleSizeTooSmall, existing.SampleSize, MinPublishSampleSize)
	}

	row, err := s.querier.PublishTasteProfile(ctx, instanceID)
	if err != nil {
		if errors.Is(err, pgxNoRows) {
			// Reachable if the profile was withdrawn between the read and here. Reporting the
			// same "nothing to publish" is honest: there is genuinely nothing to publish now.
			return nil, ErrNoProfile
		}
		return nil, fmt.Errorf("directory: publishing the profile: %w", err)
	}
	return rowToProfile(row), nil
}

// Unpublish withdraws a profile from the directory without deleting it.
//
// "Shared only on opt-in" with no way back is not consent, so the operation has to be reversible
// and the withdrawn vector stays for the operator to inspect.
func (s *Service) Unpublish(ctx context.Context, instanceID uuid.UUID) (*Profile, error) {
	if instanceID == uuid.Nil {
		return nil, errors.New("directory: an instance id is required")
	}

	row, err := s.querier.UnpublishTasteProfile(ctx, instanceID)
	if err != nil {
		if errors.Is(err, pgxNoRows) {
			return nil, ErrNoProfile
		}
		return nil, fmt.Errorf("directory: withdrawing the profile: %w", err)
	}
	return rowToProfile(row), nil
}

// Own returns this instance's profile, published or not.
//
// Exposed at ADMIN and keyed by the CALLING instance, so a client cannot ask for another
// instance's unpublished profile. An operator needs to see what they computed in order to decide
// whether to publish it; refusing would make publishing a blind act.
func (s *Service) Own(ctx context.Context, instanceID uuid.UUID) (*Profile, error) {
	if instanceID == uuid.Nil {
		return nil, errors.New("directory: an instance id is required")
	}

	row, err := s.querier.GetOwnTasteProfile(ctx, instanceID)
	if err != nil {
		if errors.Is(err, pgxNoRows) {
			return nil, ErrNoProfile
		}
		return nil, fmt.Errorf("directory: reading the profile: %w", err)
	}
	return rowToProfile(row), nil
}

// ---------------------------------------------------------------- listing

// Filters are the directory's browsable facets (§7.25.7).
//
// Every field is a pointer or optional: a nil field means "not filtered", which is different from
// "filtered to the zero value". A bool for accepting-members cannot express "either", and a
// float for uptime cannot express "any", so both are optional.
type Filters struct {
	Language         *string
	ContentPolicy    *string
	AccessModel      *string
	ModerationStyle  *string
	AcceptingMembers *bool
	MinUptime        *float64
}

// Entry is one instance in the directory listing.
type Entry struct {
	ID          uuid.UUID
	Name        string
	Fingerprint string
	// HasProfile says whether a PUBLISHED profile exists. False does not mean the instance is
	// absent or invalid -- it means fit cannot be computed, and the client should say so rather
	// than rank it or hide it.
	HasProfile bool
	// SampleSize is nil when there is no published profile, so the client can distinguish
	// "no profile" from "a profile with no votes".
	SampleSize *int
	// Signature is the profile's signature, as published. Carried so a client can verify it
	// against the instance's OWN published keys if it wants to; this service verifies it too, and
	// the verdict is in SignatureVerified.
	Signature *string
	// SignatureVerified is TRUE, FALSE, or nil:
	//
	//   true  - the signature validates against a key this instance publishes
	//   false - it does not, so the profile's claims are not backed by its key
	//   nil   - there is no signature, or no published key to check it against, so it is UNKNOWN
	//
	// Three states, not two, because the honest answer here is often "I cannot tell": an instance
	// that published before it published a key, or one whose key this build cannot parse, has not
	// been caught forging anything. Collapsing that into false would accuse it, and collapsing it
	// into true would launder an unchecked claim.
	SignatureVerified *bool
	// ProfileAgeDays is nil when there is no profile. §7.25.7 requires uncertainty stated rather
	// than hidden, and a profile's age is the honest bound on how much it can be trusted: votes
	// keep arriving, so a stale profile describes a past population.
	ProfileAgeDays *int
	// Metadata is the instance's self-described capability profile, passed through verbatim and
	// NOT treated as trustworthy. §7.25.7's "signed and computed, not self-described" is about the
	// TASTE profile; language, content policy and access model are self-declared by every
	// directory in existence and there is no signature for them here.
	Metadata map[string]any
}

// Listing is a page of directory entries plus what the client needs to reason about it.
type Listing struct {
	Entries []Entry
	// Total is the number of instances matching the filters, ignoring pagination. Without it a
	// full page is indistinguishable from everything.
	Total int
	// InstancesTotal is how many instances exist at all, published or not. The anti-concentration
	// slot needs this DENOMINATOR: "a smaller community that fits" only means something relative
	// to how many there are, and a client cannot derive it from a page.
	InstancesTotal int
	// PublishedTotal is how many have published a taste profile. Distinguishes "the directory is
	// empty" from "the finder is broken", which an empty listing alone cannot.
	PublishedTotal int
}

// maxPageSize bounds a listing.
//
// Same reason recommend bounds its ranking: an unbounded directory query is a denial-of-service
// vector on a table any instance can add rows to. 200 is more than any finder UI renders.
const maxPageSize = 200

// List returns a page of directory entries matching filters.
//
// NOT ordered by fit, because this package does not compute fit -- the client does, locally, from
// the user's own fingerprint. Ordering here would either be a ranking (forbidden) or a lie about
// one.
func (s *Service) List(ctx context.Context, filters Filters, limit, offset int) (*Listing, error) {
	if limit <= 0 || limit > maxPageSize {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}

	rows, err := s.querier.ListDirectoryInstances(ctx, filtersToParams(filters, limit, offset))
	if err != nil {
		return nil, fmt.Errorf("directory: listing instances: %w", err)
	}

	total, err := s.querier.CountDirectoryInstances(ctx, filtersToCountParams(filters))
	if err != nil {
		return nil, fmt.Errorf("directory: counting instances: %w", err)
	}

	instancesTotal, err := s.querier.CountInstances(ctx)
	if err != nil {
		return nil, fmt.Errorf("directory: counting instances: %w", err)
	}

	publishedTotal, err := s.querier.CountPublishedTasteProfiles(ctx)
	if err != nil {
		return nil, fmt.Errorf("directory: counting published profiles: %w", err)
	}

	out := &Listing{
		Entries:        make([]Entry, 0, len(rows)),
		Total:          int(total),
		InstancesTotal: int(instancesTotal),
		PublishedTotal: int(publishedTotal),
	}
	for _, row := range rows {
		out.Entries = append(out.Entries, rowToEntry(row))
	}
	return out, nil
}

// PublishedProfiles returns every published profile, for the client-side match.
//
// This is the privacy property in one function: the client downloads AGGREGATE profiles and
// computes similarity itself, so the user's taste never has to be sent to a server to obtain a
// match. Ordered by instance_id -- identity, not merit -- because ordering here would be a
// ranking.
func (s *Service) PublishedProfiles(ctx context.Context) ([]Profile, error) {
	rows, err := s.querier.ListPublishedTasteProfiles(ctx)
	if err != nil {
		return nil, fmt.Errorf("directory: listing published profiles: %w", err)
	}

	out := make([]Profile, 0, len(rows))
	for _, row := range rows {
		out = append(out, *rowToProfile(row))
	}
	return out, nil
}

// ---------------------------------------------------------------- conversion

// rowToEntry converts a generated row to a domain Entry.
func rowToEntry(row queries.ListDirectoryInstancesRow) Entry {
	e := Entry{
		ID:          row.ID,
		Name:        row.Name,
		Fingerprint: row.Fingerprint,
		// A published profile is what the LEFT JOIN's ON clause selected, so a non-nil
		// published_at is exactly "this instance has published". Anything else -- including a
		// signed-but-withdrawn profile -- means fit is not computable.
		HasProfile: row.PublishedAt.Valid,
		Metadata:   decodeObject(row.CapabilityProfile),
	}
	// GATED ON HasProfile, not merely on the column being non-nil.
	//
	// The SQL's ON clause (`p.published_at IS NOT NULL`) already yields all-NULL profile columns
	// for an unpublished profile, so today these two conditions cannot disagree. Gating anyway is
	// because an Entry that says HasProfile=false while carrying a sample size is internally
	// inconsistent, and a client rendering both would show a confidence figure for a profile it
	// was just told does not exist. Making the conversion self-consistent means that even a future
	// query which joins more loosely cannot produce that state.
	if e.HasProfile && row.SampleSize != nil {
		v := *row.SampleSize
		e.SampleSize = &v
	}
	// The signature verdict, computed HERE rather than at publish time.
	//
	// At publish time the instance signs with its own private key, so verifying then would check a
	// signature against the key of the party that just produced it -- which proves nothing. This is
	// where the claim reaches a stranger, and it is the only place a verdict changes what a reader
	// can conclude.
	//
	// Carried on the Entry so the GraphQL surface can expose it, rather than swallowed here: a
	// reader that cannot see the verdict has no way to act on it, and §7.25.7's "signed and
	// computed, not self-described" is only a guarantee if the check is visible.
	if e.HasProfile {
		e.Signature = row.Signature
		e.SignatureVerified = verifyRowSignature(row)
	}

	if row.PublishedAt.Valid && row.ComputedAt.Valid {
		days := int(row.PublishedAt.Time.Sub(row.ComputedAt.Time).Hours() / 24)
		// Negative when computed_at is after published_at, which the schema permits and a clock
		// change can produce. Clamped to 0 rather than reported: "-3 days old" is a statement
		// about nothing, and a client rendering it would show a nonsense age.
		if days < 0 {
			days = 0
		}
		e.ProfileAgeDays = &days
	}
	return e
}

// rowToProfile converts a generated row to a domain Profile.
//
// Distinct from the row type so the service layer cannot reach a database column it has no
// business reading -- the same boundary federation.FromRow draws.
func rowToProfile(row queries.InstanceTasteProfile) *Profile {
	p := &Profile{
		InstanceID: row.InstanceID,
		Vector:     decodeWeights(row.Vector),
		SampleSize: row.SampleSize,
		Provenance: decodeCounts(row.Provenance),
		Signature:  row.Signature,
		Published:  row.PublishedAt.Valid,
	}
	return p
}

func filtersToParams(f Filters, limit, offset int) queries.ListDirectoryInstancesParams {
	p := queries.ListDirectoryInstancesParams{
		FilterLanguage:        f.Language,
		FilterContentPolicy:   f.ContentPolicy,
		FilterAccessModel:     f.AccessModel,
		FilterModerationStyle: f.ModerationStyle,
		LimitCount:            int32(limit),
		OffsetCount:           int32(offset),
	}
	if f.AcceptingMembers != nil {
		p.AcceptingMembers = pgtype.Bool{Bool: *f.AcceptingMembers, Valid: true}
	}
	if f.MinUptime != nil {
		p.MinUptime = pgtype.Float8{Float64: *f.MinUptime, Valid: true}
	}
	return p
}

func filtersToCountParams(f Filters) queries.CountDirectoryInstancesParams {
	p := queries.CountDirectoryInstancesParams{}
	if f.Language != nil {
		p.FilterLanguage = f.Language
	}
	if f.ContentPolicy != nil {
		p.FilterContentPolicy = f.ContentPolicy
	}
	if f.AccessModel != nil {
		p.FilterAccessModel = f.AccessModel
	}
	if f.ModerationStyle != nil {
		p.FilterModerationStyle = f.ModerationStyle
	}
	if f.AcceptingMembers != nil {
		p.AcceptingMembers = pgtype.Bool{Bool: *f.AcceptingMembers, Valid: true}
	}
	if f.MinUptime != nil {
		p.MinUptime = pgtype.Float8{Float64: *f.MinUptime, Valid: true}
	}
	return p
}

// ---------------------------------------------------------------- hygiene

// sanitiseVector bounds every weight to [0,1] and drops NaN.
//
// The bound matters because these weights are multiplied by a client's fit computation and summed
// across keys, so an out-of-range weight does not fail -- it silently distorts a score. NaN needs
// its own case: it has no position on an interval and every comparison against it is false, so it
// passes a naive bounds check and then poisons whatever it multiplies.
func sanitiseVector(in map[string]float64) (map[string]float64, error) {
	out := make(map[string]float64, len(in))
	for k, v := range in {
		key, err := sanitiseKey(k)
		if err != nil {
			return nil, err
		}
		out[key] = unit(v)
	}
	return out, nil
}

// sanitiseProvenance refuses a NEGATIVE vote count.
//
// A negative count is not "unknown", it is a claim that a key was derived from minus votes, and
// carrying it into a published profile would let a caller claim evidence it does not have.
func sanitiseProvenance(in map[string]int) (map[string]int, error) {
	out := make(map[string]int, len(in))
	for k, v := range in {
		key, err := sanitiseKey(k)
		if err != nil {
			return nil, err
		}
		if v < 0 {
			return nil, fmt.Errorf("directory: provenance for %q is %d votes; a negative count "+
				"is a claim about evidence that does not exist", key, v)
		}
		out[key] = v
	}
	return out, nil
}

// sanitiseKey refuses an empty or over-long taste key.
//
// Not paranoia about the taste space: the key is what a client matches on, so an empty key is a
// row that compares equal to nothing and a very long one is a payload. The limit is generous
// because a legitimate key is "tag:<uuid>" -- short by construction.
func sanitiseKey(k string) (string, error) {
	if k == "" {
		return "", errors.New("directory: a taste key cannot be empty")
	}
	const maxKeyLen = 128
	if len(k) > maxKeyLen {
		return "", fmt.Errorf("directory: taste key %q is %d bytes, over the %d limit",
			k[:32], len(k), maxKeyLen)
	}
	return k, nil
}

// unit bounds v to [0,1], failing NaN to 0.
//
// The same rule elo's clampRange uses and for the same reason.
func unit(v float64) float64 {
	switch {
	case v != v: // NaN
		return 0
	case v < 0:
		return 0
	case v > 1:
		return 1
	default:
		return v
	}
}

// mustJSON marshals a value that cannot fail to marshal: maps of string to float64 and string to
// int. A NaN would fail here, and unit() has already removed every NaN before this is reached --
// which is the reason sanitiseVector runs first rather than alongside.
func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		// Unreachable given the types above, and returning an empty object beats panicking in a
		// request path: an empty vector is the honest "no taste" state and is publishable.
		return []byte("{}")
	}
	return b
}

// decodeWeights parses a stored vector, returning an empty map on anything unparseable.
//
// A malformed row degrades to "no taste" rather than failing the listing. The database has a
// CHECK on jsonb_typeof but not on the contents, so this is reachable, and one broken profile
// must not take the whole directory down for every other instance.
func decodeWeights(raw []byte) map[string]float64 {
	out := map[string]float64{}
	if len(raw) == 0 {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]float64{}
	}
	for k, v := range out {
		out[k] = unit(v)
	}
	return out
}

// decodeCounts parses stored provenance, tolerating a missing or malformed document.
func decodeCounts(raw []byte) map[string]int {
	out := map[string]int{}
	if len(raw) == 0 {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]int{}
	}
	return out
}

// decodeObject parses a JSONB document into a map, tolerating anything that is not an object.
func decodeObject(raw []byte) map[string]any {
	out := map[string]any{}
	if len(raw) == 0 {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{}
	}
	return out
}

// pgxNoRows is the sentinel for "no row", aliased so this file does not import pgx directly for
// one comparison.
//
// errors.Is against it is what distinguishes a missing profile from a database failure, and
// getting that wrong is what makes "you have not published yet" render as a server error.
var pgxNoRows = pgx.ErrNoRows

// the database's, deliberately.

// verifyRowSignature checks a row's signature against the keys that row's instance publishes.
//
// Three outcomes, mapped to the tri-state Entry.SignatureVerified:
//
//	verified   -> the signature validates against one of the instance's published keys
//	notVerified -> a signature exists and NO published key validates it
//	unknown    -> no signature, or no usable key, so nothing was checked
//
// "unknown" is not a softer "verified". An instance that published before it published a key has
// not been caught forging anything, and reporting false would accuse it -- while reporting true
// would launder a claim nobody checked. A client can render that distinction; it cannot invent it.
func verifyRowSignature(row queries.ListDirectoryInstancesRow) *bool {
	keys, ok := parseFederationKeys(row.FederationKeys)
	if !ok || len(keys) == 0 {
		return nil
	}
	if row.Signature == nil || *row.Signature == "" {
		return nil
	}

	claim := signing.Profile{
		Vector:     decodeWeights(row.Vector),
		Provenance: decodeCounts(row.Provenance),
	}
	// A nil SampleSize or an invalid ComputedAt would make the claim differ from what was signed,
	// so those rows are UNKNOWN rather than falsely "not verified": the row cannot be reassembled
	// into the bytes that were signed, which is a gap in the reader, not evidence of forgery.
	if row.SampleSize == nil || !row.ComputedAt.Valid {
		return nil
	}
	claim.SampleSize = *row.SampleSize
	claim.ComputedAt = row.ComputedAt.Time

	if err := signing.Verify(*row.Signature, claim, keys); err != nil {
		// ErrMalformedKey lands here too, and it is deliberately reported as UNKNOWN rather than
		// not-verified: the verifier could not read its own key material, which is an operator
		// problem on THIS instance and says nothing about the profile being examined.
		if errors.Is(err, signing.ErrMalformedKey) {
			return nil
		}
		f := false
		return &f
	}

	t := true
	return &t
}

// parseFederationKeys reads the published key array.
//
// The shape is open -- federation_keys is JSONB holding whatever the instance published -- so a
// document that does not parse, or an entry that is not an object, yields no keys rather than an
// error. One instance's malformed key list must not fail the whole directory listing, and it
// cannot be allowed to look like a verified profile either, which is why this returns ok=false and
// the caller maps that to UNKNOWN.
func parseFederationKeys(raw []byte) ([]signing.Key, bool) {
	if len(raw) == 0 {
		return nil, false
	}

	var docs []struct {
		// Both spellings are accepted because the column predates this consumer and other
		// writers may have used either. Refusing one would make a correctly published key
		// unreadable, which reads as "unsigned" rather than as a spelling mistake.
		Key   string `json:"key"`
		Value string `json:"value"`
		Label string `json:"label"`
	}
	if err := json.Unmarshal(raw, &docs); err != nil {
		return nil, false
	}

	out := make([]signing.Key, 0, len(docs))
	for _, doc := range docs {
		v := doc.Value
		if v == "" {
			v = doc.Key
		}
		if v == "" {
			continue
		}
		out = append(out, signing.Key{Value: v, Label: doc.Label})
	}
	return out, true
}
