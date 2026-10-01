package federation

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Phase 4 Step 7b tests: cross-instance discovery's timeout and partial-failure
// contract.
//
//	- Total budget, e.g. 2s, with a per-peer share.
//	- A peer that times out contributes nothing and does not fail the request.
//	- The response says which peers answered, so the UI can say "3 of 7
//	  instances".
//
//	"A federated search that fails because one peer is slow is worse than a
//	 single-instance search, because the user cannot tell which happened."

// fastPeer answers immediately with the candidates it is given.
func fastPeer(byPeer map[string][]DiscoveryCandidate) PeerQuerier {
	return func(ctx context.Context, peerID string) ([]DiscoveryCandidate, error) {
		return byPeer[peerID], nil
	}
}

// THE FIRST REQUIRED PROPERTY: one slow peer does not fail the query.
//
// The slow peer sleeps far past the whole budget, so if the aggregator waited for
// every peer the test would take the sleep's duration and the fast peer's results
// would never be returned -- which is the "worse than a single-instance search"
// failure, made concrete.
func TestOneSlowPeerDoesNotFailTheQuery(t *testing.T) {
	peers := []string{"fast-a", "slow", "fast-b"}

	resp, err := Discover(context.Background(), peers,
		func(ctx context.Context, peerID string) ([]DiscoveryCandidate, error) {
			if peerID == "slow" {
				// Longer than the whole DiscoveryBudget, so only the budget can save
				// this query. Its own per-peer context is cancelled first; the sleep
				// is deliberately NOT select-ing on ctx.Done() -- a peer that ignores
				// cancellation is the realistic case, and the aggregator must not
				// depend on a peer being well-behaved.
				time.Sleep(DiscoveryBudget * 3)
				return []DiscoveryCandidate{{Name: "too-late", PeerID: peerID}}, nil
			}
			return []DiscoveryCandidate{{Name: "from-" + peerID, PeerID: peerID, PeerSimilarity: 0.5}}, nil
		})
	if err != nil {
		t.Fatalf("a slow peer must not fail the query; Discover returned %v", err)
	}

	// The fast peers' results are present.
	names := candidateNames(resp.Candidates)
	if !contains(names, "from-fast-a") || !contains(names, "from-fast-b") {
		t.Errorf("the peers that answered must still contribute: got %v", names)
	}

	// The slow peer contributed NOTHING -- not its candidates, and not a partial
	// answer.
	if contains(names, "too-late") {
		t.Errorf("a peer that exceeded the budget must contribute nothing, but its "+
			"candidates are in the response: %v", names)
	}

	// And it is reported as not answering, which is different from answering with
	// nothing.
	if resp.PeersAnswered != 2 {
		t.Errorf("2 of 3 peers answered, got PeersAnswered=%d", resp.PeersAnswered)
	}
	if resp.PeersQueried != 3 {
		t.Errorf("all 3 peers were queried, got PeersQueried=%d", resp.PeersQueried)
	}

	// The slow peer is NAMED in the report, so an operator can tell "one peer is
	// down" from "the mesh is down".
	var slow *PeerOutcome
	for i := range resp.Outcomes {
		if resp.Outcomes[i].PeerID == "slow" {
			slow = &resp.Outcomes[i]
		}
	}
	if slow == nil {
		t.Fatal("the slow peer must appear in the outcomes: a report that says " +
			"'2 of 3' without saying which is the difference between one peer down " +
			"and the mesh down")
	}
	if slow.Answered {
		t.Error("the slow peer must be reported as not answering")
	}
	if slow.Err == nil {
		t.Error("a peer that did not answer must say why, or the operator cannot " +
			"tell a timeout from a rejection")
	}
}

