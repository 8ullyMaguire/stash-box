package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"

	"gopkg.in/yaml.v3"
)

const accessPolicyVersion = 1

// AccessPolicy is the reviewable, secret-free form of the effective access
// policy. It is deliberately a separate struct: an operator checks this file
// into git, so no database, session or signing key can appear in it.
type AccessPolicy struct {
	Version      int                `yaml:"version" json:"version"`
	Digest       string             `yaml:"digest,omitempty" json:"digest,omitempty"`
	InstanceID   string             `yaml:"instance_id" json:"instance_id"`
	PublicAccess bool               `yaml:"public_access" json:"public_access"`
	AgeGate      string             `yaml:"age_gate" json:"age_gate"`
	Access       AccessConfig       `yaml:"access" json:"access"`
	AccessTiers  []AccessTierConfig `yaml:"access_tiers" json:"access_tiers"`
}

func AccessPolicyFromConfig() AccessPolicy {
	return AccessPolicy{
		Version:      accessPolicyVersion,
		InstanceID:   C.InstanceID,
		PublicAccess: C.PublicAccess,
		AgeGate:      C.AgeGate,
		Access:       C.Access,
		AccessTiers:  append([]AccessTierConfig(nil), C.AccessTiers...),
	}
}

// AccessPolicyDigest is a drift check, not a signature. It covers the policy
// fields in fixed struct order so YAML key order cannot change it.
func AccessPolicyDigest(p AccessPolicy) (string, error) {
	p.Digest = ""
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func MarshalAccessPolicy(w io.Writer, p AccessPolicy) error {
	p.Version = accessPolicyVersion
	digest, err := AccessPolicyDigest(p)
	if err != nil {
		return err
	}
	p.Digest = digest
	enc := yaml.NewEncoder(w)
	defer enc.Close()
	return enc.Encode(p)
}

func ParseAccessPolicy(data []byte) (AccessPolicy, error) {
	var p AccessPolicy
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("parse access policy: %w", err)
	}
	if p.Version != accessPolicyVersion {
		return p, fmt.Errorf("access policy version = %d; want %d", p.Version, accessPolicyVersion)
	}
	want, err := AccessPolicyDigest(p)
	if err != nil {
		return p, err
	}
	if p.Digest != "" && p.Digest != want {
		return p, fmt.Errorf("access policy digest mismatch: want %s, got %s", want, p.Digest)
	}
	return p, nil
}

// ValidateAccessPolicy reuses the server's validator against a candidate copy.
// It never mutates the live config.
func ValidateAccessPolicy(p AccessPolicy) error {
	tmp := *C
	tmp.InstanceID = p.InstanceID
	tmp.PublicAccess = p.PublicAccess
	tmp.AgeGate = p.AgeGate
	tmp.Access = p.Access
	tmp.AccessTiers = append([]AccessTierConfig(nil), p.AccessTiers...)
	return validateAccess(&tmp, nil)
}
