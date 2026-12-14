#!/usr/bin/env bash
# Refuse non-portable toolchain use in the tracked shell scripts.
#
# The repo's shell scripts run on Linux and macOS, but macOS ships bash 3.2 and
# a BSD userland without the GNU commands and flags (no `timeout`, no `sed -i`,
# no `stat -c`, no GNU checksums). CI runs on `ubuntu-latest` only, so nothing
# in CI exercises that platform. Shellcheck checks shell semantics (sh vs bash),
# and actionlint shellchecks the workflow `run:` blocks, but neither knows
# whether an external command or flag exists on the other platform.
#
# This checker is a lexical scan, not a shell parser. A construct is a hit only
# at command position: the start of the input, or after `;`, `&`, `|`, `&&`,
# `||`, `(`, `{`, a backtick, or a leading shell keyword (`if`, `while`,
# `until`, `then`, `else`, `elif`, `do`, `!`, `time`), allowing whitespace and
# `command`/`env VAR=value` prefixes. An argument, a quoted word, or prose is
# not a hit. A command assembled from a variable slips past, because the scan
# does not model substitution. A construct inside a command word (a `$(...)`
# body, an `awk` program) is still scanned because the separators split it.
#
# Whole-line comments are skipped, and so is a trailing comment: a `#` starts
# one only at the start of a word outside single and double quotes, so `"see #1"`
# keeps the rest of its line in the scan. A hit opts out with a marker comment
# on the offending line or on the line directly above: the word
# `portability:allow`, the rule name the finding printed, and a required reason.
# See `.operator-shared/guides/shell-portability.md`.
#
# Usage: ci/check-shell-portability.sh [-h|--help] [ROOT]
#   ROOT defaults to the repository root; the test harness passes a fixture root.
#
# Exit status: 0 when no finding is reported, 1 on a finding, 2 on a usage or
# setup error.
#
# Rule table. One line per rule, RULE;KIND;SUBJECT;PATTERN:
#   command - SUBJECT is a command word, matched at command position.
#   flag    - SUBJECT is a command word; PATTERN is an ERE that must match the
#             same command segment (the text up to the next separator).
#   text    - PATTERN is an ERE matched against every command segment.
# Extending the list is one line inside the bounded block.

# >>> shell-portability rule table >>>
# gnu-only-command;command;timeout;
# gnu-only-command;command;setsid;
# gnu-only-command;command;flock;
# gnu-only-flag;flag;sed;[[:space:]]-[[:alnum:]]*i;
# gnu-only-flag;flag;date;[[:space:]]-[[:alnum:]]*d;
# gnu-only-flag;flag;grep;[[:space:]]-[[:alnum:]]*P;
# gnu-only-flag;flag;readlink;[[:space:]]-[[:alnum:]]*f;
# gnu-only-flag;flag;stat;[[:space:]]-[[:alnum:]]*c;
# gnu-only-flag;flag;sort;[[:space:]]-[[:alnum:]]*V;
# gnu-only-flag;flag;xargs;[[:space:]]-[[:alnum:]]*r;
# gnu-only-flag;flag;find;[[:space:]]-printf;
# gnu-only-flag;flag;base64;[[:space:]]-[[:alnum:]]*w;
# gnu-only-flag;flag;mktemp;[[:space:]]--tmpdir;
# gnu-only-checksum;command;md5sum;
# gnu-only-checksum;command;sha1sum;
# gnu-only-checksum;command;sha256sum;
# bash-4-feature;command;mapfile;
# bash-4-feature;command;readarray;
# bash-4-feature;flag;declare;[[:space:]]-[[:alnum:]]*A;
# bash-4-feature;flag;local;[[:space:]]-[[:alnum:]]*A;
# bash-4-feature;flag;wait;[[:space:]]-[[:alnum:]]*n;
# bash-4-feature;text;;\$\{[A-Za-z_][A-Za-z0-9_]*,,
# bash-4-feature;text;;\$\{[A-Za-z_][A-Za-z0-9_]*\^\^
# bash-4-feature;text;;(^|[^A-Za-z0-9_])EPOCHSECONDS([^A-Za-z0-9_]|$)
# bash-4-feature;text;;(^|[^A-Za-z0-9_])EPOCHREALTIME([^A-Za-z0-9_]|$)
# <<< shell-portability rule table <<<

set -euo pipefail

SCRIPT="${BASH_SOURCE[0]}"

usage() {
  cat <<'USAGE'
Usage: ci/check-shell-portability.sh [-h|--help] [ROOT]

Scan every tracked *.sh under ROOT (default: the repository root) for
GNU-only commands and flags, GNU-only checksums, and bash-4 features, and
report each finding as `path:line: rule: text`.

A finding opts out with a marker comment on the offending line or the line
directly above: the word portability:allow, the rule name the finding
printed, and a required reason.
USAGE
}

