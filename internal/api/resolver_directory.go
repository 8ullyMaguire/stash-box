package api

// The instance finder's GraphQL surface (SPEC §7.25.7).
//
// WHAT THIS FILE DELIBERATELY DOES NOT HAVE, which is the point of it:
//
// There is no query or mutation here that accepts a user's taste. §7.25.7's design is that the
// quiz's fingerprint is computed in the BROWSER, the client downloads the aggregates published
// below, and the similarity arithmetic happens locally — so obtaining a match never requires
// telling this server anything about what the visitor likes.
//
// That is why InstanceDirectory is a list of what INSTANCES publish about themselves, and why the
// fit fields in the schema are null on every entry as served: this server does not know the
// visitor's taste and is not going to be told. The shape exists so the client has somewhere to put
// its own arithmetic, and so "every ranked result says why" is a property the TYPE has rather than
// a convention a UI is trusted to keep.
//
// TestTheServerHasNoEndpointThatAcceptsRawQuizAnswers in internal/service/directory scans this
// package and graphql/schema for an endpoint that would take quiz answers, so adding one here is a
// test failure rather than a review comment.
//
// ADDITIVE: every type and field is new, no existing field changes meaning, and nothing is widened
// to a union. SPEC §1 makes this schema a public compatibility surface for the Stash app.

import (
	"context"
	"fmt"
	"sort"
	"strconv"

	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/service/directory"
)

// directoryService returns the wired directory service.
//
// The error propagates rather than being swallowed, for the reason Factory.Theme's does: a wiring
// mistake that returns nil becomes a nil dereference at the first request, with nothing pointing
// back at the cause.
func directoryService(r *Resolver) (*directory.Service, error) {
	svc, err := r.services.Directory()
	if err != nil {
		return nil, fmt.Errorf("getting directory service: %w", err)
	}
	return svc, nil
}

// InstanceDirectory browses instances by their published taste profiles.
//
// READ-gated in the schema. The directory is public information by design — a list of instances
// and what they say about themselves — and gating it more tightly would only push people to fetch
// the same data from elsewhere.
func (r *queryResolver) InstanceDirectory(ctx context.Context, filters *models.InstanceDirectoryFilterInput) (*models.InstanceDirectory, error) {
	svc, err := directoryService(r.Resolver)
	if err != nil {
		return nil, err
	}

	f, limit, offset, err := directoryFilters(filters)
	if err != nil {
		return nil, err
	}

	listing, err := svc.List(ctx, f, limit, offset)
	if err != nil {
		return nil, err
	}

	out := &models.InstanceDirectory{
		Entries:        make([]models.InstanceDirectoryEntry, 0, len(listing.Entries)),
		Total:          listing.Total,
		InstancesTotal: listing.InstancesTotal,
		PublishedTotal: listing.PublishedTotal,
	}

	for _, e := range listing.Entries {
		// Fit and DoesntFit are left nil / empty. See the file header: the server cannot rank by
		// a fit it does not know, and a nil fit is the honest representation of "not computed
		// here" rather than a fabricated score.
		entry := models.InstanceDirectoryEntry{
			ID:              e.ID,
			Name:            e.Name,
			Fingerprint:     e.Fingerprint,
			HasProfile:      e.HasProfile,
			Signature:       e.Signature,
			SignatureStatus: signatureStatus(e.SignatureVerified),
			Metadata:        capabilitiesFromMetadata(e.Metadata),
			DoesntFit:       []models.InstanceFitReason{},
			SampleSize:      nil,
			ProfileAgeDays:  nil,
		}

		// NOT gated on HasProfile here, deliberately.
		//
		// An Entry that claims a confidence figure for a profile it has just said does not exist
		// is self-contradictory, and it would be a client showing a number for nothing -- so
		// directory.rowToEntry gates it (internal/service/directory/directory.go, `e.HasProfile &&
		// row.SampleSize`), and the SQL's ON clause yields all-NULL profile columns for an
		// unpublished profile so there is nothing here to gate anyway.
		//
		// I first wrote this gate in the resolver too, then removed it: a mutation that deleted
		// it left every test GREEN, which means it was a second guard on a value already guarded
		// and therefore had nothing to catch. Re-adding it would be a bound that cannot be got
		// wrong, which is the argument FOR having it, and also the reason a test can never prove
		// it -- so it belongs in one place, and the service is that place.
		if e.SampleSize != nil {
			v := *e.SampleSize
			entry.SampleSize = &v
		}
		if e.ProfileAgeDays != nil {
			v := *e.ProfileAgeDays
			entry.ProfileAgeDays = &v
		}

		out.Entries = append(out.Entries, entry)
	}

	return out, nil
}

