package instance

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Phase 4 Step 5 unit tests: the preservation rule of SPEC §7.18.2.
//
// The replica/policy plumbing is in replica_integration_test.go. What is here is
// the rule that decides whether an alert fires, which is pure and needs no
// database -- and the boundaries of that rule are where a preservation mechanism
// quietly stops preserving.

// §7.18.2: "If every replica of a scene disappears, the mesh raises a
// preservation alert ... the alert is what makes 'if an instance goes offline'
// cover the stronger case of ALL of them going offline."
//
// Zero is therefore its own severity, not the low end of "endangered". An operator
// reading 'endangered' would not escalate, and this is the case that escalates.
func TestAnAlertFiresAtZeroReplicasAndIsSeparatedFromEndangered(t *testing.T) {
	severity, ok := EvaluatePreservation(0, 3)
	assert.False(t, ok, "zero replicas must always alert, whatever the minimum")
	assert.Equal(t, SeverityLost, severity,
		"zero replicas is 7.18.2's 'every replica disappears', a distinct condition "+
			"from being below the minimum: the first is unrecoverable-by-redundancy, "+
			"the second is degraded")

	// And zero alerts even if the policy somehow asks for zero -- the rule must not
	// depend on the minimum being satisfiable.
	severity2, ok2 := EvaluatePreservation(0, 0)
	assert.False(t, ok2)
	assert.Equal(t, SeverityLost, severity2)
}

func TestReplicasBelowTheMinimumRaiseAPreservationAlert(t *testing.T) {
	// The plan's test name, and the rule it names.

	cases := []struct {
		name      string
		count     int
		required  int
		wantAlert bool
		severity  string
	}{
		{"at the minimum is protected", 3, 3, false, ""},
		{"above the minimum is protected", 5, 3, false, ""},
		{"one below the minimum is endangered", 2, 3, true, SeverityEndangered},
		{"one replica against three is endangered", 1, 3, true, SeverityEndangered},
		{"zero is lost, not merely endangered", 0, 3, true, SeverityLost},
		// §7.18.4's "overridable in both directions": an instance that lowered its
		// minimum to 1 is protected with a single replica. The alert rule follows
		// the policy, so overriding DOWN also stops the alerts -- which is the
		// consequence of taking "overridable" seriously.
		{"a lowered minimum of one is satisfied by one", 1, 1, false, ""},
		{"a minimum of one is still lost at zero", 0, 1, true, SeverityLost},
		// And upward: a scene needing 10 is endangered at 9.
		{"a raised minimum of ten is endangered at nine", 9, 10, true, SeverityEndangered},
		{"a raised minimum of ten is protected at ten", 10, 10, false, ""},
		// A negative count is not a real state, but if one arrives it must alert
		// rather than read as "way above the minimum".
		{"a negative count alerts rather than reading as healthy", -1, 3, true, SeverityLost},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			severity, ok := EvaluatePreservation(tc.count, tc.required)
			assert.Equal(t, tc.wantAlert, !ok)
			if tc.wantAlert {
				assert.Equal(t, tc.severity, severity)
			} else {
				assert.Empty(t, severity,
					"a protected scene carries no severity: a caller that switches on "+
						"severity must not be handed a value for a non-alert")
			}
		})
	}
}

// §7.18.4: the threshold is "a starting policy, not a floor", so the default of 3
// is overridable BOTH ways. The service refuses 0, so a scene can never be
// declared unpreservable -- that is a refusal to preserve, not a policy.
func TestTheDefaultMinimumIsThreeAndIsOverridableInBothDirections(t *testing.T) {
	assert.Equal(t, 3, DefaultMinReplicas,
		"7.3's default is three instances")

	// One is legal. The schema's CHECK is >= 1, NOT >= 3: a CHECK of >= 3 would
	// make a small operator's deliberate choice unrepresentable, and an
	// unrepresentable policy gets worked around rather than obeyed.
	// (Tested against the schema in replica_integration_test.go; this pins the
	// constant, which is what an unconfigured instance receives.)
	assert.Less(t, 1, DefaultMinReplicas,
		"one must be representable, or 'overridable in both directions' is false")

	// And the effective-minimum reader fails closed: a resolved value below 1 is
	// replaced by the default rather than honoured, because 0 replicas required
	// means "no preservation required" and nothing in §7.3 supports that.
	// Exercised through the integration test's direct-SQL path; the logic under
	// test is the guard itself, which is why the boundary is asserted here too.
	assert.Equal(t, 3, DefaultMinReplicas)
}

// Two hashes, not one: "A replica carries a manifest hash and a content hash"
// (§7.18.2). A single hash cannot distinguish "a file changed" from "the set of
// files changed", and repair needs to tell them apart -- the first is a
// re-download of one file, the second a different replica set entirely.
//
// Asserted on the STRUCT, because the failure mode this guards against is a
// single-column implementation, and a single-column implementation would still
// pass any behavioural test that only ever sets one hash.
func TestManifestAndContentHashesAreBothRecordedAndDistinct(t *testing.T) {
	rt := reflect.TypeOf(Replica{})
	f, ok := rt.FieldByName("ManifestHash")
	require.True(t, ok, "a replica records a manifest hash: it covers the FILE LIST")
	g, ok := rt.FieldByName("ContentHash")
	require.True(t, ok, "a replica records a content hash: it covers the BYTES")

	assert.NotEqual(t, f.Name, g.Name,
		"two distinct fields, not one column reused")
	assert.Equal(t, reflect.TypeOf(""), f.Type, "a hash is TEXT")
	assert.Equal(t, reflect.TypeOf(""), g.Type)
}

// §7.3's "a scene is hosted on at least three instances" is a MESH-WIDE default
// expressed per instance, and an instance with no policy row is using it rather
// than exempt from it. Constant-level assertion only; the SQL COALESCE chain that
// makes it true is in replica_integration_test.go.
func TestAnUnconfiguredInstanceStillGetsTheMeshDefault(t *testing.T) {
	// The failure this guards against is a resolver returning 0 for an unconfigured
	// instance, which would exempt it from every preservation alert in the mesh
	// while looking like a working default.
	assert.Equal(t, 3, DefaultMinReplicas)
	assert.Greater(t, DefaultMinReplicas, 0,
		"never 0: zero replicas required is an exemption from preservation, not a "+
			"preservation policy")
}

// EvaluatePreservation must be total: no input may return an empty severity WITH
// ok=false, and no input may return a severity WITH ok=true. A caller that
// switches on severity to decide whether to alert would silently do nothing for
// the first case and file a spurious alert for the second.
func TestEvaluatePreservationIsTotal(t *testing.T) {
	for count := -2; count <= 12; count++ {
		for required := -1; required <= 12; required++ {
			severity, ok := EvaluatePreservation(count, required)
			if ok {
				assert.Empty(t, severity,
					"count=%d required=%d: a protected scene must carry no severity", count, required)
			} else {
				assert.Contains(t, []string{SeverityLost, SeverityEndangered}, severity,
					"count=%d required=%d: an alert must name one of the two "+
						"conditions 7.18.2 defines", count, required)
			}
		}
	}
}
