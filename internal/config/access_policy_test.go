package config

import (
	"bytes"
	"strings"
	"testing"
)

func canonicalPolicyYAML(t *testing.T) string {
	t.Helper()
	p := AccessPolicyFromConfig()
	p.Digest = ""
	var b bytes.Buffer
	if err := MarshalAccessPolicy(&b, p); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestParseAccessPolicyRefusesUnknownField(t *testing.T) {
	doc := strings.Replace(canonicalPolicyYAML(t), "version:", "surprise: yes\nversion:", 1)
	if _, err := ParseAccessPolicy([]byte(doc)); err == nil {
		t.Fatal("unknown field accepted")
	}
}

func TestParseAccessPolicyRefusesWrongVersion(t *testing.T) {
	doc := strings.Replace(canonicalPolicyYAML(t), "version: 1", "version: 2", 1)
	if _, err := ParseAccessPolicy([]byte(doc)); err == nil {
		t.Fatal("wrong version accepted")
	}
}

func TestParseAccessPolicyRefusesTamperedDigest(t *testing.T) {
	doc := canonicalPolicyYAML(t)
	tampered := doc
	if strings.Contains(doc, "public_access: true") {
		tampered = strings.Replace(doc, "public_access: true", "public_access: false", 1)
	} else {
		tampered = strings.Replace(doc, "public_access: false", "public_access: true", 1)
	}
	if tampered == doc {
		t.Fatal("could not tamper the policy field")
	}
	if _, err := ParseAccessPolicy([]byte(tampered)); err == nil {
		t.Fatal("tampered digest accepted")
	}
}

func TestValidateAccessPolicyRefusesBadAgeGate(t *testing.T) {
	p := AccessPolicyFromConfig()
	p.AgeGate = "bogus"
	if err := ValidateAccessPolicy(p); err == nil {
		t.Fatal("invalid age gate accepted")
	}
}

func TestAccessPolicyDigestIsIndependentOfYAMLKeyOrder(t *testing.T) {
	doc := canonicalPolicyYAML(t)
	blocks := []string{}
	current := ""
	for _, line := range strings.Split(doc, "\n") {
		if line != "" && !strings.HasPrefix(line, " ") {
			if current != "" {
				blocks = append(blocks, current)
			}
			current = line + "\n"
		} else {
			current += line + "\n"
		}
	}
	if current != "" {
		blocks = append(blocks, current)
	}
	if len(blocks) < 2 {
		t.Fatalf("not enough top-level blocks: %q", doc)
	}
	for i, j := 0, len(blocks)-1; i < j; i, j = i+1, j-1 {
		blocks[i], blocks[j] = blocks[j], blocks[i]
	}
	reordered := strings.Join(blocks, "")
	want, err := ParseAccessPolicy([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseAccessPolicy([]byte(reordered))
	if err != nil {
		t.Fatal(err)
	}
	if got.Digest != want.Digest {
		t.Fatalf("digest changed with YAML order: %s vs %s", want.Digest, got.Digest)
	}
}
