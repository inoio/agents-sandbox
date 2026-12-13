#!/usr/bin/env bash
# Validate the CI gate's path classification and the workflow-condition invariants.
#
# Four sites classify the same paths as "not code": the `grep -vqE` in
# ci/classify-changes.sh (called by ci.yml's `changes` step), the `paths-ignore`
# lists in mutation.yml and codeql.yml, and the changelog presence rule in
# ci/check-changelog.sh. GitHub cannot compute those lists (a workflow's
# `paths-ignore` is evaluated before any job runs), so each site hardcodes its
# own copy, and nothing else keeps the copies in sync. This checker is that
# something: it derives the exempt set from each site and fails, naming the
# divergent file, when one drifts from the others.
#
# It also enforces the two workflow-condition invariants actionlint does not
# cover: every `github.event_name == '<event>'` / `!= '<event>'` condition names
# an event declared in `on:`, and a declared `on.pull_request.types` repeats the
# pull_request default types (`types:` replaces the default set rather than
# extending it). It checks that every job in every workflow (not only ci.yml)
# carries a `timeout-minutes`, so a job added to a sibling workflow cannot hang
# against the 360-minute default unnoticed.
#
# Finally it pins the release invariants no other gate covers: the release/*
# push trigger, the `tag-guard` job and its place in `release.needs`, and the
# single main-push writer of the GHCR build cache.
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
CLASSIFY_SH="$ROOT/ci/classify-changes.sh"

violations_file="$(mktemp "${TMPDIR:-/tmp}/ci-guards-violations.XXXXXX")"
trap 'rm -f "$violations_file"' EXIT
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

# has_token BLOCK TOKEN MESSAGE: report MESSAGE when BLOCK lacks TOKEN.
has_token() {
  [[ "$1" == *"$2"* ]] || report "$3"
}

# block_matches BLOCK ERE: succeed when BLOCK has a line matching ERE. `grep`
# reads its whole here-string (no `-q`), so the feed cannot die of SIGPIPE.
block_matches() {
  grep -E "$2" >/dev/null <<<"$1"
}

# block_matches_fixed BLOCK STRING: succeed when BLOCK contains STRING.
block_matches_fixed() {
  grep -F "$2" >/dev/null <<<"$1"
}

