# Plan — access policy export and import

Spec: `docs/SPEC-access-policy-export-import.md`. Strict RED→GREEN. Paths relative to
`/home/alvaro/code-local/go/stash-box`.

## Step 1 — refactor validation for a candidate policy

- `internal/config/config.go`: extract
  `func validateAccess(c *config, keys []string) error` from `ValidateAccess`.
  `ValidateAccess()` becomes `return validateAccess(C, viper.AllKeys())`.
  Replace every `C.` in the body with `c.`; keep error strings unchanged.
- Verify: `go test ./internal/config/ -count=1` unchanged green.

## Step 2 — policy document and digest

Create `internal/config/access_policy.go`:

```go
type AccessPolicy struct {
    Version      int                `yaml:"version" json:"version"`
    Digest       string             `yaml:"digest,omitempty" json:"digest,omitempty"`
    InstanceID   string             `yaml:"instance_id" json:"instance_id"`
    PublicAccess bool               `yaml:"public_access" json:"public_access"`
    AgeGate      string             `yaml:"age_gate" json:"age_gate"`
    Access       AccessConfig       `yaml:"access" json:"access"`
    AccessTiers  []AccessTierConfig `yaml:"access_tiers" json:"access_tiers"`
}
```

Add `yaml` tags to `AccessConfig` and `AccessTierConfig` mirroring their `mapstructure` tags so
the exported document has the same key names the config uses. JSON tags on tiers already exist.

Functions:
- `AccessPolicyFromConfig() AccessPolicy` — copies C's policy fields, `Version: 1`.
- `AccessPolicyDigest(p AccessPolicy) (string, error)` — clear `p.Digest`, `json.Marshal(p)`,
  sha256 hex with `sha256:` prefix.
- `MarshalAccessPolicy(w io.Writer, p AccessPolicy) error` — sets the computed digest, marshals YAML
  with `yaml.v3`.
- `ParseAccessPolicy(data []byte) (AccessPolicy, error)` — decoder with `KnownFields(true)`, reject
  `version != 1`, reject a present digest that does not match the computed one.
- `ValidateAccessPolicy(p AccessPolicy) error` — copy C into a temp `config`, assign p's fields,
  call `validateAccess(&tmp, nil)`.

RED tests in `internal/config/access_policy_test.go`:
- unknown YAML field refused;
- wrong version refused;
- tampered digest refused;
- `ValidateAccessPolicy` refuses `age_gate: bogus`;
- digest unchanged when YAML is reordered but policy is identical.

## Step 3 — CLI commands

Create `cmd/stash-box/access_policy.go`:

- `runAccessExport(args []string)`: flags `-config_file`, `-output`. Load config read-only via the
  same helper as `access explain`; write canonical policy to stdout or `-output`.
- `runAccessImport(args []string)`: flags `-config_file`, `-policy`, `-dry-run`, `-apply`.
  Require exactly one of dry-run/apply. Parse and validate the policy file first. Dry-run prints
  `--- current` and `+++ candidate` canonical documents to stdout and exits 0. Apply:
  1. read original config bytes;
  2. write timestamped backup `<config>.pre-access-import-<UTC>`;
  3. `viper.Set` every policy key from the parsed document;
  4. `viper.WriteConfig()`;
  5. re-read and call `config.Initialize()` + `config.ValidateAccess()`; on failure restore the
     backup and exit non-zero.
- Add dispatch in `cmd/stash-box/main.go` for `access export` and `access import` before pflag parse.

RED tests in `cmd/stash-box/access_policy_test.go`:
- `TestAccessImportDryRunDoesNotWrite`: temp config with `jwt_secret_key: keepme`, candidate flips
  `public_access`; assert file bytes unchanged and output contains both labels.
- `TestAccessImportApplyPreservesSecrets`: apply and assert secret still loads from the config file
  and policy key changed; assert a backup file exists.
- `TestAccessImportRefusesBadPolicyBeforeBackup`: invalid age gate leaves no backup file.

## Step 4 — verification

```bash
gofmt -l cmd/stash-box internal/config
go build ./... && go vet ./cmd/stash-box/ ./internal/config/
go test ./cmd/stash-box/ ./internal/config/ -count=1
go test -tags=integration -p 1 -count=1 ./...
```

## Verification run (2026-11-28)

- `go test ./cmd/stash-box/ ./internal/config/ -count=1` green; full integration suite exit 0,
  69 ok packages, no FAIL; `go vet` and `gofmt -l` clean.
- CLI smoke on a temporary copy of the live config: export emitted only version/digest/policy keys
  (`secret|session|database` hits: 0); dry-run printed both review blocks and left the config bytes
  unchanged. Temporary copy deleted. No live config write, no restart.
- Export digest from the live policy: `sha256:79b998a8…3ce4`, recorded as a drift reference only.

## Rejected alternatives

- JSON-only export: operators edit this config as YAML; a JSON policy would be a second format.
- Signed policy document: no key management requirement was requested; digest is enough for drift.
- Hot reload in the same change: too many concurrency paths; separate scope.