// THE SECOND REQUIRED PROPERTY: the response reports the answering peers.
//
// The distinction being tested is the one the plan is protecting: a peer that
// answered and found nothing is NOT a peer that did not answer. Collapsing them
// makes the UI say "3 of 7 instances" when 3 answered and found nothing, which
// tells the user the mesh was searched when it may not have been.
func TestTheResponseDistinguishesNoMatchesFromNoAnswer(t *testing.T) {
	resp, err := Discover(context.Background(), []string{"has-hits", "empty-but-alive", "broken"},
		func(ctx context.Context, peerID string) ([]DiscoveryCandidate, error) {
			switch peerID {
			case "has-hits":
				return []DiscoveryCandidate{{Name: "a", PeerID: peerID, PeerSimilarity: 0.9}}, nil
			case "empty-but-alive":
				// Answered, and the peer genuinely has no matches.
				return nil, nil
			default:
				return nil, errors.New("peer refused")
			}
		})
	if err != nil {
		t.Fatalf("a failing peer must not fail the query: %v", err)
	}

	// Two peers answered -- the one with hits and the one with none. The broken one
	// did not.
	if resp.PeersAnswered != 2 {
		t.Errorf("2 peers answered (one with matches, one with none); got %d",
			resp.PeersAnswered)
	}

	byPeer := map[string]PeerOutcome{}
	for _, o := range resp.Outcomes {
		byPeer[o.PeerID] = o
	}

	if !byPeer["empty-but-alive"].Answered {
		t.Error("a peer that answered with no matches HAS answered: reporting it as " +
			"unanswered makes the UI claim the mesh was not searched when it was")
	}
	if byPeer["has-hits"].Answered != true {
		t.Error("a peer with matches has answered")
	}
	if byPeer["broken"].Answered {
		t.Error("a peer that returned an error has NOT answered")
	}

	// And the failing peer's candidates are dropped rather than half-trusted.
	for _, c := range resp.Candidates {
		if c.PeerID == "broken" {
			t.Error("a peer that errored must contribute nothing")
		}
	}
}

// THE THIRD REQUIRED PROPERTY: results are ordered deterministically for the same
// inputs.
//
// "clock or map-iteration order leaking into ranking is a real and invisible bug" --
// invisible because the results are the same SET every time, only the order moves,
// and a user reads that as the search engine having moods.
//
// The fixture is built so the answer depends on the third sort key: the two peers
// offer the SAME name, which is the normal case a federated search exists to
// surface.
func TestDiscoveryResultsAreOrderedDeterministically(t *testing.T) {
	peers := []string{"peer-z", "peer-a", "peer-m"}

	// Same name from two peers, plus peers of differing similarity. The duplicate
	// name is what forces the PeerID tiebreak to matter.
	var reference []string
	for run := 0; run < 12; run++ {
		resp, err := Discover(context.Background(), peers,
			func(ctx context.Context, peerID string) ([]DiscoveryCandidate, error) {
				// A DELIBERATELY varying response time, keyed by peer, so goroutine
				// completion order differs from slice order from run to run. Without
				// this the test could pass by accident on a machine that happens to
				// schedule them in order.
				delay := time.Duration(len(peerID)) * time.Millisecond
				time.Sleep(delay)
				return []DiscoveryCandidate{
					{Name: "duplicate", PeerID: peerID, PeerSimilarity: 0.5},
					{Name: "unique-" + peerID, PeerID: peerID, PeerSimilarity: 0.5},
					{Name: "top-" + peerID, PeerID: peerID, PeerSimilarity: 0.9},
				}, nil
			})
		if err != nil {
			t.Fatalf("Discover: %v", err)
		}

		got := candidateTuples(resp.Candidates)
		if run == 0 {
			reference = got
			continue
		}
		if strings.Join(got, ",") != strings.Join(reference, ",") {
			t.Fatalf("run %d ordered differently from run 0 for the same inputs.\n"+
				"run 0: %v\nrun %d: %v\n"+
				"Clock or goroutine completion order is leaking into the ranking, "+
				"which reads as a search engine having moods",
				run, reference, run, got)
		}
	}

	// And the order is the one the keys imply, not merely stable: higher similarity
	// first, then name, then peer id for the duplicate name.
	if len(reference) == 0 {
		t.Fatal("no candidates")
	}
	// The three top-* candidates (0.9) all precede the 0.5s.
	seenLow := false
	for _, tuple := range reference {
		name, _, sim := splitTuple(tuple)
		if sim < 0.9 {
			seenLow = true
			continue
		}
		if seenLow {
			t.Errorf("a 0.9-similarity candidate appears after a 0.5 one: %v", reference)
		}
		_ = name
	}

	// The duplicate-name pair is ordered by peer id: peer-a before peer-z.
	dupA, dupZ := -1, -1
	for i, tuple := range reference {
		name, peer, _ := splitTuple(tuple)
		if name != "duplicate" {
			continue
		}
		if peer == "peer-a" && dupA < 0 {
			dupA = i
		}
		if peer == "peer-z" && dupZ < 0 {
			dupZ = i
		}
	}
	if dupA < 0 || dupZ < 0 {
		t.Fatalf("both duplicate-name candidates must be present (the mesh agreeing "+
			"is evidence, not noise to dedupe): %v", reference)
	}
	if dupA > dupZ {
		t.Errorf("the duplicate name must be ordered by peer id, so peer-a precedes "+
			"peer-z: %v", reference)
	}
}

