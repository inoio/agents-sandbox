#!/usr/bin/env bash
# Validate the CI gate's path classification and the workflow-condition invariants.
#
# Four sites classify the same paths as "not code": `InertPattern` in
# internal/devtool/classify/rules.go (called by ci.yml's `changes` step through
# `devtool classify-changes`), the `paths-ignore` lists in mutation.yml and
# codeql.yml, and the changelog presence rule in ci/check-changelog.sh. GitHub
# cannot compute those lists (a workflow's `paths-ignore` is evaluated before
# any job runs), so each site hardcodes its own copy, and nothing else keeps
# the copies in sync. This checker is that something: it derives the exempt set
# from each site and fails, naming the divergent file, when one drifts from the
# others.
#
# It also enforces the two workflow-condition invariants actionlint does not
# cover: every `github.event_name == '<event>'` / `!= '<event>'` condition names
# an event declared in `on:`, and a declared `on.pull_request.types` repeats the
# pull_request default types (`types:` replaces the default set rather than
# extending it). It checks that every job in every workflow (not only ci.yml)
# carries a `timeout-minutes`, so a job added to a sibling workflow cannot hang
# against the 360-minute default unnoticed.
#
# Finally it pins the release invariants no other gate covers: release branches
# validate in the merge queue (no post-merge release/* push), the `tag-guard`
# job and its place in `release.needs`, and the single main-push writer of the
# GHCR build cache.
#
# Usage: ci/check-ci-guards.sh [ROOT]
#   ROOT defaults to the repository root; the test harness passes a fixture root.
#
# Exit status is non-zero when any divergence is found.

set -euo pipefail

ROOT="${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
CI_YML="$ROOT/.github/workflows/ci.yml"
MUTATION_YML="$ROOT/.github/workflows/mutation.yml"
CODEQL_YML="$ROOT/.github/workflows/codeql.yml"
CHANGELOG_CHECK="$ROOT/ci/check-changelog.sh"
CLASSIFY_RULES="$ROOT/internal/devtool/classify/rules.go"
CLASSIFY_GO="$ROOT/internal/devtool/classify/classify.go"

work_dir="$(mktemp -d "${TMPDIR:-/tmp}/ci-guards.XXXXXX")"
trap 'rm -rf "$work_dir"' EXIT
violations_file="$work_dir/violations"
: >"$violations_file"
# Diagnostics go to stderr and their count to a file: several callers run the
# derivation functions inside `$(...)`, where stdout is captured as the glob set
# and a shell-variable increment would be lost.
report() {
  printf 'ci-guards: %s\n' "$1" >&2
  printf 'v\n' >>"$violations_file"
}

# contains_line LIST LINE: succeed when LIST has LINE as a whole line. Bash
# matching, not `grep -q`: `grep -q` exits at the first match, the producer can
# lose the write race and die of SIGPIPE, and `pipefail` then reports a real
# match as absent — the hazard this checker forbids elsewhere.
contains_line() {
  local line
  while IFS= read -r line; do
    [[ "$line" == "$2" ]] && return 0
  done <<<"$1"
  return 1
}

# contains_trimmed_block_line BLOCK LINE: succeed when BLOCK has LINE as a whole
# line after trimming surrounding whitespace.
contains_trimmed_block_line() {
  local line
  while IFS= read -r line; do
    line="${line#"${line%%[![:space:]]*}"}"
    line="${line%"${line##*[![:space:]]}"}"
    [[ "$line" == "$2" ]] && return 0
  done <<<"$1"
  return 1
}

# has_token BLOCK TOKEN MESSAGE: report MESSAGE when BLOCK lacks TOKEN.
has_token() {
  [[ "$1" == *"$2"* ]] || report "$3"
}

# block_matches BLOCK ERE: succeed when BLOCK has a line matching ERE. Bash
# matching instead of a per-call grep keeps the many small block checks from
# spawning a process each; the regex still matches within one line.
block_matches() {
  local line
  while IFS= read -r line; do
    [[ "$line" =~ $2 ]] && return 0
  done <<<"$1"
  return 1
}

# block_matches_fixed BLOCK STRING: succeed when BLOCK contains STRING.
block_matches_fixed() {
  [[ "$1" == *"$2"* ]]
}

# matching_lines BLOCK ERE: print the lines of BLOCK that match ERE.
matching_lines() {
  local line
  while IFS= read -r line; do
    if [[ "$line" =~ $2 ]]; then
      printf '%s\n' "$line"
    fi
  done <<<"$1"
  return 0
}

# lines_containing BLOCK STRING: print the lines of BLOCK that contain STRING.
lines_containing() {
  local line
  while IFS= read -r line; do
    if [[ "$line" == *"$2"* ]]; then
      printf '%s\n' "$line"
    fi
  done <<<"$1"
  return 0
}

# A producer piped into an early-exit reader is a flake, not an error: the
# reader stops at its last match, the producer loses the write race and dies of
# SIGPIPE, and `pipefail` turns a real result into exit 141.
#
# This is a lexical scan of the tracked shell scripts, not a shell parser. Within
# one pipeline segment — the text after a `|` up to the next one — it reports a
# `head` word or a `grep` with a `q` or `m` short flag, wherever the flag or a
# command prefix (`LC_ALL=C grep -q`) sits. It errs wide on purpose: a false
# positive (`| sed s/head/x/`) costs one marked line, while a narrow pattern
# costs a review round per missed form. Whole-line comments and any line marked
# `# pipe-guard: ok: <reason>` are skipped, and quoting is not modelled: a
# segment assembled from a variable, or one whose reader name never appears in
# the text, can slip past.
refuse_early_exit_reader_pipes() {
  local root list file hits line
  if ! root="$(git -C "$ROOT" rev-parse --show-toplevel 2>/dev/null)"; then
    report "cannot list the tracked shell scripts under $ROOT (is it a git checkout?)"
    return
  fi
  # A file, not a variable: a path list is NUL-delimited, and a shell variable
  # cannot hold a NUL. Without -z git C-quotes a non-ASCII path
  # (`"caf\303\251.sh"`), which the read below cannot open.
  list="$work_dir/scripts"
  if ! git -C "$root" ls-files -z --full-name '*.sh' >"$list"; then
    report "cannot list the tracked shell scripts under $root"
    return
  fi
  while IFS= read -r -d '' file; do
    [[ -n "$file" ]] || continue
    if [[ ! -r "$root/$file" ]]; then
      report "cannot read $file: unreadable"
      continue
    fi
    # Scan in awk: a per-line bash regex over every tracked script is ~50x
    # slower, and this check runs on every fixture and every CI guard run.
    hits="$(awk '
      /^[[:space:]]*#/ { next }
      /pipe-guard: ok/ { next }
      /(^|[^|])\|(([^|]*[^A-Za-z0-9_])?head([^A-Za-z0-9_]|$)|[^|]*grep[^|]*[[:space:]]-[[:alpha:]]*[qm])/ { print NR } # pipe-guard: ok: matches the pattern it forbids
    ' "$root/$file")" || {
      report "cannot read $file: unreadable"
      continue
    }
    while IFS= read -r line; do
      [[ -n "$line" ]] || continue
      report "$file:$line pipes a producer into an early-exit reader (SIGPIPE under pipefail fails the run)"
    done <<<"$hits"
  done <"$list"
}

# The canonical non-code path set, in the `paths-ignore` glob form. Every site
# below must classify exactly these paths; the changelog rule adds one more (a
# *_test.go change needs no fragment), asserted separately.
canonical="$(
  printf '%s\n' \
    'docs/**' \
    '.operator-shared/**' \
    'Formula/**' \
    '.github/ISSUE_TEMPLATE/**' \
    '.agents-sandbox/**' \
    '.agents/**' \
    '.idea/**' \
    'opencode.jsonc' \
    '.coderabbit.yaml' \
    '**.md' \
    '.gitignore' | LC_ALL=C sort
)"

# alternation_parts BODY: print each top-level `|`-separated part of BODY. A
# top-level alternative is one not nested inside a `(...)` group, so the
# `^(a/|b/|...)` body stays a single part.
alternation_parts() {
  local str="$1" part="" c depth=0 i
  for ((i = 0; i < ${#str}; i++)); do
    c="${str:i:1}"
    case "$c" in
      '(') depth=$((depth + 1)) ;;
      ')') depth=$((depth - 1)) ;;
      '|')
        if [[ "$depth" -eq 0 ]]; then
          printf '%s\n' "$part"
          part=""
          continue
        fi
        ;;
    esac
    part+="$c"
  done
  [[ -n "$part" ]] && printf '%s\n' "$part"
}

# dir_prefix_globs BODY: turn an alternation body `a/|b/|...` into `a/**`, `b/**`.
dir_prefix_globs() {
  local part
  while IFS= read -r part; do
    printf '%s**\n' "${part//\\/}"
  done <<<"$(alternation_parts "$1")"
}

