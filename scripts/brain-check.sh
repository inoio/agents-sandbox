#!/usr/bin/env bash
# Structural checks for the Operator brain in .operator-shared/.
#
# The brain is injected into every session and is the only map of the project's
# durable truth, so its structural rules are worth enforcing mechanically:
#
# - Frontmatter: every index and spec file declares a non-empty `description`
#   and `read_if`.
# - Links: every relative markdown link in the brain resolves.
# - Catalog: every path the catalog names exists, and every spec subsystem,
#   guide, and plan is catalogued.
# - Plans: no spec cites a plan (a plan is process, deleted once its work lands;
#   detail belongs in the owning spec).
# - Read If style: a catalog Read If does not open with the empty prefix
#   "Implementing"/"Reviewing"/"Resuming".
# - Partition isolation: no shared document references the private partition.
# - Injected-surface budget: the catalog, the main index, and operator.md are
#   injected into every session in full, so they carry byte ceilings; every
#   catalog Description and Read If carries its own ceiling.
#
# These are the rules of guides/operator-brain-maintenance.md, not a proof of
# accuracy: a stale-but-consistent document still passes.
#
# Usage: scripts/brain-check.sh [ROOT]
#   ROOT defaults to the repository root; the test harness passes a fixture root.
# Exit status is non-zero when any violation is found.

# Catalog paths are written in Markdown backticks, so the patterns below contain
# backticks that are literal, not command substitution.
# shellcheck disable=SC2016
set -euo pipefail

ROOT="${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
BRAIN="$ROOT/.operator-shared"

# The auto-injected surface. The plugin injects operator.md, catalog.md and
# index/index.md in full on every session, and each catalog entry's two fields
# in the map, so these are per-session costs (see guides/operator-brain-maintenance.md).
MAX_CATALOG_BYTES=22000
MAX_INDEX_BYTES=3000
MAX_OPERATOR_BYTES=2400
MAX_DESCRIPTION_BYTES=200
MAX_READ_IF_BYTES=320

violations=0

report() {
  printf 'brain-check: %s\n' "$1"
  violations=$((violations + 1))
}

relative() { # absolute path -> brain-relative path
  printf '%s\n' "${1#"$BRAIN"/}"
}

frontmatter_value() { # file key -> the value's first non-empty text, empty when absent
  awk -v key="$2" '
    NR == 1 && $0 != "---" { exit }
    NR > 1 && $0 == "---" { exit }
    index($0, key ":") == 1 {
      value = substr($0, length(key) + 2)
      sub(/^[ \t]+/, "", value)
      found = 1
      if (value != "") { print value; exit }
      next # the value may start on the line below
    }
    found && /^[ \t]+[^[:space:]]/ { sub(/^[ \t]+/, ""); print; exit }
  ' "$1"
}

check_frontmatter() {
  local file rel key value
  while IFS= read -r file; do
    rel="$(relative "$file")"
    for key in description read_if; do
      value="$(frontmatter_value "$file" "$key")"
      value="${value#"${value%%[![:space:]]*}"}"
      [[ -n "$value" ]] || report "$rel: missing $key"
    done
  done < <(find "$BRAIN/index" "$BRAIN/specs" -name '*.md' -type f | sort)
}

# check_frontmatter_yaml rejects the plain-scalar forms a YAML reader silently
# mangles: an unquoted ": " or " #" in the value, on the key's own line or on a
# folded continuation line. Quoted values and block scalars (`>`/`|`) keep such
# punctuation literally and are skipped.
check_frontmatter_yaml() {
  local file rel finding
  local -a findings=()
  while IFS= read -r file; do
    rel="$(relative "$file")"
    findings=()
    while IFS= read -r finding; do
      findings+=("$finding")
    done < <(frontmatter_keys "$file")
    for finding in "${findings[@]}"; do
      report "$rel: $finding"
    done
  done < <(find "$BRAIN" -name '*.md' -type f | sort)
}