# executable_shell MODE: print the executable shell of stdin, one logical line
# per output line, dropping comments and the text of quoted literals. A pipeline
# mention inside a comment or a quoted string is not executable code; the code
# inside `$(...)` and backtick substitutions is. A statement ends at a newline,
# a `|` or `&&`/`||`, so the next line's text after those is the same logical
# line and the pipeline patterns see it whole.
#
# Each line is rendered on its own, carrying the quote and `$(...)` state across
# lines (a multi-line string is one string), so a `#` comment always ends at its
# own newline, even one the line ends in a backslash with. A backslash outside a
# comment escapes the next character (an escaped `'` opens no string) unless it
# is the last character of the line, where it joins the next line to this one
# and its own indentation is dropped. Single quotes are literal; `$'...'` is
# ANSI-C quoting, where a backslash escapes the next character as well; a `"`
# keeps its literal text, while `$'...'` and substitutions contribute their
# executable code.
#
# MODE `code` renders for the pipeline patterns. MODE `search` joins a
# continuation without dropping its indentation, so a phrase whose two halves a
# continuation wraps (`a &&` then `b`) still matches once joined.
# shellcheck disable=SC2016 # awk fields and regex anchors, not shell expansions.
executable_shell() {
  awk -v mode_arg="${1:-code}" '
    BEGIN { SQ = "\047"; DQ = "\042"; BT = "\140"; DOLLAR = "\044"; search = (mode_arg == "search") }
    # render_line(   i, c) renders the current line into seg, carrying quote and
    # substitution state across lines.
    function render_line(   i, len) {
      seg = ""
      len = length($0)
      for (i = 1; i <= len; i++) {
        c = substr($0, i, 1)
        if (mode == 1) {
          if (c == SQ) { mode = stack_mode[sp]; sp--; seg = seg " "; prev = SQ }
          continue
        }
        if (mode == 5) {
          if (c == "\\") { i++; continue }
          if (c == SQ) { mode = stack_mode[sp]; sp--; seg = seg " "; prev = SQ }
          continue
        }
        if (mode == 2) {
          if (c == "\\") { i++; continue }
          if (c == DQ) { mode = stack_mode[sp]; sp--; seg = seg " "; prev = DQ; continue }
          if (c == DOLLAR && substr($0, i + 1, 1) == "(") {
            sp++
            stack_mode[sp] = 2
            stack_paren[sp] = 1
            mode = 3
            seg = seg " "
            i++
            continue
          }
          if (c == BT) {
            sp++
            stack_mode[sp] = 2
            mode = 4
            seg = seg " "
            continue
          }
          continue
        }
        if (mode == 3 || mode == 4) {
          if (c == SQ) { sp++; stack_mode[sp] = mode; mode = 1; seg = seg " "; continue }
          if (c == DQ) { sp++; stack_mode[sp] = mode; mode = 2; seg = seg " "; continue }
          if (c == "\\") {
            seg = seg c
            if (i < len) { i++; seg = seg substr($0, i, 1) }
            prev = ""
            continue
          }
          if (mode == 3 && c == "(") { stack_paren[sp]++; seg = seg c; prev = c; continue }
          if (mode == 3 && c == ")") {
            stack_paren[sp]--
            if (stack_paren[sp] == 0) { mode = stack_mode[sp]; sp--; seg = seg " "; prev = ")"; continue }
            seg = seg c
            prev = c
            continue
          }
          if (mode == 4 && c == BT) { mode = stack_mode[sp]; sp--; seg = seg " "; prev = BT; continue }
          if (c == "#" && (prev == "" || prev ~ /[ \t;&|()]/)) break
          seg = seg c
          prev = c
          continue
        }
        if (c == SQ) { sp++; stack_mode[sp] = 0; mode = 1; seg = seg " "; continue }
        if (c == DQ) { sp++; stack_mode[sp] = 0; mode = 2; seg = seg " "; continue }
        if (c == DOLLAR && substr($0, i + 1, 1) == SQ) { sp++; stack_mode[sp] = 0; mode = 5; seg = seg " "; i++; continue }
        if (c == "#" && (prev == "" || prev ~ /[ \t;&|()]/)) break
        if (c == "\\") {
          if (i == len) {
            backslash_at_end = 1
            continue
          }
          seg = seg c
          i++
          seg = seg substr($0, i, 1)
          prev = ""
          continue
        }
        seg = seg c
        prev = c
      }
    }
    # ends_statement: the rendered line finishes its statement unless it ends in
    # a backslash continuation, a `|`, or `&&`/`||`.
    function ends_statement(   rtrimmed) {
      if (backslash_at_end) return 0
      rtrimmed = seg
      sub(/[ \t]+$/, "", rtrimmed)
      return !(rtrimmed ~ /(\|\||&&|\|)$/)
    }
    {
      backslash_at_end = 0
      render_line()
      complete = ends_statement()
      if (length(buf) > 0) {
        buf = buf " " (search && !complete ? seg : (seg ~ /^[ \t]*$/ ? "" : seg))
      } else {
        buf = seg
      }
      if (!complete) next
      if (buf !~ /^[ \t]*$/) print buf
      buf = ""
    }
    # A newline ends the current word, so a `#` at the start of the next line
    # starts a comment even when this line ended in a word character. Keep the
    # quote state (a multi-line string is one string); only the token boundary
    # resets, and a backslash continuation has no boundary to reset.
    { if (backslash_at_end == 0) prev = "" }
    END { if (length(buf) > 0) print buf }
  '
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
    '.idea/**' \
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

# globs_from_changes_regex: the exempt set encoded in ci/classify-changes.sh's
# `grep -vqE` regex. Every top-level alternative in the regex is decoded to a
# glob (a `^(a/|b/|...)` group to its dir globs, `\.md$` to `**.md`,
# `^\.gitignore$` to `.gitignore`); an alternative this derivation cannot model
# fails loudly rather than being silently dropped, so a site that gains an
# exemption it does not model is caught.
globs_from_changes_regex() {
  local line regex alt body
  # `awk … exit`, not a grep quiet-and-stop mode (`-q -m1`) and not a producer
  # into the first-line reader: the reader exits early, the producer loses the
  # write race and dies of SIGPIPE, and `pipefail` turns a real match into exit
  # 141 with no output at all. Whether a grep with `-q -m1` drains its input
  # before exiting is a build property (GNU grep drains it from 3.12 on), so the
  # hazard surfaces on some builds only. `awk` reads every record itself, so
  # nothing is left writing into a closed pipe.
  line="$(awk -F 'grep -vqE' 'NF > 1 { print; exit }' "$CLASSIFY_SH")"
  regex="$(printf '%s\n' "$line" | sed -E "s/.*grep -vqE '([^']*)'.*/\1/")"
  while IFS= read -r alt; do
    if [[ "$alt" =~ ^\^\((.+)\)$ ]]; then
      body="${BASH_REMATCH[1]}"
      dir_prefix_globs "$body"
    elif [[ "$alt" == '\.md$' ]]; then
      printf '%s\n' '**.md'
    elif [[ "$alt" == '^\.gitignore$' ]]; then
      printf '%s\n' '.gitignore'
    else
      report "ci/classify-changes.sh: changes gate regex has an unrecognized alternative '$alt'"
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
    # clause carries its negation in the `!=` operator itself.
    if [[ "$expr" =~ \!=\ *\"\.gitignore\" ]]; then
      printf '%s\n' '.gitignore'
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
  local site="$1" file="$2" expected="$3" block="" line n=0 globs raw found
  raw="$(globs_from_paths_ignore "$file")"
  if [[ -n "$raw" ]]; then
    found=$((1 + $(printf '%s\n' "$raw" | grep -c '^--block--$' || true)))
  else
    found=0
  fi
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
  n=$((n + 1))
  globs="$(printf '%s' "$block" | LC_ALL=C sort -u)"
  assert_canonical "$site block $n" "$globs"
  [[ "$found" -eq "$expected" ]] \
    || report "$site: expected $expected paths-ignore block(s), found $found"
}

assert_canonical ci/classify-changes.sh "$(globs_from_changes_regex | LC_ALL=C sort -u)"
assert_paths_ignore_blocks mutation.yml "$MUTATION_YML" 1
assert_paths_ignore_blocks codeql.yml "$CODEQL_YML" 2
assert_canonical check-changelog.sh "$(globs_from_changelog_check | LC_ALL=C sort -u)"

# The changelog rule's extra exemption is easy to drop by accident; keep it.
grep -qF '_test\.go$' "$CHANGELOG_CHECK" \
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
  grep -oE "github\.event_name[[:space:]]*[!=]=[[:space:]]*'[a-z_]+'" "$CI_YML" \
    | sed -E "s/.*'([a-z_]+)'/\1/" | LC_ALL=C sort -u
)"

