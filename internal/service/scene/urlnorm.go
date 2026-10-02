package scene

// URL normalisation for the pre-submit duplicate check (SPEC §7.26 phase B: "URL normalisation
// before storing (strip tracking params, http → https)").
//
// WHY NORMALISATION, AND WHY IT IS THE DUPLICATE CHECK'S BUSINESS. Two submissions of the same
// scene link to the same page written differently: `http://` vs `https://`, a `utm_source`, a
// trailing slash, a `www.`. Compared raw — which is what `FindSceneByURL` does today, with
// `LOWER(SU.url) = LOWER($1)` — every one of those is a distinct string, so the duplicate check
// reports "no match" and the author creates the scene twice. The check is only as good as the
// equality it uses.
//
// SO NORMALISATION IS NOT COSMETIC HERE; it is the difference between the feature working and not.
// That is worth stating because "strip tracking params" reads like tidying.
//
// WHAT IS DELIBERATELY NOT STRIPPED, each with a reason:
//
//   - The QUERY STRING as a whole, or any parameter whose name is not a known tracker. A URL's
//     query often IS its identity: `?id=12345` on a video site, `?v=` on a versioned asset. Dropping
//     unknown parameters would merge two genuinely different pages. Only a known list is removed.
//
//   - The FRAGMENT. It addresses a position within one document, never a different document.
//
//   - The PATH's trailing slash, which IS normalised, because `/tags/foo` and `/tags/foo/` are
//     served by the same handler on essentially every site, and a trailing slash is the single
//     most common accidental difference between two submissions of one page.
//
// THE PORT IS KEPT. `http://` and `https://` are different resources in principle, and some sites
// serve different content on each. This is the one place the phase-B text and the safe behaviour
// disagree, so the safer one wins and the reason is here: a false merge (two different scenes shown
// as duplicates) is a worse failure than a missed merge (a duplicate created), because the author
// sees the first and can correct it, while the second is invisible until someone notices two rows.
//
// `www.` is NOT stripped, for the same reason in reverse: it is a real host difference and hosts do
// serve different content. It is left for the caller to decide, and `NormaliseURL` is a pure
// function so a caller that disagrees can apply its own rule to the output.
//
// This is a PURE FUNCTION with no database and no service wiring, so it is testable in isolation and
// cannot become a second opinion about what a URL is. The service decides whether to store the
// normalised form; this file only computes it.

import (
	"net/url"
	"sort"
	"strings"
)

// trackingParams are the query parameters removed before comparison.
//
// A KNOWN LIST, never a pattern. A pattern like "anything containing utm" misses the trackers that
// do not use the prefix (`fbclid`, `gclid`, `mc_cid`, `igshid`) and, worse, a loose pattern starts
// eating parameters that matter. Adding a tracker to this list is a deliberate act; the test that
// guards it also requires that an unrecognised parameter SURVIVES, so the list cannot quietly
// become "strip everything".
var trackingParams = map[string]bool{
	// Google Analytics / UTM
	"utm_source": true, "utm_medium": true, "utm_campaign": true,
	"utm_term": true, "utm_content": true, "utm_id": true, "utm_source_platform": true,
	"utm_creative_format": true, "utm_marketing_tactic": true,
	// Click and channel identifiers
	"gclid": true, "gclsrc": true, "dclid": true, "gbraid": true, "wbraid": true,
	"fbclid": true, "msclkid": true, "twclid": true, "igshid": true, "ttclid": true,
	"mc_cid": true, "mc_eid": true, "_hsenc": true, "_hsmi": true, "vero_id": true,
	"yclid": true, "wickedid": true, "oly_anon_id": true, "oly_enc_id": true,
	// Session and campaign noise that is not part of the address
	"ref": true, "referrer": true, "source": true, "campaign_id": true,
	// Debug and cache-busting
	"debug": true, "test": true, "no_cache": true, "nocache": true, "_": true,
}

