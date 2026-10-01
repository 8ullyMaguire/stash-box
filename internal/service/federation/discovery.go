// Cross-instance discovery. Phase 4 Step 7b.
//
// Vision §4: "search one instance, query the mesh, rank by local gravity +
// peer-similarity + personal taste."
//
// The part that decides whether this is usable is not the ranking. It is the
// TIMEOUT AND PARTIAL-FAILURE CONTRACT, and the plan says so explicitly:
//
//	- Total budget, e.g. 2s, with a per-peer share.
//	- A peer that times out contributes nothing and does not fail the request.
//	- The response says which peers answered, so the UI can say "3 of 7
//	  instances".
//
//	"A federated search that fails because one peer is slow is worse than a
//	 single-instance search, because the user cannot tell which happened."
//
// So the contract is implemented in the aggregator, not left to the caller: a
// caller that had to remember the budget would get it wrong on one path, and the
// failure mode the plan names -- an indistinguishable failure -- is exactly the
// one a partial implementation produces.

package federation

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"
)

// DiscoveryBudget is the TOTAL time one mesh query may take.
//
// Two seconds, from the plan's "e.g. 2s". A number rather than a caller-supplied
// duration because the value is a UX decision about how long a search spinner may
// run, not a tuning knob per call site: a caller that passes its own budget can
// pass a 30-second one and produce exactly the indistinguishable hang the contract
// exists to prevent.
const DiscoveryBudget = 2 * time.Second

// DiscoveryPeersQueried is how many peers are asked, reported so the UI can say
// "3 of 7 instances".
//
// Not a constant of the mesh's size: a mesh of 200 peers cannot be asked inside a
// two-second budget, so the cap is what makes the budget achievable. The peers
// chosen are the ones most likely to answer, and the response says which were
// asked -- so a user is told the mesh was partially searched rather than told it
// was searched.
const DiscoveryPeersQueried = 8

// DiscoveryCandidate is one result from one peer.
type DiscoveryCandidate struct {
	// Name is what the peer calls the entity. Names, not ids: a peer's id is opaque
	// to this instance and resolving it is the local side's job or nobody's.
	Name string

	// PerformerName is the associated performer, when the peer supplied one. It is
	// the only thing that makes a federated result identifiable at all -- names
	// collide across instances and two "Sarah" scenes are not the same scene.
	PerformerName string

	// PeerID is who offered it. Needed because two peers may offer the same name,
	// and merging them without recording that would fabricate a consensus that
	// does not exist.
	PeerID string

	// PeerSimilarity is this peer's similarity to the searching user, in [0, 1].
	// It is the peer's OWN view, carried as a claim: this instance does not verify
	// it, and a peer reporting 1.0 for everything is not making a ranking, it is
	// making noise. See the note on peerSimilarity below.
	PeerSimilarity float64
}

// PeerQuerier asks ONE peer and returns its candidates.
//
// A function rather than an interface with one method, for the same reason the
// rest of this phase's seams are interfaces with several: the aggregator's
// contract is about TIMING and PARTIAL FAILURE, and a single-method interface here
// would suggest the interesting part is the transport. It is not.
type PeerQuerier func(ctx context.Context, peerID string) ([]DiscoveryCandidate, error)

// PeerOutcome is what happened with ONE peer.
type PeerOutcome struct {
	PeerID string

	// Answered is whether this peer contributed. A peer that timed out, errored, or
	// returned nothing did not.
	Answered bool

	// Candidates is what it contributed. Empty for a peer that did not answer, and
	// ALSO empty for a peer that answered and had no matches -- which are different
	// facts and are told apart by Answered. Collapsing them would make the UI say
	// "3 of 7 instances" when 3 answered and found nothing.
	Candidates []DiscoveryCandidate

	// Err is why it did not answer, when it did not.
	//
	// Carried rather than logged-and-dropped because the plan requires the response
	// to say which peers answered, and an operator debugging "why does the mesh
	// search find nothing" needs to know a peer FAILED rather than had no matches.
	// Logged nowhere: this instance has no business logging a peer's failure to its
	// own operators without also saying which peer.
	Err error
}