while IFS= read -r event; do
  [[ -n "$event" ]] || continue
  contains_line "$declared_events" "$event" \
    || report "ci.yml: github.event_name is compared to '$event', which is not declared in on:"
done <<<"$used_events"

# The `types:` block as written, in either the flow form
# (`types: [opened, ...]`) or the block form (a `types:` line followed by
# indented `- item` lines), joined for matching below.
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
  ' "$CI_YML"
)"
if [[ -n "$types_block" ]]; then
  for default_type in opened synchronize reopened; do
    block_matches "$types_block" "(^|[^a-z_])$default_type([^a-z_]|$)" \
      || report "ci.yml: on.pull_request.types omits the default type '$default_type' (declaring types: replaces the default set)"
  done
  # `labeled` is not a pull_request default, but it is what opts a PR into the
  # podman integration job, so declaring types: must keep it too.
  block_matches "$types_block" '(^|[^a-z_])labeled([^a-z_]|$)' \
    || report "ci.yml: on.pull_request.types omits 'labeled', which opts a PR into the podman integration job"
else
  # No `types:` block is not "nothing to check": the pull_request defaults
  # return, `labeled` is gone, and the podman opt-in can never fire. Deleting
  # the block would otherwise slip past every check above.
  if contains_line "$declared_events" pull_request; then
    report "ci.yml: on.pull_request declares no types: list (the default types return and 'labeled' is absent, so the podman opt-in can never fire)"
  fi
fi

# --- Fast-path and fail-closed workflow invariants. ---------------------------
#
# The `changes` gate emits three outputs, `code`, `exec`, and `harness`, all derived from the
# shared `ci/event-base.sh` base and classified by the tested
# `ci/classify-changes.sh`: the Go jobs gate on `merge_group || exec` (a docs-only
# change is inert for them too), the integration jobs on `code`. These invariants
# tie that shape down. A job that re-inlines the merge-base, swallows a failed
# diff, drops the `docs/` exec rule, inlines classification, forgets a `needs:`,
# loses its timeout, drops its job-level `!cancelled()`, or reverts a consumer to
# `== 'true'` silently undoes the optimization or the fail-closed behavior. Every
# message names the job (or the classifier) and the missing token.

