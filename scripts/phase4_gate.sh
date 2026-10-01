#!/bin/bash
# Phase 4 final gate. Every item of the plan's definition of done that can be
# checked mechanically.
set -u
cd ~/code-local/go/stash-box || exit 1
export PATH="$(go env GOROOT)/bin:$PATH"
FAILED=0
step () { echo; echo "######## $*"; }
ok   () { echo "  OK    $*"; }
bad  () { echo "  FAIL  $*"; FAILED=$((FAILED+1)); }

step "1. gofmt clean"
out=$(gofmt -l internal/ 2>&1 | head -5)
[ -z "$out" ] && ok "gofmt clean" || bad "gofmt reports: $out"

step "2. go build ./..."
out=$(go build ./... 2>&1 | head -8)
[ -z "$out" ] && ok "build clean" || bad "build: $out"

step "3. go vet ./... (both tag sets)"
out=$(go vet ./... 2>&1 | head -8)
[ -z "$out" ] && ok "vet clean" || bad "vet: $out"
out=$(go vet -tags=integration ./... 2>&1 | head -8)
[ -z "$out" ] && ok "vet -tags=integration clean" || bad "vet -tags=integration: $out"

step "4. sqlc generate is IDEMPOTENT"
before=$(git status --porcelain internal/queries internal/database | md5sum)
go run github.com/sqlc-dev/sqlc/cmd/sqlc generate >/tmp/gen.log 2>&1 || bad "sqlc generate failed: $(tail -3 /tmp/gen.log)"
after=$(git status --porcelain internal/queries internal/database | md5sum)
# The generated tree must not CHANGE on a second run. Compare the diff against HEAD
# before and after, which is what "idempotent" means here.
go run github.com/sqlc-dev/sqlc/cmd/sqlc generate >/dev/null 2>&1
h1=$(git diff --stat internal/queries internal/database | md5sum)
go run github.com/sqlc-dev/sqlc/cmd/sqlc generate >/dev/null 2>&1
h2=$(git diff --stat internal/queries internal/database | md5sum)
[ "$h1" = "$h2" ] && ok "sqlc output stable across runs" || bad "sqlc output changed between runs"

step "5. no swarm-protocol dependency (7.19)"
if grep -qiE 'bittorrent|webtorrent|edonkey|emule|kademlia|libp2p' go.mod; then
  bad "a swarm-protocol dependency is in go.mod"
else
  ok "no swarm dependency in go.mod"
fi

step "6. unit suite"
go test -count=1 ./... >/tmp/unit.log 2>&1
if [ $? -eq 0 ]; then
  ok "unit suite green ($(grep -c '^ok' /tmp/unit.log) packages)"
else
  bad "unit suite: $(grep -m3 -E '^(FAIL|---)' /tmp/unit.log | tr '\n' ' ')"
fi

step "7. integration suite (serial)"
export POSTGRES_DB='postgres:smoke_pw@127.0.0.1:5436/stash-box-test?sslmode=disable'
go test -tags=integration -count=1 -p 1 ./... >/tmp/integ.log 2>&1
if [ $? -eq 0 ]; then
  ok "integration suite green ($(grep -c '^ok' /tmp/integ.log) packages)"
else
  bad "integration suite: $(grep -m3 -E '^(FAIL|---)' /tmp/integ.log | tr '\n' ' ')"
fi

step "8. race detector on the packages this phase added concurrency to"
out=$(go test -count=1 -race ./internal/service/federation/ 2>&1 | grep -E 'DATA RACE|^FAIL' | head -3)
[ -z "$out" ] && ok "federation package race-clean" || bad "race: $out"

step "9. the decision tests, named and run"
# -p 1 is REQUIRED here, not an optimisation. The harness drops all tables on entry
# to every package, so two integration packages running at once corrupt each
# other's schema. The first version of this gate omitted it and reported all three
# named tests FAILED -- the tests were fine; internal/api had lost its tables to a
# concurrent package. Verified: the same command with -p 1 passes 34/34.
for t in TestTheSyncPayloadNeverContainsContentBytes \
         TestTheAllocationPrefersMoreCompleteMetadataAmongEquallyEnjoyableContent \
         TestTheDefaultForANewUserIsPseudonymousWithNoContentSharing; do
  go test -count=1 -tags=integration -p 1 -run "^$t\$" ./... >/tmp/named.log 2>&1
  rc=$?
  if [ $rc -eq 0 ] && grep -q '^ok' /tmp/named.log; then
    ok "$t"
  elif [ $rc -eq 0 ]; then
    bad "$t did not run anywhere (no package matched)"
  else
    bad "$t FAILED: $(grep -m1 -E '^(--- FAIL|FAIL)' /tmp/named.log)"
  fi
