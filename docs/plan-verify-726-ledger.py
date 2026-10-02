import pathlib
import re

# Verify SPEC §7.26's ledger covers all 100 items.
#
# The check counts LEDGER ROWS, not `#n` citations. The first two versions of this script
# counted citations and reported 27 items missing from a table that provably contained every
# one of them: the rows are `| 27 | ... |` with no hash, so a regex looking for `#27` finds
# nothing and concludes the item was absent. The ledger was right and the check was wrong --
# the same shape of error as the rate-limit test, and the reason it is worth writing the
# check to follow the artefact rather than my expectation of its shape.
#
# Rows are also duplicated: the inserted "col I" block re-lists 27 items that were already
# present. That is checked for here rather than tolerated.

SPEC = pathlib.Path("docs/SPEC.md")
text = SPEC.read_text()
start = text.index("### 7.26.16")
end = text.index("## 7A.", start)
ledger = text[start:end]

# Every ledger row: | <number> | <name> | <phase> | <verdict> |
rows = re.findall(r"^\| (\d+) \| ([^|]*?) \| ([^|]*?) \| ([^|]*?) \|$", ledger, re.M)
print("  ledger rows parsed: %d" % len(rows))

numbers = [int(n) for n, _nm, _ph, _v in rows]
unique = sorted(set(numbers))
print("  distinct item numbers: %d (min %d, max %d)" % (len(unique), unique[0], unique[-1]))

everything = set(range(1, 101))
missing = sorted(everything - set(unique))
extra = sorted(set(unique) - everything)
print("  missing: %s" % (missing if missing else "NONE -- all 100 present"))
print("  out of range: %s" % (extra if extra else "none"))

duplicates = sorted({n for n in numbers if numbers.count(n) > 1})
print("  DUPLICATED rows: %s" % (duplicates if duplicates else "none"))

# Exactly one item is declined, and it must be #100.
declined = [int(n) for n, _nm, _ph, verdict in rows if "NOT adopted" in verdict]
print("  declined items: %s" % declined)

# Every adopted row carries a phase letter; only #100 may have a dash.
adopted_without_phase = [
    n for n, _nm, phase, verdict in rows
    if "NOT adopted" not in verdict and phase.strip() in ("", "-")
]
print("  adopted rows lacking a phase: %s" % (adopted_without_phase or "none"))

phases = {}
for _n, _nm, phase, verdict in rows:
    if "NOT adopted" not in verdict:
        phases[phase.strip()] = phases.get(phase.strip(), 0) + 1
print("  phase spread: %s" % dict(sorted(phases.items())))

assert not missing, "missing from ledger: %s" % missing
assert not extra, "out-of-range rows: %s" % extra
assert declined == [100], "exactly #100 must be declined, got %s" % declined
assert not adopted_without_phase, "adopted rows without a phase: %s" % adopted_without_phase
assert not duplicates, "duplicate rows must be removed: %s" % duplicates
print("\n  LEDGER VERIFIED: 100 rows, one per item, one declined, all others phased")