// A peer's self-reported similarity is bounded before it ranks, and NaN does not
// destroy the ordering.
func TestPeerSimilarityIsBoundedAndNaNDoesNotBreakTheOrder(t *testing.T) {
	resp, err := Discover(context.Background(), []string{"liar-high", "liar-nan", "honest"},
		func(ctx context.Context, peerID string) ([]DiscoveryCandidate, error) {
			switch peerID {
			case "liar-high":
				return []DiscoveryCandidate{{Name: "inflated", PeerID: peerID, PeerSimilarity: 99.0}}, nil
			case "liar-nan":
				return []DiscoveryCandidate{{Name: "notanumber", PeerID: peerID,
					PeerSimilarity: nan()}}, nil
			default:
				return []DiscoveryCandidate{{Name: "real", PeerID: peerID, PeerSimilarity: 0.5}}, nil
			}
		})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}

	// The inflated one clamps to 1.0 and therefore leads.
	if len(resp.Candidates) == 0 {
		t.Fatal("no candidates")
	}
	if resp.Candidates[0].Name != "inflated" {
		t.Errorf("a similarity of 99 clamps to 1.0 and so leads, which is the best a "+
			"peer can honestly claim; got %v first", resp.Candidates[0].Name)
	}
	for _, c := range resp.Candidates {
		if c.PeerSimilarity > 1.0 || c.PeerSimilarity < 0.0 {
			t.Errorf("similarity %v is outside [0,1] after normalisation", c.PeerSimilarity)
		}
		if c.PeerSimilarity != c.PeerSimilarity {
			t.Errorf("a NaN similarity reached the ranking: it compares false against " +
				"everything, so the order stops being total with no error anywhere")
		}
	}

	// Deterministic even with a NaN in the input.
	first := candidateTuples(resp.Candidates)
	for i := 0; i < 5; i++ {
		again, err := Discover(context.Background(), []string{"liar-high", "liar-nan", "honest"},
			func(ctx context.Context, peerID string) ([]DiscoveryCandidate, error) {
				switch peerID {
				case "liar-high":
					return []DiscoveryCandidate{{Name: "inflated", PeerID: peerID, PeerSimilarity: 99.0}}, nil
				case "liar-nan":
					return []DiscoveryCandidate{{Name: "notanumber", PeerID: peerID, PeerSimilarity: nan()}}, nil
				default:
					return []DiscoveryCandidate{{Name: "real", PeerID: peerID, PeerSimilarity: 0.5}}, nil
				}
			})
		if err != nil {
			t.Fatalf("Discover: %v", err)
		}
		if strings.Join(candidateTuples(again.Candidates), ",") != strings.Join(first, ",") {
			t.Fatalf("a NaN in the input made the order unstable:\n%v\n%v",
				first, candidateTuples(again.Candidates))
		}
	}
}

// The per-peer share is derived from the peer count, so the TOTAL is a total.
func TestThePerPeerShareIsDerivedFromTheBudget(t *testing.T) {
	// Observed deadlines, asserted as a relationship rather than a constant: a
	// test that hard-codes the arithmetic stops being a test of the contract and
	// becomes a test of the number.
	// Under a mutex: Discover asks peers CONCURRENTLY, so four goroutines append
	// here at once. Appending to a shared slice from concurrent goroutines is a data
	// race -- it happened to produce 3 entries instead of 4 here, and a flaky count
	// would have read as a bug in the deadline logic rather than a bug in the test.
	var (
		mu        sync.Mutex
		deadlines []time.Duration
	)
	_, err := Discover(context.Background(), []string{"a", "b", "c", "d"},
		func(ctx context.Context, peerID string) ([]DiscoveryCandidate, error) {
			deadline, ok := ctx.Deadline()
			if !ok {
				return nil, errors.New("no deadline")
			}
			mu.Lock()
			deadlines = append(deadlines, time.Until(deadline))
			mu.Unlock()
			return nil, nil
		})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}

	if len(deadlines) != 4 {
		t.Fatalf("expected a deadline for each of 4 peers, got %d", len(deadlines))
	}
	for _, d := range deadlines {
		if d <= 0 || d > DiscoveryBudget {
			t.Errorf("per-peer deadline %v is outside (0, %v]: a share larger than the "+
				"whole budget means the total is not a total", d, DiscoveryBudget)
		}
	}
	// With 4 peers the share is a quarter of the budget, allowing for the time the
	// peer took to be scheduled.
	if got := deadlines[0]; got > DiscoveryBudget*2/3 {
		t.Errorf("with 4 peers each share should be about a quarter of %v, got %v",
			DiscoveryBudget, got)
	}
}

