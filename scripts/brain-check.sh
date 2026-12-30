#!/usr/bin/env bash
# Structural checks for the Operator brain in .operator-shared/.
#
# The brain is injected into every session and is the only map of the project's
# durable truth, so its structural rules are worth enforcing mechanically:
#
# - Frontmatter: every index and spec file declares a non-empty `description`
#   and `read_if`, each a single-quoted scalar on its key line.
# - Links: every relative markdown link in the brain resolves, and so does every
#   backticked brain path a document cites in prose.
# - Catalog: every path the root catalog or a linked sub-catalog names exists,
#   every non-root catalog is linked from the root, and every spec subsystem,
#   guide, plan, and research file is catalogued.
# - Plans: no spec cites a plan (a plan is process, deleted once its work lands;
#   detail belongs in the owning spec).
# - Read If style: a catalog Read If does not open with the empty prefix
#   "Implementing"/"Reviewing"/"Resuming".
# - Partition isolation: no shared document references the private partition.
# - Injected-surface budget: the main index and operator.md are injected into
#   every session in full, so they carry byte ceilings; every catalog
#   Description and Read If carries its own ceiling. The root catalog's size is
#   reported for visibility but is not gated.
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
# The root catalog's size is reported without failing; index/index.md and
# operator.md keep their ceilings.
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

catalog_files() { # root catalog plus any linked sub-catalogs, sorted
  find "$BRAIN" -name catalog.md -type f | sort
}

frontmatter_value() { # file key -> the text after the key, empty when absent
  awk -v key="$2" '
    NR == 1 && $0 != "---" { exit }
    NR > 1 && $0 == "---" { exit }
    index($0, key ":") == 1 {
      value = substr($0, length(key) + 2)
      sub(/^[ \t]+/, "", value)
      print value
      exit
    }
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

# check_frontmatter_yaml enforces the brain's frontmatter subset: `description`
# and `read_if` are single-quoted scalars on the key's own line. The subset keeps
# this a line match, so no accepted value can read differently to a YAML parser
# (an unquoted `: `, a ` #`, a folded continuation, a block scalar, or an anchor
# all do), and the check has no YAML grammar to approximate.
check_frontmatter_yaml() {
  local file rel finding
  local -a findings=()
  while IFS= read -r file; do
    rel="$(relative "$file")"
    findings=()
    while IFS= read -r finding; do
      findings+=("$finding")
    done < <(frontmatter_key_problems "$file")
    for finding in "${findings[@]}"; do
      report "$rel: $finding"
    done
  done < <(find "$BRAIN" -name '*.md' -type f | sort)
}

# frontmatter_key_problems reports each `description`/`read_if` line in file's
# frontmatter that is not a non-empty single-quoted scalar on that line.
frontmatter_key_problems() {
  awk '
    function problem(text,   inner) {
      if (text !~ /^\047([^\047]|\047\047)*\047$/) {
        return key ": the value must be a single-quoted string on the key line"
      }
      inner = substr(text, 2, length(text) - 2)
      gsub(/\047\047/, "\047", inner)
      if (inner == "") { return key ": the value is empty" }
      return ""
    }
    NR == 1 && $0 != "---" { exit }
    NR > 1 && $0 == "---" { exit }
    /^(description|read_if):/ {
      key = $0
      sub(/:.*/, "", key)
      rest = substr($0, length(key) + 2)
      active = 0
      if (rest == "" || rest ~ /^[^ \t]/) {
        print key ": the value must follow the key on the same line"
      } else {
        sub(/^[ \t]+/, "", rest)
        finding = problem(rest)
        if (finding != "") {
          print finding
        } else {
          active = 1
        }
      }
      next
    }
    active && /^[ \t]/ {
      print key ": the value must be on the key line"
      active = 0
      next
    }
    { active = 0 }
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

# check_brain_references resolves backticked brain paths cited in prose, which
# check_links does not see. It catches a path a file move left behind. Plans are
# process documents deleted with their work, so they keep check_links only.
check_brain_references() {
  local file rel target
  while IFS= read -r file; do
    rel="$(relative "$file")"
    case "$rel" in
      plans/*) continue ;;
    esac
    while IFS= read -r target; do
      target="${target%%#*}"
      case "$target" in
        *'<'*|*'*'*|*' '*) continue ;;
        .operator-shared/*|../*|./*|specs/*|guides/*|research/*|adr/*|index/*) ;;
        *) continue ;;
      esac
      [[ "$target" == *.md ]] || continue
      if [[ -e "$(dirname "$file")/$target" || -e "$BRAIN/$target" || -e "$ROOT/$target" ]]; then
        continue
      fi
      report "$rel: missing reference $target"
    done < <(grep -oE '`[^`]*\.md[^`]*`' "$file" | tr -d '`' | sort -u || true)
  done < <(find "$BRAIN" -name '*.md' -type f | sort)
}

check_catalog() {
  local catalog rel entry
  # A newline-delimited set, not an associative array: macOS ships bash 3.2.
  # The leading newline lets a membership test match the first entry too.
  local catalogued=$'\n'
  local root_entries=$'\n'

  # The backticks are literal Markdown delimiters in the catalog, not command substitution.
  while IFS= read -r catalog; do
    rel="$(relative "$catalog")"
    while IFS= read -r entry; do
      [[ -n "$entry" ]] || continue
      catalogued="${catalogued}${entry}"$'\n'
      if [[ "$rel" == "catalog.md" ]]; then
        root_entries="${root_entries}${entry}"$'\n'
      fi
      if [[ "$entry" == */ ]]; then
        [[ -d "$BRAIN/$entry" ]] || report "$rel: $entry: no such directory"
      else
        [[ -e "$BRAIN/$entry" ]] || report "$rel: $entry: no such file"
      fi
    done < <(grep -oE '`(specs|guides|plans|index|research|adr)/[^`]*`' "$catalog" | tr -d '`' | grep -vE '[<>*]' || true)
  done < <(catalog_files)

  local root_catalog="$BRAIN/catalog.md"
  while IFS= read -r catalog; do
    [[ "$catalog" == "$root_catalog" ]] && continue
    rel="$(relative "$catalog")"
    [[ "$root_entries" == *$'\n'"$rel"$'\n'* ]] || report "$rel: not linked from catalog.md"
  done < <(catalog_files)

  local file
  while IFS= read -r file; do
    rel="$(relative "$file")"
    [[ "$catalogued" == *$'\n'"$rel"$'\n'* ]] || report "catalog.md: $rel: no catalog entry"
  done < <(find "$BRAIN/guides" "$BRAIN/plans" "$BRAIN/research" -name '*.md' -type f 2>/dev/null | sort)

  local subsystem
  while IFS= read -r subsystem; do
    [[ "$catalogued" == *$'\n'"$subsystem"$'\n'* ]] || report "catalog.md: $subsystem: no catalog entry"
  done < <(find "$BRAIN/specs" -mindepth 1 -maxdepth 1 -type d | sed -e "s|^$BRAIN/||" -e 's|$|/|' | sort)
}