# globs_from_paths_ignore FILE: print each `paths-ignore` block's globs, blocks
# separated by a `--block--` line. A file may hold several blocks (codeql.yml
# declares one per trigger); the caller compares each block on its own so a
# drift in either is caught rather than hidden by their union.
globs_from_paths_ignore() {
  awk '
    /^[[:space:]]*paths-ignore:[[:space:]]*$/ {
      if (seen) print "--block--"
      seen = 1
      in_block = 1
      next
    }
    in_block && /^[[:space:]]*-[[:space:]]*.+/ {
      line = $0
      sub(/^[[:space:]]*-[[:space:]]*/, "", line)
      gsub(/'"'"'/, "", line)
      print line
      next
    }
    { in_block = 0 }
  ' "$1"
}

# raw_constant FILE NAME: print the contents of a single-line Go raw-string
# constant `NAME = `...`` from FILE. Fails when the constant is absent or not
# a backtick literal, so a rewritten declaration is caught instead of silently
# decoding an empty pattern.
raw_constant() {
  local file="$1" name="$2" line literal
  if [[ ! -r "$file" ]]; then
    return 1
  fi
  while IFS= read -r line || [[ -n "$line" ]]; do
    if [[ "$line" == *"$name = "* ]]; then
      literal="${line#*\`}"
      if [[ "$literal" == "$line" ]]; then
        return 1
      fi
      literal="${literal%%\`*}"
      printf '%s\n' "$literal"
      return 0
    fi
  done <"$file"
  return 1
}

# contains_trimmed_line FILE LINE: succeed when FILE has LINE as a whole line,
# ignoring surrounding whitespace.
contains_trimmed_line() {
  local file="$1" want="$2" line
  if [[ ! -r "$file" ]]; then
    return 1
  fi
  while IFS= read -r line || [[ -n "$line" ]]; do
    line="${line#"${line%%[![:space:]]*}"}"
    line="${line%"${line##*[![:space:]]}"}"
    [[ "$line" == "$want" ]] && return 0
  done <"$file"
  return 1
}

# globs_from_changes_regex: the exempt set encoded in internal/devtool/classify/
# rules.go's InertPattern raw literal. Every top-level alternative in the regex
# is decoded to a glob (a `^(a/|b/|...)` group to its dir globs, `\.md$` to
# `**.md`, `^\.gitignore$` to `.gitignore`); an alternative this derivation
# cannot model fails loudly rather than being silently dropped, so a site that
# gains an exemption it does not model is caught.
globs_from_changes_regex() {
  local regex alt body
  if ! regex="$(raw_constant "$CLASSIFY_RULES" InertPattern)"; then
    report "internal/devtool/classify/rules.go: InertPattern raw literal not found"
    return
  fi
  while IFS= read -r alt; do
    if [[ "$alt" =~ ^\^\((.+)\)$ ]]; then
      body="${BASH_REMATCH[1]}"
      dir_prefix_globs "$body"
    elif [[ "$alt" == '\.md$' ]]; then
      printf '%s\n' '**.md'
    elif [[ "$alt" == '^\.gitignore$' ]]; then
      printf '%s\n' '.gitignore'
    elif [[ "$alt" == '^\.coderabbit\.yaml$' ]]; then
      printf '%s\n' '.coderabbit.yaml'
    elif [[ "$alt" == '^opencode\.jsonc$' ]]; then
      printf '%s\n' 'opencode.jsonc'
    else
      report "internal/devtool/classify/rules.go: changes gate regex has an unrecognized alternative '$alt'"
    fi
  done <<<"$(alternation_parts "$regex")"
}

# globs_from_changelog_check: the exempt set in ci/check-changelog.sh's presence
# rule's `if` condition (the `&&`-chained `[[ ... ]]` sub-tests), minus its
# *_test.go addition (asserted separately below). The condition is extracted as
# a block, not from a whole-file grep, so an unrelated `.gitignore`/`.md`
# mention elsewhere (the IGNORE list, a comment) cannot spoof an exemption that
# the rule no longer makes. A sub-test must be negated (`! ... =~`) to read as an
# exemption, so reversing one is unrecognized and fails loudly too.
globs_from_changelog_check() {
  local cond line expr
  cond="$(awk '
    /if \[\[ ! "\$line" =~/ { in_if = 1; print; next }
    in_if {
      print
      if (/; then/) exit
      if (!/\\$/) exit
    }
  ' "$CHANGELOG_CHECK")"
  if [[ -z "$cond" ]]; then
    report "check-changelog.sh: presence condition not found"
    return
  fi
  while IFS= read -r line; do
    # Normalize each sub-test line down to its `[[ ... ]]` inner text.
    line="${line#"${line%%[![:space:]]*}"}"
    line="${line#if }"
    line="${line#&& }"
    line="${line%; then}"
    line="${line%\\}"
    line="${line%"${line##*[![:space:]]}"}"
    expr="${line#*\[\[ }"
    expr="${expr%\]\]}"
    expr="${expr#"${expr%%[![:space:]]*}"}"
    expr="${expr%"${expr##*[![:space:]]}"}"
    [[ -n "$expr" ]] || continue
    # Each `=~` sub-test is matched with its leading `!`, so an exemption that
    # was reversed (the `!` dropped, turning "exempt" into "counts as code")
    # fails loudly instead of still reading as an exemption. The `.gitignore`
    # and `.coderabbit.yaml` clauses carry their negation in the `!=` operator
    # itself.
    if [[ "$expr" =~ \!=\ *\"\.gitignore\" ]]; then
      printf '%s\n' '.gitignore'
    elif [[ "$expr" =~ \!=\ *\"\.coderabbit\.yaml\" ]]; then
      printf '%s\n' '.coderabbit.yaml'
    elif [[ "$expr" =~ \!=\ *\"opencode\.jsonc\" ]]; then
      printf '%s\n' 'opencode.jsonc'
    elif [[ "$expr" =~ ^\!.*=\~\ *\^\((.+)\)$ ]]; then
      dir_prefix_globs "${BASH_REMATCH[1]}"
    elif [[ "$expr" =~ ^\!.*=\~\ *\\\.md\$ ]]; then
      printf '%s\n' '**.md'
    elif [[ "$expr" =~ ^\!.*=\~\ *_test\\\.go\$ ]]; then
      :
    else
      report "check-changelog.sh: presence condition has an unrecognized or un-negated exempt test '$expr'"
    fi
  done <<<"$cond"
}

# --- The exempt-path set must agree across all four sites. ---------------------

# assert_canonical SITE GLOBS: report when a site's set differs from canonical.
assert_canonical() {
  local site="$1" globs="$2"
  if [[ "$globs" == "$canonical" ]]; then
    return
  fi
  report "$site: the non-code path set differs from the canonical set"
  diff <(printf '%s\n' "$canonical") <(printf '%s\n' "$globs") | sed 's/^/    /' >&2 || true
}

# assert_paths_ignore_blocks SITE FILE EXPECTED: assert each `paths-ignore` block
# separately, naming the block when one diverges, and require exactly EXPECTED
# blocks. GitHub cannot compute the lists, so every block is a site that must
# carry the canonical set; a block that disappears entirely is a site lost, not a
# drift the surviving blocks can stand in for.
assert_paths_ignore_blocks() {
  local site="$1" file="$2" expected="$3" block="" line n=0 globs raw
  raw="$(globs_from_paths_ignore "$file")"
  while IFS= read -r line; do
    if [[ "$line" == '--block--' ]]; then
      n=$((n + 1))
      globs="$(printf '%s' "$block" | LC_ALL=C sort -u)"
      assert_canonical "$site block $n" "$globs"
      block=""
    else
      block+="$line"$'\n'
    fi
  done <<<"$raw"
  if [[ -n "$raw" ]]; then
    n=$((n + 1))
    globs="$(printf '%s' "$block" | LC_ALL=C sort -u)"
    assert_canonical "$site block $n" "$globs"
  fi
  [[ "$n" -eq "$expected" ]] \
    || report "$site: expected $expected paths-ignore block(s), found $n"
}

assert_canonical internal/devtool/classify/rules.go "$(globs_from_changes_regex | LC_ALL=C sort -u)"
assert_paths_ignore_blocks mutation.yml "$MUTATION_YML" 1
assert_paths_ignore_blocks codeql.yml "$CODEQL_YML" 1
assert_canonical check-changelog.sh "$(globs_from_changelog_check | LC_ALL=C sort -u)"

docs_pattern="$(raw_constant "$CLASSIFY_RULES" DocsPattern || true)"
if [[ "$docs_pattern" != '^docs/' ]]; then
  report "internal/devtool/classify/rules.go: DocsPattern must be '^docs/' (found '${docs_pattern}')"
fi
if ! contains_trimmed_line "$CLASSIFY_GO" 'if code || docsPattern.MatchString(path) {'; then
  report "internal/devtool/classify/classify.go: exec derivation line 'if code || docsPattern.MatchString(path) {' is missing"
fi
image_pattern="$(raw_constant "$CLASSIFY_RULES" ImagePattern || true)"
if [[ "$image_pattern" != '^(internal/sandbox/image/|internal/agent/|internal/sandbox/guest/|internal/sandbox/mounts/)' ]]; then
  report "internal/devtool/classify/rules.go: ImagePattern must be '^(internal/sandbox/image/|internal/agent/|internal/sandbox/guest/|internal/sandbox/mounts/)' (found '${image_pattern}')"
fi
if ! contains_trimmed_line "$CLASSIFY_GO" 'if imagePattern.MatchString(path) {'; then
  report "internal/devtool/classify/classify.go: image derivation line 'if imagePattern.MatchString(path) {' is missing"
fi

# The changelog rule's extra exemption is easy to drop by accident; keep it.
changelog_content="$(<"$CHANGELOG_CHECK")"
[[ "$changelog_content" == *'_test\.go$'* ]] \
  || report "check-changelog.sh: the *_test.go exemption is missing from the presence rule"

# --- Workflow-condition invariants (the ones actionlint does not cover). -------

declared_events="$(
  awk '
    { sub(/[[:space:]]+#.*$/, "") }
    /^on:[[:space:]]*$/ { in_on = 1; next }
    in_on && /^[^[:space:]]/ { in_on = 0 }
    in_on && /^  [a-z_]+:[[:space:]]*$/ { sub(/^  /, ""); sub(/:.*/, ""); print }
  ' "$CI_YML" | LC_ALL=C sort -u
)"

used_events="$(
  awk '
    {
      line = $0
      quote = sprintf("%c", 39)
      pattern = "github\\.event_name[[:space:]]*[!=]=[[:space:]]*" quote "[a-z_]+" quote
      while (match(line, pattern)) {
        offset = RSTART
        span = RLENGTH
        token = substr(line, offset, span)
        if (match(token, quote "[a-z_]+" quote)) {
          print substr(token, RSTART + 1, RLENGTH - 2)
        }
        line = substr(line, offset + span)
      }
    }
  ' "$CI_YML" | LC_ALL=C sort -u
)"

while IFS= read -r event; do
  [[ -n "$event" ]] || continue
  contains_line "$declared_events" "$event" \
    || report "ci.yml: github.event_name is compared to '$event', which is not declared in on:"
done <<<"$used_events"

# assert_pull_request_types FILE LABEL REQUIRE_LABELED: pin the workflow's
# `on.pull_request.types` list, written in either the flow form
# (`types: [opened, ...]`) or the block form (a `types:` line followed by
# indented `- item` lines). Declaring `types:` replaces the pull_request default
# set, so the defaults must be repeated and `ready_for_review` included (a PR
# opened as draft then marked ready must re-trigger every PR workflow).
assert_pull_request_types() {
  local file="$1" label="$2" require_labeled="$3" types_block
  types_block="$(
    awk '
      { sub(/[[:space:]]+#.*$/, "") }
      /^  pull_request:[[:space:]]*$/ { in_pr = 1; next }
      in_pr && /^  [^[:space:]]/ {
        if (in_types) exit
        in_pr = 0
        next
      }
      in_pr && /types:/ {
        match($0, /types:/)
        types_indent = RSTART - 1
        print
        in_types = 1
        next
      }
      in_types {
        match($0, /[^[:space:]]/)
        if (RSTART - 1 <= types_indent) exit
        if ($0 ~ /^[[:space:]]*-/) print
      }
    ' "$file"
  )"
  if [[ -z "$types_block" ]]; then
    report "$label: on.pull_request declares no types (the default types exclude ready_for_review)"
    return
  fi
  for default_type in opened synchronize reopened; do
    block_matches "$types_block" "(^|[^a-z_])$default_type([^a-z_]|$)" \
      || report "$label: on.pull_request.types omits the default type '$default_type' (declaring types: replaces the default set)"
  done
  block_matches "$types_block" '(^|[^a-z_])ready_for_review([^a-z_]|$)' \
    || report "$label: on.pull_request.types omits 'ready_for_review' (a draft marked ready would never run)"
  if [[ "$require_labeled" == yes ]]; then
    # `labeled` is not a pull_request default, but it is what opts a PR into the
    # label-triggered jobs (integration, podman, msb journeys), so declaring
    # types: must keep it too.
    block_matches "$types_block" '(^|[^a-z_])labeled([^a-z_]|$)' \
      || report "$label: on.pull_request.types omits 'labeled', which opts a PR into a label-triggered job"
  fi
}
assert_pull_request_types "$CI_YML" ci.yml yes
assert_pull_request_types "$MUTATION_YML" mutation.yml no
assert_pull_request_types "$CODEQL_YML" codeql.yml no
assert_pull_request_types "$ROOT/.github/workflows/msb-pr.yml" msb-pr.yml yes

# --- Fast-path and fail-closed workflow invariants. ---------------------------
#
# The `changes` gate emits three outputs, `code`, `harness`, and `image`, all derived from the
# shared `ci/event-base.sh` base and classified by the tested
# `internal/devtool/classify` package through `devtool classify-changes`: the Go jobs gate on `merge_group || code`, as do the
# integration jobs. These invariants tie that shape down. A job that re-inlines
# the merge-base, swallows a failed diff, inlines classification, forgets a
# `needs:`, loses its timeout, drops its job-level `!cancelled()`, or reverts a
# consumer to `== 'true'` silently undoes the optimization or the fail-closed
# behavior. Every message names the job (or the classifier) and the missing
# token.

# job_block JOB: print JOB's block (its `  <job>:` line's body up to the next
# top-level job key). Scoping to the block keeps a job-local assertion honest:
# the `changelog` job legitimately keeps a `git diff ... || true`, and a
# whole-file grep would false-positive on it.
workflow_section_pattern='^jobs:[[:space:]]*$'
job_key_pattern='^  [A-Za-z0-9_-]+:[[:space:]]*$'
non_space_pattern='^[^[:space:]#]'

# cache_ci_jobs writes each ci.yml job block into work_dir once, so the many
# job_block calls below read a file instead of spawning an awk per lookup.
cache_ci_jobs() {
  [[ -f "$work_dir/jobs.ready" ]] && return 0
  awk -v dir="$work_dir" '
    /^jobs:[[:space:]]*$/ { in_jobs = 1; next }
    in_jobs && /^[^[:space:]#]/ { in_jobs = 0 }
    in_jobs && /^  [A-Za-z0-9_-]+:[[:space:]]*$/ {
      if (job != "") {
        path = dir "/job_" job
        printf "%s", content > path
        close(path)
      }
      job = $0
      sub(/^  /, "", job)
      sub(/:.*/, "", job)
      content = ""
      next
    }
    in_jobs && job != "" { content = content $0 "\n" }
    END {
      if (job != "") {
        path = dir "/job_" job
        printf "%s", content > path
        close(path)
      }
    }
  ' "$CI_YML"
  : >"$work_dir/jobs.ready"
}

workflow_job_block() {
  local file="$1" want="$2" line name="" in_jobs=0 in_job=0 content=""
  while IFS= read -r line || [[ -n "$line" ]]; do
    if [[ "$line" =~ $workflow_section_pattern ]]; then
      in_jobs=1
      continue
    fi
    if (( in_jobs )) && [[ "$line" =~ $non_space_pattern ]]; then
      in_jobs=0
    fi
    if (( in_jobs )) && [[ "$line" =~ $job_key_pattern ]]; then
      name="${line#  }"
      name="${name%%:*}"
      if [[ "$name" == "$want" ]]; then
        in_job=1
        continue
      fi
      if (( in_job )); then
        break
      fi
      continue
    fi
    if (( in_job )); then
      content+="$line"$'\n'
    fi
  done <"$file"
  printf '%s' "$content"
}

job_block() {
  cache_ci_jobs
  local path="$work_dir/job_$1" content=""
  if [[ -f "$path" ]]; then
    IFS= read -r -d '' content <"$path" || true
  fi
  printf '%s' "$content"
}

# job_if_expression: print a ci.yml job's job-level `if:` block, comments stripped.
job_if_expression() {
  awk '
    /^    if:/ { in_if = 1 }
    in_if && /^    [A-Za-z0-9_-]+:/ && !/^    if:/ { exit }
    in_if {
      line = $0
      sub(/[[:space:]]+#.*$/, "", line)
      print line
    }
  ' <<<"$1"
}

# normalize_if_expression IF_BLOCK: print a job-level `if:` block as one
# whitespace-collapsed expression, without the `if:` key, a block scalar marker
# (`>-`, `|`, ...) or the `${{ ... }}` wrapper.
normalize_if_expression() {
  awk '
    {
      line = $0
      sub(/^[[:space:]]+/, "", line)
      sub(/[[:space:]]+$/, "", line)
      out = (out == "" ? line : out " " line)
    }
    END {
      sub(/^if:[[:space:]]*/, "", out)
      sub(/^[>|][-+0-9]*[[:space:]]*/, "", out)
      if (out ~ /^\$\{\{/) {
        sub(/^\$\{\{[[:space:]]*/, "", out)
        if (out ~ /\}\}[[:space:]]*$/) sub(/[[:space:]]*\}\}$/, "", out)
      }
      gsub(/[[:space:]]+/, " ", out)
      sub(/^[[:space:]]+/, "", out)
      sub(/[[:space:]]+$/, "", out)
      print out
    }
  ' <<<"$1"
}

# parens_wrap_whole EXPR: succeed when EXPR's outermost parentheses enclose the
# whole expression, balanced, with no trailing text.
parens_wrap_whole() {
  local expr="$1" c depth=0 i
  for ((i = 0; i < ${#expr}; i++)); do
    c="${expr:i:1}"
    case "$c" in
      '(') depth=$((depth + 1)) ;;
      ')')
        depth=$((depth - 1))
        if [[ "$depth" -lt 0 ]]; then
          return 1
        fi
        if [[ "$depth" -eq 0 && "$i" -lt $((${#expr} - 1)) ]]; then
          return 1
        fi
        ;;
    esac
  done
  [[ "$depth" -eq 0 ]]
}

# if_has_clause_conjunct EXPR CLAUSE: succeed when CLAUSE is an exact top-level
# `&&` conjunct of EXPR, optionally parenthesized. A top-level `||`, a negation,
# or a different comparison does not count.
if_has_clause_conjunct() {
  local expr="$1" clause="$2" section="" c depth=0 quote="" i candidate
  local sections=()
  for ((i = 0; i < ${#expr}; i++)); do
    c="${expr:i:1}"
    if [[ -n "$quote" ]]; then
      section+="$c"
      [[ "$c" == "$quote" ]] && quote=""
      continue
    fi
    case "$c" in
      "'"|'"') quote="$c"; section+="$c" ;;
      '(') depth=$((depth + 1)); section+="$c" ;;
      ')') depth=$((depth - 1)); section+="$c" ;;
      '|')
        if [[ "$depth" -eq 0 && "${expr:i+1:1}" == '|' ]]; then
          return 1
        fi
        section+="$c"
        ;;
      '&')
        if [[ "$depth" -eq 0 && "${expr:i+1:1}" == '&' ]]; then
          sections+=("$section")
          section=""
          i=$((i + 1))
          continue
        fi
        section+="$c"
        ;;
      *) section+="$c" ;;
    esac
  done
  sections+=("$section")
  for candidate in "${sections[@]}"; do
    candidate="${candidate#"${candidate%%[![:space:]]*}"}"
    candidate="${candidate%"${candidate##*[![:space:]]}"}"
    while [[ "$candidate" == '('*')' ]] && parens_wrap_whole "$candidate"; do
      candidate="${candidate:1:${#candidate}-2}"
      candidate="${candidate#"${candidate%%[![:space:]]*}"}"
      candidate="${candidate%"${candidate##*[![:space:]]}"}"
    done
    [[ "$candidate" == "$clause" ]] && return 0
  done
  return 1
}

# if_has_positive_clause EXPR CLAUSE: succeed when normalized EXPR is CLAUSE
# itself or CLAUSE is an exact top-level `&&` conjunct (optionally
# parenthesized). A top-level `||` around it or a negation does not count.
if_has_positive_clause() {
  local expr="$1" clause="$2"
  [[ "$expr" == "$clause" ]] && return 0
  if_has_clause_conjunct "$expr" "$clause"
}

# if_offset_negated EXPR OFFSET: succeed when the expression position OFFSET
# sits under an odd number of `!` operators, directly (`!predicate`) or through
# an enclosing negated parenthesized group (`!(... predicate ...)`).
if_offset_negated() {
  local expr="$1" offset="$2" i char quote="" parity=0 run=0 depth=0
  local -a parent_parity=()
  for ((i = 0; i < offset; i++)); do
    char="${expr:i:1}"
    if [[ -n "$quote" ]]; then
      [[ "$char" == "$quote" ]] && quote=""
      continue
    fi
    case "$char" in
      "'"|'"') quote="$char" ;;
      '!') run=$((run + 1)) ;;
      '(')
        parent_parity[depth]="$parity"
        parity=$((parity ^ (run % 2)))
        depth=$((depth + 1))
        run=0
        ;;
      ')')
        if [[ "$depth" -gt 0 ]]; then
          depth=$((depth - 1))
          parity="${parent_parity[depth]}"
        fi
        run=0
        ;;
      ' '|$'\t') ;;
      *) run=0 ;;
    esac
  done
  [[ $((parity ^ (run % 2))) -ne 0 ]]
}

# if_has_unnegated_substring EXPR NEEDLE: succeed when NEEDLE occurs in EXPR
# outside a negation, so `!(... NEEDLE ...)` does not count.
if_has_unnegated_substring() {
  local expr="$1" needle="$2" rest="$1" before offset=0
  while [[ "$rest" == *"$needle"* ]]; do
    before="${rest%%"$needle"*}"
    offset=$((offset + ${#before}))
    if ! if_offset_negated "$expr" "$offset"; then
      return 0
    fi
    rest="${rest#*"$needle"}"
    offset=$((offset + ${#needle}))
  done
  return 1
}

# if_has_positive_predicate EXPR PREDICATE: succeed when PREDICATE occurs in
# EXPR outside a negation (`!predicate`, `!(... predicate ...)`) or a false
# comparison (`== false` / `!= true`). Unlike if_has_clause_conjunct it also
# finds a predicate inside a disjunction, so it can validate a positive arm of
# a nested condition.
if_has_positive_predicate() {
  local expr="$1" predicate="$2" rest="$1" before after offset=0 trailing
  while [[ "$rest" == *"$predicate"* ]]; do
    before="${rest%%"$predicate"*}"
    offset=$((offset + ${#before}))
    after="${rest#*"$predicate"}"
    trailing="$after"
    while true; do
      trailing="${trailing#"${trailing%%[![:space:]]*}"}"
      if [[ "$trailing" == ')'* ]]; then
        trailing="${trailing:1}"
      else
        break
      fi
    done
    if ! if_offset_negated "$expr" "$offset" \
      && [[ ! "$trailing" =~ ^(==[[:space:]]*false|!=[[:space:]]*true)([^[:alnum:]_]|$) ]]; then
      return 0
    fi
    offset=$((offset + ${#predicate}))
    rest="$after"
  done
  return 1
}

# active_login_step_ifs BLOCK: print `if:<value>` for every active step whose
# non-comment content includes `docker login ghcr.io`, one per line; a step
# without an active `if:` prints `if:`. Comments cannot create a step, satisfy
# the login match, or supply the condition.
active_login_step_ifs() {
  awk '
    function emit_step() {
      if (in_step && is_login) print "if:" step_if
    }
    function reset_step() {
      in_step = 1
      is_login = 0
      step_if = ""
      collecting_if = 0
    }
    /^    steps:[[:space:]]*$/ { in_steps = 1; next }
    in_steps && /^    [^[:space:]#]/ {
      if (in_step) emit_step()
      in_steps = 0
      in_step = 0
      is_login = 0
      step_if = ""
      collecting_if = 0
      next
    }
    in_steps && /^      - / {
      if (in_step) emit_step()
      reset_step()
      line = $0
      sub(/^      - /, "", line)
      stripped = line
      sub(/^[[:space:]]+/, "", stripped)
      if (stripped !~ /^#/ && line ~ /docker login ghcr[.]io/) is_login = 1
      next
    }
    in_steps && in_step {
      stripped = $0
      sub(/^[[:space:]]+/, "", stripped)
      if (stripped ~ /^#/) next
      if (collecting_if) {
        if ($0 ~ /^          /) {
          continuation = stripped
          sub(/[[:space:]]+#.*$/, "", continuation)
          step_if = step_if " " continuation
          next
        }
        collecting_if = 0
      }
      if ($0 ~ /^        if:/) {
        value = $0
        sub(/^        if:[[:space:]]*/, "", value)
        sub(/[[:space:]]+#.*$/, "", value)
        if (value ~ /^[>|][-+0-9]*$/) {
          step_if = ""
          collecting_if = 1
        } else {
          step_if = value
          collecting_if = 0
        }
      }
      if ($0 ~ /docker login ghcr[.]io/) is_login = 1
    }
    END { if (in_step) emit_step() }
  ' <<<"$1"
}

# assert_login_step_if BLOCK EXPECTED MESSAGE: report MESSAGE unless BLOCK has
# at least one active GHCR login step and every such step's active step-level
# `if:` normalizes to EXPECTED.
assert_login_step_if() {
  local block="$1" expected="$2" message="$3"
  local conditions line normalized found=0
  conditions="$(active_login_step_ifs "$block")"
  while IFS= read -r line; do
    [[ -n "$line" ]] || continue
    found=$((found + 1))
    line="${line#if:}"
    normalized="$(normalize_if_expression "if: $line")"
    if [[ "$normalized" != "$expected" ]]; then
      report "$message"
      return 0
    fi
  done <<<"$conditions"
  if [[ "$found" -eq 0 ]]; then
    report "$message"
  fi
}

# job_names: every job key under `jobs:`, in order (the `on:` events share the
# two-space indent, so the section boundary has to be tracked).
job_names() {
  awk '
    /^jobs:[[:space:]]*$/ { in_jobs = 1; next }
    in_jobs && /^[^[:space:]#]/ { in_jobs = 0 }
    in_jobs && /^  [A-Za-z0-9_-]+:[[:space:]]*$/ {
      line = $0
      sub(/^  /, "", line)
      sub(/:.*/, "", line)
      print line
    }
  ' "$CI_YML"
}

changes_block="$(job_block changes)"
has_token "$changes_block" 'ci/event-base.sh' \
  "ci.yml: 'changes' does not call ci/event-base.sh (the merge-base must not be re-inlined)"
has_token "$(job_block changelog)" 'ci/event-base.sh' \
  "ci.yml: 'changelog' does not call ci/event-base.sh (the merge-base must not be re-inlined)"

# A pull request in a stack is evaluated as if it targets the stack base, and
# GitHub sets GITHUB_BASE_REF to that trunk. The changelog job must diff the
# branch the pull request directly targets (GH_PR_BASE_REF), or every lower
# fragment in the stack trips its slug gate.
has_token "$(job_block changelog)" 'GH_PR_BASE_REF' \
  "ci.yml: 'changelog' does not pass the pull request's own base (GH_PR_BASE_REF); a stacked PR would diff against the stack trunk"
# GitHub's merge ref for a native-stack member merges the stack base into the
# trunk before the pull request head, so diffing it against the direct base
# still carries the trunk's (and lower pull requests') changes. The changelog
# job must diff the pull request head itself. GitHub Actions ignores attempts to
# override the default `GITHUB_*` variables in a step's env, so a step-level
# `GITHUB_SHA` does not replace the merge SHA the shell or `ci/event-base.sh`
# sees: the job passes the head through `PR_HEAD_SHA` instead, forwards it
# explicitly as `GITHUB_SHA` to the resolver, and diffs the head itself.
changelog_job="$(job_block changelog)"
if block_matches "$changelog_job" '^[[:space:]]*GITHUB_SHA:'; then
  report "ci.yml: 'changelog' sets a step-level GITHUB_SHA, which GitHub Actions ignores (pass PR_HEAD_SHA instead)"
fi
# shellcheck disable=SC2016 # the workflow expression is literal text, not a shell expansion.
has_token "$changelog_job" 'PR_HEAD_SHA: ${{ github.event.pull_request.head.sha }}' \
  "ci.yml: 'changelog' does not pass the pull request head as PR_HEAD_SHA; a stacked PR would diff the merge ref and pick up the trunk's changes"
# shellcheck disable=SC2016 # the command substitution is literal text, not a shell expansion.
has_token "$changelog_job" 'base=$(GITHUB_SHA="$PR_HEAD_SHA" ci/event-base.sh)' \
  "ci.yml: 'changelog' does not forward PR_HEAD_SHA as GITHUB_SHA to ci/event-base.sh; the resolver would read the merge ref"
# shellcheck disable=SC2016 # the regex is literal text, not a shell expansion.
if ! block_matches "$changelog_job" 'git diff[^|]*"\$PR_HEAD_SHA"'; then
  report "ci.yml: 'changelog' diff does not target PR_HEAD_SHA; a stacked PR would diff the merge ref"
fi

# Presence is a pull-request gate. `main` and `release/*` accept no change
# without a pull request (the protect rulesets have no bypass actors), so the
# push and tag runs add nothing. The merge queue needs the required check to
# report, but every constituent PR already passed presence and slug, so the
# queue runs the shape rule only.
changelog_block="$(job_block changelog)"
has_token "$changelog_block" '--changed-status /tmp/changed.txt' \
  "ci.yml: 'changelog' does not pass the pull request's changed list with statuses"
has_token "$changelog_block" "--author \"\$PR_AUTHOR\"" \
  "ci.yml: 'changelog' does not pass the pull request's author for the dependency-bot exemption"
changelog_if="$(matching_lines "$changelog_block" '^    if:' || true)"
if ! block_matches "$changelog_if" "github.event_name == 'pull_request'"; then
  report "ci.yml: 'changelog' does not run for a pull_request"
fi
if ! block_matches "$changelog_if" "github.event_name == 'merge_group'"; then
  report "ci.yml: 'changelog' does not run for a merge_group"
fi

# The merge-queue step must be shape-only: presence there would re-derive a
# batch diff the PR gate already covered, and has no single pull-request author.
# The block reaches `awk` as a here-string, not through a `printf` producer: the
# program stops at the next step, so a producer would lose the write race to
# SIGPIPE once the block outgrew the pipe buffer and `pipefail` would report 141
# with no finding — the hazard this checker forbids elsewhere.
shape_step="$(awk '
  /^[[:space:]]*- name: Check fragment shape/ { in_step = 1; next }
  in_step && /^[[:space:]]*- name:/ { exit }
  in_step { print }
' <<<"$changelog_block")"
if ! block_matches_fixed "$shape_step" 'ci/check-changelog.sh .'; then
  report "ci.yml: 'changelog' merge-group step does not run shape-only ci/check-changelog.sh ."
fi
if block_matches "$shape_step" '[[:space:]]--changed'; then
  report "ci.yml: 'changelog' merge-group step runs the presence rule; the queue must check shape only"
fi

# Presence is the only gate on a pull request's changeset (the queue re-checks
# shape only), so the pull_request step must carry no `||` fallback after its
# base or diff and must not disable errexit. These checks cannot prove the step
# fails on every conceivable masking (e.g. `&& true`); they pin the shapes a
# plausible edit reintroduces. The step is located by its pull_request `if:` so
# renaming it cannot hide the regression; comments are removed (they must not
# trip the scan) and backslash continuations are joined (a wrapped `||` must not
# slip past the line match).
changelog_code="$(printf '%s\n' "$changelog_block" | sed -E 's/[[:space:]]+#.*$//')"
changelog_code="$(printf '%s\n' "$changelog_code" | sed -e ':a' -e '/\\$/{N;s/\\\n/ /;ta}')"
presence_code="$(printf '%s\n' "$changelog_code" | awk '
  function flush() {
    if (buf ~ /github\.event_name == .pull_request./) printf "%s", buf
    buf = ""
  }
  /^[[:space:]]*- name:/ { if (started) flush(); started = 1 }
  started { buf = buf $0 "\n" }
  END { if (started) flush() }
')"
if ! block_matches_fixed "$presence_code" 'set -euo pipefail'; then
  report "ci.yml: 'changelog' pull-request step does not enable errexit (set -euo pipefail)"
fi
if block_matches "$presence_code" 'ci/event-base\.sh.*\|\|'; then
  report "ci.yml: 'changelog' hides a failed base behind '||'"
fi
if block_matches "$presence_code" 'git diff.*\|\|'; then
  report "ci.yml: 'changelog' hides a failed diff behind '||'"
fi
if block_matches "$presence_code" 'set[[:space:]]+\+([A-Za-z]*e|o[[:space:]]+errexit)'; then
  report "ci.yml: 'changelog' disables errexit (set +e / set +o errexit)"
fi

# Classification lives in the tested internal/devtool/classify package,
# reached through `devtool classify-changes`, never inline: a producer piped
# into grep's quiet mode fails open once the list outgrows the pipe buffer (the
# producer dies of SIGPIPE, pipefail reads 141 as a non-match, and every
# required job is skipped). The `changes` step must call the devtool launcher
# after installing Go, since devtool builds the command.
has_token "$changes_block" './scripts/devtool.sh classify-changes' \
  "ci.yml: 'changes' does not call ./scripts/devtool.sh classify-changes (classification must not be inline)"
has_token "$changes_block" 'actions/setup-go@' \
  "ci.yml: 'changes' is missing actions/setup-go before invoking devtool"
has_token "$changes_block" 'go-version-file: .go-version' \
  "ci.yml: 'changes' setup-go does not pin go-version-file: .go-version"

# A `git diff ... || true` in `changes` hides a failed diff, so the fail-closed
# branch never runs and the gate can run nothing.
if block_matches "$changes_block" 'git diff.*\|\|[[:space:]]*true'; then
  report "ci.yml: 'changes' keeps a 'git diff ... || true' that hides a failed diff"
fi

# The `changes` step's inline shell stays pipe-free: with no single `|` in the
# block, nothing there can pipe a producer into an early exit, and the check
# needs no shell parsing. `||` is a logical OR, not a pipeline, a block scalar's
# `key: |` (with any chomping indicator) is YAML, not shell, and a whole-line
# comment or a line marked `# pipe-guard: ok: <reason>` is skipped.
changes_pipes="$(printf '%s\n' "$changes_block" | awk '
  /pipe-guard: ok/ { next }
  /^[[:space:]]*#/ { next }
  /^[[:space:]]*[A-Za-z_-]+:[[:space:]]*\|[-+0-9]*[[:space:]]*$/ { next }
  { line = $0; gsub(/\|\|/, "", line); if (line ~ /\|/) print }
')"
if [[ -n "$changes_pipes" ]]; then
  report "ci.yml: 'changes' run body carries a pipe; keep the step pipe-free (a producer into an early exit fails under pipefail): $(sed -n '1p' <<<"$changes_pipes")"
fi

refuse_early_exit_reader_pipes

# Rename detection is on by default, and `--name-only` then prints only the
# destination of a detected rename: `git mv internal/foo/bar.go
# .agents-sandbox/bar.go` yields one `.agents-sandbox/**` path, so the change
# classifies as non-code and every required job's work is skipped while the run
# reports green. `--no-renames` keeps the source path in the diff. The
# `changelog` job builds the same list for its presence rule, so it needs the
# flag too.
if ! block_matches "$changes_block" 'git diff[^|]*--no-renames'; then
  report "ci.yml: 'changes' git diff is missing --no-renames (a detected rename collapses to its destination and classifies as non-code)"
fi
if ! block_matches "$(job_block changelog)" 'git diff[^|]*--no-renames'; then
  report "ci.yml: 'changelog' git diff is missing --no-renames (a detected rename hides the source path from the presence rule)"
fi

# A release tag forces the full set: a force-updated tag can carry a resolvable
# `before`, so a diff that looks execution-inert could otherwise skip a required
# check's work on a release.
has_token "$changes_block" 'refs/tags/' \
  "ci.yml: 'changes' is missing the forced-full-set rule refs/tags/ (a release tag must force code=true, harness=true, and image=true)"

# The `harness` output gates the KVM-only msb suite. The gate job must expose it
# and the classify step must parse it; the msb PR workflow re-runs the same
# classifier, so a dropped output would silently skip the suite everywhere.
# shellcheck disable=SC2016 # the workflow expression is literal text, not a shell expansion.
has_token "$changes_block" 'harness: ${{ steps.filter.outputs.harness }}' \
  "ci.yml: 'changes' does not expose the harness output"
has_token "$changes_block" 's/^harness=//p' \
  "ci.yml: 'changes' does not parse the classifier's harness output"
# shellcheck disable=SC2016 # the workflow expression is literal text, not a shell expansion.
has_token "$changes_block" 'image: ${{ steps.filter.outputs.image }}' \
  "ci.yml: 'changes' does not expose the image output"
has_token "$changes_block" 's/^image=//p' \
  "ci.yml: 'changes' does not parse the classifier's image output"
has_token "$changes_block" 'image=false' \
  "ci.yml: 'changes' does not initialize image=false"
# shellcheck disable=SC2016 # the workflow token is literal text, not a shell expansion.
has_token "$changes_block" 'echo "image=$image"' \
  "ci.yml: 'changes' does not write the image output"
changes_fail_closed="$(awk '
  /if base=.*&&.*git diff/ { in_classify = 1 }
  in_classify && /^[[:space:]]*else[[:space:]]*$/ { in_else = 1; next }
  in_else && /^[[:space:]]*fi[[:space:]]*$/ { exit }
  in_else { print }
' <<<"$changes_block")"
if ! block_matches "$changes_fail_closed" '^[[:space:]]*image=true[[:space:]]*$'; then
  report "ci.yml: 'changes' fail-closed branch is missing image=true"
fi
changes_tag_block="$(awk '
  /refs\/tags\/\*/ && /if \[\[/ { in_tag = 1; next }
  in_tag && /^[[:space:]]*fi[[:space:]]*$/ { exit }
  in_tag { print }
' <<<"$changes_block")"
if ! block_matches "$changes_tag_block" '^[[:space:]]*image=true[[:space:]]*$'; then
  report "ci.yml: 'changes' refs/tags/ branch is missing image=true"
fi

# The four Go jobs depend on the changes gate.
for job in lint test race deadcode; do
  needs_line="$(matching_lines "$(job_block "$job")" '^    needs:' || true)"
  if [[ "$needs_line" != *changes* ]]; then
    report "ci.yml: '$job' needs: does not include 'changes'"
  fi
done

# Post-merge validation is the queue's: a main push re-runs nothing the landed
# SHA already proved, while PRs, tags, release pushes, and dispatch keep running.
# Match the complete normalized expression, requiring the exclusion to be an
# exact top-level `&&` conjunct so a flipped `||` or a negated clause fails.
main_push_exclusion="github.event_name != 'push' || github.ref != 'refs/heads/main'"
for job in lint test race deadcode hermetic vulncheck; do
  job_if_normalized="$(normalize_if_expression "$(job_if_expression "$(job_block "$job")")")"
  if ! if_has_clause_conjunct "$job_if_normalized" "$main_push_exclusion"; then
    report "ci.yml: '$job' is missing the main-push exclusion (post-merge validation is the queue's)"
  fi
done

# Every required Go job must always run: GitHub reports a skipped required check
# as Success, so the job-level `if` stays `!cancelled()` — a status-check
# function, which keeps the job running when the `changes` dependency was skipped
# on a merge group. A bare `success()` (the default) or a missing `if` would
# skip it and still report Success, so the queue could pass without running.
for job in lint test race deadcode; do
  job_if="$(matching_lines "$(job_block "$job")" '^    if:' || true)"
  if [[ "$job_if" != *'!cancelled()'* ]]; then
    report "ci.yml: '$job' job-level if: is missing !cancelled() (a skipped required check reports Success)"
  fi
done

# Every code-gated body step must keep `merge_group` running (the queue) and
# skip only on an inert changeset. Every one, not just one of them: a job with
# several gated steps (test has three) would otherwise hide a single step that
# lost the merge_group fast path behind a sibling that kept it.
for job in lint test race deadcode; do
  gate_count=0
  group_count=0
  while IFS= read -r gate_line; do
    [[ "$gate_line" == '        if:'* ]] || continue
    [[ "$gate_line" == *"needs.changes.outputs.code != 'false'"* ]] || continue
    gate_count=$((gate_count + 1))
    if [[ "$gate_line" == *merge_group* ]]; then
      group_count=$((group_count + 1))
    fi
  done <<<"$(job_block "$job")"
  if [[ "$gate_count" -eq 0 ]]; then
    report "ci.yml: '$job' body-step if: is missing needs.changes.outputs.code != 'false'"
    continue
  fi
  [[ "$group_count" -eq "$gate_count" ]] \
    || report "ci.yml: '$job' body-step if: is missing merge_group on $((gate_count - group_count)) of $gate_count gated step(s) (the gate must keep the merge queue running)"
done

# The code-affecting cache writer and vulncheck gate on code too. The
# integration reader is label-only on PRs and runs for real on the merge queue,
# so it no longer consumes the changeset gate.
for job in integration-cache-writer vulncheck; do
  has_token "$(job_block "$job")" "needs.changes.outputs.code != 'false'" \
    "ci.yml: '$job' if: is missing needs.changes.outputs.code != 'false'"
done

# Label-triggered jobs use persistent labels: the condition checks the PR's
# current labels (`contains(..., labels.*.name, ...)`), never an event-only
# `github.event.action == 'labeled'`, so a later synchronize while the label is
# still present runs the job again. Because the label is the opt-in, these jobs
# also run on a draft when the label is applied.
draft_gate="github.event_name != 'pull_request' || github.event.pull_request.draft != true"
assert_label_triggered_job() {
  local label="$1" block="$2" job="$3" document="$4" job_if_normalized predicate
  job_if_normalized="$(normalize_if_expression "$(job_if_expression "$block")")"
  predicate="contains(github.event.pull_request.labels.*.name, '$label')"
  if [[ "$job_if_normalized" == *"github.event.action"* ]]; then
    report "$document '$job' if: restricts on github.event.action (the persistent $label label must re-run on later pull_request events)"
  fi
  if ! if_has_positive_predicate "$job_if_normalized" "$predicate"; then
    report "$document '$job' if: is missing the persistent $label label gate"
  elif [[ "$job_if_normalized" == *"github.event_name == 'pull_request'"* ]]; then
    if ! if_has_unnegated_substring "$job_if_normalized" "github.event_name == 'pull_request' && $predicate"; then
      report "$document '$job' if: is missing the persistent $label label gate (the PR arm must require the label positively)"
    fi
  elif ! if_has_positive_clause "$job_if_normalized" "$predicate"; then
    report "$document '$job' if: is missing the persistent $label label gate"
  fi
  if [[ "$job_if_normalized" == *"github.event.pull_request.draft"* ]]; then
    report "$document '$job' must let a label-triggered job run on a draft"
  fi
}
assert_label_triggered_job run-integration "$(job_block integration)" integration "ci.yml:"
assert_label_triggered_job run-integration-podman "$(job_block integration-podman)" integration-podman "ci.yml:"

# The integration reader runs for real on the merge queue and is label-only on
# a PR; it must stay off the changeset gate.
integration_if_normalized="$(normalize_if_expression "$(job_if_expression "$(job_block integration)")")"
if ! if_has_positive_predicate "$integration_if_normalized" "github.event_name == 'merge_group'"; then
  report "ci.yml: 'integration' if: is missing github.event_name == 'merge_group' (the queue must run the build for real)"
fi
if [[ "$integration_if_normalized" == *"github.event_name != 'merge_group'"* ]]; then
  report "ci.yml: 'integration' if: excludes merge_group (the queue must run the build for real)"
fi
if [[ "$integration_if_normalized" == *"needs.changes.outputs.code"* ]]; then
  report "ci.yml: 'integration' if: still gates PR runs on the changeset (the PR reader is label-only)"
fi

# Draft PRs run only the cheap trio (`changes`, `changelog`, `lint`); every
# other expensive PR job carries the shared draft gate so a pushed draft costs
# no runner, and `ready_for_review` in the types list re-triggers the full set.
# Label-triggered jobs (checked above) are the explicit exception.
for job in test race deadcode hermetic vulncheck; do
  job_if_normalized="$(normalize_if_expression "$(job_if_expression "$(job_block "$job")")")"
  if ! if_has_positive_clause "$job_if_normalized" "$draft_gate"; then
    report "ci.yml: '$job' if: is missing the draft gate (drafts must skip expensive PR jobs; ready_for_review runs them)"
  fi
done
for job in changes changelog lint; do
  job_if_normalized="$(normalize_if_expression "$(job_if_expression "$(job_block "$job")")")"
  if [[ "$job_if_normalized" == *"$draft_gate"* ]]; then
    report "ci.yml: '$job' must keep running on drafts (must not carry the draft gate)"
  fi
done
assert_workflow_draft_gate() {
  local label="$1" file="$2" job="$3"
  local job_if_normalized
  job_if_normalized="$(normalize_if_expression "$(job_if_expression "$(workflow_job_block "$file" "$job")")")"
  if ! if_has_positive_clause "$job_if_normalized" "$draft_gate"; then
    report "$label: '$job' if: is missing the draft gate (drafts must skip the job; ready_for_review runs it)"
  fi
}
assert_workflow_draft_gate mutation.yml "$MUTATION_YML" mutation
assert_workflow_draft_gate codeql.yml "$CODEQL_YML" analyze
msb_pr_harness_draft_gate="github.event_name != 'pull_request' || github.event.pull_request.draft != true || contains(github.event.pull_request.labels.*.name, 'run-msb-journeys')"
msb_pr_harness_if_normalized="$(normalize_if_expression "$(job_if_expression "$(workflow_job_block "$ROOT/.github/workflows/msb-pr.yml" harness)")")"
if ! if_has_positive_clause "$msb_pr_harness_if_normalized" "$msb_pr_harness_draft_gate"; then
  report "msb-pr.yml: 'harness' if: is missing the draft gate with the run-msb-journeys exception (a labeled draft must still classify)"
fi

# Every job in every workflow bounds itself with a timeout; a hung job otherwise
# burns a runner for the default 360 minutes. Scanning every workflow, not just
# ci.yml, is what keeps a job added to a sibling workflow from slipping through.
# A job that calls a reusable workflow is exempt: GitHub does not support
# `timeout-minutes` on it, and the called workflow's own jobs carry theirs.
assert_workflow_job_timeouts() {
  local file="$1" missing job
  missing="$(awk '
    /^jobs:[[:space:]]*$/ { in_jobs = 1; next }
    in_jobs && /^[^[:space:]#]/ { in_jobs = 0 }
    in_jobs && /^  [A-Za-z0-9_-]+:[[:space:]]*$/ {
      if (job != "" && !has_uses && !has_timeout) print job
      job = $0
      sub(/^  /, "", job)
      sub(/:.*/, "", job)
      has_uses = 0
      has_timeout = 0
      next
    }
    in_jobs && job != "" {
      if ($0 ~ /^    uses:/) has_uses = 1
      if ($0 ~ /^    timeout-minutes:[[:space:]]*[0-9]+/) has_timeout = 1
    }
    END { if (job != "" && !has_uses && !has_timeout) print job }
  ' "$file")"
  while IFS= read -r job; do
    [[ -n "$job" ]] || continue
    report "${file##*/}: '$job' is missing a job-level timeout-minutes"
  done <<<"$missing"
}

for file in "$ROOT"/.github/workflows/*.yml; do
  [[ -f "$file" ]] || continue
  assert_workflow_job_timeouts "$file"
done

# --- Release-invariant guards. -------------------------------------------------
#
# The scans in this section read every line of their input. A `grep` (or `sed`)
# that stops at its own last match while a `printf` producer still writes is the
# hazard this checker forbids elsewhere: the producer loses the write race, dies
# of SIGPIPE, and `pipefail` turns a passing scan into exit 141. Whether a
# build's grep stops reading early is a build property (GNU grep did before
# 3.12), and a single matching line in a small block hides the race, so the scan
# itself is written to read everything: `block_matches` on a here-string,
# `printf … | sort`/`sed` with no early exit, and the file-level `grep -q` with
# no producer.
#
# Five facts keep the release pipeline honest, and no other gate pins them:
# release branches validate in the merge queue (no post-merge release/* push),
# a `tag-guard` job gates a release tag on main or a release branch, the release
# waits on the guard *and* the full check set (`tag-guard`, `lint`, `test`,
# `race`, `deadcode`, `integration`, `integration-podman`, `hermetic`) before
# publishing, and the GHCR build cache keeps exactly one writer (a main push). A
# silent edit — reintroducing a release push, dropping the guard, unbundling the
# guard or a check from `release.needs`, or widening the writer's ref — reopens
# the hole the design closed. Each message names the job and the missing token.

# push_branches: the `on.push.branches` list, in flow (`branches: [a, b]`) or
# block (`branches:` then indented `- a` lines) form.
push_branches() {
  awk '
    { sub(/[[:space:]]+#.*$/, "") }
    /^  push:[[:space:]]*$/ { in_push = 1; next }
    in_push && /^  [^[:space:]]/ { in_push = 0 }
    in_push && /^    branches:/ { in_branches = 1; print; next }
    in_branches && /^      - / { print; next }
    in_branches { in_branches = 0 }
  ' "$CI_YML"
}

if block_matches_fixed "$(push_branches)" 'release/*'; then
  report "ci.yml: on.push.branches still includes 'release/*' (release branches validate in the merge queue, not post-merge)"
fi

# The guard job's own gate is what stops a tag on nothing/another branch. Scope
# the token to the `if:` line: a whole-block grep would pass on a job that
# un-gated itself while leaving the phrase in a comment or `name:`.
if contains_line "$(job_names)" 'tag-guard'; then
  tag_guard_if="$(matching_lines "$(job_block tag-guard)" '^    if:' || true)"
  if [[ "$tag_guard_if" != *"startsWith(github.ref, 'refs/tags/')"* ]]; then
    report "ci.yml: 'tag-guard' if: is missing startsWith(github.ref, 'refs/tags/') (the guard must run on a release tag)"
  fi
  if ! block_matches_fixed "$(job_block tag-guard)" "refs/remotes/origin/release/"; then
    report "ci.yml: 'tag-guard' must accept release/* branches (a patch tags the release branch tip)"
  fi
else
  report "ci.yml: the 'tag-guard' job is missing (a release tag must be gated on main or a release branch)"
fi

# A release must name every gate in `needs:`: the ancestry guard and the whole
# check set. Dropping the guard starts the release before the tag's ancestry is
# proven; dropping a check (e.g. `integration`) publishes without the
# from-scratch build. Each missing token is reported on its own.
release_needs="$(matching_lines "$(job_block release)" '^    needs:' || true)"
if [[ -z "$release_needs" ]]; then
  report "ci.yml: 'release' has no needs: list (the release must wait on the tag guard and the check set)"
else
  for required in tag-guard lint test race deadcode integration integration-podman hermetic; do
    # Match the token as a whole list element, so `integration` cannot be
    # satisfied by the `integration-podman` substring.
    if ! [[ "$release_needs" =~ (^|[^A-Za-z0-9_-])${required}([^A-Za-z0-9_-]|$) ]]; then
      report "ci.yml: 'release' needs: does not include '$required' (the release must wait on $required)"
    fi
  done
fi

# The signer must cover exactly the targets the release builds: a target added
# to `release` alone would be published without an attestation, because the
# `attest` download simply never asks for it.
release_targets="$(
  while IFS= read -r line; do
    if [[ "$line" =~ ^[[:space:]]*-[[:space:]]target:[[:space:]](.*)$ ]]; then
      printf '%s\n' "${BASH_REMATCH[1]}"
    fi
  done <<<"$(job_block release)" | sort
)"
attest_targets="$(
  while IFS= read -r line; do
    [[ "$line" =~ ^[[:space:]]*target:[[:space:]]*\[(.*)\]$ ]] || continue
    targets="${BASH_REMATCH[1]//,/ }"
    for target in $targets; do
      printf '%s\n' "$target"
    done
  done <<<"$(job_block attest)" | sort
)"
if [[ "$release_targets" != "$attest_targets" ]]; then
  report "ci.yml: 'attest' matrix targets do not match 'release' matrix targets (a release target added alone would ship unattested)"
fi

# assert_block_on FILE: report and return non-zero when FILE's top-level `on:`
# carries an inline value (a flow-style mapping or sequence such as
# `on: {push: null, ...}`) instead of opening a block mapping. The line-based
# trigger scans that follow cannot read a flow mapping's keys reliably, so they
# must be skipped rather than pass by never seeing the key at line start.
assert_block_on() {
  local file="$1" line value
  while IFS= read -r line || [[ -n "$line" ]]; do
    [[ "$line" =~ ^on:(.*)$ ]] || continue
    value="${BASH_REMATCH[1]}"
    value="${value%%#*}"
    value="${value//[[:space:]]/}"
    if [[ -n "$value" ]]; then
      report "${file##*/}: has a flow-style on: mapping (declare triggers as a block mapping)"
      return 1
    fi
    return 0
  done <"$file"
  return 0
}

# top_level_on_block FILE: print FILE's top-level `on:` mapping, from the `on:`
# key through the last line before the next top-level key. Only the `on:` block
# is inspected for triggers: a job named `schedule` or `pull_request` (indented
# under `jobs:`) is not in it, while a quoted or space-before-colon trigger key
# inside it is.
top_level_on_block() {
  awk '
    /^on:/ { in_on = 1; print; next }
    in_on && /^[^[:space:]#]/ { in_on = 0 }
    in_on { print }
  ' "$1"
}

# mapping_child_keys BLOCK: print the immediate child keys of the block mapping
# whose header is BLOCK's first line (`on:` or `matrix:`). The child indent is
# taken from the first content line after the header, so a key nested deeper
# (e.g. a `workflow_dispatch.inputs.schedule` or `push` input) is not reported
# as an immediate child.
mapping_child_keys() {
  awk '
    BEGIN {
      single = sprintf("%c", 39)
      double = sprintf("%c", 34)
      quoted = "[" double single "]*"
    }
    NR == 1 { next }
    {
      line = $0
      sub(/[[:space:]]+#.*$/, "", line)
      if (line ~ /^[[:space:]]*$/) next
      match(line, /^[[:space:]]*/)
      indent = RLENGTH
      rest = substr(line, indent + 1)
      if (child_indent == "") child_indent = indent
      if (indent != child_indent) next
      pattern = "^" quoted "[A-Za-z0-9_-]+" quoted "[[:space:]]*:"
      if (rest !~ pattern) next
      sub(/[[:space:]]*:.*$/, "", rest)
      sub("^" quoted, "", rest)
      sub(quoted "$", "", rest)
      print rest
    }
  ' <<<"$1"
}

# on_has_trigger ON_BLOCK TRIGGER...: succeed when ON_BLOCK declares at least
# one of TRIGGER as an immediate child of `on:`. Nested keys, such as dispatch
# inputs named `schedule` or `push`, do not count as triggers.
on_has_trigger() {
  local block="$1" keys trigger
  shift
  keys="$(mapping_child_keys "$block")"
  for trigger in "$@"; do
    contains_line "$keys" "$trigger" && return 0
  done
  return 1
}

# --- Triggers and the nightly workflow. ----------------------------------------

# Scheduled work lives in nightly.yml, never in ci.yml.
if assert_block_on "$CI_YML" && on_has_trigger "$(top_level_on_block "$CI_YML")" schedule; then
  report "ci.yml: declares a schedule trigger (scheduled work lives in nightly.yml)"
fi

FUZZ_YML="$ROOT/.github/workflows/fuzz.yml"
if [[ -f "$FUZZ_YML" ]]; then
  if assert_block_on "$FUZZ_YML"; then
    fuzz_on="$(top_level_on_block "$FUZZ_YML")"
    if on_has_trigger "$fuzz_on" push; then
      report "fuzz.yml: has a push trigger (fuzzing is nightly and dispatch only)"
    fi
    if ! on_has_trigger "$fuzz_on" schedule; then
      report "fuzz.yml: missing a schedule trigger"
    fi
    if ! on_has_trigger "$fuzz_on" workflow_dispatch; then
      report "fuzz.yml: missing a workflow_dispatch trigger"
    fi
  fi
else
  report "fuzz.yml: missing"
fi

if assert_block_on "$CODEQL_YML"; then
  codeql_on="$(top_level_on_block "$CODEQL_YML")"
  if on_has_trigger "$codeql_on" push; then
    report "codeql.yml: has a push trigger (scanning is PR, weekly schedule, and dispatch only)"
  fi
  for trigger in pull_request schedule workflow_dispatch; do
    if ! on_has_trigger "$codeql_on" "$trigger"; then
      report "codeql.yml: missing a ${trigger} trigger"
    fi
  done
fi
codeql_matrix_line="include: \${{ fromJSON(github.event_name == 'pull_request' && '[{\"language\":\"actions\",\"build-mode\":\"none\"},{\"language\":\"go\",\"build-mode\":\"autobuild\"}]' || '[{\"language\":\"actions\",\"build-mode\":\"none\"},{\"language\":\"go\",\"build-mode\":\"autobuild\"},{\"language\":\"ruby\",\"build-mode\":\"none\"}]') }}"
codeql_analyze="$(workflow_job_block "$CODEQL_YML" analyze)"
codeql_matrix="$(awk '
  /^    strategy:[[:space:]]*$/ { in_strategy = 1; next }
  in_strategy && /^    [^[:space:]]/ { exit }
  in_strategy && !in_matrix && /^      matrix:[[:space:]]*$/ { print; in_matrix = 1; next }
  in_strategy && in_matrix {
    match($0, /^[[:space:]]*/)
    if (RLENGTH <= 6) exit
    print
  }
' <<<"$codeql_analyze")"
while IFS= read -r axis; do
  [[ -n "$axis" ]] || continue
  if [[ "$axis" != include ]]; then
    report "codeql.yml: the matrix does not keep ruby off pull_request (analyze matrix declares an extra axis '$axis' beside include)"
  fi
done <<<"$(mapping_child_keys "$codeql_matrix")"
contains_trimmed_block_line "$codeql_matrix" "$codeql_matrix_line" \
  || report "codeql.yml: the matrix does not keep ruby off pull_request"

NIGHTLY_YML="$ROOT/.github/workflows/nightly.yml"
if [[ ! -f "$NIGHTLY_YML" ]]; then
  report "nightly.yml: missing (scheduled validations live there)"
else
  if assert_block_on "$NIGHTLY_YML" && ! on_has_trigger "$(top_level_on_block "$NIGHTLY_YML")" schedule; then
    report "nightly.yml: missing a schedule trigger"
  fi
  for job in integration-fresh integration-podman reviewed-releases coverage vulncheck; do
    if [[ -z "$(workflow_job_block "$NIGHTLY_YML" "$job")" ]]; then
      report "nightly.yml: '$job' job is missing"
    fi
  done
  if block_matches "$(<"$NIGHTLY_YML")" "^[[:space:]]*[\"']?continue-on-error[\"']?[[:space:]]*:"; then
    report "nightly.yml: sets continue-on-error (a failed job must fail the run)"
  fi
fi

# --- The hosted msb workflows. -------------------------------------------------
#
# The KVM-only suites are one body (`msb-suite.yml`) shared by two callers that
# split the token: `msb.yml` is the nightly/dispatch acceptance tier and the
# only writer of the suite's BuildKit cache ref (`:msb-buildcache`), so it raises
# `packages: write` and must stay off the pull_request event, or a PR would run
# behind the write token; it must also keep a schedule or a manual trigger.
# Both callers fan out a pinned `smoke` job and two journeys harness-group
# shards (`group-a`, `group-b`) with `fail-fast: false`, so one job's failure
# does not cancel the others, and forward the selected cell through
# `suite: ${{ matrix.suite }}` and `shard: ${{ matrix.shard }}`. Only the
# nightly's smoke entry writes the cache (`matrix.suite == 'smoke'`), keeping
# exactly one writer. `msb-pr.yml` is the path-scoped PR signal: it must keep
# its pull_request trigger, gate the suite on the classifier's `harness` output,
# and skip the suite on a merge_group while still declaring the trigger so the
# required check reports. It must hold no write scope — it calls the suite with
# `cache-write: false`. `msb-suite.yml` must declare no permissions block,
# because a called workflow can only reduce the caller's grants, so one there
# would either strip the nightly's export or grant it to the PR caller; its
# logs and report artifact names include the suite and shard so parallel jobs
# do not collide.
# Checkouts without a file are not checked.
MSB_YML="$ROOT/.github/workflows/msb.yml"
MSB_PR_YML="$ROOT/.github/workflows/msb-pr.yml"
MSB_SUITE_YML="$ROOT/.github/workflows/msb-suite.yml"
msb_suite_use='^[[:space:]]*uses:[[:space:]]*\./\.github/workflows/msb-suite\.yml[[:space:]]*$'
if [[ -f "$MSB_YML" ]]; then
  msb_yml="$(<"$MSB_YML")"
  if assert_block_on "$MSB_YML"; then
    msb_on="$(top_level_on_block "$MSB_YML")"
    if on_has_trigger "$msb_on" pull_request; then
      report "msb.yml: declares pull_request but holds packages: write (the write token must not reach PR code)"
    fi
    if ! on_has_trigger "$msb_on" schedule workflow_dispatch; then
      report "msb.yml: has neither a schedule nor a workflow_dispatch trigger (a host-only acceptance tier must stay off the merge path)"
    fi
  fi
  block_matches "$msb_yml" "$msb_suite_use" \
    || report "msb.yml: does not call the shared msb-suite.yml (the nightly and PR tiers must run identical steps)"
  block_matches "$msb_yml" '^[[:space:]]*packages:[[:space:]]*write[[:space:]]*$' \
    || report "msb.yml: no longer holds packages: write (the nightly is the only writer of the msb build cache)"
  contains_trimmed_line "$MSB_YML" 'fail-fast: false' \
    || report "msb.yml: the suite matrix is missing fail-fast: false (one suite's failure must not cancel the other)"
  contains_trimmed_line "$MSB_YML" "matrix: \${{ fromJSON(inputs.suite == 'smoke' && '{\"include\":[{\"suite\":\"smoke\",\"shard\":\"\"}]}' || inputs.suite == 'journeys' && '{\"include\":[{\"suite\":\"journeys\",\"shard\":\"group-a\"},{\"suite\":\"journeys\",\"shard\":\"group-b\"}]}' || '{\"include\":[{\"suite\":\"smoke\",\"shard\":\"\"},{\"suite\":\"journeys\",\"shard\":\"group-a\"},{\"suite\":\"journeys\",\"shard\":\"group-b\"}]}') }}" \
    || report "msb.yml: the suite matrix does not pin the fromJSON fan-out (the schedule has no inputs and must run smoke and both journeys harness-group shards)"
  contains_trimmed_line "$MSB_YML" "suite: \${{ matrix.suite }}" \
    || report "msb.yml: does not forward the matrix suite (suite: \${{ matrix.suite }} is missing)"
  contains_trimmed_line "$MSB_YML" "shard: \${{ matrix.shard }}" \
    || report "msb.yml: does not forward the matrix shard (shard: \${{ matrix.shard }} is missing)"
  contains_trimmed_line "$MSB_YML" "cache-write: \${{ matrix.suite == 'smoke' }}" \
    || report "msb.yml: does not export the msb build cache from exactly one suite (cache-write: \${{ matrix.suite == 'smoke' }} is missing)"
fi
if [[ -f "$MSB_PR_YML" ]]; then
  msb_pr_yml="$(<"$MSB_PR_YML")"
  if assert_block_on "$MSB_PR_YML"; then
    msb_pr_on="$(top_level_on_block "$MSB_PR_YML")"
    if ! on_has_trigger "$msb_pr_on" pull_request; then
      report "msb-pr.yml: has no pull_request trigger (the advisory PR signal is gone)"
    fi
    if ! on_has_trigger "$msb_pr_on" merge_group; then
      report "msb-pr.yml: does not declare merge_group (a required check must report on the merge queue; the suite stays skipped there)"
    fi
  fi
  msb_pr_harness_block="$(workflow_job_block "$MSB_PR_YML" harness)"
  if ! block_matches_fixed "$msb_pr_harness_block" "./scripts/devtool.sh classify-changes"; then
    report "msb-pr.yml: no harness gate (the suite must be gated by ./scripts/devtool.sh classify-changes, not run on every pull request)"
  fi
  if ! block_matches_fixed "$msb_pr_harness_block" "actions/setup-go@"; then
    report "msb-pr.yml: 'harness' is missing actions/setup-go before invoking devtool"
  fi
  if ! block_matches_fixed "$msb_pr_yml" "ci/event-base.sh"; then
    report "msb-pr.yml: the harness gate does not call ci/event-base.sh (the merge-base must not be re-inlined)"
  fi
  msb_pr_harness_if="$(matching_lines "$msb_pr_harness_block" '^    if:' || true)"
  if [[ "$msb_pr_harness_if" != *"github.event_name != 'merge_group'"* ]]; then
    report "msb-pr.yml: the harness gate does not skip a merge_group "
  fi
  msb_pr_smoke_block="$(workflow_job_block "$MSB_PR_YML" smoke)"
  msb_pr_smoke_if_normalized="$(normalize_if_expression "$(job_if_expression "$msb_pr_smoke_block")")"
  if [[ "$msb_pr_smoke_if_normalized" != *"needs.harness.outputs.required == 'true'"* ]]; then
    report "msb-pr.yml: the smoke job is not gated on needs.harness.outputs.required == 'true'"
  fi
  if [[ "$msb_pr_smoke_if_normalized" != *"github.event_name != 'merge_group'"* ]]; then
    report "msb-pr.yml: the smoke job does not skip a merge_group (the queue must not run the suite)"
  fi
  if ! if_has_positive_clause "$msb_pr_smoke_if_normalized" "$draft_gate"; then
    report "msb-pr.yml: 'smoke' if: is missing the draft gate (drafts must skip expensive PR jobs; ready_for_review runs them)"
  fi
  contains_trimmed_block_line "$msb_pr_smoke_block" "suite: smoke" \
    || report "msb-pr.yml: the smoke job must pass suite: smoke"
  contains_trimmed_block_line "$msb_pr_smoke_block" 'shard: ""' \
    || report "msb-pr.yml: the smoke job must carry an empty shard (shard: \"\" is missing)"
  block_matches "$msb_pr_smoke_block" "$msb_suite_use" \
    || report "msb-pr.yml: 'smoke' does not call the shared msb-suite.yml (the nightly and PR tiers must run identical steps)"

  msb_pr_journeys_block="$(workflow_job_block "$MSB_PR_YML" journeys)"
  msb_pr_journeys_if_normalized="$(normalize_if_expression "$(job_if_expression "$msb_pr_journeys_block")")"
  if [[ "$msb_pr_journeys_if_normalized" != *"needs.harness.outputs.required == 'true'"* ]]; then
    report "msb-pr.yml: the journeys job is not gated on needs.harness.outputs.required == 'true'"
  fi
  if [[ "$msb_pr_journeys_if_normalized" != *"github.event_name != 'merge_group'"* ]]; then
    report "msb-pr.yml: the journeys job does not skip a merge_group (the queue must not run the suite)"
  fi
  assert_label_triggered_job run-msb-journeys "$msb_pr_journeys_block" journeys "msb-pr.yml:"
  contains_trimmed_block_line "$msb_pr_journeys_block" 'fail-fast: false' \
    || report "msb-pr.yml: the journeys matrix is missing fail-fast: false (one job's failure must not cancel the others)"
  if ! contains_trimmed_block_line "$msb_pr_journeys_block" 'shard: group-a' \
    && ! contains_trimmed_block_line "$msb_pr_journeys_block" '- shard: group-a'; then
    report "msb-pr.yml: the journeys matrix is missing the group-a shard"
  fi
  if ! contains_trimmed_block_line "$msb_pr_journeys_block" 'shard: group-b' \
    && ! contains_trimmed_block_line "$msb_pr_journeys_block" '- shard: group-b'; then
    report "msb-pr.yml: the journeys matrix is missing the group-b shard"
  fi
  contains_trimmed_block_line "$msb_pr_journeys_block" "suite: journeys" \
    || report "msb-pr.yml: the journeys job must pass suite: journeys"
  contains_trimmed_block_line "$msb_pr_journeys_block" "shard: \${{ matrix.shard }}" \
    || report "msb-pr.yml: the journeys job does not forward the matrix shard (shard: \${{ matrix.shard }} is missing)"
  block_matches "$msb_pr_journeys_block" "$msb_suite_use" \
    || report "msb-pr.yml: 'journeys' does not call the shared msb-suite.yml (the nightly and PR tiers must run identical steps)"
  if block_matches "$msb_pr_yml" '^[[:space:]]*[A-Za-z-]+:[[:space:]]*write[[:space:]]*$' \
    || block_matches "$msb_pr_yml" '^[[:space:]]*permissions:[[:space:]]*write-all[[:space:]]*$'; then
    report "msb-pr.yml: grants a write scope (the write token must not reach PR code)"
  fi
  if ! contains_trimmed_block_line "$msb_pr_smoke_block" 'cache-write: false' \
    || ! contains_trimmed_block_line "$msb_pr_journeys_block" 'cache-write: false'; then
    report "msb-pr.yml: does not pass cache-write: false (a pull request must not export the msb build cache)"
  fi
fi
if [[ -f "$MSB_SUITE_YML" ]]; then
  if assert_block_on "$MSB_SUITE_YML" && ! on_has_trigger "$(top_level_on_block "$MSB_SUITE_YML")" workflow_call; then
    report "msb-suite.yml: has no workflow_call trigger (the shared suite body must stay reusable)"
  fi
  if block_matches "$(<"$MSB_SUITE_YML")" '^[[:space:]]*permissions:'; then
    report "msb-suite.yml: declares a permissions block (a called workflow can only reduce the caller's grants)"
  fi
  if ! block_matches_fixed "$(<"$MSB_SUITE_YML")" "name: msb-logs-\${{ inputs.suite }}\${{ inputs.shard && format('-{0}', inputs.shard) || '' }}"; then
    report "msb-suite.yml: the suite logs artifact name does not include the suite and shard (parallel jobs would collide)"
  fi
  if ! block_matches_fixed "$(<"$MSB_SUITE_YML")" "name: msb-journeys-report-\${{ inputs.shard || 'all' }}"; then
    report "msb-suite.yml: the journeys report artifact name does not include the shard (parallel jobs would collide)"
  fi
  block_matches_fixed "$(<"$MSB_SUITE_YML")" "SHARD: \${{ inputs.shard }}" \
    || report "msb-suite.yml: the journeys step does not receive the shard input"
  block_matches_fixed "$(<"$MSB_SUITE_YML")" "SHARD=\"\$SHARD\"" \
    || report "msb-suite.yml: the journeys step does not forward the shard to make"
fi

# The GHCR build-cache package is publicly readable, so a fork PR passes the
# cache ref and imports it anonymously with no token. Only the login is
# same-repo scoped: a fork's read-only token has no `packages` scope. The
# containerd image store still enables whenever a cache ref is passed, because
# a fork needs it for registry cache import too.
integration_cache_from="AGENTS_SANDBOX_IMAGE_CACHE_FROM: \${{ !(github.event_name == 'push' && (github.ref == 'refs/heads/main' || startsWith(github.ref, 'refs/tags/'))) && 'type=registry,ref=ghcr.io/inoio/agents-sandbox:buildcache' || '' }}"
contains_trimmed_line_job() {
  local block="$1" want="$2" line
  while IFS= read -r line; do
    line="${line#"${line%%[![:space:]]*}"}"
    line="${line%"${line##*[![:space:]]}"}"
    [[ "$line" == "$want" ]] && return 0
  done <<<"$block"
  return 1
}
integration_block="$(job_block integration)"
contains_trimmed_line_job "$integration_block" "$integration_cache_from" \
  || report "ci.yml: 'integration' cache-from line must pass the public cache for fork PRs with no same-repo exclusion"
integration_cache_login_if="github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository"
assert_login_step_if "$integration_block" "$integration_cache_login_if" \
  "ci.yml: 'integration' cache login must keep the same-repo guard (a fork PR has no packages scope)"
if [[ -f "$MSB_PR_YML" ]]; then
  msb_pr_cache_ref_lines="$(matching_lines "$(<"$MSB_PR_YML")" '^[[:space:]]*cache-ref:' || true)"
  if [[ "$msb_pr_cache_ref_lines" != *"cache-ref: ghcr.io/inoio/agents-sandbox:msb-buildcache"* ]]; then
    report "msb-pr.yml: cache-ref must pass ghcr.io/inoio/agents-sandbox:msb-buildcache unconditionally (forks import the public cache anonymously)"
  fi
  if [[ "$msb_pr_cache_ref_lines" == *"github.event.pull_request.head.repo"* ]]; then
    report "msb-pr.yml: cache-ref must not restrict forks to same-repo (a fork passes the ref and imports anonymously)"
  fi
fi
if [[ -f "$MSB_SUITE_YML" ]]; then
  msb_suite_cache_login_if="inputs.cache-ref != '' && (github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository)"
  assert_login_step_if "$(workflow_job_block "$MSB_SUITE_YML" msb)" "$msb_suite_cache_login_if" \
    "msb-suite.yml: GHCR cache login must require inputs.cache-ref != '' and a same-repo PR (forks import anonymously)"
  contains_trimmed_line "$MSB_SUITE_YML" "if: \${{ inputs.cache-ref != '' }}" \
    || report "msb-suite.yml: containerd image store must enable whenever inputs.cache-ref != '' (forks need it for registry import)"
fi

# Exactly one cache writer: a ref wider than main lets a release push or tag
# clobber the shared GHCR tag a main push owns.
has_token "$(job_block integration-cache-writer)" "github.ref == 'refs/heads/main'" \
  "ci.yml: 'integration-cache-writer' if: is missing github.ref == 'refs/heads/main' (the build cache must keep exactly one writer, a main push)"
has_token "$(job_block integration-cache-writer)" "needs.changes.outputs.image == 'true'" \
  "ci.yml: 'integration-cache-writer' if: is missing needs.changes.outputs.image == 'true' (the build cache writes only image-affecting changes)"

# Release-branch validation moved into the merge queue; a surviving release-push
# clause on the integration reader would restore the post-merge build the queue
# replaced.
release_clause="$(lines_containing "$(job_block integration)" 'refs/heads/release/' || true)"
if [[ -n "$release_clause" ]]; then
  report "ci.yml: 'integration' must not run on a release-branch push (release validation moved to the merge queue)"
fi

violations=0
while IFS= read -r violation; do
  if [[ "$violation" == v ]]; then
    violations=$((violations + 1))
  fi
done <"$violations_file"
if [[ "$violations" -gt 0 ]]; then
  printf 'ci-guards: %d violation(s) found\n' "$violations"
  exit 1
fi
exit 0
