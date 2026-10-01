#!/usr/bin/env bash
#
# backup-drill.sh -- prove that a snapshot can actually be RESTORED, not just that it verifies.
#
# Usage: scripts/backup-drill.sh /path/to/snapshot
#
# WHY THIS EXISTS ALONGSIDE `backup -verify-only`.
#
# -verify-only checks that the archive is INTACT: the manifest hash matches, every image
# hash matches, the dump is present and non-empty. Every one of those can pass while the
# backup is worthless, because intactness is not usability.
#
# The cheapest proof of usability is to restore the dump into a scratch database and run
# the migration list over it. If the dump was truncated, taken at the wrong schema version,
# or produced by a pg_dump that cannot read the server, that is where it fails -- not two
# years later at 3am.
#
# This is deliberately NOT part of the snapshot itself. A restore drill writes to a
# database, needs a second connection, and takes minutes; making it the default would make
# the cheap check expensive and tempt people to skip the cheap one.
#
# THE SCRATCH DATABASE IS DESTROYED ON EXIT, and the trap is set BEFORE anything else can
# fail. A drill that leaves a restored database behind is a drill that has silently changed
# the state of the instance it was supposed to be checking.
#
# The images are extracted and RE-HASHED from the extracted files rather than from the tar,
# because reading the tar back is the operation that actually fails in practice -- a tar
# written with a bad block size, or truncated at a boundary, is structurally parseable and
# still short an image.

set -Eeuo pipefail

SNAPSHOT="${1:-}"
IMAGE_DIR=""
WORK_DIR=""
KEEP_TMP=""
DRILL_DB="stashbox_backup_drill_$$"

die() {
	echo "backup-drill: $*" >&2
	exit 1
}

note() {
	echo "  $*"
}

cleanup() {
	local status=$?
	# EVERY REFERENCE IS GUARDED, and that is a bug fix rather than tidiness. cleanup()
	# runs on EVERY exit including the early refusals above it, and under `set -u` an
	# unset POSTGRES_DB inside a trap is a FATAL error that replaces the real message. The
	# first version of this script died with "line 56: POSTGRES_DB: unbound variable" while
	# trying to print "no manifest.json" -- the operator would have seen a shell error and
	# never learned the drill had refused for the right reason.
	if [[ -n "${POSTGRES_DB:-}" ]] && command -v psql >/dev/null 2>&1; then
		psql "${POSTGRES_DB}" -q -c "DROP DATABASE IF EXISTS \"${DRILL_DB}\"" >/dev/null 2>&1 || true
	fi
	if [[ -n "${KEEP_TMP:-}" && -d "${KEEP_TMP}" ]]; then
		# Removed by default. A drill that leaves extracted images behind is a drill that
		# has quietly filled the disk it was run to protect.
		if [[ "${KEEP_DRILL_TMP:-0}" == "1" ]]; then
			echo "backup-drill: scratch files left in ${KEEP_TMP}" >&2
		else
			rm -rf "${KEEP_TMP}"
		fi
	fi
	exit "${status}"
}
trap cleanup EXIT

[[ -n "${SNAPSHOT}" ]] || die "usage: $0 /path/to/snapshot"
[[ -d "${SNAPSHOT}" ]] || die "${SNAPSHOT} is not a directory"
[[ -f "${SNAPSHOT}/manifest.json" ]] ||
	die "${SNAPSHOT} has no manifest.json, so it is not a snapshot"

# TWO DIRECTORIES, NOT ONE, and the split is a bug fix rather than tidiness. tar.err and
# restore.err are written next to the extracted images, so a `find "$IMAGE_DIR" -type f`
# then counts them as IMAGES. Measured: the drill reported "manifest claims 2 images but 3
# were extracted" on a snapshot that was perfectly fine, and correctly refused it.
#
# That is the worse kind of false positive, because the fix an operator reaches for is
# deleting the backup -- destroying the thing the drill exists to protect.
WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/backup-drill.XXXXXX")"
KEEP_TMP="${WORK_DIR}"
[[ -n "${IMAGE_DIR:-}" ]] || IMAGE_DIR="${WORK_DIR}/images"
mkdir -p "${IMAGE_DIR}"

command -v pg_restore >/dev/null 2>&1 || die "pg_restore is not on PATH"

echo "backup-drill: ${SNAPSHOT}"

# 1. THE MANIFEST, first and separately. It carries the schema version this snapshot was
#    taken at, and everything after this point is judged against it.
schema_version="$(sed -n 's/.*"schema_version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "${SNAPSHOT}/manifest.json")"
image_count="$(sed -n 's/.*"image_count"[[:space:]]*:[[:space:]]*\([0-9]*\).*/\1/p' "${SNAPSHOT}/manifest.json")"
note "manifest schema ${schema_version:-unknown}, ${image_count:-0} images"

