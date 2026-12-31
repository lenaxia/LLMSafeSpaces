#!/usr/bin/env bash
#
# spec/tla/run-tlc-lane.sh — the TLC model-checking lane.
#
# Runs EVERY MC_*.cfg in spec/tla/ against its module with a pinned tla2tools
# build, and enforces the state-space bounds in spec/tla/models.tsv. Exit 1 on
# any failure; every failure mode is loud:
#
#   1. TLC nonzero exit           — invariant/property violation (12), config
#                                   error (151), wall-clock guard (124), crash
#   2. no clean-completion line   — TLC reported any Error; exit codes are
#                                   belt, output parsing is braces (TLC 1.8.0
#                                   exits 0 on some config errors, so the lane
#                                   parses the summary line, never trusts rc alone)
#   3. distinct-state drift       — a model's state space changed: the run's
#                                   distinct count must equal models.tsv's
#                                   `distinct` column (docs-current: update the
#                                   TSV + README table in the same PR)
#   4. state-space bound exceeded — distinct > max_distinct: the model outgrew
#                                   its documented bound
#   5. silent mass-pruning        — the CONSTRAINT pruned more candidates than
#                                   max_prunes allows: the bound is masking the
#                                   space (silently incomplete exploration),
#                                   not bounding it
#   6. unbounded model            — an MC_*.cfg with no CONSTRAINT line, a
#                                   model missing from models.tsv, or a stale
#                                   row for a deleted model: every MC_*.cfg
#                                   must bound its state space, no exceptions
#   7. counterexample regression  — every NEG_*.cfg (negatives.tsv) is an
#                                   EXPECTED violation: it must FAIL, with TLC
#                                   rc 12/13 and exactly one violation line
#                                   naming the property its row pins. A NEG
#                                   config that passes, fails on another
#                                   property, or errors out reddens the lane
#                                   (a removed defense must stay visibly unsafe)
#
# Local run (same lane CI runs):  make tla   — or —  spec/tla/run-tlc-lane.sh
#
# Environment overrides (all optional):
#   TLA2TOOLS_VERSION      checker version label       (default v1.8.0)
#   TLA2TOOLS_SHA256       the jar's pinned sha256     (see below)
#   TLA2TOOLS_JAR          checker jar path            (default: the vendored
#                                                       spec/tla/vendor/tla2tools-v1.8.0.jar)
#   TLA_OUT_DIR            output dir for logs/scratch (default spec/tla/out)
#   TLA_MODEL_TIMEOUT_SECS DEFAULT per-config wall-clock guard (default 600);
#                          a config with a spec/tla/timeouts.tsv row runs
#                          under that row's budget instead
#   TLA_WORKERS            TLC worker threads for MC_*.cfg runs (default
#                          auto = one per core). NEG_*.cfg runs always use 1
#                          worker (see README "Per-model budgets and workers")
#   TLA_JAVA_OPTS          JVM options                 (default -Xmx4g -XX:+UseParallelGC)

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

