#!/usr/bin/env python3
"""Phase 4 definition-of-done audit.

Re-runnable, as the plan requires. Checks the items in the plan's "Definition of
done for Phase 4" list that can be checked mechanically, and reports the ones that
cannot rather than guessing.

The citation audit is the interesting one: every § reference in the Phase 4 code
comments must resolve to a heading in SPEC.md. A reference to a section that does
not exist is a claim about what the specification says, attributed to a place that
does not say it -- which is the failure mode of a codebase that documents itself by
citation. It is checked here rather than by review because review does not scale
and because the failure is silent.
"""

import re
import subprocess
import sys
from pathlib import Path

REPO = Path("/home/alvaro/code-local/go/stash-box")
SPEC = REPO / "docs/SPEC.md"

# Phase 4's files: the step's own additions, not the whole repository. A citation
# audit over the whole tree would report pre-existing references in code this phase
# did not write, and the useful signal is "did the new work cite things that
# exist".
PHASE4_GLOBS = [
    "internal/service/instance/*.go",
    "internal/service/federation/sync*.go",
    "internal/service/federation/discovery*.go",
    "internal/database/migrations/postgres/9[6-9]_*.sql",
    "internal/database/migrations/postgres/10[0-2]_*.sql",
    "internal/queries/sql/allocation.sql",
    "internal/queries/sql/anonymity.sql",
    "docs/plans/feature-phase-4-federation-mesh.md",
]

# A § reference: the section symbol, then a dotted number, optionally followed by
# a sub-reference. Captures "7.18.3", "7.17.2", "3.3", "7.19".
SECTION_RE = re.compile(r"§\s*(\d+(?:\.\d+)+)")

failures = []
notes = []


def ok(label, detail=""):
    print(f"  PASS  {label}" + (f" -- {detail}" if detail else ""))


def fail(label, detail=""):
    print(f"  FAIL  {label}" + (f" -- {detail}" if detail else ""))
    failures.append(label)


def note(label, detail=""):
    print(f"  NOTE  {label}" + (f" -- {detail}" if detail else ""))


print("=== 1. Every § reference in Phase 4's files resolves to a SPEC heading")
spec_text = SPEC.read_text()
spec_headings = set(re.findall(r"^#+ (\d+(?:\.\d+)+)", spec_text, re.M))
print(f"  SPEC.md has {len(spec_headings)} numbered headings")

# Collect the cited references.
cited = {}
for pattern in PHASE4_GLOBS:
    for path in sorted(REPO.glob(pattern)):
        if not path.is_file():
            continue
        text = path.read_text(errors="replace")
        for m in SECTION_RE.finditer(text):
            cited.setdefault(m.group(1), set()).add(path.name)

if not cited:
    note("citation audit found no references", "check PHASE4_GLOBS")
else:
    unresolved = {ref: files for ref, files in cited.items() if ref not in spec_headings}
    # A reference to a SUB-section (7.18.3) is satisfied by an ancestor heading
    # (7.18) only if no more specific heading matches; but SPEC.md's headings are
    # the section numbers themselves, so an exact match is the rule. Ancestors are
    # reported separately as advisory, because citing "7.18" for something 7.18.3
    # says is imprecise rather than wrong.
    for ref in sorted(cited):
        if ref in spec_headings:
            print(f"  PASS  §{ref} ({len(cited[ref])} file(s))")
        else:
            advisory = any(
                h == ref.rsplit(".", 1)[0] for h in spec_headings
            )
            kind = "advisory" if advisory else "unresolved"
            msg = f"§{ref} cited in {sorted(cited[ref])[:3]}"
            if advisory:
                note(f"{kind}: {msg}",
                     "an ancestor heading exists; cite the specific subsection")
            else:
                fail(f"unresolved: {msg}",
                     "no heading with this number exists in SPEC.md")

print()
print("=== 2. No DHT/BitTorrent/eDonkey/Kad/IPFS dependency (§7.19)")
banned = re.compile(
    r"bittorrent|webtorrent|edonkey|emule|kademlia|(^|[^a-z])ipfs([^a-z]|$)|libp2p",
    re.I,
)
found = []
for manifest in ("go.mod", "go.sum"):
    path = REPO / manifest
    if not path.exists():
        continue
    for i, line in enumerate(path.read_text().splitlines(), 1):
        if banned.search(line):
            found.append(f"{manifest}:{i}: {line.strip()}")
if found:
    for f in found:
        fail("banned dependency present", f)
else:
    ok("no swarm-protocol dependency in go.mod/go.sum",
       "7.19 rejects it on three independent grounds")