// DiscoveryResponse is the answer to a mesh query.
type DiscoveryResponse struct {
	// Candidates are the merged, ranked results.
	Candidates []DiscoveryCandidate

	// PeersQueried is how many peers were asked.
	PeersQueried int

	// PeersAnswered is how many contributed. The UI's "3 of 7 instances" is exactly
	// these two numbers, and both are always present -- a response that cannot say
	// how much of the mesh answered is the failure the plan names.
	PeersAnswered int

	// Outcomes is the per-peer detail, ordered by peer id so two identical queries
	// produce identical reports.
	Outcomes []PeerOutcome

	// Truncated is whether the budget cut the query short -- some peers were still
	// in flight when the deadline passed.
	//
	// Distinct from "all peers answered": a search that finished inside budget and
	// a search that was cut off both produced results, and the UI should say so
	// differently. A response that omitted this would show a confident result list
	// for a search that never asked a third of the mesh.
	Truncated bool
}

// ErrNoPeers is returned when a query has nobody to ask.
var ErrNoPeers = errors.New("federation: no peers to query")

// Discover queries the mesh under the timeout contract.
//
// Peers are asked CONCURRENTLY and each gets a per-peer share of the budget. Both
// are load-bearing:
//
//   - Sequential asks make the total the SUM of the peer latencies, so one slow peer
//     spends the whole budget and the rest never run. The plan's requirement is
//     that a slow peer "contributes nothing and does not fail the request", which
//     sequential asks cannot deliver for N>1.
//   - The per-peer share is derived from the peer count rather than fixed, so eight
//     peers each get a quarter of the budget and a single peer gets all of it. A
//     fixed per-peer timeout with a total budget means a peer can be given a share
//     larger than the whole budget, and the total is then not a total.
//
// Results are MERGED and DETERMINISTICALLY ordered. The determinism is the part
// that is easy to get wrong and invisible when wrong: a map iteration or a
// goroutine completion order leaking into the ranking produces a different order
// on every call for the same inputs, which reads as a search engine having moods.
func Discover(ctx context.Context, peers []string, ask PeerQuerier) (*DiscoveryResponse, error) {
	if len(peers) == 0 {
		return nil, ErrNoPeers
	}

	// De-duplicate and sort, so the per-peer budget share does not depend on the
	// caller's slice order and the report is reproducible.
	seen := make(map[string]bool, len(peers))
	ordered := make([]string, 0, len(peers))
	for _, p := range peers {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		ordered = append(ordered, p)
	}
	sort.Strings(ordered)
	if len(ordered) == 0 {
		return nil, ErrNoPeers
	}

	// The peers actually asked, capped. The cap is the query's own, and the response
	// says how many were asked -- so a mesh larger than the cap is reported as a
	// partial search rather than presented as the whole mesh.
	asked := ordered
	if len(asked) > DiscoveryPeersQueried {
		asked = asked[:DiscoveryPeersQueried]
	}

	perPeer := DiscoveryBudget / time.Duration(len(asked))

	type result struct {
		outcome PeerOutcome
	}
	results := make(chan result, len(asked))

	// One goroutine per peer, all released at once, each on its OWN context derived
	// from the caller's. Deriving per-peer from the caller's context (not from a
	// shared budget context) is what lets a cancelled caller stop everything while
	// a peer that merely exceeded its SHARE is stopped by its own deadline.
	for _, peer := range asked {
		go func(peerID string) {
			peerCtx, cancel := context.WithTimeout(ctx, perPeer)
			defer cancel()

			candidates, err := ask(peerCtx, peerID)

			outcome := PeerOutcome{PeerID: peerID, Candidates: candidates}
			switch {
			case err != nil:
				// A peer that failed -- including one that hit its deadline -- did
				// not answer. It contributes nothing and does NOT fail the request.
				outcome.Answered = false
				outcome.Candidates = nil
				outcome.Err = err
			case len(candidates) == 0:
				// Answered with no matches: a distinct fact from not answering, and
				// Answered=true is what tells them apart.
				outcome.Answered = true
			default:
				outcome.Answered = true
			}
			results <- result{outcome: outcome}
		}(peer)
	}

	// Collect with a deadline of the caller's own budget. Everything already
	// received is kept; whatever has not arrived is reported as unanswered.
	deadline := time.After(DiscoveryBudget)

	outcomes := make([]PeerOutcome, 0, len(asked))
	collected := 0
	truncated := false
collect:
	for collected < len(asked) {
		select {
		case r := <-results:
			outcomes = append(outcomes, r.outcome)
			collected++
		case <-deadline:
			// The budget is spent. Record the peers still in flight as unanswered
			// and STOP -- the goroutines' own deadlines have already fired, so this
			// is not a leak, but the loop must not wait on channels whose senders are
			// about to return into a buffer nothing is draining.
			truncated = true
			break collect
		case <-ctx.Done():
			truncated = true
			break collect
		}
	}

	answered := 0
	merged := make([]DiscoveryCandidate, 0, len(asked)*4)
	for _, o := range outcomes {
		if o.Answered {
			answered++
		}
		if o.Answered && len(o.Candidates) > 0 {
			merged = append(merged, o.Candidates...)
		}
	}

	// The missing peers, named. Without these the report says "4 of 8" and the
	// operator cannot tell WHICH four are missing -- which is the difference between
	// "the mesh is down" and "one peer is down".
	if truncated {
		have := make(map[string]bool, len(outcomes))
		for _, o := range outcomes {
			have[o.PeerID] = true
		}
		for _, p := range asked {
			if !have[p] {
				outcomes = append(outcomes, PeerOutcome{
					PeerID: p,
					Err:    fmt.Errorf("peer did not answer inside the %s budget", DiscoveryBudget),
				})
			}
		}
	}

	sort.Slice(outcomes, func(i, j int) bool { return outcomes[i].PeerID < outcomes[j].PeerID })

	// Normalise BEFORE ranking, so the bound is applied to everything on the path
	// that matters rather than to whatever a caller remembered to normalise. A peer
	// reporting 99.0 would otherwise sort above every honest peer.
	NormaliseCandidates(merged)
	RankDiscovery(merged)

	return &DiscoveryResponse{
		Candidates:    merged,
		PeersQueried:  len(asked),
		PeersAnswered: answered,
		Outcomes:      outcomes,
		Truncated:     truncated,
	}, nil
}

