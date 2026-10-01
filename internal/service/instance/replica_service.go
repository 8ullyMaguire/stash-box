// Content plane: replicas, preservation policy, and alerts. Phase 4 Step 5
// (SPEC §7.18.2, §7.3, §7.18.4).
//
// The two properties this file exists to keep:
//
//   - §7.18.4: a per-entity override ALWAYS takes precedence over the instance
//     default. Resolved in SQL (GetEffectiveMinReplicas) so the precedence rule
//     is written once rather than in every caller.
//   - §7.18.2: "If every replica of a scene disappears, the mesh raises a
//     preservation alert." The alert fires on a COUNT below the policy minimum,
//     so an instance that overrides its minimum DOWNWARDS also stops being
//     alerted -- which is §7.18.4's "overridable in both directions" taken to its
//     consequence.

package instance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/stashapp/stash-box/internal/queries"
)

// DefaultMinReplicas is the mesh-wide floor used when an instance has configured
// nothing.
//
// §7.3: "The default is a scene is hosted on at least three instances." It is a
// DEFAULT, not a floor: §7.18.4 makes the threshold overridable in both
// directions, and this constant is only the value an unconfigured instance gets.
const DefaultMinReplicas = 3

// ErrNoPolicy is already declared in attestation.go for attestor policies; this
// file reuses it rather than shadowing it, because "this receiver has no policy
// for X" is one fact with one sentinel.

// ErrNoReplicas is returned when a scene has no replicas at all, so the caller
// can distinguish "none" from "some, but too few".
var ErrNoReplicas = errors.New("instance: scene has no replicas")

// Replica is one registered content replica.
type Replica struct {
	ID              uuid.UUID
	SceneID         uuid.UUID
	HostingInstance uuid.UUID
	ManifestHash    string
	ContentHash     string
	LastVerifiedAt  *time.Time
	VerifiedOK      bool
	CreatedAt       time.Time
}

// PreservationPolicy is one instance's preservation configuration.
type PreservationPolicy struct {
	InstanceID           uuid.UUID
	MinReplicas          int
	MaxReplicas          *int
	StorageBudgetBytes   *int64
	BandwidthBudgetBytes *int64
	// RetentionDays is nil for INDEFINITE, which is the default posture: §7.3's
	// preservation is not a countdown.
	RetentionDays *int
	// Overrides is the per-entity map. Read by GetEffectiveMinReplicas in SQL, not
	// by callers, so §7.18.4's precedence is written once.
	Overrides map[string]any
	UpdatedAt time.Time
}

// Alert is a preservation alert.
type Alert struct {
	ID           uuid.UUID
	SceneID      uuid.UUID
	Severity     string
	ReplicaCount int
	ResolvedAt   *time.Time
	CreatedAt    time.Time
}

// Alert severities. Two, not one, because §7.18.2's "if EVERY replica disappears"
// is a stronger condition than "below the minimum" and an operator needs to tell
// them apart.
const (
	// SeverityEndangered: fewer replicas than the policy minimum.
	SeverityEndangered = "endangered"
	// SeverityLost: no replicas at all. §7.18.2's "every replica disappears".
	SeverityLost = "lost"
)

// RecordReplica registers that an instance hosts a scene.
func (s *Service) RecordReplica(ctx context.Context, scene, host uuid.UUID,
	manifestHash, contentHash string) (*Replica, error) {

	// Both hashes required, separately. One hash cannot distinguish "a file
	// changed" from "the set of files changed" (§7.18.2), and a half-populated pair
	// is the exact failure the pair exists to prevent -- so it is refused here with
	// the offending value, and by the schema for any non-Go writer.
	if manifestHash == "" || contentHash == "" {
		return nil, fmt.Errorf("%w: a replica needs BOTH hashes -- the manifest hash "+
			"covers the file list and the content hash covers the bytes, and one "+
			"cannot stand in for the other (7.18.2)", ErrInvalidRelationship)
	}

	row, err := s.queries.RecordReplica(ctx, queries.RecordReplicaParams{
		SceneID:           scene,
		HostingInstanceID: host,
		ManifestHash:      manifestHash,
		ContentHash:       contentHash,
	})
	if err != nil {
		return nil, err
	}
	r := rowToReplica(row)
	return &r, nil
}