# job_block JOB: print JOB's block (its `  <job>:` line's body up to the next
# top-level job key). Scoping to the block keeps a job-local assertion honest:
# the `changelog` job legitimately keeps a `git diff ... || true`, and a
# whole-file grep would false-positive on it.
workflow_job_block() {
  awk -v want="$2" '
    /^jobs:[[:space:]]*$/ { in_jobs = 1; next }
    in_jobs && /^[^[:space:]]/ { in_jobs = 0 }
    in_jobs && /^  [A-Za-z0-9_-]+:[[:space:]]*$/ {
      name = $0
      sub(/^  /, "", name)
      sub(/:.*$/, "", name)
      if (name == want) { in_job = 1; next }
      if (in_job) exit
      next
    }
    in_job { print }
  ' "$1"
}

job_block() {
  workflow_job_block "$CI_YML" "$1"
}

# job_names: every job key under `jobs:`, in order (the `on:` events share the
# two-space indent, so the section boundary has to be tracked).
workflow_job_names() {
  awk '
    /^jobs:[[:space:]]*$/ { in_jobs = 1; next }
    in_jobs && /^[^[:space:]]/ { in_jobs = 0 }
    in_jobs && /^  [A-Za-z0-9_-]+:[[:space:]]*$/ {
      name = $0
      sub(/^  /, "", name)
      sub(/:.*$/, "", name)
      print name
    }
  ' "$1"
}