TLA2TOOLS_VERSION="${TLA2TOOLS_VERSION:-v1.8.0}"
# The checker is VENDORED (spec/tla/vendor/, MIT, see README "The checker
# jar"), not downloaded. The upstream v1.8.0 GitHub release is NOT immutable
# (release API: "immutable": false): its tla2tools.jar was replaced from 2026-12-24
# and after (b6cd3c35… -> 660e7b33…, final release 2026-12-27) every run died
# at the pin. A committed jar cannot be re-published under us; the sha256
# check below still guards it (and any TLA2TOOLS_JAR override) before use.
# There is deliberately NO network fallback: a missing or mismatched jar is a
# lane error, never a silent re-fetch of a mutable asset.
TLA2TOOLS_SHA256="${TLA2TOOLS_SHA256:-660e7b331afbf57249801377f8352d12d953c838bf94e1dedd6b4c42bc6766c8}"
JAR_PATH="${TLA2TOOLS_JAR:-${SCRIPT_DIR}/vendor/tla2tools-${TLA2TOOLS_VERSION}.jar}"
# Everything downstream runs TLC with the scratch dir as cwd (TLC resolves
# -config <name>.cfg and the module files against its cwd), so the dirs the
# lane passes by path must be absolute.
OUT_DIR="$(mkdir -p "${TLA_OUT_DIR:-${SCRIPT_DIR}/out}" && cd "${TLA_OUT_DIR:-${SCRIPT_DIR}/out}" && pwd)"
MODEL_TIMEOUT_SECS="${TLA_MODEL_TIMEOUT_SECS:-600}"
WORKERS="${TLA_WORKERS:-auto}"
JAVA_OPTS="${TLA_JAVA_OPTS:--Xmx4g -XX:+UseParallelGC}"
BOUNDS_TSV="${SCRIPT_DIR}/models.tsv"
NEGATIVES_TSV="${SCRIPT_DIR}/negatives.tsv"
TIMEOUTS_TSV="${SCRIPT_DIR}/timeouts.tsv"

FAILURES=0

die() { echo "LANE ERROR: $*" >&2; exit 1; }

jar_ok() {
	local jar="$1"
	[ -f "$jar" ] && echo "${TLA2TOOLS_SHA256}  ${jar}" | sha256sum --check --status >/dev/null 2>&1
}

verify_jar() {
	[ -f "$JAR_PATH" ] || die "tla2tools.jar not found at ${JAR_PATH} — the checker is vendored in spec/tla/vendor/ (see spec/tla/README.md); the lane never downloads it"
	jar_ok "$JAR_PATH" || die "tla2tools.jar at ${JAR_PATH} failed its sha256 pin (${TLA2TOOLS_SHA256}) — refusing to run an unpinned checker"
	echo "[jar] ${JAR_PATH} sha256 verified (${TLA2TOOLS_VERSION}, ${TLA2TOOLS_SHA256})"
}

# module_of <model> [<module column>] — the TLC module a config runs against:
# the optional models.tsv `module` column, else the MC_<Model> convention.
# Several configs may check one module (ImageBuildLifecycle: Poll/Push shapes,
# safety/liveness runs), so the column names it explicitly.
module_of() {
	if [ -n "${2:-}" ]; then echo "$2"; else echo "${1#MC_}"; fi
}

# timeout_rows — timeouts.tsv without comments/blank lines (empty when the
# file is absent: every config then runs under the default budget).
timeout_rows() {
	[ -f "$TIMEOUTS_TSV" ] || return 0
	grep -vE '^(#|$)' "$TIMEOUTS_TSV" || true
}

# budget_of <config> — the config's wall-clock budget in seconds: its
# timeouts.tsv row, else the default (TLA_MODEL_TIMEOUT_SECS, 600).
budget_of() {
	local secs
	secs="$(timeout_rows | awk -v c="$1" '$1 == c { print $2; exit }')"
	echo "${secs:-$MODEL_TIMEOUT_SECS}"
}

