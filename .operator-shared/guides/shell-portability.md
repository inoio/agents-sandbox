---
description: 'Why the repo''s bash scripts must stay within a bash-3.2/BSD envelope on macOS, what the tooling does and does not cover, the curated non-portable list `ci/check-shell-portability.sh` enforces, the judgement rules a checker cannot see, and the allow-marker convention.'
read_if: 'Writing or reviewing a `*.sh` script (`timeout`, `sed -i`, `stat -c`, `grep -P`, `date -d`, `sha256sum`, `mapfile`, `local -A`, `${var,,}`, `EPOCHSECONDS`); a `make shell-portability` or `make shellcheck` finding; a review round about macOS portability, `wc -l` padding, an invalid-octal `08`, or process-group/`exec` semantics in a harness; or adding a checker rule or an `# portability:allow` marker.'
---

# Shell portability

The repo targets Linux (KVM) and macOS (Apple Silicon). Its shell scripts run under `bash` on both, but the two
platforms are not one toolchain:

- macOS `/bin/bash` is **3.2**. No associative arrays (`declare -A`, `local -A`), no `mapfile`/`readarray`, no
  `${var,,}`/`${var^^}`, no `EPOCHSECONDS`/`EPOCHREALTIME`, no `wait -n`.
- macOS userland is **BSD**. There is no `timeout`, `setsid`, `flock`, `md5sum`/`sha1sum`/`sha256sum`, no
  `sed -i` without an explicit suffix argument, and no `date -d`, `grep -P`, `readlink -f`, `stat -c`, `sort -V`,
  `xargs -r`, `find -printf`, `base64 -w`, or `mktemp --tmpdir`.

CI runs on `ubuntu-latest` only. There is no macOS runner (the project has none), so a GNU-only call or a bash-4
construct passes every check and fails only on a macOS user's machine — typically as a missing command, a silently
different flag meaning, or a syntax error the review sees one round at a time.

## Tool survey

- **ShellCheck** (`make shellcheck`) checks shell *semantics*: quoting, word splitting, `sh` vs `bash` syntax,
  control flow, and the usual bug classes. It does not know whether `timeout` exists on the target or whether
  `sed -i` needs an argument on BSD, and its `--shell=bash` accepts every bash-4 construct. It cannot carry this
  gate.
- **checkbashisms** covers only sh-vs-bash portability (`[[ ]]`, arrays). It says nothing about external command
  availability, and everything here is executed as bash, so it adds nothing.
- **Semgrep / ast-grep** can encode the same patterns as custom rules, but either is a new build dependency for a
  short, curated list, and neither is present in CI (ast-grep happens to be in the dev image, not on the runner).
  A small script in the style of `ci/check-ci-guards.sh` is cheaper, testable offline, and runs anywhere `git` and
  `awk` do.
- **actionlint** shellchecks each workflow `run:` block. Those blocks run on the Linux runner only, so workflow
  shell is out of scope here.

## The checked list

`ci/check-shell-portability.sh` (`make shell-portability`) scans `git ls-files '*.sh'` and reports
`path:line: rule: text` for four rule families:

| rule | matches |
| --- | --- |
| `gnu-only-command` | `timeout`, `setsid`, `flock` |
| `gnu-only-flag` | `sed -i`, `date -d`, `grep -P`, `readlink -f`, `stat -c`, `sort -V`, `xargs -r`, `find -printf`, `base64 -w`, `mktemp --tmpdir` |
| `gnu-only-checksum` | `md5sum`, `sha1sum`, `sha256sum` |
| `bash-4-feature` | `mapfile`, `readarray`, `declare -A`, `local -A`, `wait -n`, `${var,,}`, `${var^^}`, `EPOCHSECONDS`, `EPOCHREALTIME` |

The list is a table of comments at the top of the script; extending it is one line. The scan is lexical, not a
shell parser. A construct is a hit only at command position (start of line, after `; & | && || ( {` or a shell
keyword, inside `$(...)`/backticks, after `command`/`env VAR=value`), so an argument, a quoted word, or prose is
not one. Whole-line comments are skipped, and a trailing comment is stripped only where a `#` starts a word
outside single and double quotes: a quoted `#` (`"see #1"`) does not end the line's scan early, while a command
assembled from a variable still slips past and a hit inside a quoted string is possible (it errs wide on
purpose).

Both this gate and `make shellcheck` read `git ls-files '*.sh'`, so a script is unchecked until it is tracked:
`git add` a new script before trusting a green run.

## Judgement rules

These are not mechanically scanned; a reviewer enforces them.

- **Decimal-normalize numeric environment variables.** A leading zero makes `08`/`09` an invalid octal in
  arithmetic context. Strip it with `10#`: `n=$((10#$n))`. A test that sets `FOO=08` and runs arithmetic on it
  passes on bash builds that treat the value differently and fails on those that do not.
- **Compare `wc -l` output arithmetically.** BSD `wc` pads its count with leading spaces (`      3`). A string
  comparison (`[ "$count" = 3 ]`) fails on macOS while an arithmetic one (`[ "$count" -eq 3 ]`) holds; strip the
  whitespace (`tr -d '[:space:]'`) when the value is printed or embedded in a message.
- **A blocking test fake spawns a child; it does not `exec`.** An `exec` replaces the fake's process image, so the
  statements after that call never run: the fake cannot record the target's outcome, run its own exit trap, or
  clean up after it, and the harness only sees whatever the target itself exits with. Spawn the real child under
  the fake, wait for it, and hand its status up.

All four were review-round findings on PR #1189: a padded `wc -l` comparison, an absent `timeout`, an `08` read
as octal, and process-group semantics around a fake.

## Allow markers

An intentional non-portable call opts out with a marker comment on the offending line or on the line directly
above it:

```bash
# portability:allow gnu-only-flag GNU date -d; the BSD date -j form is the fallback on the next line
if epoch="$(date -u -d "$1" +%s 2>/dev/null)"; then printf '%s' "$epoch"; return 0; fi
```

The rule name is the one the finding printed, and the reason is required — a marker with no reason, or one naming
an unknown rule, is itself a finding (`allow-marker`). Use it for a dual path that already carries the other
platform's fallback, never to silence a single-platform bug. The tree's two markers are exactly that shape:
`scripts/backport-audit.sh` (`date -d` with a BSD `date -j` fallback) and `scripts/cleanup-merged-branches.sh`
(`stat -c` with a BSD `stat -f` fallback).