job_names() {
  workflow_job_names "$CI_YML"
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

# Presence is a pull-request gate. `main` and `release/*` accept no change
# without a pull request (the protect rulesets have no bypass actors), so the
# push and tag runs add nothing. The merge queue needs the required check to
# report, but every constituent PR already passed presence and slug, so the
# queue runs the shape rule only.
changelog_block="$(job_block changelog)"
has_token "$changelog_block" '--changed /tmp/changed.txt' \
  "ci.yml: 'changelog' does not pass the pull request's changed list"
has_token "$changelog_block" "--author \"\$PR_AUTHOR\"" \
  "ci.yml: 'changelog' does not pass the pull request's author for the dependency-bot exemption"
changelog_if="$(printf '%s\n' "$changelog_block" | grep -E '^    if:' || true)"
if ! block_matches "$changelog_if" "github.event_name == 'pull_request'"; then
  report "ci.yml: 'changelog' does not run for a pull_request"
fi
if ! block_matches "$changelog_if" "github.event_name == 'merge_group'"; then
  report "ci.yml: 'changelog' does not run for a merge_group"
fi

# The merge-queue step must be shape-only: presence there would re-derive a
# batch diff the PR gate already covered, and has no single pull-request author.
shape_step="$(printf '%s\n' "$changelog_block" | awk '
  /^[[:space:]]*- name: Check fragment shape/ { in_step = 1; next }
  in_step && /^[[:space:]]*- name:/ { exit }
  in_step { print }
')"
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

# Classification lives in the tested ci/classify-changes.sh, never inline: a
# producer piped into grep's quiet mode fails open once the list outgrows the
# pipe buffer (the producer dies of SIGPIPE, pipefail reads 141 as a non-match,
# and every required job is skipped). The `changes` step must call the script.
has_token "$changes_block" 'ci/classify-changes.sh' \
  "ci.yml: 'changes' does not call ci/classify-changes.sh (classification must not be inline)"

# A `git diff ... || true` in `changes` hides a failed diff, so the fail-closed
# branch never runs and the gate can run nothing.
if block_matches "$changes_block" 'git diff.*\|\|[[:space:]]*true'; then
  report "ci.yml: 'changes' keeps a 'git diff ... || true' that hides a failed diff"
fi

# The exec rule and its derivation from code live in the classifier: a docs/
# change runs the Go jobs (a default-suite test reads docs/), an execution-inert
# change skips them.
classify_content="$(cat "$CLASSIFY_SH" 2>/dev/null || true)"
has_token "$classify_content" "grep -qE '^docs/'" \
  "ci/classify-changes.sh: missing the exec rule grep -qE '^docs/'"
# shellcheck disable=SC2016 # literal '[ "$code" = true ]' token, not an expansion
has_token "$classify_content" '[ "$code" = true ]' \
  "ci/classify-changes.sh: does not derive exec from code (missing [ \"\$code\" = true ])"
# It must read the file directly: any producer piped into grep's quiet mode
# fails open on a list larger than the pipe buffer (the producer dies of SIGPIPE
# and pipefail reads the 141 as a non-match). Producer-agnostic — `printf`,
# `cat`, `git diff`, … — and the `([^|]|^)\|` prefix keeps it from matching the
# `|| grep -q` of a logical OR, so the classifier's own exec-rule line is not a
# false positive.
quiet_grep_pipe='([^|]|^)\|[^|]*grep[[:space:]]+-[[:alpha:]]*q'
if grep -qE "$quiet_grep_pipe" "$CLASSIFY_SH"; then
  report "ci/classify-changes.sh: pipes a producer into grep -q (a list past the pipe buffer fails open)"
fi

# The same hazard in the `changes` step's own inline shell: a future
# `git diff … | grep -q` classification would fail open exactly as the old
# inline form did. Prepare the executable view first, so quoted literals and
# comments cannot spoof or hide the pipeline.
changes_code="$(printf '%s\n' "$changes_block" | executable_shell)"
if block_matches "$changes_code" "$quiet_grep_pipe"; then
  report "ci.yml: 'changes' pipes a producer into grep -q (a list past the pipe buffer fails open)"
fi

# `head` is the same SIGPIPE hazard without grep's quiet mode: it exits after
# its line, the producer loses the write race and dies of SIGPIPE, and pipefail
# turns a successful command into exit 141. A producer piped into it in the
# `changes` step (or anywhere in this checker) reddens CI under load.
producer_into_head='[^|]\|[[:space:]]*head([^[:alnum:]_]|$)'
if block_matches "$changes_code" "$producer_into_head"; then
  report "ci.yml: 'changes' pipes a producer into head (early exit can kill the producer with SIGPIPE and fail the step under pipefail)"
fi

# The checker is not exempt from the hazard it enforces elsewhere: scan its own
# executable text for a producer piped straight into grep's quiet mode or into
# `head`. Quoted literals and inline comments are dropped by the same
# preprocessor, so the pattern's own definition and its diagnostic cannot trip
# the scan. `grep` here reads the whole here-string (no `-q`), so it cannot
# itself trip the pattern it detects.
#
# The `head` scan reads the view once and searches it in a here-string, where
# grep's own early exit has nothing to starve: a pipeline would put the
# producer's output on the wire, and whichever stage stopped first would be the
# only one that has to be right about draining it.
self_code="$(executable_shell <"${BASH_SOURCE[0]}")"
self_quiet_grep_pipe='([^|]|^)\|[[:space:]]*grep[[:space:]]+-[[:alpha:]]*q'
if grep -E "$self_quiet_grep_pipe" >/dev/null <<<"$self_code"; then
  report "ci/check-ci-guards.sh itself pipes a producer into grep -q (a real match can fail open under load)"
fi
if grep -E "$producer_into_head" >/dev/null <<<"$self_code"; then
  report "ci/check-ci-guards.sh itself pipes a producer into head (early exit can kill the producer with SIGPIPE and fail the run under pipefail)"
fi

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
  "ci.yml: 'changes' is missing the forced-full-set rule refs/tags/ (a release tag must force code=true, exec=true, and harness=true)"

# The `harness` output gates the KVM-only msb suite. The gate job must expose it
# and the classify step must parse it; the msb PR workflow re-runs the same
# classifier, so a dropped output would silently skip the suite everywhere.
# shellcheck disable=SC2016 # the workflow expression is literal text, not a shell expansion.
has_token "$changes_block" 'harness: ${{ steps.filter.outputs.harness }}' \
  "ci.yml: 'changes' does not expose the harness output"
has_token "$changes_block" 's/^harness=//p' \
  "ci.yml: 'changes' does not parse the classifier's harness output"

# The four Go jobs depend on the changes gate.
for job in lint test race deadcode; do
  needs_line="$(printf '%s\n' "$(job_block "$job")" | grep -E '^    needs:' || true)"
  if [[ "$needs_line" != *changes* ]]; then
    report "ci.yml: '$job' needs: does not include 'changes'"
  fi
done

# Every required Go job must always run: GitHub reports a skipped required check
# as Success, so the job-level `if` stays `!cancelled()` — a status-check
# function, which keeps the job running when the `changes` dependency was skipped
# on a merge group. A bare `success()` (the default) or a missing `if` would
# skip it and still report Success, so the queue could pass without running.
for job in lint test race deadcode; do
  job_if="$(printf '%s\n' "$(job_block "$job")" | grep -E '^    if:' || true)"
  if [[ "$job_if" != *'!cancelled()'* ]]; then
    report "ci.yml: '$job' job-level if: is missing !cancelled() (a skipped required check reports Success)"
  fi
done

# Every exec-gated body step must keep `merge_group` running (the queue) and
# skip only on an execution-inert changeset. Every one, not just one of them: a
# job with several gated steps (test has three) would otherwise hide a single
# step that lost the merge_group fast path behind a sibling that kept it.
for job in lint test race deadcode; do
  gate_lines="$(
    printf '%s\n' "$(job_block "$job")" \
      | grep -E '^        if:' | grep -F "needs.changes.outputs.exec != 'false'" || true
  )"
  if [[ -z "$gate_lines" ]]; then
    report "ci.yml: '$job' body-step if: is missing needs.changes.outputs.exec != 'false'"
    continue
  fi
  # `awk` counts, not `grep -c`: a GNU grep that stops early on its own may read
  # a whole here-string or not; `awk` reads every record, so neither count can
  # come back 141 on a build where grep stops at its last match.
  gate_count="$(printf '%s\n' "$gate_lines" | awk 'NF { n++ } END { print n + 0 }')"
  # shellcheck disable=SC2016 # awk field and program, not shell expansions.
  group_count="$(printf '%s\n' "$gate_lines" | awk 'index($0, "merge_group") { n++ } END { print n + 0 }')"
  [[ "$group_count" -eq "$gate_count" ]] \
    || report "ci.yml: '$job' body-step if: is missing merge_group on $((gate_count - group_count)) of $gate_count gated step(s) (the gate must keep the merge queue running)"