# The budget map is validated like the bounds tables: a malformed budget
# would make `timeout` reject its argument (rc 125) and fail the model with
# an opaque message, and a row for a deleted or misspelled config would be a
# budget silently applying to nothing (the model it meant runs at the default
# and times out instead).
check_timeouts() {
	case "$MODEL_TIMEOUT_SECS" in
	''|*[!0-9]*|0) die "TLA_MODEL_TIMEOUT_SECS must be a positive integer (seconds), got '${MODEL_TIMEOUT_SECS}'" ;;
	esac
	case "$WORKERS" in
	auto) ;;
	''|*[!0-9]*|0) die "TLA_WORKERS must be 'auto' or a positive integer, got '${WORKERS}'" ;;
	esac
	local cfg secs extra n=0
	while read -r cfg secs extra; do
		[ -n "$cfg" ] || continue
		n=$((n + 1))
		[ -n "${secs:-}" ] && [ -z "${extra:-}" ] || die "timeouts.tsv row '${cfg}': expected exactly 2 columns (config timeout_secs)"
		case "$cfg" in MC_*|NEG_*) ;; *) die "timeouts.tsv row '${cfg}': budgets apply to MC_*.cfg / NEG_*.cfg configs" ;; esac
		[ -f "${SCRIPT_DIR}/${cfg}.cfg" ] || die "timeouts.tsv row '${cfg}' has no ${cfg}.cfg — remove the stale row"
		case "$secs" in
		''|*[!0-9]*|0) die "timeouts.tsv row '${cfg}': timeout_secs must be a positive integer, got '${secs}'" ;;
		esac
		[ "$(timeout_rows | awk -v c="$cfg" '$1 == c' | wc -l)" -eq 1 ] || die "timeouts.tsv: duplicate rows for '${cfg}'"
	done < <(timeout_rows)
	echo "[set] ${n} per-config budget(s) in timeouts.tsv (default ${MODEL_TIMEOUT_SECS} s); TLC workers: ${WORKERS} (MC_*), 1 (NEG_*)"
}

