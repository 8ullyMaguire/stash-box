#!/usr/bin/env bash
# goal-check C4 -- mutation sweep.
#
#   python3 docs/goal-check-mutation-c4.py
#
# Every probe calls c4_narrow_merged() DIRECTLY rather than running the whole predicate,
# because the full run takes ~4 minutes and the clause itself is milliseconds. The three
# cases below are the shapes the clause has to tell apart.
set -u
cd ~/code-local/go/stash-box || exit 1

cat > /tmp/c4probe.py <<'PY'
import importlib.util
import sys

spec = importlib.util.spec_from_file_location("gc", "docs/goal-check.py")
m = importlib.util.module_from_spec(spec)
sys.argv = ["goal-check.py"]
spec.loader.exec_module(m)
m.results.clear()
m.c4_narrow_merged()
for clause, status, detail in m.results:
    if clause.startswith("C4"):
        print(f"    [{status}] {detail[:120]}")
PY

cleanup() {
  git checkout -q master 2>/dev/null
  for b in mA mB mC mD mMerged; do git branch -D "$b" >/dev/null 2>&1; done
  rm -f docs/sp.txt docs/pb.txt docs/pc.txt docs/pd.txt
}

echo "=== control: the real tree. Expect PASS."
python3 /tmp/c4probe.py

echo "=== M-A: a branch cut from master with one NEW commit. Must FAIL."
echo "    This is the case that SURVIVED the ancestry-only version, which called mA the tip"
echo "    and reported master as fully merged while a commit sat unmerged."
git checkout -q -b mA master
printf 'stranded\n' > docs/sp.txt
git add docs/sp.txt
git commit -q -m "probe: stranded work"
# Back to the trunk BEFORE probing. Probing while standing on the feature branch is a
# probe bug, not a clause bug -- and the clause now refuses outright when HEAD is not the
# trunk rather than grading whichever branch happens to be checked out.
git checkout -q master
python3 /tmp/c4probe.py
git branch -D mA >/dev/null 2>&1
rm -f docs/sp.txt

echo "=== M-B: two branches, each with its own unique commit. Must FAIL."
git checkout -q -b mB master
printf 'b\n' > docs/pb.txt
git add docs/pb.txt
git commit -q -m "probe B"
git checkout -q master
git checkout -q -b mC master
printf 'c\n' > docs/pc.txt
git add docs/pc.txt
git commit -q -m "probe C"
git checkout -q master
python3 /tmp/c4probe.py
git branch -D mB mC >/dev/null 2>&1
rm -f docs/pb.txt docs/pc.txt

echo "=== M-C: a MERGED branch (a plain ancestor of the trunk). Must PASS."
echo "    The clause flags unmerged branches, so a merged one must not trip it."
git branch mMerged HEAD~5 2>/dev/null
python3 /tmp/c4probe.py
git branch -D mMerged >/dev/null 2>&1

echo "=== M-D: probed while HEAD is the FEATURE branch. Must be UNKNOWN, not a verdict."
echo "    An earlier version used HEAD as the trunk and passed this, grading the wrong branch."
git checkout -q -b mD master
printf 'd\n' > docs/pd.txt
git add docs/pd.txt
git commit -q -m "probe D"
python3 /tmp/c4probe.py
git checkout -q master
git branch -D mD >/dev/null 2>&1
rm -f docs/pd.txt

echo "=== control again, after cleanup"
python3 /tmp/c4probe.py

cleanup
echo "--- branches:"; git for-each-ref '--format=%(refname:short)' refs/heads/ | sed 's/^/    /'
echo "--- tree:";   git status --porcelain | sed 's/^/    /'
echo "--- HEAD:     $(git rev-parse --abbrev-ref HEAD) $(git rev-parse --short HEAD)"