done

# The code-affecting integration jobs gate on code, not the rawer exec.
for job in integration integration-cache-writer vulncheck; do
  has_token "$(job_block "$job")" "needs.changes.outputs.code != 'false'" \
    "ci.yml: '$job' if: is missing needs.changes.outputs.code != 'false'"
done

# Every job in every workflow bounds itself with a timeout; a hung job otherwise
# burns a runner for the default 360 minutes. Scanning every workflow, not just
# ci.yml, is what keeps a job added to a sibling workflow from slipping through.
# A job that calls a reusable workflow is exempt: GitHub does not support
# `timeout-minutes` on it, and the called workflow's own jobs carry theirs.
while IFS=$'\t' read -r file job; do
  [[ -n "$file" ]] || continue
  block="$(workflow_job_block "$file" "$job")"
  block_matches "$block" '^    uses:' && continue
  block_matches "$block" '^    timeout-minutes:[[:space:]]*[0-9]+' \
    || report "$(basename "$file"): '$job' is missing a job-level timeout-minutes"
done < <(
  for file in "$ROOT"/.github/workflows/*.yml; do
    [[ -f "$file" ]] || continue
    while IFS= read -r job; do
      [[ -n "$job" ]] && printf '%s\t%s\n' "$file" "$job"
    done <<<"$(workflow_job_names "$file")"
  done
)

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
# Five facts keep the release pipeline honest, and no other gate pins them: a
# push to a release branch triggers CI (so a patch reaches a tag only through a
# checked ref), a `tag-guard` job gates a release tag on main or a release branch,
# the release waits on the guard *and* the full check set (`tag-guard`, `lint`,
# `test`, `race`, `deadcode`, `integration`, `integration-podman`, `hermetic`)
# before publishing, and the GHCR
# build cache keeps exactly one writer (a main push). A silent edit — dropping the
# branch trigger, deleting the guard, unbundling the guard or a check from
# `release.needs`, or widening the writer's ref — reopens the hole the design
# closed. Each message names the job and the missing token.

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

if ! block_matches_fixed "$(push_branches)" 'release/*'; then
  report "ci.yml: on.push.branches does not include 'release/*' (a release-branch push must run the required checks)"
fi

# The guard job's own gate is what stops a tag on nothing/another branch. Scope
# the token to the `if:` line: a whole-block grep would pass on a job that
# un-gated itself while leaving the phrase in a comment or `name:`.
if contains_line "$(job_names)" 'tag-guard'; then
  tag_guard_if="$(printf '%s\n' "$(job_block tag-guard)" | grep -E '^    if:' || true)"
  if [[ "$tag_guard_if" != *"startsWith(github.ref, 'refs/tags/')"* ]]; then
    report "ci.yml: 'tag-guard' if: is missing startsWith(github.ref, 'refs/tags/') (the guard must run on a release tag)"
  fi
else
  report "ci.yml: the 'tag-guard' job is missing (a release tag must be gated on main or a release branch)"
fi

# A release must name every gate in `needs:`: the ancestry guard and the whole
# check set. Dropping the guard starts the release before the tag's ancestry is
# proven; dropping a check (e.g. `integration`) publishes without the
# from-scratch build. Each missing token is reported on its own.
release_needs="$(printf '%s\n' "$(job_block release)" | grep -E '^    needs:' || true)"
if [[ -z "$release_needs" ]]; then
  report "ci.yml: 'release' has no needs: list (the release must wait on the tag guard and the check set)"
else
  for required in tag-guard lint test race deadcode integration integration-podman hermetic; do
    # Match the token as a whole list element, so `integration` cannot be
    # satisfied by the `integration-podman` substring.
    if ! block_matches "$release_needs" "(^|[^A-Za-z0-9_-])${required}([^A-Za-z0-9_-]|\$)"; then
      report "ci.yml: 'release' needs: does not include '$required' (the release must wait on $required)"
    fi
  done
fi

# The signer must cover exactly the targets the release builds: a target added
# to `release` alone would be published without an attestation, because the
# `attest` download simply never asks for it.
release_targets="$(printf '%s\n' "$(job_block release)" | sed -n 's/^[[:space:]]*- target: //p' | sort)"
attest_targets="$(printf '%s\n' "$(job_block attest)" | sed -n 's/^[[:space:]]*target: \[\(.*\)\]$/\1/p' | tr ',' '\n' | tr -d ' ' | sort)"
if [[ "$release_targets" != "$attest_targets" ]]; then
  report "ci.yml: 'attest' matrix targets do not match 'release' matrix targets (a release target added alone would ship unattested)"
fi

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

# --- The hosted msb workflows. -------------------------------------------------
#
# The KVM-only suites are one body (`msb-suite.yml`) shared by two callers that
# split the token: `msb.yml` is the nightly/dispatch acceptance tier and the
# only writer of the suite's BuildKit cache ref (`:msb-buildcache`), so it raises
# `packages: write` and must stay off the pull_request event, or a PR would run
# behind the write token; it must also keep a schedule or a manual trigger.
# `msb-pr.yml` is the path-scoped PR signal: it must keep its pull_request
# trigger, gate the suite on the classifier's `harness` output, and skip the
# suite on a merge_group while still declaring the trigger so the required check
# reports. It must hold no write scope — it calls the suite with
# `cache-write: false`. `msb-suite.yml` must declare no permissions
# block, because a called workflow can only reduce the caller's grants, so one
# there would either strip the nightly's export or grant it to the PR caller.
# Checkouts without a file are not checked.
MSB_YML="$ROOT/.github/workflows/msb.yml"
MSB_PR_YML="$ROOT/.github/workflows/msb-pr.yml"
MSB_SUITE_YML="$ROOT/.github/workflows/msb-suite.yml"
msb_suite_use='^[[:space:]]*uses:[[:space:]]*\./\.github/workflows/msb-suite\.yml[[:space:]]*$'
if [[ -f "$MSB_YML" ]]; then
  msb_on="$(top_level_on_block "$MSB_YML")"
  msb_yml="$(<"$MSB_YML")"
  if block_matches "$msb_on" "^[[:space:]]*[\"']?pull_request[\"']?[[:space:]]*:"; then
    report "msb.yml: declares pull_request but holds packages: write (the write token must not reach PR code)"
  fi
  if ! block_matches "$msb_on" "^[[:space:]]*[\"']?(schedule|workflow_dispatch)[\"']?[[:space:]]*:"; then
    report "msb.yml: has neither a schedule nor a workflow_dispatch trigger (a host-only acceptance tier must stay off the merge path)"
  fi
  block_matches "$msb_yml" "$msb_suite_use" \
    || report "msb.yml: does not call the shared msb-suite.yml (the nightly and PR tiers must run identical steps)"
  block_matches "$msb_yml" '^[[:space:]]*packages:[[:space:]]*write[[:space:]]*$' \
    || report "msb.yml: no longer holds packages: write (the nightly is the only writer of the msb build cache)"
  block_matches "$msb_yml" '^[[:space:]]*cache-write:[[:space:]]*true[[:space:]]*$' \
    || report "msb.yml: no longer exports the msb build cache (cache-write: true is missing)"
fi
if [[ -f "$MSB_PR_YML" ]]; then
  msb_pr_on="$(top_level_on_block "$MSB_PR_YML")"
  msb_pr_yml="$(<"$MSB_PR_YML")"
  if ! block_matches "$msb_pr_on" "^[[:space:]]*[\"']?pull_request[\"']?[[:space:]]*:"; then
    report "msb-pr.yml: has no pull_request trigger (the advisory PR signal is gone)"
  fi
  if ! block_matches "$msb_pr_on" "^[[:space:]]*[\"']?merge_group[\"']?[[:space:]]*:"; then
    report "msb-pr.yml: does not declare merge_group (a required check must report on the merge queue; the suite stays skipped there)"
  fi
  if ! block_matches_fixed "$msb_pr_yml" "ci/classify-changes.sh"; then
    report "msb-pr.yml: no harness gate (the suite must be gated by ci/classify-changes.sh, not run on every pull request)"
  fi
  if ! block_matches_fixed "$msb_pr_yml" "ci/event-base.sh"; then
    report "msb-pr.yml: the harness gate does not call ci/event-base.sh (the merge-base must not be re-inlined)"
  fi
  msb_pr_job_if="$(printf '%s\n' "$(workflow_job_block "$MSB_PR_YML" msb)" | grep -E '^    if:' || true)"
  if [[ "$msb_pr_job_if" != *"needs.harness.outputs.required == 'true'"* ]]; then
    report "msb-pr.yml: the msb job is not gated on needs.harness.outputs.required == 'true'"
  fi
  if [[ "$msb_pr_job_if" != *"github.event_name != 'merge_group'"* ]]; then
    report "msb-pr.yml: the msb job does not skip a merge_group (the queue must not run the suite)"
  fi
  if block_matches "$msb_pr_yml" '^[[:space:]]*[A-Za-z-]+:[[:space:]]*write[[:space:]]*$' \
    || block_matches "$msb_pr_yml" '^[[:space:]]*permissions:[[:space:]]*write-all[[:space:]]*$'; then
    report "msb-pr.yml: grants a write scope (the write token must not reach PR code)"
  fi
  block_matches "$msb_pr_yml" "$msb_suite_use" \
    || report "msb-pr.yml: does not call the shared msb-suite.yml (the nightly and PR tiers must run identical steps)"
  block_matches "$msb_pr_yml" '^[[:space:]]*cache-write:[[:space:]]*false[[:space:]]*$' \
    || report "msb-pr.yml: does not pass cache-write: false (a pull request must not export the msb build cache)"
fi
if [[ -f "$MSB_SUITE_YML" ]]; then
  if ! block_matches "$(top_level_on_block "$MSB_SUITE_YML")" "^[[:space:]]*[\"']?workflow_call[\"']?[[:space:]]*:"; then
    report "msb-suite.yml: has no workflow_call trigger (the shared suite body must stay reusable)"
  fi
  if block_matches "$(<"$MSB_SUITE_YML")" '^[[:space:]]*permissions:'; then
    report "msb-suite.yml: declares a permissions block (a called workflow can only reduce the caller's grants)"
  fi
fi

# Exactly one cache writer: a ref wider than main lets a release push or tag
# clobber the shared GHCR tag a main push owns.
has_token "$(job_block integration-cache-writer)" "github.ref == 'refs/heads/main'" \
  "ci.yml: 'integration-cache-writer' if: is missing github.ref == 'refs/heads/main' (the build cache must keep exactly one writer, a main push)"

# The reader's release-push clause must carry the same `code` gate as the main
# push's build, so a docs-only release push skips a build. The whole-block token
# check above passes on the pull_request clause, so this must scope to the
# release clause itself: the `if:` block as written, read with its expressions
# intact, so `refs/heads/release/` in the `on.push.branches` list or a comment
# cannot stand in for the clause.
release_clause="$(printf '%s\n' "$(job_block integration)" | grep -F 'refs/heads/release/' || true)"
if [[ -z "$release_clause" ]]; then
  report "ci.yml: 'integration' if: is missing refs/heads/release/ (a release-branch push must run the build)"
elif [[ "$release_clause" != *"needs.changes.outputs.code != 'false'"* ]]; then
  report "ci.yml: 'integration' release-push clause is missing needs.changes.outputs.code != 'false'"
fi

violations="$(grep -c '^v$' "$violations_file" || true)"
if [[ "$violations" -gt 0 ]]; then
  printf 'ci-guards: %d violation(s) found\n' "$violations"
  exit 1
fi
exit 0