# run_model <model> <expected_distinct> <max_distinct> <max_prunes> [<module>]
run_model() {
	local model="$1" expected="$2" max_distinct="$3" max_prunes="$4"
	local module
	module="$(module_of "$model" "${5:-}")"
	local scratch="${OUT_DIR}/${model}.run"
	local out="${OUT_DIR}/${model}.tlc.log"
	local cfg="${SCRIPT_DIR}/${model}.cfg"
	local rc=0 summary distinct fires evals prunes problems=""
	local budget
	budget="$(budget_of "$model")"

	rm -rf "$scratch" "$out"
	mkdir -p "${scratch}/states"
	cp "${SCRIPT_DIR}"/*.tla "$cfg" "$scratch/"

	echo "--- ${model}: TLC ${TLA2TOOLS_VERSION}, bound ${max_distinct} distinct (expected ${expected}), prune allowance ${max_prunes}, budget ${budget} s, workers ${WORKERS}"

	# cwd = the scratch dir: TLC resolves -config <name>.cfg and the module
	# files against its cwd, so the run must happen where the copies live.
	# rc capture: `if ! cmd; then rc=$?` captures the NEGATED status (always
	# 0 inside the then-branch) — the failure rc would be lost and a nonzero
	# exit after a clean summary line would pass the lane. `|| rc=$?` keeps
	# the real status (and is -e-safe).
	# Workers: distinct/generated counts are properties of the explored graph,
	# not of the schedule, so the exact drift and bound checks hold under any
	# worker count. The constraint's coverage counters (fires:evals) can move
	# by a few hundredths of a percent under N workers, well inside the prune
	# allowance's headroom (README "Per-model budgets and workers" records
	# the 1-vs-N verification).
	rc=0
	(cd "$scratch" && timeout "$budget" java $JAVA_OPTS -cp "$JAR_PATH" tlc2.TLC \
		-nowarning -coverage 1 -workers "$WORKERS" -metadir "states" \
		-config "${model}.cfg" "$module") >"$out" 2>&1 || rc=$?

	# 1+2: the checker must exit clean AND say so. Parse the output; never
	# trust the exit code alone (TLC exits 0 on some config errors).
	summary="$(grep -E '^[0-9,]+ states generated, [0-9,]+ distinct states found' "$out" | tail -1 || true)"
	if [ "$rc" -ne 0 ]; then
		problems+="
    TLC exited rc=${rc} (12 = invariant/property violation, 151 = config error, 124 = wall-clock guard)"
		if [ "$rc" -eq 124 ]; then
			problems+="
    WALL-CLOCK BUDGET EXCEEDED: ${model} ran past its ${budget} s budget — raise its timeouts.tsv row (and the workflow's timeout-minutes) deliberately, or trim the model"
		fi
		problems+="
    last lines:
$(tail -5 "$out" | sed 's/^/      /')"
	fi
	if ! grep -q "No error has been found." "$out"; then
		problems+="
    TLC did not report 'Model checking completed. No error has been found.' — the run has errors"
	fi
	if [ -z "$summary" ]; then
		problems+="
    could not parse a TLC summary line — output kept at ${out}"
	fi

	# 3+4: the state-space bounds.
	if [ -n "$summary" ]; then
		distinct="$(sed -E 's/^[0-9,]+ states generated, ([0-9,]+) distinct states found.*/\1/' <<<"$summary" | tr -d ',')"
		if [ "$distinct" -ne "$expected" ]; then
			problems+="
    state count drifted: run found ${distinct} distinct states, models.tsv documents ${expected} — update models.tsv AND the README table in the same PR"
		fi
		if [ "$distinct" -gt "$max_distinct" ]; then
			problems+="
    STATE-SPACE BOUND EXCEEDED: ${distinct} distinct states > bound ${max_distinct} — the model outgrew its documented bound"
		fi
		echo "    ${summary}"
	else
		distinct=""
	fi

	# 5: silent mass-pruning. The CONSTRAINT's coverage line "fires:evals"
	# counts how many candidate states the constraint admitted vs evaluated;
	# pruned = evals - fires. Over the allowance, the bound masks the space.
	if ! grep -qE '^[[:space:]]*CONSTRAINT' "$cfg"; then
		problems+="
    ${model}.cfg declares no CONSTRAINT — the state space is unbounded; every MC_*.cfg must bound it"
	fi
	local cov
	cov="$(grep -E 'StateConstraint.*>: *[0-9]+:[0-9]+' "$out" | tail -1 || true)"
	if [ -n "$cov" ]; then
		read -r fires evals <<<"$(sed -E 's/.*>: *([0-9]+):([0-9]+).*/\1 \2/' <<<"$cov")"
		prunes=$((evals - fires))
		echo "    constraint coverage: admitted ${fires} / evaluated ${evals} candidates (pruned ${prunes}, allowance ${max_prunes})"
		if [ "$prunes" -gt "$max_prunes" ]; then
			problems+="
    silent mass-pruning: the CONSTRAINT pruned ${prunes} candidates > allowance ${max_prunes} — the bound is masking the state space, exploration is silently incomplete"
		fi
	elif grep -qE '^[[:space:]]*CONSTRAINT' "$cfg"; then
		problems+="
    no StateConstraint coverage line although ${model}.cfg declares a CONSTRAINT — cannot verify the prune bound (broken -coverage output?)"
	fi

	if [ -n "$problems" ]; then
		echo "    FAIL:${problems}"
		FAILURES=$((FAILURES + 1))
		return 1
	fi

	echo "    PASS (${distinct} distinct states, within bounds)"
	rm -rf "$scratch"
	return 0
}