check_plan_citations() {
  local match
  while IFS= read -r match; do
    report "$(relative "${match%%:*}"): cites a plan (${match#*:})"
  done < <(grep -rn 'plans/' "$BRAIN/specs" || true)
}

check_read_if_style() {
  local catalog rel match
  while IFS= read -r catalog; do
    rel="$(relative "$catalog")"
    while IFS= read -r match; do
      report "$rel: Read If restates the description (${match%%:*}: ${match#*:})"
    done < <(grep -nE '^[[:space:]]*- Read If: (Implementing|Reviewing|Resuming)' "$catalog" || true)
  done < <(catalog_files)
}

check_partition_isolation() {
  local match
  while IFS= read -r match; do
    report "$(relative "${match%%:*}"): private partition reference (${match#*:})"
  done < <(grep -rnF '.operator/' "$BRAIN" --include='*.md' --exclude='operator.md' || true)
}

check_injected_budget() {
  local rel max size
  for rel in index/index.md operator.md; do
    case "$rel" in
      index/index.md) max="$MAX_INDEX_BYTES" ;;
      operator.md) max="$MAX_OPERATOR_BYTES" ;;
    esac
    size="$(wc -c < "$BRAIN/$rel")"
    if (( size > max )); then
      report "$rel: $size bytes exceeds the $max-byte injected-surface budget"
    fi
  done
}

report_catalog_size() {
  local size
  size="$(wc -c < "$BRAIN/catalog.md" | tr -d '[:space:]')"
  printf 'brain-check: catalog.md is %s bytes (reported, not gated)\n' "$size"
}

check_catalog_entry_budget() {
  local catalog rel
  while IFS= read -r catalog; do
    rel="$(relative "$catalog")"
    check_catalog_entry_budget_file "$catalog" "$rel"
  done < <(catalog_files)
}

check_catalog_entry_budget_file() {
  local file="$1" rel="$2"
  local -a lines=()
  local index line next key value max size indent
  # || keeps a final line with no trailing newline.
  while IFS= read -r line || [[ -n "$line" ]]; do
    lines+=("$line")
  done < "$file"
  # A catalog field is one line: its label (at any indentation) and its value.
  # A value wrapped onto the next line would go unmeasured, so it is refused.
  for index in "${!lines[@]}"; do
    line="${lines[index]}"
    if [[ "$line" =~ ^([[:space:]]*)-[[:space:]]Description:[[:space:]]*(.*)$ ]]; then
      key=Description
      max="$MAX_DESCRIPTION_BYTES"
      indent="${BASH_REMATCH[1]}"
      value="${BASH_REMATCH[2]}"
    elif [[ "$line" =~ ^([[:space:]]*)-[[:space:]]Read[[:space:]]If:[[:space:]]*(.*)$ ]]; then
      key='Read If'
      max="$MAX_READ_IF_BYTES"
      indent="${BASH_REMATCH[1]}"
      value="${BASH_REMATCH[2]}"
    else
      continue
    fi
    next=$((index + 1))
    # A blank line does not end a Markdown list item, so skip blanks (including
    # whitespace-only lines) before deciding whether the field is continued.
    while [[ "$next" -lt "${#lines[@]}" && "${lines[next]}" =~ ^[[:space:]]*$ ]]; do
      next=$((next + 1))
    done
    if [[ "$next" -lt "${#lines[@]}" && "${lines[next]}" == "$indent"[[:space:]]* &&
      "${lines[next]}" == *[![:space:]]* ]]; then
      report "$rel: $key continues on a following line"
      continue
    fi
    if [[ -z "$value" ]]; then
      report "$rel: $key has no value on its label line"
      continue
    fi
    size="$(printf '%s' "$value" | wc -c)"
    if [[ "$size" -gt "$max" ]]; then
      report "$rel: $key is $size bytes, over the $max-byte limit (${value:0:48}…)"
    fi
  done
}

if [[ ! -d "$BRAIN" ]]; then
  report "$BRAIN: no such directory"
else
  check_frontmatter
  check_frontmatter_yaml
  check_links
  check_brain_references
  check_catalog
  check_plan_citations
  check_read_if_style
  check_partition_isolation
  check_injected_budget
  check_catalog_entry_budget
  report_catalog_size
fi

if [[ "$violations" -gt 0 ]]; then
  printf 'brain-check: %d violation(s)\n' "$violations" >&2
  exit 1
fi
printf 'brain-check: ok\n'