case "${1:-}" in
  -h|--help)
    usage
    exit 0
    ;;
  -*)
    printf 'shell-portability: unknown option: %s\n' "$1" >&2
    usage >&2
    exit 2
    ;;
esac
if [[ $# -gt 1 ]]; then
  printf 'shell-portability: unexpected argument: %s\n' "$2" >&2
  usage >&2
  exit 2
fi

ROOT="${1:-$(cd "$(dirname "$SCRIPT")/.." && pwd)}"

rule_table="$(awk '
  /^# >>> shell-portability rule table >>>$/ { in_table = 1; next }
  /^# <<< shell-portability rule table <<<$/ { in_table = 0; next }
  in_table {
    line = $0
    sub(/^#[[:space:]]*/, "", line)
    sub(/[[:space:]]+$/, "", line)
    if (line != "") print line
  }
' "$SCRIPT")"
if [[ -z "$rule_table" ]]; then
  printf 'shell-portability: the rule table is missing from %s\n' "$SCRIPT" >&2
  exit 2
fi

if ! toplevel="$(git -C "$ROOT" rev-parse --show-toplevel 2>/dev/null)"; then
  printf 'shell-portability: not a git checkout: %s\n' "$ROOT" >&2
  exit 2
fi

list="$(mktemp "${TMPDIR:-/tmp}/shell-portability-list.XXXXXX")"
trap 'rm -f "$list"' EXIT
# -z keeps a non-ASCII path intact (git C-quotes it otherwise); the list is
# turned into newline-separated records because the scanner opens each file
# itself. A *.sh path holding a newline is not supported.
if ! git -C "$toplevel" ls-files -z --full-name '*.sh' | tr '\0' '\n' >"$list"; then
  printf 'shell-portability: cannot list the tracked shell scripts under %s\n' "$toplevel" >&2
  exit 2
fi

status=0
# ENVIRON, not -v: awk's -v processes backslash escapes, and the patterns carry
# literal `\$`, `\{`, and `\^`.
findings="$(RULES="$rule_table" awk -v root="$toplevel" '
  function trim(s) {
    sub(/^[[:space:]]+/, "", s)
    sub(/[[:space:]]+$/, "", s)
    return s
  }

  function report(file, lineno, rule, text) {
    printf "%s:%d: %s: %s\n", file, lineno, rule, text
    findings++
  }

  function allowed(set, rule) {
    return index(set, "|" rule "|") > 0
  }

  # comment_start returns the 1-based index of the `#` that starts a comment -
  # the first one outside single and double quotes at the start of a word - or 0.
  # A quoted `#` is data (`"see #1"`), and a `#` inside a word is not a comment
  # (`${var#prefix}`).
  function comment_start(s,   i, c, quote, n) {
    quote = ""
    n = length(s)
    for (i = 1; i <= n; i++) {
      c = substr(s, i, 1)
      if (quote == SQUOTE) {
        if (c == SQUOTE) quote = ""
        continue
      }
      if (quote == "\"") {
        if (c == "\\") { i++; continue }
        if (c == "\"") quote = ""
        continue
      }
      if (c == "\\") { i++; continue }
      if (c == SQUOTE || c == "\"") { quote = c; continue }
      if (c == "#" && (i == 1 || substr(s, i - 1, 1) ~ /[[:space:]]/)) return i
    }
    return 0
  }

  function is_rule(name,   i) {
    for (i = 1; i <= nrules; i++) {
      if (rname[i] == name) return 1
    }
    return 0
  }

  # marker_allowed returns the allow set a marker comment names, reporting an
  # unusable marker (no reason, or an unknown rule) as a finding of its own.
  function marker_allowed(comment, file, lineno,   rest, rule, reason) {
    rest = comment
    sub(/^[[:space:]]*#[[:space:]]*/, "", rest)
    rest = trim(rest)
    if (rest !~ /^portability:allow([[:space:]]|$)/) return ""
    sub(/^portability:allow/, "", rest)
    rest = trim(rest)
    if (rest == "") {
      report(file, lineno, "allow-marker", "missing a reason (portability:allow <rule> <reason>)")
      return ""
    }
    split(rest, fields, /[[:space:]]+/)
    rule = fields[1]
    reason = rest
    sub(/^[^[:space:]]+[[:space:]]*/, "", reason)
    reason = trim(reason)
    if (reason == "") {
      report(file, lineno, "allow-marker", "missing a reason for rule " rule)
      return ""
    }
    if (!is_rule(rule)) {
      report(file, lineno, "allow-marker", "unknown rule " rule)
      return ""
    }
    return "|" rule "|"
  }

  # strip_prefixes removes assignment, keyword, and command/env prefixes so the
  # next word is the command word. An assignment-only segment has no command.
  function strip_prefixes(s,   rounds) {
    for (rounds = 0; rounds < 20; rounds++) {
      if (s ~ /^(command|builtin|if|while|until|then|else|elif|do|time)[[:space:]]+/) {
        sub(/^(command|builtin|if|while|until|then|else|elif|do|time)[[:space:]]+/, "", s)
        continue
      }
      if (s ~ /^![[:space:]]+/) {
        sub(/^![[:space:]]+/, "", s)
        continue
      }
      if (s ~ /^env[[:space:]]+/) {
        sub(/^env[[:space:]]+/, "", s)
        continue
      }
      if (s ~ /^[A-Za-z_][A-Za-z0-9_]*=[^[:space:]]*[[:space:]]+/) {
        sub(/^[A-Za-z_][A-Za-z0-9_]*=[^[:space:]]*[[:space:]]+/, "", s)
        continue
      }
      if (s ~ /^[A-Za-z_][A-Za-z0-9_]*=/) return ""
      break
    }
    return s
  }

  BEGIN {
    # The awk program is single-quoted by the shell, so the single quote is
    # built here rather than written literally.
    SQUOTE = sprintf("%c", 39)
    nrules = 0
    n = split(ENVIRON["RULES"], table_lines, "\n")
    for (i = 1; i <= n; i++) {
      if (table_lines[i] == "") continue
      entry = table_lines[i]
      sub(/;$/, "", entry)
      if ((field_count = split(entry, fields, "[;]")) < 3) {
        printf "shell-portability: malformed rule table line: %s\n", table_lines[i] > "/dev/stderr"
        exit 2
      }
      nrules++
      rname[nrules] = fields[1]
      rkind[nrules] = fields[2]
      rsubject[nrules] = fields[3]
      rpattern[nrules] = (field_count >= 4) ? fields[4] : ""
    }
    findings = 0
    read_failed = 0
  }

  {
    file = $0
    if (file == "") next
    path = root "/" file
    lineno = 0
    carry = ""
    while (1) {
      # A read failure must not read as a clean file: -1 is an error, 0 is EOF.
      if ((read_status = (getline line < path)) < 0) {
        printf "shell-portability: cannot read %s\n", path > "/dev/stderr"
        read_failed = 1
        break
      }
      if (read_status == 0) break
      lineno++
      sub(/\r$/, "", line)
      text = trim(line)
      allowed_rules = carry
      carry = ""
      code = line

      if (code ~ /^[[:space:]]*#[[:space:]]*portability:allow([[:space:]]|$)/) {
        carry = marker_allowed(substr(code, index(code, "#") + 1), file, lineno)
        continue
      }
      if (code ~ /^[[:space:]]*#/) continue

      # The comment, marker or prose, starts at the first unquoted `#` at the
      # start of a word; the code before it is what the scan reads.
      if ((comment = comment_start(code)) > 0) {
        marker = substr(code, comment)
        if (marker ~ /^#[[:space:]]*portability:allow([[:space:]]|$)/) {
          allowed_rules = allowed_rules marker_allowed(marker, file, lineno)
        }
        code = substr(code, 1, comment - 1)
      }

      # A construct rule (`${var,,}`, `$EPOCHSECONDS`) can span a separator
      # that the command scan splits on, so it is matched against the whole
      # command text instead.
      for (r = 1; r <= nrules; r++) {
        if (rkind[r] != "text" || allowed(allowed_rules, rname[r])) continue
        if (code ~ rpattern[r]) report(file, lineno, rname[r], text)
      }

      nsegments = split(code, segments, /[;&|(){}`]/)
      for (s = 1; s <= nsegments; s++) {
        segment = strip_prefixes(trim(segments[s]))
        if (segment == "") continue
        word = segment
        sub(/[[:space:]].*$/, "", word)
        sub(/^.*\//, "", word)
        for (r = 1; r <= nrules; r++) {
          if (rkind[r] == "text" || allowed(allowed_rules, rname[r])) continue
          hit = 0
          if (rkind[r] == "command") {
            if (word == rsubject[r]) hit = 1
          } else if (rkind[r] == "flag") {
            if (word == rsubject[r] && segment ~ rpattern[r]) hit = 1
          }
          if (hit) report(file, lineno, rname[r], text)
        }
      }
    }
    close(path)
  }

  END {
    if (read_failed) exit 2
    if (findings > 0) exit 1
  }
' "$list")" || status=$?

case "$status" in
  0) printf 'shell-portability: no findings in the tracked shell scripts\n' ;;
  1)
    printf '%s\n' "$findings"
    count="$(printf '%s\n' "$findings" | grep -c . || true)"
    printf 'shell-portability: %s finding(s) in the tracked shell scripts\n' "$count" >&2
    exit 1
    ;;
  *)
    printf '%s\n' "$findings" >&2
    printf 'shell-portability: the scan failed (exit %s)\n' "$status" >&2
    exit 2
    ;;
esac