# Cross-check: every MC_*.cfg must have a bounds row; every row must have a
# live MC_*.cfg; every row's numeric columns must be integers. A new model
# without a row fails; a stale row fails; a MALFORMED number fails — [ "100"
# -gt "40O0" ] errors (rc 2) and the `if` silently skips the check, i.e. a
# malformed TSV row would disable the bounds enforcement for that model
# while the lane printed PASS. The bounds are load-bearing; their inputs
# must be loud, never skipped.
check_model_set() {
	local model distinct max_distinct max_prunes module extra col
	while read -r model distinct max_distinct max_prunes module extra; do
		[ -n "$model" ] || continue
		[ -z "${extra:-}" ] || die "models.tsv row '${model}': too many columns (model distinct max_distinct max_prunes [module])"
		[ -f "${SCRIPT_DIR}/${model}.cfg" ] || die "models.tsv row '${model}' has no ${model}.cfg — remove the stale row"
		module="$(module_of "$model" "${module:-}")"
		[ -f "${SCRIPT_DIR}/${module}.tla" ] || die "models.tsv row '${model}' has no matching module ${module}.tla (MC_<Model>.cfg ↔ <Model>.tla, or the row's module column)"
		for col in "$distinct" "$max_distinct" "$max_prunes"; do
			case "$col" in
			''|*[!0-9]*) die "models.tsv row '${model}': columns must be non-negative integers, got '${col}' — a malformed value would silently disable the drift/bound/prune checks" ;;
			esac
		done
	done < <(grep -vE '^(#|$)' "$BOUNDS_TSV")

	local cfg base
	for cfg in "${SCRIPT_DIR}"/MC_*.cfg; do
		base="$(basename "$cfg" .cfg)"
		if ! grep -vE '^(#|$)' "$BOUNDS_TSV" | awk -v b="$base" '$1 == b { found=1 } END { exit !found }'; then
			die "${base}.cfg has no models.tsv row — add one (its clean-run distinct count) before the lane can check it"
		fi
	done
	echo "[set] $(grep -cvE '^(#|$)' "$BOUNDS_TSV") model(s) in models.tsv, $(find "$SCRIPT_DIR" -maxdepth 1 -name 'MC_*.cfg' | wc -l) MC_*.cfg file(s) — matched"
	check_negative_set
	check_timeouts
}

# negative_rows — negatives.tsv without comments/blank lines (empty when the
# file is absent: a tree with no NEG_*.cfg needs no table).
negative_rows() {
	[ -f "$NEGATIVES_TSV" ] || return 0
	grep -vE '^(#|$)' "$NEGATIVES_TSV" || true
}

# The counterexample-regression set is closed the same way as models.tsv:
# every NEG_*.cfg has a negatives.tsv row; every row has a live NEG_*.cfg, a
# module, a CONSTRAINT, and its cfg actually checks the pinned property (a
# row pinning a property the cfg never lists could only "fail" by accident).
check_negative_set() {
	local cfg base neg module property extra n=0
	while read -r neg module property extra; do
		[ -n "$neg" ] || continue
		n=$((n + 1))
		[ -n "${property:-}" ] && [ -z "${extra:-}" ] || die "negatives.tsv row '${neg}': expected exactly 3 columns (config module violated_property)"
		case "$neg" in NEG_*) ;; *) die "negatives.tsv row '${neg}': expected-violation configs are named NEG_*.cfg" ;; esac
		[ -f "${SCRIPT_DIR}/${neg}.cfg" ] || die "negatives.tsv row '${neg}' has no ${neg}.cfg — remove the stale row"
		[ -f "${SCRIPT_DIR}/${module}.tla" ] || die "negatives.tsv row '${neg}' has no module ${module}.tla"
		grep -qE '^[[:space:]]*CONSTRAINT' "${SCRIPT_DIR}/${neg}.cfg" \
			|| die "${neg}.cfg declares no CONSTRAINT — a counterexample config must be bounded too (if it ever stops failing it must still terminate)"
		grep -qE "^[[:space:]]*${property}[[:space:]]*\$" "${SCRIPT_DIR}/${neg}.cfg" \
			|| die "negatives.tsv row '${neg}' pins ${property}, but ${neg}.cfg does not check it (list it under INVARIANT or PROPERTIES)"
	done < <(negative_rows)

	for cfg in "${SCRIPT_DIR}"/NEG_*.cfg; do
		[ -e "$cfg" ] || continue
		base="$(basename "$cfg" .cfg)"
		if ! negative_rows | awk -v b="$base" '$1 == b { found=1 } END { exit !found }'; then
			die "${base}.cfg has no negatives.tsv row — pin the property it must violate"
		fi
	done
	echo "[set] ${n} counterexample regression(s) in negatives.tsv — matched"
}