// directoryFilters converts the GraphQL input into the service's Filters plus pagination.
//
// A BAD FILTER IS REFUSED rather than dropped. A filter the client believes it applied and the
// server silently ignored is worse than an error: the user narrows the finder to "English,
// permissive, accepting members" and gets back everything, and the only honest reading of that
// result is that the filter works.
func directoryFilters(in *models.InstanceDirectoryFilterInput) (directory.Filters, int, int, error) {
	var f directory.Filters

	// The service's own bounds, not gqlgen's: an out-of-range value is clamped there so a caller
	// cannot ask for the whole table. These defaults match the service's, and the service remains
	// the authority — this is only where the zero values are turned into something meaningful.
	limit, offset := 50, 0

	if in == nil {
		return f, limit, offset, nil
	}

	if in.Language != nil {
		v, err := nonEmptyFilter("language", *in.Language)
		if err != nil {
			return f, 0, 0, err
		}
		f.Language = &v
	}
	if in.ContentPolicy != nil {
		v, err := nonEmptyFilter("contentPolicy", *in.ContentPolicy)
		if err != nil {
			return f, 0, 0, err
		}
		f.ContentPolicy = &v
	}
	if in.AccessModel != nil {
		v, err := nonEmptyFilter("accessModel", *in.AccessModel)
		if err != nil {
			return f, 0, 0, err
		}
		f.AccessModel = &v
	}
	if in.ModerationStyle != nil {
		v, err := nonEmptyFilter("moderationStyle", *in.ModerationStyle)
		if err != nil {
			return f, 0, 0, err
		}
		f.ModerationStyle = &v
	}
	if in.AcceptingMembers != nil {
		v := *in.AcceptingMembers
		f.AcceptingMembers = &v
	}
	if in.MinUptime != nil {
		// NaN is refused rather than clamped. Unlike a weight, an out-of-range uptime is not a
		// noisy measurement: it is a comparison that will silently match or silently match
		// nothing, and a filter that quietly selects the entire directory is a wrong answer
		// presented as a right one. NaN is refused for the same reason it must be bounded
		// everywhere else -- every comparison against it is false.
		if *in.MinUptime < 0 || *in.MinUptime > 1 || *in.MinUptime != *in.MinUptime {
			return f, 0, 0, fmt.Errorf(
				"minUptime must be a fraction in [0,1]: got %s", strconv.FormatFloat(*in.MinUptime, 'g', -1, 64))
		}
		v := *in.MinUptime
		f.MinUptime = &v
	}
	if in.Limit != nil {
		limit = *in.Limit
	}
	if in.Offset != nil {
		offset = *in.Offset
	}

	return f, limit, offset, nil
}

// nonEmptyFilter refuses an empty or whitespace-only filter value.
//
// An empty string is a real hazard here rather than a cosmetic one: the SQL matches on
// `capability_profile ->> 'language' = $1`, and for an instance that has NOT declared a language
// that expression yields SQL NULL, which no equality ever matches — so `language: ""` would
// return nothing at all while looking like a filter on the empty string.
func nonEmptyFilter(name, value string) (string, error) {
	if value == "" {
		return "", fmt.Errorf("%s must not be empty; omit it to not filter by %s", name, name)
	}
	for _, r := range value {
		switch r {
		case ' ', '\t', '\n', '\r':
			return "", fmt.Errorf("%s must not be blank: got %q", name, value)
		}
	}
	return value, nil
}

// capabilitiesFromMetadata flattens a free-form capability document into the typed list the
// schema declares.
//
// SORTED, and that is not cosmetic: map iteration order is randomised in Go, so an unsorted
// conversion would return a different order on every request for an unchanged row. A client
// rendering capabilities as a list would then see spurious changes on every poll.
//
// Nested values are stringified rather than dropped: `{"limits": {"video": "4k"}}` becomes
// `limits` = `{"video":"4k"}`. A capability nobody declared is not a capability the instance does
// not have, so dropping it would be the opposite error.
func capabilitiesFromMetadata(md map[string]any) []models.InstanceCapability {
	out := make([]models.InstanceCapability, 0, len(md))
	for k, v := range md {
		out = append(out, models.InstanceCapability{
			Key:   k,
			Value: capabilityValue(v),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// capabilityValue renders a declared value as a string.
//
// json.Number and float64 both need care: a float64 renders as "0.5" but as "1e+06" for a large
// value, and an uptime of 99.99 must not come back as "99.989999999999994". json.Number keeps the
// literal the instance actually wrote.
func capabilityValue(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	default:
		return fmt.Sprint(t)
	}
}

// signatureStatus maps the service's tri-state verdict onto the schema's enum.
//
// nil becomes `unknown`, never `refuted`. The service uses nil for three distinct situations --
// no signature, no published key, or a row this build cannot reassemble -- and all three mean
// NOTHING WAS ESTABLISHED. Reporting them as `refuted` would tell a user an instance forged a
// profile when the truth is that nobody checked, which is the accusation the signing
// requirement exists to make evidence for.
func signatureStatus(verified *bool) models.SignatureStatus {
	switch {
	case verified == nil:
		return models.SignatureStatusUnknown
	case *verified:
		return models.SignatureStatusVerified
	default:
		return models.SignatureStatusRefuted
	}
}