done

step "10. the DoD audit"
if python3 scripts/dod_audit.py >/tmp/audit.log 2>&1; then
  ok "dod_audit.py passed"
else
  bad "dod_audit.py: $(grep -A5 'AUDIT FAILED' /tmp/audit.log | tr '\n' ' ')"
fi

step "11. migrations apply from EMPTY (fresh database)"
# A separate database, so this cannot be masked by the test database's existing
# schema -- which is the whole point of "from empty".
# Underscores, NOT hyphens. `CREATE DATABASE stash-box-phase4-empty-591181` is a
# SYNTAX ERROR at the first hyphen, and the first version of this step reported that
# as "could not create a fresh database (permission?)" -- the wrong cause for the
# right failure, which is worse than no message: it invites a permissions fix that
# cannot help. Quote the identifier regardless; the name is the only unquoted one.
FRESH="stash_box_phase4_empty_$$"
export PGPASSWORD=smoke_pw
# Created through the SAME container's superuser, connecting over TCP as the
# harness does. The earlier version's failure was not permissions: it created the
# database but then applied every migration with ON_ERROR_STOP=1 into a database
# missing the ParadeDB extensions, so migration 56 hard-failed -- and the loop
# reported "could not create" for what was actually a migration failure. The
# extensions must be installed first, which is what the container image provides.
if psql -h 127.0.0.1 -p 5436 -U postgres -d postgres -tAc \
     "CREATE DATABASE \"$FRESH\"" >/tmp/cd.log 2>&1; then
  # The ParadeDB extensions migration 56 needs, created before the loop so the
  # failure below is a real migration failure rather than a missing extension.
  psql -h 127.0.0.1 -p 5436 -U postgres -d "$FRESH" -q \
    -c "CREATE EXTENSION IF NOT EXISTS pg_search; CREATE EXTENSION IF NOT EXISTS bktree;" \
    >/tmp/ext.log 2>&1
  applied=0
  # Sort with -V (VERSION SORT), not lexically and not `sort -t_ -k1,1n`.
  #
  # A shell glob puts 100_replicas before 09_image_data, so 96_instance_identity
  # never ran and the failure read as a dependency violation that does not exist:
  #
  #   migration 100_replicas failed: relation "instances" does not exist
  #
  # The first fix here was `sort -t_ -k1,1n`, and it was a SILENT NO-OP: the
  # separator between the number and the name is a DOT -- 100_replicas.up.sql -- not
  # an underscore, so -t_ never split the field and -n applied to a field containing
  # the whole path. Verified: `sort -V` puts 10_tag_categories in the tenth slot,
  # where the other two do not.
  mapfile -t MIGRATIONS < <(ls internal/database/migrations/postgres/*.up.sql | sort -V)
  total=${#MIGRATIONS[@]}
  for f in "${MIGRATIONS[@]}"; do
    n=$(basename "$f" .up.sql)
    if psql -h 127.0.0.1 -p 5436 -U postgres -d "$FRESH" -v ON_ERROR_STOP=1 -q -f "$f" >/tmp/mig.log 2>&1; then
      applied=$((applied+1))
    else
      bad "migration $n failed: $(grep -m1 ERROR /tmp/mig.log)"
      break
    fi
  done
  if [ $applied -eq $total ]; then
    ok "all $total migrations applied from empty into a fresh database"
  else
    bad "only $applied of $total migrations applied"
  fi
  # sqlc must still be consistent after a clean apply.
  go run github.com/sqlc-dev/sqlc/cmd/sqlc generate >/dev/null 2>&1 && ok "sqlc generate after clean apply" || bad "sqlc generate failed"
  psql -h 127.0.0.1 -p 5436 -U postgres -d postgres -tAc "DROP DATABASE $FRESH" >/dev/null 2>&1
else
  bad "could not create the fresh database"
  echo "        $(cat /tmp/cd.log 2>/dev/null | head -2)"
  echo "        (this is a real failure, not a skip: 'migrations apply from empty'" \
  echo "         is the one definition-of-done item that cannot be checked any other way)"
fi

echo
echo "================================================"
if [ $FAILED -eq 0 ]; then
  echo "  GATE PASSED -- every mechanical DoD item holds"
else
  echo "  GATE FAILED -- $FAILED item(s)"
fi
echo "================================================"
exit $FAILED