# run_negative <config> <module> <property> — an EXPECTED violation. Passes
# only if TLC exits with a violation code (12 safety / 13 liveness or action
# property) and reports exactly one violation, of the pinned property.
run_negative() {
	local neg="$1" module="$2" property="$3"
	local scratch="${OUT_DIR}/${neg}.run"
	local out="${OUT_DIR}/${neg}.tlc.log"
	local rc=0 violations problems=""
	local budget
	budget="$(budget_of "$neg")"

	rm -rf "$scratch" "$out"
	mkdir -p "${scratch}/states"
	cp "${SCRIPT_DIR}"/*.tla "${SCRIPT_DIR}/${neg}.cfg" "$scratch/"

	echo "--- ${neg}: TLC ${TLA2TOOLS_VERSION}, module ${module}, MUST violate ${property}, budget ${budget} s, 1 worker"
	# One worker, always: TLC stops at the FIRST violation it finds, and a NEG
	# config checks several properties. With N workers which violating state
	# is reached first is a race, so the "exactly the pinned property" check
	# could flip between runs. A single worker's BFS order is deterministic.
	(cd "$scratch" && timeout "$budget" java $JAVA_OPTS -cp "$JAR_PATH" tlc2.TLC \
		-nowarning -workers 1 -metadir "states" \
		-config "${neg}.cfg" "$module") >"$out" 2>&1 || rc=$?

	violations="$(grep -E '^Error: (Invariant|Action property|Temporal property) [A-Za-z0-9_]+ (is|was) violated' "$out" || true)"
	if grep -q "No error has been found." "$out"; then
		problems+="
    COUNTEREXAMPLE REGRESSION LOST: ${neg} no longer violates ${property} — TLC found no error. The defense this config removes is no longer load-bearing in the model, or the model changed under it; fix the model or retire the row deliberately"
	fi
	case "$rc" in
	12|13) ;;
	*) problems+="
    TLC exited rc=${rc}; an expected violation exits 12 (safety) or 13 (liveness/action property) — 0 = no violation, 124 = wall-clock guard, 151 = config error
    last lines:
$(tail -5 "$out" | sed 's/^/      /')" ;;
	esac
	if [ -z "$violations" ]; then
		problems+="
    no violation line in the TLC output — ${neg} must fail with ${property}"
	elif [ "$(wc -l <<<"$violations")" -ne 1 ] || ! grep -qE " ${property} (is|was) violated" <<<"$violations"; then
		problems+="
    wrong violation: ${neg} must fail with exactly ${property}, TLC reported:
$(sed 's/^/      /' <<<"$violations")"
	fi

	if [ -n "$problems" ]; then
		echo "    FAIL:${problems}"
		FAILURES=$((FAILURES + 1))
		return 1
	fi
	echo "    ${violations}"
	echo "    PASS (expected violation of ${property})"
	rm -rf "$scratch"
	return 0
}

main() {
	local start
	start="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
	mkdir -p "$OUT_DIR"
	echo "TLC model-checking lane — start ${start}"

	check_model_set
	verify_jar

	# Walk the bounds table; run every model. A missing live cfg dies inside
	# check_model_set, so the read here is safe.
	local model expected max_distinct max_prunes module
	while read -r model expected max_distinct max_prunes module; do
		[ -n "$model" ] || continue
		run_model "$model" "$expected" "$max_distinct" "$max_prunes" "${module:-}" || true
	done < <(grep -vE '^(#|$)' "$BOUNDS_TSV")

	# Counterexample regressions: each NEG_*.cfg must keep failing, with
	# exactly the property it pins (negatives.tsv).
	local neg property
	while read -r neg module property; do
		[ -n "$neg" ] || continue
		run_negative "$neg" "$module" "$property" || true
	done < <(negative_rows)

	local end
	end="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
	echo
	echo "TLC model-checking lane — end ${end}"
	if [ "$FAILURES" -gt 0 ]; then
		echo "LANE FAILURE: ${FAILURES} model(s) failed — see ${OUT_DIR}/ for the full TLC logs"
		exit 1
	fi
	echo "LANE PASS: all models clean, state-space bounds verified, every counterexample regression still fails as pinned"
}

main