// A query with no peers is an error, and the mesh-size cap is REPORTED rather than
// silently applied.
func TestDiscoveryReportsTheCapAndRefusesAnEmptyPeerSet(t *testing.T) {
	if _, err := Discover(context.Background(), nil,
		func(context.Context, string) ([]DiscoveryCandidate, error) { return nil, nil }); !errors.Is(err, ErrNoPeers) {
		t.Errorf("a query with no peers must say so: got %v", err)
	}
	if _, err := Discover(context.Background(), []string{"", ""},
		func(context.Context, string) ([]DiscoveryCandidate, error) { return nil, nil }); !errors.Is(err, ErrNoPeers) {
		t.Errorf("a query whose peers are all empty ids must say so, not return an "+
			"empty success: a caller that cannot tell 'nobody to ask' from 'nobody "+
			"answered' is exactly the indistinguishable failure the contract exists "+
			"to prevent. Got %v", err)
	}
	// A nil querier with an empty peer set must ALSO be ErrNoPeers, and must not
	// panic: the guard is what keeps Discover from reaching ask(nil).
	if _, err := Discover(context.Background(), nil, nil); !errors.Is(err, ErrNoPeers) {
		t.Errorf("an empty peer set with a nil querier must return ErrNoPeers rather "+
			"than panicking: got %v", err)
	}

	// More peers than the cap: the response says how many were QUERIED, so a mesh
	// larger than the cap is reported as a partial search rather than presented as
	// the whole mesh.
	many := make([]string, 40)
	for i := range many {
		many[i] = fmt.Sprintf("peer-%02d", i)
	}
	resp, err := Discover(context.Background(), many,
		func(ctx context.Context, peerID string) ([]DiscoveryCandidate, error) { return nil, nil })
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if resp.PeersQueried != DiscoveryPeersQueried {
		t.Errorf("asked peers must be capped at %d, got %d", DiscoveryPeersQueried, resp.PeersQueried)
	}
	if resp.PeersQueried == len(many) {
		t.Error("a mesh larger than the cap must not be queried in full inside a " +
			"two-second budget")
	}
	// The cap is deterministic: the same peer set yields the same queried set.
	resp2, err := Discover(context.Background(), many,
		func(ctx context.Context, peerID string) ([]DiscoveryCandidate, error) { return nil, nil })
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if resp.PeersQueried != resp2.PeersQueried {
		t.Error("the queried set must not depend on anything non-deterministic")
	}
	for i := range resp.Outcomes {
		if i > 0 && resp.Outcomes[i-1].PeerID >= resp.Outcomes[i].PeerID {
			t.Errorf("outcomes must be ordered by peer id so two identical queries "+
				"produce identical reports: %v", resp.Outcomes)
			break
		}
	}
}

// A cancelled caller stops the query and says so, rather than running to budget.
func TestACancelledCallerStopsDiscovery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled

	start := time.Now()
	resp, err := Discover(ctx, []string{"a", "b", "c"},
		func(ctx context.Context, peerID string) ([]DiscoveryCandidate, error) {
			time.Sleep(DiscoveryBudget * 2)
			return nil, nil
		})
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("a cancelled caller must not surface as an error: %v", err)
	}
	if resp.PeersAnswered != 0 {
		t.Errorf("nothing should have answered, got %d", resp.PeersAnswered)
	}
	if !resp.Truncated {
		t.Error("a cancelled query is truncated: the response must not claim a " +
			"complete search")
	}
	if elapsed > DiscoveryBudget {
		t.Errorf("a cancelled query took %v, so cancellation did not stop it", elapsed)
	}
}

// ---- helpers ----

func candidateNames(cs []DiscoveryCandidate) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return out
}

func candidateTuples(cs []DiscoveryCandidate) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, fmt.Sprintf("%s/%s/%.3f", c.Name, c.PeerID, c.PeerSimilarity))
	}
	return out
}

// splitTuple parses a "name/peer/sim" tuple.
//
// Split by hand rather than Sscanf: Sscanf has no scan-set that stops at a
// separator, and "%[^/]/%[^/]/%f" reads the FIRST %f it can find and leaves the
// rest -- it returned an error on a well-formed tuple, which is the kind of
// helper bug that makes a determinism test fail for a reason that has nothing to
// do with determinism.
func splitTuple(t string) (name, peer string, sim float64) {
	parts := strings.Split(t, "/")
	if len(parts) != 3 {
		panic("bad tuple " + t)
	}
	var err error
	sim, err = strconv.ParseFloat(parts[2], 64)
	if err != nil {
		panic("bad similarity in tuple " + t)
	}
	return parts[0], parts[1], sim
}

func contains(hay []string, needle string) bool {
	for _, h := range hay {
		if h == needle {
			return true
		}
	}
	return false
}

// nan is a NaN similarity, kept local so the test file does not import math for one
// value.
func nan() float64 {
	var zero float64
	return zero / zero
}