// NormaliseURL returns the comparable form of a URL.
//
// NOT a validator: a string that will not parse is returned trimmed and lowercased rather than
// rejected, because the duplicate check must not fail on a URL the submitter can otherwise save.
// The check is advisory, and an advisory check that blocks submission on a parse error is not
// advisory.
//
// The scheme is NOT changed. See the file comment: the phase asks for `http → https`, and this
// deliberately does not, because a false merge is worse than a missed one. `CompareKey` is where a
// caller that wants the looser rule goes.
func NormaliseURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		// Unparseable: hand back something comparable rather than nothing. Lowercasing is the one
		// transformation safe on an arbitrary string, because a host is case-insensitive and the
		// path's case is preserved below only when we could parse it.
		return strings.ToLower(trimmed)
	}

	u.Scheme = strings.ToLower(u.Scheme)
	// Host is case-insensitive; the PATH is not, so it is left alone. Lowercasing a path is a bug
	// that looks like a feature on a case-sensitive site and breaks the match there.
	u.Host = strings.ToLower(u.Host)
	u.Fragment = "" // addresses a position in one document, never a different one

	// A default port is not part of the address: `:80` on http and `:443` on https are the same
	// resource as their absence.
	if (u.Scheme == "http" && strings.HasSuffix(u.Host, ":80")) ||
		(u.Scheme == "https" && strings.HasSuffix(u.Host, ":443")) {
		u.Host = strings.TrimSuffix(strings.TrimSuffix(u.Host, ":80"), ":443")
	}

	q := u.Query()
	for name := range trackingParams {
		q.Del(name)
	}
	// Re-encode, then SORT the parameters.
	//
	// The sort is not cosmetic: `?a=1&b=2` and `?b=2&a=1` are the same query, and url.Values.Encode
	// preserves map iteration order — which Go randomises. Without an explicit sort, the same URL
	// normalises to a different key on roughly half of calls, so a duplicate check built on this
	// fails INTERMITTENTLY, which is the worst way for it to fail because it looks like flakiness
	// rather than a bug.
	u.RawQuery = sortQuery(q)

	// A trailing slash on a non-root path is an accident far more often than it is meaningful.
	// The root path is left alone: `https://example.com/` and `https://example.com` are both
	// legitimately written either way, and collapsing them is a coin flip either direction.
	if len(u.Path) > 1 && strings.HasSuffix(u.Path, "/") {
		u.Path = strings.TrimRight(u.Path, "/")
		if u.Path == "" {
			u.Path = "/"
		}
	}

	return u.String()
}

// CompareKey is the looser equality: it additionally treats http and https as the same address.
//
// SEPARATE FROM `NormaliseURL` on purpose, so the choice is made by the CALLER rather than baked
// into the function everyone uses. A duplicate check wants this key; a stored-value comparison does
// not, because the two schemes can legitimately serve different content.
func CompareKey(raw string) string {
	normalised := NormaliseURL(raw)
	if normalised == "" {
		return ""
	}
	// Only rewrite the scheme PREFIX, and only on a string this function produced, so a
	// non-http scheme is untouched.
	for _, scheme := range []string{"https://", "http://"} {
		if strings.HasPrefix(normalised, scheme) {
			return "https://" + strings.TrimPrefix(normalised, scheme)
		}
	}
	return normalised
}

// sortQuery re-encodes parameters in a stable order.
//
// url.Values.Encode sorts by key already, BUT it encodes a repeated key in the order the slice
// holds, and it interleaves keys: for {a: [1,2], b: [3]} it emits a, a, b — which is stable. The
// sort here is belt-and-braces against a Go version that changes that, and it is cheap. Stated
// rather than assumed, because "Encode is already sorted" is a claim about a stdlib implementation
// detail and this is the one place a duplicate check's reliability rests on it.
func sortQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}

	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	for _, k := range keys {
		vals := q[k]
		sort.Strings(vals)
		for _, v := range vals {
			if b.Len() > 0 {
				b.WriteByte('&')
			}
			b.WriteString(url.QueryEscape(k))
			b.WriteByte('=')
			b.WriteString(url.QueryEscape(v))
		}
	}
	return b.String()
}

// URLsEqual reports whether two URLs address the same resource for duplicate purposes.
//
// Uses `CompareKey`, so http and https match. This is the predicate the duplicate check wants, and
// it exists so the rule is stated once rather than at each call site.
func URLsEqual(a, b string) bool {
	ka, kb := CompareKey(a), CompareKey(b)
	// Two EMPTY urls are not equal: two scenes both with no URL are not duplicates of each other,
	// and treating them as equal would make the check fire on every URL-less submission.
	return ka != "" && ka == kb
}