// Replicas returns the instances holding a scene.
func (s *Service) Replicas(ctx context.Context, scene uuid.UUID) ([]Replica, error) {
	rows, err := s.queries.ListReplicasForScene(ctx, scene)
	if err != nil {
		return nil, err
	}
	out := make([]Replica, 0, len(rows))
	for _, r := range rows {
		out = append(out, rowToReplica(r))
	}
	return out, nil
}

// ReplicaCount returns how many instances hold a scene.
func (s *Service) ReplicaCount(ctx context.Context, scene uuid.UUID) (int, error) {
	n, err := s.queries.CountReplicasForScene(ctx, scene)
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// RecordVerification stores the result of a random challenge (§7.18.2).
func (s *Service) RecordVerification(ctx context.Context, scene, host uuid.UUID,
	ok bool) (*Replica, error) {

	row, err := s.queries.RecordVerification(ctx, queries.RecordVerificationParams{
		SceneID:           scene,
		HostingInstanceID: host,
		VerifiedOk:        ok,
	})
	if err != nil {
		return nil, err
	}
	r := rowToReplica(row)
	return &r, nil
}

// DropReplica removes a replica and reports whether the scene is now UNPROTECTED.
//
// "Unprotected" is computed here rather than left to the caller, because the
// caller is the one that just deleted a row and therefore cannot see the count it
// needs. The rule: a scene is unprotected when its live replica count is below the
// receiving instance's effective minimum for it.
func (s *Service) DropReplica(ctx context.Context, receiver, scene, host uuid.UUID) (bool, error) {
	row, err := s.queries.DeleteReplica(ctx, queries.DeleteReplicaParams{
		SceneID:           scene,
		HostingInstanceID: host,
	})
	if err != nil {
		return false, err
	}
	_ = row

	count, err := s.ReplicaCount(ctx, scene)
	if err != nil {
		return false, err
	}
	required, err := s.EffectiveMinReplicas(ctx, receiver, scene)
	if err != nil {
		return false, err
	}
	return count < required, nil
}

// EffectiveMinReplicas resolves §7.18.4's precedence for one scene at one receiver.
//
// The SQL does the resolution; this is the typed edge around it. The interesting
// property is that an instance with NO policy row still gets the mesh-wide default
// rather than zero -- an unconfigured instance is not exempt from preservation, it
// is using the defaults.
func (s *Service) EffectiveMinReplicas(ctx context.Context, receiver, scene uuid.UUID) (int, error) {
	v, err := s.queries.GetEffectiveMinReplicas(ctx, queries.GetEffectiveMinReplicasParams{
		InstanceID: receiver,
		Column2:    scene.String(),
	})
	if err != nil {
		return 0, err
	}
	n, err := asInt(v)
	if err != nil {
		return 0, fmt.Errorf("effective min replicas for %s: %w", scene, err)
	}
	// Fail closed: a resolved minimum of 0 or less would mean "no preservation
	// required", and the schema already refuses to configure that. A value that
	// arrives here is either a misconfiguration or a different code path, and
	// neither is a reason to stop preserving.
	if n < 1 {
		return DefaultMinReplicas, nil
	}
	return n, nil
}

// OverrideMinReplicas returns a scene's explicit override, and whether one exists.
//
// Separate from EffectiveMinReplicas so the precedence is OBSERVABLE: with only
// the effective value, "the override beat the default" and "there was no override"
// are the same answer.
func (s *Service) OverrideMinReplicas(ctx context.Context, receiver, scene uuid.UUID) (int, bool, error) {
	v, err := s.queries.GetOverrideMinReplicas(ctx, queries.GetOverrideMinReplicasParams{
		InstanceID: receiver,
		Column2:    scene.String(),
	})
	if isNoRows(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	n, err := asInt(v)
	if err != nil {
		return 0, false, err
	}
	return n, true, nil
}

// SetPreservationPolicy records an instance's preservation configuration.
//
// Named apart from Service.SetPolicy (attestation policy): both set a policy, and
// one method name for both would make the wrong one a plausible-looking call. Go
// has no method overloading, which settled it.
func (s *Service) SetPreservationPolicy(ctx context.Context, instance uuid.UUID, minReplicas int,
	maxReplicas *int, storage, bandwidth *int64, retentionDays *int,
	overrides map[string]any) (*PreservationPolicy, error) {

	// Overridable in BOTH directions (§7.18.4), so 1 is legal and so is 50. The
	// schema refuses 0, and so does this, with the value -- zero replicas is not a
	// preservation policy, it is an exemption from one.
	if minReplicas < 1 {
		return nil, fmt.Errorf("%w: min_replicas %d means this instance will not "+
			"preserve anything, which is a refusal to preserve rather than a policy "+
			"about how much", ErrInvalidRelationship, minReplicas)
	}
	if maxReplicas != nil && *maxReplicas < minReplicas {
		return nil, fmt.Errorf("%w: max_replicas %d is below min_replicas %d, so "+
			"every replica would violate the policy the moment it was recorded",
			ErrInvalidRelationship, *maxReplicas, minReplicas)
	}
	if overrides == nil {
		overrides = map[string]any{}
	}

	row, err := s.queries.SetPreservationPolicy(ctx, queries.SetPreservationPolicyParams{
		InstanceID:           instance,
		MinReplicas:          minReplicas,
		MaxReplicas:          maxReplicas,
		StorageBudgetBytes:   pgInt8(storage),
		BandwidthBudgetBytes: pgInt8(bandwidth),
		RetentionDays:        retentionDays,
		Overrides:            mustJSON(overrides),
	})
	if err != nil {
		return nil, err
	}
	p := rowToPolicy(row)
	return &p, nil
}

// EvaluatePreservation is §7.18.2's alert rule, as a pure decision.
//
// A scene is LOST at zero replicas and ENDANGERED below the required minimum.
// Pure, so the boundary cases are testable without a database, and because the
// zero case is the one most worth stating out loud: at zero replicas the required
// minimum is irrelevant, since nothing is protected either way.
//
// Returns ok=true when no alert is warranted, so the call site reads
// "evaluate, and raise if not ok".
func EvaluatePreservation(replicaCount, requiredMin int) (severity string, ok bool) {
	switch {
	case replicaCount <= 0:
		// §7.18.2's "if every replica of a scene disappears". The strongest case,
		// and the one the alert exists for: a single instance going offline is
		// covered by the other two replicas, and ALL of them going offline is not.
		return SeverityLost, false
	case replicaCount < requiredMin:
		return SeverityEndangered, false
	}
	return "", true
}

// CheckPreservation evaluates a scene and raises an alert if it is at risk.
//
// Returns nil (no error, no alert) when the scene is fine -- and the DISTINCTION
// matters: a nil alert with a nil error is "protected", which is different from
// "not checked". The severity is returned alongside the alert so the caller can
// see which of §7.18.2's two conditions fired.
func (s *Service) CheckPreservation(ctx context.Context, receiver, scene uuid.UUID) (*Alert, error) {
	count, err := s.ReplicaCount(ctx, scene)
	if err != nil {
		return nil, err
	}
	required, err := s.EffectiveMinReplicas(ctx, receiver, scene)
	if err != nil {
		return nil, err
	}

	severity, ok := EvaluatePreservation(count, required)
	if ok {
		return nil, nil
	}

	row, err := s.queries.RaisePreservationAlert(ctx, queries.RaisePreservationAlertParams{
		SceneID:      scene,
		Severity:     severity,
		ReplicaCount: count,
	})
	if err != nil {
		return nil, err
	}
	a := rowToAlert(row)
	return &a, nil
}

// ResolveAlert closes an open alert. Idempotent.
func (s *Service) ResolveAlert(ctx context.Context, scene uuid.UUID) (bool, error) {
	n, err := s.queries.ResolvePreservationAlert(ctx, scene)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// OpenAlerts returns the allocation queue, oldest first.
//
// §7.18.2 promotes an endangered scene to the TOP of every matching instance's
// queue, so the ordering is the requirement and it lives in the query rather than
// in whatever order a caller happens to iterate.
func (s *Service) OpenAlerts(ctx context.Context) ([]Alert, error) {
	rows, err := s.queries.ListOpenAlerts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Alert, 0, len(rows))
	for _, r := range rows {
		out = append(out, rowToAlert(r))
	}
	return out, nil
}

// UnverifiedReplicas is §7.18.2's repair queue.
func (s *Service) UnverifiedReplicas(ctx context.Context) ([]Replica, error) {
	rows, err := s.queries.ListUnverifiedReplicas(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Replica, 0, len(rows))
	for _, r := range rows {
		out = append(out, rowToReplica(r))
	}
	return out, nil
}

// asInt converts a sqlc interface{} column to an int, without panicking.
//
// Same reasoning as asFloat in change_service.go: these columns come through
// COALESCE over a JSONB extraction, which sqlc cannot type, and a panic in the
// preservation path would take down the mechanism that protects endangered content.
func asInt(v any) (int, error) {
	switch n := v.(type) {
	case int:
		return n, nil
	case int32:
		return int(n), nil
	case int64:
		return int(n), nil
	case float64:
		return int(n), nil
	case float32:
		return int(n), nil
	case string:
		// A JSONB number extracted as text. Parsed rather than treated as zero,
		// because zero here means "no preservation required" and a silent parse
		// failure would exempt a scene from preservation.
		i, err := strconv.Atoi(n)
		if err != nil {
			return 0, fmt.Errorf("cannot parse %q as an integer: %w", n, err)
		}
		return i, nil
	case nil:
		return 0, nil
	}
	return 0, fmt.Errorf("column has unexpected type %T", v)
}

// rowToReplica converts a generated row.
func rowToReplica(r queries.ContentReplica) Replica {
	out := Replica{
		ID:              r.ID,
		SceneID:         r.SceneID,
		HostingInstance: r.HostingInstanceID,
		ManifestHash:    r.ManifestHash,
		ContentHash:     r.ContentHash,
		VerifiedOK:      r.VerifiedOk,
		CreatedAt:       r.CreatedAt.Time,
	}
	if r.LastVerifiedAt.Valid {
		t := r.LastVerifiedAt.Time
		out.LastVerifiedAt = &t
	}
	return out
}

// rowToPolicy converts a generated policy row.
func rowToPolicy(r queries.PreservationPolicy) PreservationPolicy {
	p := PreservationPolicy{
		InstanceID:  r.InstanceID,
		MinReplicas: int(r.MinReplicas),
		UpdatedAt:   r.UpdatedAt.Time,
	}
	// MaxReplicas and RetentionDays are *int in the generated row; a nil pointer is
	// the absent case, which is "no maximum" and "indefinite" respectively.
	if r.MaxReplicas != nil {
		v := *r.MaxReplicas
		p.MaxReplicas = &v
	}
	if r.StorageBudgetBytes.Valid {
		v := r.StorageBudgetBytes.Int64
		p.StorageBudgetBytes = &v
	}
	if r.BandwidthBudgetBytes.Valid {
		v := r.BandwidthBudgetBytes.Int64
		p.BandwidthBudgetBytes = &v
	}
	if r.RetentionDays != nil {
		v := *r.RetentionDays
		p.RetentionDays = &v
	}
	return p
}

// rowToAlert converts a generated alert row.
func rowToAlert(r queries.PreservationAlert) Alert {
	a := Alert{
		ID:           r.ID,
		SceneID:      r.SceneID,
		Severity:     r.Severity,
		ReplicaCount: int(r.ReplicaCount),
		CreatedAt:    r.CreatedAt.Time,
	}
	if r.ResolvedAt.Valid {
		t := r.ResolvedAt.Time
		a.ResolvedAt = &t
	}
	return a
}

// pgInt8 maps a nil pointer to SQL NULL, so an absent budget stays absent rather
// than becoming 0 -- and a zero-byte storage budget would read as "store nothing",
// which is the opposite of the default posture (unbounded).
func pgInt8(v *int64) pgtype.Int8 {
	if v == nil {
		return pgtype.Int8{}
	}
	return pgtype.Int8{Int64: *v, Valid: true}
}

// mustJSON marshals the overrides map.
//
// Panics on a marshal failure rather than returning an error, and the panic is
// correct here: the value is a map[string]any built in Go from typed data, and the
// only way json.Marshal fails on it is a non-string key or a channel/function
// somewhere inside, which is a programming error rather than a runtime condition.
// A caller that had to handle it would be handling a bug.
func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic("preservation overrides are not marshallable: " + err.Error())
	}
	return b
}