# frontmatter_keys reports each plain-scalar "description"/"read_if" problem in
# file's frontmatter as "<key>: <problem>". A quoted value or a block scalar is
# not a plain scalar, so it and its continuations are not checked.
frontmatter_keys() {
  awk '
    function check(text, where) {
      if (text ~ /:[ \t]/) { print key ": unquoted colon in " where ; return 1 }
      if (text ~ /[ \t]#/) { print key ": unquoted hash in " where ; return 1 }
      return 0
    }
    function null_value() { print key ": a value that stays empty reads as null" }
    NR == 1 && $0 != "---" { exit }
    NR > 1 && $0 == "---" { exit }
    # variant: "plain" (text follows the label), "pending" (a value may start
    # below), "null" (only a comment so far), "quoted" (taken literally below).
    {
      line = $0
      if (variant != "" && line ~ /^[ \t]+#/) { next } # a full-line comment is not content
      if (variant == "quoted" && line ~ /^[ \t]/) { next }
      if (variant == "pending" && line ~ /^[ \t]+/) {
        # The value starts here; only a comment holds a null.
        if (line ~ /^[ \t]+#[ \t]*$/) { variant = "null" } else { variant = "quoted" }
        next
      }
      if (variant == "pending" || variant == "null") { null_value() ; variant = "" }
      if (variant == "plain" && line ~ /^[ \t]/) { check(line, "a plain-scalar continuation") ; next }
      variant = ""
      if (line !~ /^(description|read_if):/) { next }
      key = line
      sub(/:.*/, "", key)
      rest = substr(line, length(key) + 2)
      sub(/^[ \t]+/, "", rest)
      if (rest ~ /^(\||>)/ || rest ~ /^["\047]/) { variant = "quoted" }
      else if (rest == "") { variant = "pending" } # the value may start on the next line
      else if (rest ~ /^#/) { variant = "null" }
      else { variant = "plain" ; check(rest, "the plain scalar") }
    }
    END {
      if (variant == "pending" || variant == "null") { null_value() }
    }
  ' "$1"
}

check_links() {
  local file rel target resolved
  while IFS= read -r file; do
    rel="$(relative "$file")"
    while IFS= read -r target; do
      target="${target#<}"
      target="${target%>}"
      target="${target%%#*}"
      case "$target" in
        '' | http://* | https://* | mailto:*) continue ;;
      esac
      resolved="$(dirname "$file")/$target"
      [[ -e "$resolved" ]] || report "$rel: broken link $target"
    done < <(grep -oE '\]\([^)]*\)' "$file" | sed -e 's/^](//' -e 's/)$//' || true)
  done < <(find "$BRAIN" -name '*.md' -type f | sort)
}

check_catalog() {
  local catalog="$BRAIN/catalog.md" entry
  local -A catalogued=()

  # The backticks are literal Markdown delimiters in the catalog, not command substitution.
  while IFS= read -r entry; do
    catalogued["$entry"]=1
    if [[ "$entry" == */ ]]; then
      [[ -d "$BRAIN/$entry" ]] || report "catalog.md: $entry: no such directory"
    else
      [[ -e "$BRAIN/$entry" ]] || report "catalog.md: $entry: no such file"
    fi
  done < <(grep -oE '`(specs|guides|plans|index)/[^`]*`' "$catalog" | tr -d '`' | grep -vE '[<>*]' || true)

  local file rel
  while IFS= read -r file; do
    rel="$(relative "$file")"
    [[ -n "${catalogued["$rel"]:-}" ]] || report "catalog.md: $rel: no catalog entry"
  done < <(find "$BRAIN/guides" "$BRAIN/plans" -name '*.md' -type f | sort)

  local subsystem
  while IFS= read -r subsystem; do
    [[ -n "${catalogued["$subsystem"]:-}" ]] || report "catalog.md: $subsystem: no catalog entry"
  done < <(find "$BRAIN/specs" -mindepth 1 -maxdepth 1 -type d | sed -e "s|^$BRAIN/||" -e 's|$|/|' | sort)
}

check_plan_citations() {
  local match
  while IFS= read -r match; do
    report "$(relative "${match%%:*}"): cites a plan (${match#*:})"
  done < <(grep -rn 'plans/' "$BRAIN/specs" || true)
}

check_read_if_style() {
  local match
  while IFS= read -r match; do
    report "catalog.md: Read If restates the description (${match%%:*}: ${match#*:})"
  done < <(grep -nE '^[[:space:]]*- Read If: (Implementing|Reviewing|Resuming)' "$BRAIN/catalog.md" || true)
}

check_partition_isolation() {
  local match
  while IFS= read -r match; do
    report "$(relative "${match%%:*}"): private partition reference (${match#*:})"
  done < <(grep -rnF '.operator/' "$BRAIN" --include='*.md' --exclude='operator.md' || true)
}

check_injected_budget() {
  local rel max size
  for rel in catalog.md index/index.md operator.md; do
    case "$rel" in
      catalog.md) max="$MAX_CATALOG_BYTES" ;;
      index/index.md) max="$MAX_INDEX_BYTES" ;;
      operator.md) max="$MAX_OPERATOR_BYTES" ;;
    esac
    size="$(wc -c < "$BRAIN/$rel")"
    if (( size > max )); then
      report "$rel: $size bytes exceeds the $max-byte injected-surface budget"
    fi
  done
}

check_catalog_entry_budget() {
  local -a lines=()
  local index key value max size next line field_indentation
  # || keeps a final line with no trailing newline.
  while IFS= read -r line || [[ -n "$line" ]]; do
    lines+=("$line")
  done < "$BRAIN/catalog.md"
  strip_indent() { # line -> line without its leading whitespace
    printf '%s' "${1#"${1%%[![:space:]]*}"}"
  }
  # A field is its own label line plus every line indented deeper than it, so a
  # wrapped value is measured in full; a line at the field's own depth ends it.
  # The label is followed by any run of spaces and tabs (or by the line end, the
  # value starting on the next line); only that label is stripped from the value.
  for index in "${!lines[@]}"; do
    line="${lines[index]}"
    field_indentation="${line%%[![:space:]]*}"
    value="$(strip_indent "$line")"
    case "$value" in
      '- Description:'*)
        key=Description
        max="$MAX_DESCRIPTION_BYTES"
        ;;
      '- Read If:'*)
        key='Read If'
        max="$MAX_READ_IF_BYTES"
        ;;
      *) continue ;;
    esac
    value="${value#"- $key:"}"
    value="${value#"${value%%[![:space:]]*}"}"
    next=$((index + 1))
    while [[ "$next" -lt "${#lines[@]}" ]]; do
      line="${lines[next]}"
      if [[ "$line" != "$field_indentation"[[:space:]]* ]]; then
        break
      fi
      line="$(strip_indent "${line#"$field_indentation"}")"
      value="${value:+$value }$line"
      next=$((next + 1))
    done
    size="$(printf '%s' "$value" | wc -c)"
    if [[ "$size" -gt "$max" ]]; then
      report "catalog.md: $key is $size bytes, over the $max-byte limit (${value:0:48}…)"
    fi
  done
}

if [[ ! -d "$BRAIN" ]]; then
  report "$BRAIN: no such directory"
else
  check_frontmatter
  check_frontmatter_yaml
  check_links
  check_catalog
  check_plan_citations
  check_read_if_style
  check_partition_isolation
  check_injected_budget
  check_catalog_entry_budget
fi

if [[ "$violations" -gt 0 ]]; then
  printf 'brain-check: %d violation(s)\n' "$violations" >&2
  exit 1
fi
printf 'brain-check: ok\n'