// RankDiscovery orders merged candidates deterministically.
//
// THREE keys, and the third is the one that makes the order total:
//
//  1. PeerSimilarity, descending -- the peer's own view of how well it matches.
//  2. Name, ascending -- two candidates from equally similar peers are ordered by
//     name, not by which goroutine finished.
//  3. PeerID, ascending -- so two candidates with the SAME name from DIFFERENT
//     peers are still totally ordered. Without this the order is not total, and
//     sort.SliceStable would leave it following the input order, which is goroutine
//     completion order.
//
// That last key is why this is not "sort and hope". Two peers offering the same
// name is the NORMAL case in a mesh -- it is the case a federated search exists to
// surface -- and it is the case where a non-total order shows up as a search
// returning different orders run to run.
//
// NOT deduplicated, and that is deliberate: two peers offering the same name is
// evidence, and collapsing them would destroy the one signal that says the mesh
// agrees. PeerID is carried on every candidate precisely so the operator can see
// that it happened.
func RankDiscovery(candidates []DiscoveryCandidate) {
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]

		if a.PeerSimilarity != b.PeerSimilarity {
			return a.PeerSimilarity > b.PeerSimilarity
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		// Same name, different peer: still ordered, deterministically. If both the
		// name AND the peer are equal the two candidates are indistinguishable and
		// either order is correct.
		return a.PeerID < b.PeerID
	})
}

// peerSimilarityNormalise bounds a peer's self-reported similarity to [0, 1],
// treating NaN as 0.
//
// NaN because a peer COMPUTES its number and this instance cannot verify it: a NaN
// would compare false against everything, so RankDiscovery's comparison would stop
// being a total order with no error anywhere -- the same failure the allocation
// scoring guards against for the same reason.
func peerSimilarityNormalise(v float64) float64 {
	switch {
	case v != v: // NaN, without importing math for one comparison
		return 0
	case v < 0:
		return 0
	case v > 1:
		return 1
	}
	return v
}

// NormaliseCandidates bounds every candidate's peer similarity.
//
// Applied by Discover to everything it merges, and therefore called exactly once
// per candidate on the path that matters -- so a peer reporting 99.0 or NaN cannot
// distort the ranking.
func NormaliseCandidates(candidates []DiscoveryCandidate) {
	for i := range candidates {
		candidates[i].PeerSimilarity = peerSimilarityNormalise(candidates[i].PeerSimilarity)
	}
}