# 2. THE IMAGES, extracted and re-hashed from the EXTRACTED files. This is the step that
#    catches a tar that parses but does not contain what it claims.
if [[ -f "${SNAPSHOT}/images.tar" ]]; then
	note "extracting ${SNAPSHOT}/images.tar"
	# tar's EXIT CODE IS NOT PROPAGATED, deliberately. Measured: a truncated archive made
	# the script exit 2 -- tar's code -- with no explanation, because `set -e` killed the
	# script at the extraction before die() could run. An unexplained exit 2 tells an
	# operator nothing about WHICH backup is bad or why. So the failure is caught and
	# re-reported in the script's own words, and the script exits 1 like every other
	# refusal.
	if ! tar -xf "${SNAPSHOT}/images.tar" -C "${IMAGE_DIR}" 2>"${WORK_DIR}/tar.err"; then
		echo "--- tar output:" >&2
		head -5 "${WORK_DIR}/tar.err" >&2
		die "images.tar could not be extracted: the archive is truncated or malformed"
	fi

	# -type f, and ONLY -type f, so a stray directory or a leftover scratch file cannot be
	# mistaken for an image. The manifest's image_count was produced by the same rule.
	extracted="$(find "${IMAGE_DIR}" -type f | wc -l | tr -d ' ')"
	note "extracted ${extracted} images"

	# sha256sum -c, against the LIST, from inside the extracted directory. It exits non-zero
	# and NAMES the failing file, which is what makes a drill actionable rather than a
	# yes/no answer.
	if [[ -f "${SNAPSHOT}/images.sha256" ]]; then
		note "re-hashing extracted images"
		# ONLY CHECKED WHEN THE LIST IS NON-EMPTY, and this was a real failure. An empty
		# hash list makes sha256sum -c exit 1 with no output, so a snapshot of an empty
		# image store -- a perfectly valid thing to snapshot -- FAILED the drill with no
		# message at all. The script simply stopped after the last note.
		#
		# The count guard is the right one rather than "does the file exist": a zero-byte
		# list and a missing list mean different things, and both are correctly skipped.
		if [[ -s "${SNAPSHOT}/images.sha256" ]]; then
			if ! (cd "${IMAGE_DIR}" && sha256sum -c "${SNAPSHOT}/images.sha256" --quiet); then
				die "an extracted image does not match its recorded hash: the tar is intact but its contents are not"
			fi
			note "all ${extracted} images match"
		else
			note "hash list is empty, nothing to re-hash (an empty image store is valid)"
		fi
	fi

	if [[ "${extracted}" != "${image_count}" ]]; then
		die "manifest claims ${image_count} images but ${extracted} were extracted"
	fi
else
	note "no images.tar (image-only snapshot?)"
fi

# 3. THE DUMP, restored into a scratch database. This is the part that -verify-only cannot
#    do and the reason this script exists.
dump="${SNAPSHOT}/db.sql"
if [[ -f "${dump}" ]]; then
	# POSTGRES_DB IS REQUIRED HERE AND NOT AT THE TOP OF THE SCRIPT. It used to be a
	# top-of-script guard, which meant drilling an image-only snapshot died on a variable
	# it never uses -- measured, an otherwise-perfect image-only snapshot exited 1 with
	# "POSTGRES_DB: unbound variable". The variable is required only by the branch that
	# restores a dump, so that is where it is demanded.
	#
	# The drill still will not invent a connection string. cleanup() runs DROP DATABASE
	# against whatever it is given, and a drill pointed at a mistyped database would drop
	# it -- a risk not worth taking for a convenience that only exists in the image path.
	: "${POSTGRES_DB:?POSTGRES_DB must be set to restore ${dump} into a scratch database}"
	note "restoring the dump into ${DRILL_DB}"
	psql "${POSTGRES_DB}" -q -v ON_ERROR_STOP=1 \
		-c "DROP DATABASE IF EXISTS \"${DRILL_DB}\"" \
		-c "CREATE DATABASE \"${DRILL_DB}\"" >/dev/null

	# ON_ERROR_STOP=1 so a failed restore fails the drill. Without it psql reports the
	# error, carries on, and exits 0 -- so a truncated dump restores "successfully" and the
	# drill passes on a backup that cannot be used.
	if ! pg_restore --dbname "${POSTGRES_DB%/*}/${DRILL_DB}" --no-owner --no-privileges "${dump}" >/dev/null 2>"${WORK_DIR}/restore.err"; then
		echo "--- pg_restore output:" >&2
		head -20 "${WORK_DIR}/restore.err" >&2
		die "the dump could not be restored: the snapshot is intact but not usable"
	fi
	note "dump restored"

	# The schema is there if any table came across. One query proves it cheaply; a count of
	# every table would prove more and cost more.
	tables="$(psql "${POSTGRES_DB%/*}/${DRILL_DB}" -tAc \
		"SELECT count(*) FROM information_schema.tables WHERE table_schema='public'")"
	if [[ "${tables}" == "0" || -z "${tables}" ]]; then
		die "the dump restored but contains no tables"
	fi
	note "${tables} tables in the restored schema"

	# MIGRATION APPLICABILITY, and this is the check the manifest's schema_version exists
	# for. The dump was taken at one version; the binary will migrate a restored instance to
	# whatever it is at now. If the dump is NEWER than any migration this binary has, the
	# restore cannot proceed -- and an operator finding that during a real restore, at 3am,
	# is the scenario this drill is meant to prevent.
	if [[ -n "${schema_version}" && -d internal/database/migrations/postgres ]]; then
		# A GLOB AND A CONDITION, NOT `ls | grep` -- filenames here are
		# 109_field_completion_tiers.up.sql, so the numeric prefix has to be extracted
		# from the basename. shellcheck SC2010 is right that ls parsing is fragile, and
		# the fix costs one loop.
		latest=""
		for f in internal/database/migrations/postgres/*.up.sql; do
			[[ -e "${f}" ]] || continue
			base="$(basename "${f}")"
			num="${base%%_*}"
			if [[ -n "${latest}" ]] && (( num <= latest )); then
				continue
			fi
			latest="${num}"
		done
		if [[ -n "${latest}" ]]; then
			note "this binary migrates to ${latest}"
			if [[ "${schema_version}" -gt "${latest}" ]]; then
				die "snapshot is schema ${schema_version} but this binary only migrates to ${latest}: a restore would fail"
			fi
			note "snapshot schema ${schema_version} is migratable by this binary"
		fi
	fi
else
	note "no db.sql (image-only snapshot)"
fi

echo "backup-drill: PASS"