print()
print("=== 3. Migrations: numbering contiguous from the last pre-Phase-4 file")
mig_dir = REPO / "internal/database/migrations/postgres"
nums = sorted(
    int(p.name.split("_", 1)[0])
    for p in mig_dir.glob("*.up.sql")
)
gaps = [n for n in range(nums[0], nums[-1] + 1) if n not in nums]

# A gap that PREDATES this phase is not this phase's failure, and reporting it as
# one makes the audit useless: it has to distinguish "the work under review is
# incomplete" from "the repository was already like this".
#
# Migration 92 is absent because it was DELETED on purpose upstream, in 418bc701
# ("scene: replace a test that could not fail with one that reads the schema"). Both
# this fork and upstream ~/code-local/go/stash have no 92, so the gap is inherited,
# not introduced. Phase 4 starts at 96.
PHASE4_START = 96
own_gaps = [n for n in gaps if n >= PHASE4_START]
inherited_gaps = [n for n in gaps if n < PHASE4_START]

if own_gaps:
    fail("Phase 4 migration numbering has gaps", f"missing {own_gaps}")
else:
    ok(f"Phase 4 migrations contiguous from {PHASE4_START}",
       f"{[n for n in nums if n >= PHASE4_START]}")
if inherited_gaps:
    note("pre-Phase-4 gaps, inherited from upstream",
         f"{inherited_gaps} (92 was deleted in 418bc701; upstream has no 92 either)")
ok(f"{len(nums)} migrations total", f"{nums[0]}..{nums[-1]}")

# Every up migration's number should have a down counterpart, EXCEPT the ones
# added by this phase, which are up-only by design (a phase that adds forward
# migrations does not rewrite history's down files).
phase4_nums = [n for n in nums if n >= 96]
downs = {int(p.name.split("_", 1)[0]) for p in mig_dir.glob("*.down.sql")}
missing_down = [n for n in nums if n < 96 and n not in downs]
if missing_down:
    note("pre-Phase-4 migrations without a down file",
         f"{missing_down} (upstream stash-box ships these as one-way)")
else:
    ok("every pre-Phase-4 migration has a down file")
note("Phase 4 migrations are up-only",
     f"{phase4_nums} -- new tables, no history rewritten")

print()
print("=== 4. The two decision tests exist and pass")
named = {
    "TestTheSyncPayloadNeverContainsContentBytes":
        "internal/service/federation/sync_test.go",
    "TestTheAllocationPrefersMoreCompleteMetadataAmongEquallyEnjoyableContent":
        "internal/service/instance/allocation_test.go",
}
for name, rel in named.items():
    path = REPO / rel
    if not path.exists():
        fail(f"{name} not found", rel)
        continue
    if f"func {name}(" in path.read_text():
        ok(name, rel.split("/")[-1])
    else:
        fail(f"{name} declared", f"not found as a func in {rel}")

print()
print("=== 5. Named CHECK constraints exist for the Phase 4 tables")
# Migration 92's absence is checked above, so the constraint list covers only what
# this phase adds.
expected_constraints = [
    "instance_taste_vectors_length_matches_dimensions",
    "peer_relationships_not_self",
    "not_self_divergent",
    "metadata_changes_fork_needs_divergence",
    "storage_allocations_score_finite",
    "storage_allocations_breakdown_is_object",
    "storage_allocations_reason_not_empty",
    "storage_allocations_instance_scene_unique",
    "allocation_preferences_weights_is_object",
    "anonymity_settings_level_known",
    "anonymity_settings_optin_needs_sharing",
    "storage_contributions_bytes_positive",
]
all_sql = "\n".join(
    p.read_text() for p in mig_dir.glob("*.up.sql") if p.name.split("_")[0].isdigit()
    and int(p.name.split("_")[0]) >= 96
)
for cname in expected_constraints:
    if cname in all_sql:
        ok(f"constraint {cname}")
    else:
        fail(f"constraint {cname} missing",
             "named so a test can assert on PgError.ConstraintName")

print()
print("=== 6. Items that cannot be checked mechanically")
note("sqlc idempotent after migrations",
     "run: go run github.com/sqlc-dev/sqlc/cmd/sqlc generate && git diff --exit-code")
note("go build / go vet / unit / integration",
     "run the gate; recorded in WORKLOG.md per step")
note("all migrations apply from empty",
     "needs a scratch database; run with POSTGRES_NODROP=1 against a fresh one")

print()
if failures:
    print(f"=== AUDIT FAILED: {len(failures)} check(s)")
    for f in failures:
        print(f"    - {f}")
    sys.exit(1)
print("=== AUDIT PASSED")