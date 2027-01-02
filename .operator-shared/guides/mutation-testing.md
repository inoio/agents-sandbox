---
description: 'Mutation-testing field guide for Go in this repo: how to close gomutants survivors (the recurring mutant types and their kills, the equivalent-mutant traps, the record-with-a-reason fallback) and operational lessons from real sweeps.'
read_if: 'Triaging LIVED mutants from a sweep (strengthen a test, delete redundant production code, or record a `// gomutants:disable` reason), or picking a `SINCE` scope for a branch/PR sweep. The tool, contract, and `make mutation` target are in `specs/ci/mutation-testing.md`.'
---

# Mutation testing for Go

## Triaging mutation survivors

The rule lives in `specs/ci/mutation-testing.md`: a survivor is killed, deleted, or recorded, a PR handles its own
before merging, and an unclosed survivor is tracked debt rather than a merge blocker. This is the field guide for the
recurring types. It was distilled from the first full sweep of `internal/agent` (`make mutation FULL=1
PKG=./internal/agent/`): 36 survivors from 322 mutants, all under-asserted tests, no defects.

### Redundant production code: delete it

A survivor that no input can kill because the code it mutates is implied by other code points at code to delete, in
the same change. It is one of the most valuable sweep results. Prove the redundancy before deleting: trace every
caller and every return of the helpers involved. In `prepare`'s `availableAgentUpgrade`, the
`a.Upgrade == nil || current == ""` guard restates its only caller's earlier returns, while the `!checked` guard is
not redundant: a root lock taken during the version request returns with `checked=false`, and only that guard defers
the offer. Its survivor was a missing test. An early `return err` whose error the next step would re-derive is not
redundant code either: dropping it would ignore an error, so record it as equivalent.

### Recurring mutant types and their kills

- **`ERRORF_WRAP` (`%w` → `%v`)** is invisible to `err != nil` because the message text is unchanged; only the wrapping
  relationship is lost. Kill it by reaching the preserved cause with `errors.Is`/`errors.AsType`. Causes seen here:
  `*url.Error` (both `http.NewRequestWithContext` on a malformed URL and `client.Do`),
  `*json.SyntaxError` (`json.Unmarshal` and `json.NewDecoder(...).Decode`), `semver.ErrInvalidSemVer` (returned
  unwrapped by `semver.NewVersion`), `context.Canceled` (reached through `client.Do`'s `*url.Error`).
- **When the wrapped cause has no sentinel, assert the wrap itself.** `%w` yields a `*fmt.wrapError` (reachable through
  `errors.Unwrap`), while `%v` yields an unwrappable error with the same message. `errors.Unwrap(err) != nil` kills the
  `ERRORF_WRAP` when the cause is a fresh `errors.New` from a mock (e.g. `doctor`'s docker check, `docker`'s
  default-error mock) and `errors.Is` to a sentinel is unavailable.
- **`BRANCH_IF` (body removal)** hides behind a *later* error on the same path: deleting an `if resp.StatusCode != 200`
  guard still fails, later, while decoding the error body, so `err != nil` stays true. Kill it by asserting the branch's
  own message (`strings.Contains(err.Error(), "unexpected status")`) or a value the branch alone produces.
- **A `return err` branch whose fall-through wraps the same error with `%w` is invisible to `errors.Is`: assert
  identity.** `prepareHomeVolume` deliberately returns the sentinel `runtimemigration.ErrMigrationPending` unwrapped so
  the user sees its guidance, and the fall-through wraps it as `fmt.Errorf("…: %w", err)`; `errors.Is(err, sentinel)`
  therefore accepts both and the branch survives. `err != sentinel` (or the absence of the wrap phrase) is the
  assertion that kills it.
- **`RETURN_ZERO` on a constant that is already the type's zero value compiles to the identical constant — record it.**
  `vmBootConnected` is the first `iota` constant of `vmBoot`, so a `RETURN_ZERO` replacement of a `return …,
  vmBootConnected, …` is literally the same value; place a `// gomutants:disable-next-line RETURN_ZERO reason="…"` on
  the return.
- **`STATEMENT_REMOVE` on `req.Header.Set`** needs the test server to assert what it received
  (`Accept: application/json`, `User-Agent: agents-sandbox`).
- **`STATEMENT_REMOVE` inside a conditional record-build needs an exact-value assertion, not an inequality.** Two
  folded writes (`b.WriteString("|")`, `b.WriteString(fields)`) in `state.SecretsContentHash` survived a test that
  asserted only `scoped != allHeaders`: dropping either write still left the scoped digest differing from the unscoped
  one. Pin a golden digest of the scoped record (and assert two distinct field sets hash differently) so dropping a
  write changes the asserted value.
- **`RETURN_TRUE` / `RETURN_FALSE` / `RETURN_ZERO`** need the *value* asserted alongside the error: the returned `ok`,
  the copied `count` before a later rule failed, the boolean from a version compare. `if _, err := f(); err == nil`
  leaves the value free.
- **`INTEGER_INCREMENT` / `INTEGER_DECREMENT` / `ARITHMETIC_BASE` on a defensive `http.Client{Timeout: …}`** cannot be
  observed against a local server that answers immediately, and the value is not a contract. Record it:
  `// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT,ARITHMETIC_BASE reason="…"`.
- **A string `+=` onto a field the record literal already filled dies to a prefix assertion.** Unlike the accumulator
  trap (Traps below), one pass suffices because the receiver starts non-empty — but the assertion must pin the base
  text: a Contains check matching only the appended notice (`interceptionFinding`'s bypassed-hosts write) passes under
  `=`.
- **A sentinel `if x > 0` guard (zero means unknown) carries two boundary mutants that need two distinct cases.**
  `>`→`>=` (`CONDITIONALS_BOUNDARY`) is observable only at `x == 0`, where the clamp becomes a clamp to zero
  (`reconfig`'s `HostMaxMemoryMiB`); `0`→`1` (`INTEGER_INCREMENT`) is observable only at `x == 1`, where the real code
  clamps to one and the mutant skips the clamp. No single case kills both.

### Traps

- **`err != nil && !errors.Is(err, X)` can be unable to lose its `err != nil`:** removing the operand runs the `if`
  body for a nil error too, which is equivalent only when that body yields the same result for nil as falling through;
  a body that returns a new error, as in the `internal/opener/forward.go` read path, makes the removal observable. Where it is equivalent, route the check through a helper (`ignoreError(err, X)` returning
  nil for nil or `X`) so the whole family disappears instead of being marked.
- **A shape rule can hide a policy refusal.** When the transfer's shape rules already refuse a credential-bearing
  table, the policy's own `ReasonExcludedPath` row for that path never decides; an empty table (`"headers":{}`) passes
  the shape rules and makes the policy refusal observable.
- **`EXPRESSION_REMOVE` on `A && B` emits two mutants, one per operand.** If an operand is redundant the mutant is
  equivalent and unfalsifiable: `strings.HasPrefix(p, "!") && p == "!"` with the left operand removed becomes
  `true && p == "!"`, which is the original. A same-line or `disable-next-line` directive is **type-scoped** (it cannot
  name a stable-id), so recording that one also suppresses the *killable* sibling. Delete the redundant operand — the
  mutant ceases to exist — and let the surviving condition be killed normally. On a multi-line `a || b || c || d` chain
  each candidate reports at its operand's own start, so the left operand of every nested pair lands on the first
  operand's line (three candidates there for a four-term chain) while `b`, `c`, and `d` each report on their own line:
  one `disable-next-line` above the `if` therefore suppresses only the left-side family, and a directive on a later
  operand's line matches just that operand. A redundant first operand (a `!exists ||` before a nil-check that a zero
  value already satisfies) is what makes that left family suppression-only, so deleting it exposes the rest as
  killable — and any operand removal that leaves the next one dereferencing a nil pointer is then killed by the test
  that exercises the nil case (it panics, it does not merely fail).
- **An `&&` operand that is not itself redundant can still have an equivalent removal mutant, when the code it guards
  feeds a consumer that discards the mutant's effect.** `runoptions.ResolveDockerSetting` guarded an `append` of
  `{Source: cfg.DockerSource(), Value: cfg.Docker}` with `cfg != nil && cfg.DockerExplicit()`; a config with no explicit
  source appends `viperconfig.DockerSourceNone`, which `viperconfig.EffectiveDockerSource` drops, so `cfg != nil && true`
  resolved identically and one of the two operand mutants survived. Deleting the operand was not available — it would
  have made `viperconfig.Config.DockerExplicit` test-only and tripped the dead-code gate — and a line-scoped directive
  would also suppress the killable `cfg != nil` sibling, so **nest the guards** (`if cfg != nil { if cfg.DockerExplicit()
  { … } }`): the `&&` mutant family ceases to exist, the inner body stays load-bearing, and the predicate stays
  production-reachable.
- **Two operands that are equivalent under a documented invariant leave no killable mutant — keep the one that states
  the intent.** `session.Run`/`Shell` guarded `if mode.SkipsVM() && sb == nil`, but `PrepareSandbox`'s skipVM contract
  already makes `sb == nil` true exactly when the mode skips the VM, so both operand removals and the `&&`→`||`
  inversion were equivalent (three mutants per guard). Keeping only `mode.SkipsVM()` — the dry-run intent — removed the
  whole family; the guard body stays covered by the dry-run-vm tests, and a real-run path is asserted not to take it.
  Note each table entry "`mode.SkipsVM()` → `true`" was an operand removal *of the `&&`*, not a standalone expression
  replacement — once the `&&` is gone no condition mutant is generated at all.
- **A clearance guard does nothing under the tests whose input exactly satisfies the flag it guards; place the cleared
  value where the flag is inherited instead.** `removed_credentials.go`'s `collectSecretContext` guarded its `add` with
  `!IsReferenceValue(node.Scalar)`, but its `secret` flag rises only when `EntryLeaksValue(key, subtree)` holds, and
  that rule is itself `!IsReferenceValue` for string leaves — a reference directly under the secret-shaped key makes
  the flag false, so `!secret → true` mutants survive every "reference under apiKey is no credential" test that
  walks the walk's own predicates. The guard acts only where `secret` is carried in from an ancestor whose subtree
  leaks through a sibling literal, so the kill needs `{"apiKey":{"note":"<literal>","fileRef":"{file:...}"}}`:
  the mutant collects the reference, the fix leaves only the literal.
- **A selector argument that every caller ORs across calls is redundant — drop the parameter.** `hasDockerMarker(data,
  want)` had exactly two callers, each `OR`-ing the current and former marker forms, so its `ok && marker == want` was
  equivalent to `marker != ""`: any match satisfied both calls' `OR`. Returning "any marker" and dropping `want` deleted
  four unfalsifiable mutants (the `ok` removal, `&&`→`||`, `marker == want`→`true`, and
  the `==`→`!=` negation) instead of recording them.
- **A later strip or short-circuit can make an earlier one unobservable, so hand-apply before recording.** In
  `internal/git`, `lastPathSegment`'s `://` strip, its `>= 0` bounds, and its `+3` arithmetic are all masked by the
  following `LastIndex("/")` strip: for any URL containing `://` the scheme is discarded either way, so those mutants
  are equivalent and recorded, not killed. Check whether a subsequent operation already throws the mutated value away.
- **`net/url` refuses only ASCII control characters, so a control-character guard beside `url.Parse` stays killable
  in the C1 range.** `codexMCPServerURL`'s `IsSpace || IsControl` filter looked covered by its `\x7f` case, but
  `url.Parse` already refuses every ASCII control, so the `IsControl` removal survived on U+0092: it parses, and
  only the control check refuses. Kill the removal with a non-ASCII control character in the URL path — one that
  is not `unicode.IsSpace`, since U+0085 NEL dies in the space sibling first.
- **A stdlib guarantee can make one operand of a condition redundant; delete it, do not record it.** `strings.CutLast`
  returns an empty `name` whenever the separator is absent, so `if !found || name == "" || strings.Contains(name, "/")`
  is exactly `if name == "" || strings.Contains(name, "/")`. A line-scoped `disable` for the `!found` operand would also
  suppress the killable `name == ""` and `Contains` siblings on the same line, so remove the `!found` operand (taking
  `CutLast`'s third result as `_`) instead.
- **A digest that encodes failures to an empty text can make an err operand redundant: delete the operand, not its
  mutants.** `sameSidedValues` compared `firstErr == nil && secondErr == nil && firstDigest == secondDigest`;
  `valueDigest` returns `""` on an encode failure and no successful encoding is empty, so
  `secondErr == nil && firstDigest == secondDigest` already implies the first check. Deleting the first operand turned
  the three conjunction mutants into one killable `secondErr == nil` removal, killed by asserting
  `sameSidedValues(nil, nil)` is false: two values that cannot encode share the same `""` and still must not read as
  "the same text".
- **A length guard before an index is redundant when the container is provably non-empty; swap the index for a stdlib
  suffix check to delete the family.** `setting_writer.go`'s `if len(edited) > 0 && edited[len(edited)-1] != '\n'`
  guarded an index on `document.Bytes()` that the appended key always makes non-empty, so the `len(edited) > 0` operand
  was equivalent (its `EXPRESSION_REMOVE`, `CONDITIONALS_BOUNDARY`, and both `INTEGER_*` mutants all survived).
  `if !bytes.HasSuffix(edited, []byte("\n"))` removes the whole family rather than recording it, and also drops the
  index-arithmetic mutants.
- **A kind guard in front of a method that already no-ops on the other kinds is equivalent; delete the guard.**
  `findEntryFold`'s `if mapping.Kind() != oneyaml.MappingNode { return oneyaml.Node{}, oneyaml.Node{}, false }` fell
  through to `for … range mapping.Entries()` and a final `return …, false`, but oneyaml's `Entries()` yields nothing for
  a scalar, sequence, alias, or invalid node, so both the `BRANCH_IF` (body removal) and the `RETURN_TRUE` (flipped
  bool) were unobservable. Deleting the guard removed both; the loop's own `EqualFold` match stays killed by the
  overwrite tests.
- **A `RETURN_ZERO` on a branch-local return the caller ignores in that same branch is equivalent; record it.**
  `resolveExistingPath` returns `(tokens, node, found)`, but the caller reads `node` only when `found` is true and
  `tokens` only when it is false, so the `current` on the not-found return and the `tokens` on the found return are both
  discarded. The two `RETURN_ZERO` mutants are unfalsifiable and were each closed with a `disable-next-line` reason.
  When EVERY failure path's copies of a multi-return are discarded that way, the values themselves are the redundancy:
  re-shape the helper to update the caller's variables through pointers and return only the `ok` boolean —
  `reviewedFinding`'s three failure returns carried a dead `finding`/`plans` pair each (six `RETURN_ZERO` mutants that
  no input can reach), and the pointer form deletes the family at once instead of recording it.
- **Splitting a guard to narrow a type-scoped exclusion can mint a new equivalent survivor.** `gitdirFile`'s `if err !=
  nil || info.IsDir()` bundled a killable operand (`err != nil` removal leaves `info` nil, so `info.IsDir()` panics on a
  missing `.git`) with a redundant one (`info.IsDir()`: a directory makes the following `os.ReadFile` fail identically).
  Splitting into two `if`s exposes the killable operand but the added `return "", false` mints an unobservable
  `RETURN_TRUE` — `("", true)` for a directory is invisible because `resolveGitDir` returns before `gitdirFile` for a
  directory and `isLinkedWorktree`'s `worktreeRegistration(root, "")` rejects it. Delete the redundant operand instead
  (drop the stat; let `os.ReadFile` reject the directory), which removes the mutant family rather than recording a new
  one.
- **`cmd.Args = cobra.ArbitraryArgs` is only observable through `Command.Find`, not `ValidateArgs`.** cobra's
  `ValidateArgs` defaults to `ArbitraryArgs` when `Command.Args` is nil, so a `ValidateArgs` assertion passes under the
  removal; `Find` instead falls back to `legacyArgs`, which rejects extra args on a root with subcommands. Call
  `cmd.Find([]string{"<bare-positional>"})` — a `--flag value` pair is stripped before `Find` checks, so it would not
  reach the fallback.
- **A try-verify-fallback design hides every mutant before the verifier: make the verifier the only gate.**
  `viperconfig.WriteSetting` edits the file text in place, checks the edit reads back as the value, and re-encodes the
  document otherwise. Every pre-check before the read-back (node kind, anchor, quote scanning, a flow-root guard) and
  every wrong edit just fell back to the re-encode, which still wrote the right value, so ~100 mutants lived. Delete
  the pre-checks the read-back subsumes, keep the verifier minimal (decode, compare), and pin the in-place result byte
  for byte with inputs whose re-encode differs (a blank line, two-space indentation, a non-first key), so a broken edit
  shows as lost formatting.
- **gomutants runs only the mutated package's tests: assert a return value in the package's own tests.** A
  `return 0` → `return 1` in `resourceproposal` survived although `prepare` and `session` tests checked the value the
  callers received. Return a value the callers cannot misread (the persisted setting string rather than a MiB count
  with a zero sentinel) and assert it on every path in the package's tests.
- **`tb.Setenv` inside a `tb.Cleanup` is a no-op restore; use `os.Setenv` (error ignored).** `testing.T.Setenv`
  registers its *own* cleanup that resets the variable to its pre-call value; called from within a cleanup that inner
  cleanup runs afterward (LIFO) and undoes the restore. `testutil.UnsetEnv`'s `tb.Setenv(name, value)` therefore left a
  previously-present variable **unset** after the test — restoring neither its value nor its presence. The three
  survivors on the cleanup body (the `STATEMENT_REMOVE` of the whole `tb.Cleanup`, the `BRANCH_IF` body removal, and the
  `STATEMENT_REMOVE` of the `Setenv`) were a real isolation defect, not inert code: they were the only changed-line
  mutants on the PR, all LIVED, and the existing tests asserted only that the variable got unset, never that cleanup
  restored it. Replace the call with `os.Setenv(name, value)` and pin the restore with a subtest whose *parent* asserts
  the value after the subtest returns (the subtest's cleanups run before the parent's assertion).
- **A `termio.Mock` needs `IsInteractiveResult` (or `assumeYes`) for `Confirm` to reach the code under test.** With
  neither, `Confirm` returns `ErrConfirmationRequired` before the prompt, so a test that sets only `ConfirmResult` never
  exercises the path it meant to — a `RETURN_ERROR_NIL` on the pruner's error return stayed green that way.
- **A `RETURN_ERROR_NIL` on a function's sole `return x` orphans the variable and fails to compile (`NOT VIABLE`).**
  Wrap it as `if x != nil { return x }; return nil` so the mutant compiles; the non-nil branch is then killable.
- **A guard whose error is re-derived identically downstream needs to add its own context.** If the step a guard
  protects re-raises the same failure and message, removing the guard's branch is invisible; wrapping the guard as
  `fmt.Errorf("<context>: %w", err)` makes the wrapper text (kills the `BRANCH_IF`) and the preserved cause (kills the
  `ERRORF_WRAP`) observable.
- **A sub-unit factor mutant can be equivalent over small inputs; test one near a unit boundary.** `mibString`'s
  `1024`→`1025` leaves `mibString(1) == "1 MiB"` unchanged, but `mibString(1023)` flips `"1023 MiB"`→`"1024 MiB"`.
- **A guard can be operationally equivalent to its fall-through.** `if err := json.Unmarshal(...); err != nil { return
  "", false }` is indistinguishable from falling through to `return resp.Directory, resp.Directory != ""` for every
  payload *except* one that sets the field and then errors — a duplicate JSON key
  (`{"directory":"/x","directory":123}`). `json.Unmarshal` pre-validates syntax over the whole input, so a trailing
  syntax error aborts before any field is set; only a type error on a later duplicate key leaves the field populated.
- **`yaml.v3` does NOT pre-validate like `encoding/json`: it sets earlier fields before a later type error.** A parse
  guard (`if err := yaml.Unmarshal(...); err != nil { return zero }`) is therefore killable — `last_checked: <ts>`
  followed by `agents: 5` (a scalar where a map is expected) returns an error *and* leaves `LastChecked` populated, so
  the guard must discard that partial state. Do not generalize the json bullet above to yaml.
- **`map[string]json.RawMessage` never partially populates: no input leaves the map filled when `Unmarshal` errors.** A
  guard that returns a zero value on an unmarshal error is equivalent to the fall-through's missing-key check; record it.
  Likewise `string(raw) == "null"` is a redundant operand (unmarshalling literal `null` into a `string` yields `""` with
  no error); delete it so a type-scoped directive need not suppress the sibling `!ok` operand.
- **Go randomizes map iteration, so a `continue` in a `for … range map` is not testable against a `break` without
  controlling the order.** Restructure to iterate `slices.Sorted(maps.Keys(m))` (behaviour-preserving when the body's
  effects are independent), then a test whose skipped entry sorts first makes a `break` deterministically drop a later
  entry.
- **A `<`-vs-`<=` comparator boundary is unobservable through a caller that feeds it unique keys.** Extract the comparator
  to a named function (`lessMountByGuestPath`) and assert strict weak ordering directly: distinct keys order by value
  (kills a constant-true body) and an equal-key call is irreflexive (kills `<=`).
- **A caller guard duplicated by the callee is an equivalent `BRANCH_IF`.** When `if _, ok := asX(a); !ok { return }`
  merely precedes a call that performs the same guard internally, removing the caller's branch is unobservable; delete
  the redundant guard rather than recording it (the callee's own branch still kills the mutant's intent).
- **An assertion in a *consumer* package does not kill a mutant in a *test-support* package.** gomutants runs only the
  mutated package's tests, so `termio.Mock`'s spinner recording (asserted from `internal/sandbox/vm`) stayed LIVED when
  `internal/termio` was swept — and the double's new guard `return`s were the codecov patch lines, uncovered the same way.
  Assert a test double's recording where the double lives, in the double's own `*_test.go`.
- **A test-support helper in an importable package is mutated; the same helper as a `_test.go` file is not.** gomutants
  enumerates only `pkg.GoFiles` (production), so nothing in a `_test.go` file generates a mutant. A sweep of importable
  test support therefore fills with `tb.Helper()`/`tb.Fatalf`/mode-literal survivors that no consumer test can kill; moving
  the helper into its consumer as a `*_helpers_test.go` (the `test/scripts` pattern, `specs/testing/shell-script-harnesses.md`)
  deletes the whole family at once rather than triaging each. Prefer the re-home over recording or a linkname-free seam.
- **`crypto/rand` cannot fail since Go 1.24, so its error branch is unkillable: drop it.** `rand.Read` and `rand.Text`
  never return an error (the runtime aborts instead), and a seam taking an `io.Reader` only to test a short read keeps a
  branch production never reaches. The docker journey's run ID became `strings.ToLower(rand.Text())`.
- **A caller's `return err` after a helper whose error only a direct test can provoke survives; move the caller's
  outcome into the helper.** `rejectGitMetadata(dir, found func(string) error)` returns the caller's own "found" error,
  so the callers have no branch left; the helper's own error path is killed directly (an unsearchable ancestor makes
  `Lstat` fail with `EACCES`). Likewise return the value a later step re-derives (the project's `git.Identity`) instead
  of resolving it twice, which deletes the second, unreachable error branch.
- **`--detect-equivalent` compares assembly, not behaviour.** A mutation that is logically equivalent but compiles to
  different code still reports LIVED, and must be closed by hand (delete or record).
- **A "restore the factory" mutant (`Get = orig` removed from a `t.Cleanup`) needs a type or behavioural check, not a
  func-pointer comparison.** `reflect.ValueOf(fn).Pointer()` returns the *code* pointer, so two closures minted from the
  same function literal compare equal — a mock installed by the helper reads as "restored" against a leak of that same
  literal from an earlier test (and the test then passes under the mutant). Assert the concrete type
  (`Get().(*mockConfigPaths)` must be false after the installing subtest returns) or the restored factory's behaviour
  (the fail-fast default panics).
- **`BRANCH_IF`/`STATEMENT_REMOVE` on a `fmt.Fprintln(os.Stdout, err)` failure report is only visible as text.** Swap
  `os.Stdout` for an `os.Pipe` write end around the call, restore `os.Stdout` and close the write end *before* any
  `t.Errorf` (the test framework's own output goes to stdout too), then assert the read end contains the error's path —
  the mutated branch prints nothing, or `<nil>` when the condition is negated.
- **A best-effort helper's `t.Logf` diagnostics are observable through a recording `testing.TB`; assert them instead of
  recording a "log only" claim.** `CleanupRunnerImages` logs a skipped project dir and each failed `docker rmi`; a
  `recordingTB{TB: t}` that overrides `Logf` (embedding `testing.TB` supplies its private method) pins the failure text,
  which kills the `STATEMENT_REMOVE` and the `BRANCH_IF`. Add a case that logs nothing on the success path: the
  `CONDITIONALS_NEGATION` (`err != nil` → `==`) inverts *which* outcomes are reported, so only that case kills it.
- **An `if len(xs) == 0 { return }` directly before `for … range xs` is redundant; delete the guard, not its mutants.**
  Its "nothing happens without input" test passes under the removed guard because the empty range also does nothing, so
  the branch and its integer mutants are unobservable by construction.
- **`// gomutants:disable` is same-line-scoped, so a standalone comment above a statement records nothing.** gomutants
  parses a bare `disable` as `directiveSameLine` and matches it against mutants on *the comment's own line*
  (`internal/discover/directives.go` in v0.7.1); the only other forms are `disable-next-line`, `disable-func`, and
  `disable-regexp`. Place the directive **same-line** on the guarded statement — `if err != nil { // gomutants:disable
  BRANCH_IF reason="…"` — or use `disable-next-line` on the line directly above it (blank lines and other comments are
  skipped, so it binds to the next code line). A `BRANCH_IF` reports its line at the body's `{`, i.e. the `if` line, not
  the body line. A mis-placed directive is a **silent no-op**: after adding one, re-run the tool and confirm the
  package's `mutants_lived` drops and its suppressed count rises.
- **A directive binds to the mutated token's line, not to the statement that encloses it.** An `INVERT_LOOP_CTRL` on a
  `continue` inside `if … {` reports the `continue` line, so a `disable-next-line` above the `if` misses it; put a bare
  `disable` on the `continue` line, or a `disable-next-line` directly above it. A `disable-regexp` pattern ends at the first whitespace — spell spaces `\s`
  (`^\s*return\s(allow\(\)|CompareNone)$`) — and matches the mutant's source line; it covers the whole file, which
  suits a zero-valued helper such as `allow()` whose every `return allow()` has an identical `RETURN_ZERO`.
- **A formatter can move an inline `disable` off the mutant's line and silently un-suppress it.** `golangci-lint fmt`
  wraps a call whose inline `// gomutants:disable …` pushes it past the width, so the directive lands on the closing `)`
  line while gomutants reports the mutant (e.g. an argument literal like `64`) on an earlier line; the directive then
  matches nothing and the mutant survives. Prefer a `// gomutants:disable-next-line <TYPE> reason="…"` on its own line
  above the statement, which the formatter leaves intact — then re-sweep and confirm the suppressed count rose and
  `Lived` dropped. (A wrapped `if f(x) {` is the exception: `BRANCH_IF` reports at the `{`, which stays on the `) {`
  line, so an inline directive there can still bind.)
- **A `disable` reason must argue the mutation cannot change behaviour, not that the condition is hard to reach.** A
  suppressed branch whose body is removed can still be observable through a caller-supplied input or predicate:
  `filewalk.Walk`'s `rel == "."` root skip looked unreachable until a filter that rejects `"."` was considered — the
  mutation then calls `filter(".", true)`, which returns `SkipDir` and prunes the whole tree. Trace the fall-through
  under a hostile caller before recording a branch.
- **Prove unobservability before recording — a too-eager record hides a testable change and the package's real state.**
  Hand-apply the mutant and try to make a test fail before falling back to a record; "the condition looks unreachable" is
  not a reason. `filewalk.Walk`'s `err != nil` guard was recorded as unreachable, but `filepath.WalkDir` calls the
  callback a *second* time carrying the `ReadDir` error when a directory cannot be read, so a filter that removes the
  directory mid-walk reaches the mutated guard, which re-invokes the filter for the same entry — a call-counting test
  kills it. The wrong record also masked the package's true state: `filewalk` read "0 LIVED" in the PR while two
  `readFile` success-return mutants survived untriaged, so re-sweep the whole package (`FULL=1 PKG=…`) after triage
  instead of trusting the count.
- **`os.ReadDir` and `os.ReadFile` return partial results *alongside* an error, so "returns nil on error" is a false
  equivalence.** Both document returning what they read before the error (`os.ReadDir`: "the entries it was able to read
  before the error"; `os.ReadFile`: the bytes read so far). Removing an `if err != nil { continue }` guard after either
  is observable: the partial directory entries get merged, or the partial bytes get parsed (a truncated `MemTotal` line
  yields a nonzero memory figure). Kill it with a function-variable seam (`var readDir = os.ReadDir` /
  `var readMeminfo = os.ReadFile`), have the test return `(partial, err)`, and assert the partial result is discarded —
  the directory is skipped, or the value is 0. Check any "returns nil on error" reason against the stdlib's documented
  behaviour before recording it; the wrong claim is worse than an honest "untestable" record.
- **A clamp's literal bounds are observable: parameterize the helper and table-test literal limits, never suppress the
  constants.** `min(max(runtime.NumCPU(), 1), maxCPUs)` reads as unreachable, but `1`→`2` changes the result on a
  one-CPU host and `maxCPUs` (255)→`254` changes it at 255 CPUs. Extract `clampNumCPUs(cpus int) uint8` and test the
  boundaries. The table's values must be **literals** (0/1, 254/255/256), not `maxCPUs`-relative: a symbolic expectation
  moves with the mutated constant, so the decrement compiles, passes, and LIVEs (`{maxCPUs, maxCPUs}` expected 254 once
  the constant became 254). A literal table kills all four integer mutants on the bounds.
- **Removing `tb.Fatalf` from a test-support helper can be killed with a recording `testing.TB`, or a child process.**
  A test-package fake that embeds `testing.TB` (which satisfies its private method), overrides `Helper`/`TempDir`, and
  makes `Fatalf` append the message then `panic` a sentinel lets the test `recover` and assert the report
  deterministically — cheaper than the child-process form (see `internal/upgrade/upgrade_extra_test.go`). Only the
  helper's input and `tb.TempDir()` are injectable: a failure mid-sequence (between `PlainInit` and `Commit`) still
  needs a production seam, so record those when the test costs more than it is worth. `yaml.Marshal` rejects a `chan`
  with a `panic`, not an error — reach a marshal-error branch with a value implementing `MarshalYAML() (any, error)`.
- **`t.Helper()` changes stack-trace metadata, not the helper's result.** Record its removal when checking the reported
  location would add little value; do not invent a production seam just to make it killable.
- **In `make([]T, len, cap)` the length is observable and the capacity is not; delete the capacity hint.** The length
  mutant (`0`→`1`) leaves a leading zero element, so an exact-contents assertion kills it, but the capacity mutants
  (`cap`→`cap±1`) change nothing a caller can see. Replace `make([]T, 0, 3)` with `var xs []T` to remove the capacity
  family outright, and assert the returned slice exactly to kill the length one.
- **A map's size hint is the same trap with no observable fallback: drop the hint.** Go exposes no capacity (or length)
  for a map, so `make(map[string]string, len(a)+len(b))` yields a LIVED `ARITHMETIC_BASE` on the `+` that no assertion
  can reach — the negative hint is clamped to zero internally. Write `make(map[string]string)`; the pre-size is
  unobservable at any input, so there is nothing to record and nothing to test.
- **A guard whose fields are only *partly* redundant is best extracted and table-tested with synthetic values.**
  `parsedA.Slug == "" || parsedA.Agent == "" || parsedA.Digest != ""` (`sameImageIdentity`): `ParseImageTag` never yields
  a digest with an agent, so `Digest != ""` is fully redundant, and it yields an agent with an empty slug only for a
  pathological `"agents-sandbox/runner-:agent"` ref, so `Slug == ""` is redundant for every real ref. Rather than craft
  that ref, pull the guard into a predicate (`isNameImage`/`hasNameIdentity`) returning `Slug != "" && Agent != "" [&&
  Digest == ""]` and table-test it directly: one row per field makes that field's removal change the result (`{Agent:
  "opencode"}` with no slug fails the `Slug` row), and the `&&`→`||` inversion fails too. Asserting the *predicate*
  keeps the caller's guard intact instead of deleting a check for good. The predicate's rows do **not** kill the
  caller's own `if !isNameImage(parsed) { return false }` (`sameImageRef`, #412): the following `parsed.Slug !=
  image.Slug || parsed.Agent != image.Agent` subsumes it for every complete desired identity, because `ParseImageTag`
  never yields a digest together with an agent, so a digest-pinned parse is rejected by the pair comparison too. Only a
  direct call with an *incomplete* identity — a slug-only or empty `ImageIdentity`, which the sole production caller's
  `image.Ref() != ""` precondition excludes — makes removing the guard observable; assert that row rather than deleting
  a check that is not redundant as a total function.
- **A `x != "" && x == y` guard is killable when *both* sides can be empty; "the caller's `y` is never empty" is not proof of redundancy.**
  `cachedImageMatches` returns `mInspect.Digest != "" && mInspect.Digest == info.Digest` (#410). Each earlier table row varied
  only one side, so removing the middle operand looked equivalent — but with a cached image that records no digest *and* an
  empty `info.Digest`, the mutant's bare `"" == ""` returns `true` while the original returns `false` (reload). The
  distinguishing input is the one where both sides are empty, which is exactly the state the guard exists to reject. Add
  that row; do not generalize from "only one side is ever empty in production".
- **`if len(x) > N { x = x[:N] }`: only one of the condition's integer mutants is observable.** `>N`↔`>=N` and `N`→`N-1`
  differ only when `len==N`, where both branches leave the same `N` characters, so they are equivalent — record them
  with `disable-next-line CONDITIONALS_BOUNDARY,INTEGER_DECREMENT`. Only `N`→`N+1` changes behaviour (an `N+1`-length
  input stops truncating), so kill it with a boundary-length input. The `x[:N]` on the next line is a *separate* mutant
  family (`INTEGER_*` on the slice constant) already killed by a long-enough input.
- **A reflective derivation's skip guards can be unobservable through the production type.** `viperconfig`'s
  `walkConfigKeys` skips unexported fields and untagged fields, but `Config` has no unexported *tagged* field and no
  untagged exported field, so removing either guard changed no derived key (the `BRANCH_IF` body removal and the
  `EXPRESSION_REMOVE` on `!tagged` → `false` both survived). Pass the walk a synthetic `reflect.Type` with one field
  per guard (an unexported tagged field, an untagged exported field) and assert the returned keys — both guards are
  real contracts, so recording them would be wrong.
- **A non-positive-age guard is killable with a *future* timestamp, so do not record it as equivalent.**
  `if age <= 0 { return false }` (`imageWithinAge`) reads as always-true-equivalent because for a past timestamp the
  fall-through `time.Since(used) < age` is also false. A hostile caller gets through: set `LastUsedAt` to
  `now.Add(time.Hour)` so `time.Since` is negative, and the fall-through returns true — that single subtest kills the
  `BRANCH_IF`, the `<=`→`<` boundary, and the `0`→`-1`/`0`→`1` decrement/increment. Only the downstream `<` vs `<=` on
  the final comparison (nanosecond equality, no injectable clock) still needs a record.
- **Two calls to the same test seam need an invocation count, not a presence flag.** A hook that fires at two sites;
  a test that sets `probed = true` in the hook passes when either call alone is removed, so the `BRANCH_IF` and
  `STATEMENT_REMOVE` at *both* sites stay LIVED. Count the calls and assert the exact number.
- **A guard whose error is re-derived identically by the step it protects is unobservable until the guard adds its own
  context.** `if err != nil { return err }` after a derivation falls through, under the mutant, into a step that
  re-derives the same work and fails with the same message — so a message-only assertion still passes. Wrap the
  guard's error, assert the wrapper's text to kill the `BRANCH_IF`, and assert `errors.Is` to the cause to kill the
  `ERRORF_WRAP` (`%w`→`%v`) the wrapper itself introduces.
- **Assert a mode literal through the injected seam, not by `os.Stat`.** `os.MkdirAll(dir, 0o700)` /
  `OpenFile(…, 0o600)` mutate to `0o701`/`0o601`, which the process umask may or may not preserve (`0o701 &^ 0o022`
  is `0o701`, but `&^ 0o077` is `0o700`). Replacing the `mkdir`/`open` seams with a recorder makes the argument
  assertion deterministic and umask-free.
- **When there is no seam for the mode, assert "no wider than" instead of equality.** A `MkdirAll(dir, 0o750)` on a
  real filesystem is umask-masked, so `stat`-ing for exactly `0o750` is fragile; `got&^0o750 != 0 || got&0o007 != 0`
  still kills `0o750`→`0o749`/`0o751` under any umask (the `configpathstest` pattern), while a bare `IsDir()` check
  leaves both integer mutants LIVED.
- **A truthiness guard on a slice whose fixture payload is always multi-byte needs a boundary input.** `if
  len(cf.Merged) > 0` mutated to `> 1` still writes every fixture whose merged config is a JSON document (length ≫ 1),
  so the `INTEGER_INCREMENT` LIVEs; add a case with a **one-byte** payload and assert it is still written.
- **When the wrapped cause is a plain stdlib `errors.New` with no sentinel and a `%v` would embed the same message,
  assert the wrap by unwrap depth on the wrapping function directly.** `filepath.Rel` returns a fresh
  `*errors.errorString`, so no `errors.Is`/`errors.As` distinguishes `%w` from `%v`; test the wrapper
  (`targetPath`) in-package and assert `errors.Unwrap(err) != nil`.
- **A `blocking bool` flock seam's blocking branch is observable in-process.** Mutating `if blocking { return
  hostlock.Exclusive(f) }` to fall through to the non-blocking call is invisible while the lock is free (both succeed)
  and unreachable through the same-process registry (it fails before the flock), but a test that holds a raw flock on a
  second open file description and calls the seam from a goroutine with `blocking=true` sees an immediate contention
  error under the mutant and a block-then-success under the original. The "must not have returned" window costs
  nothing and cannot be flaky: the correct code cannot return while the lock is held.
- **A "drop the rune" sentinel is equivalent under any negative value — record it.** `strings.Map`'s contract drops the
  rune for *any* negative mapping result, so `MarkerText`'s `return -1` mutated to `return -2` changes nothing; a
  `// gomutants:disable-next-line INTEGER_INCREMENT reason="strings.Map drops the rune for any negative mapping"` closes
  it. Confirm the stdlib's documented tolerance before assuming a sentinel's exact value is load-bearing.
- **A wall-clock budget constant is observable as an exact value; pin it with a literal test.** `heavyweightReadyTimeout`'s
  `120` mutated to `119`/`121` and its `*` to `/` (integer constant division makes the Duration `0`, silently disabling
  the ceiling) all survived a test that compared the spec field *to the constant itself*; a test asserting
  `heavyweightReadyTimeout != 120*time.Second` — a literal expected value in the test file, as for
  `autoPruneDefaultThreshold` — kills the whole family.
- **A "nothing happens" assertion is vacuous when the fixture lacks what would make it happen.** Three
  `resolveReconfigDecision` "fingerprint unchanged → no recreate" tests ran without a live VM, and without a VM the
  decision never recreates; their env file was also written to a directory nothing read. Hand-apply the *inverse*
  mutant (`envHasChanged := true`): a negative test that stays green is vacuous. Rebuild it from a fixture where the
  outcome is reachable and change one input per case.
- **A fixture value equal to the fallback's result hides the fallback.** A pass-through test planned port 4096, which
  is `ServeOnlyBasePort`, so `planned == 0` → `true` (probe a free port instead) returned the same value. Pick a value
  the fallback cannot produce.
- **A unit test that calls the next pipeline step by hand does not pin the wiring.** A test that returned the offered
  release from `resolveBuildVersion` and then called `persistOfferedVersion` itself stayed green with the call removed
  from `ensureHomeStage`. Pin a hand-off between stages with a flow test through the entry point.
- **A failure-path test must stub every wait seam it can fall through to.** When a mutant drops an error return, the
  run continues into later stages; a case without the daemon-health stub then waits out the production probe timeout
  and the mutant reports `TIMED OUT` instead of `KILLED`. A jump in `TIMED OUT` against a baseline sweep of the same
  package is the signal; re-run those ids with `--run-mutant-id` to see which test hangs.
- **To kill an HTTP error-path mutant without waiting out its retry/polling budget, hijack the response and declare a
  `Content-Length` larger than the body you send: `io.ReadAll` then fails at once with `unexpected EOF`, which
  `pollUntil` returns immediately.** `returnToCallback` retries a refused dial for the whole `loginCallbackDial` (10 s),
  so a dead callback URL would make the test pay the budget on every run; a lying `Content-Length` runs the error path —
  and the mutant that drops the `return err` and falls through to dereference the nil answer — in milliseconds.
- **A test readiness budget must stay small against the whole suite's runtime.** In `vm`, `TestMain` and a helper set
  the daemon and dockerd readiness budgets to 2 s while the package ran in 0.3 s, so a mutant that broke the health
  probe made a dozen tests each poll out 2 s and the sweep reported 17 `TIMED OUT`. Passing cases are healthy on their
  first probe, so 200 ms costs nothing and turns them into kills.
- **`strconv.ParseUint` returns a *clamped maximum* alongside its range error, so a guard that discards the value is
  load-bearing, not redundant.** `splitHostPort`'s `if err != nil { return hostname, 0 }` reads as equivalent to the
  fall-through (a malformed port "obviously yields zero"), but the on-error value is the clamped max for the bitSize —
  65535 for `bitSize=16` — so dropping the guard turns `:65536` into port 65535. Kill it with an out-of-range port row
  (`{"api.example:65536", 0}`), and kill the bitSize mutant from the same table: `:65535` flips a `16→15` decrement
  (it no longer parses) and `:70000` flips `16→17` (`uint16(70000)` wraps to 4464). Check a `Parse*` function's
  documented on-error value before calling its guard redundant.
- **An explicit assignment that only restores a library default is equivalent to its `STATEMENT_REMOVE`; verify the
  default and delete the line.** `goproxy.NewProxyHttpServer` already sets `Verbose: false` (and the following
  `proxy.Logger = discardLogger{}` would swallow every level anyway), so `proxy.Verbose = false` was unobservable and
  its removal minted a survivor family that no test can kill. The neighbouring `proxy.Tr.Proxy = nil` and
  `proxy.ConnectDial = nil` do overwrite non-nil defaults, so they stay and are asserted instead.
- **A `RETURN_ZERO` on a per-entry counter at a failure return is unreachable without a race — but prove the failure
  is directory-wide before recording.** `pruneSlugDir` returns `(removed, err)` at its stat and remove failures, and
  both failure modes a test can build (a non-executable directory fails every `entry.Info`, a non-writable one fails
  every `os.Remove`) abort on the *first* entry, so `removed` is always zero there; only a concurrent deletion between
  `ReadDir` and `Info`/`Remove` could make it nonzero. Record both with `disable-next-line RETURN_ZERO`; the
  `ERRORF_WRAP` on the same lines stays killable by asserting the cause is preserved.
- **An accumulator's `+=`→`=` (`REMOVE_SELF_ASSIGNMENTS`) survivor needs two accumulations in one call.** `Prune`'s
  `removed += count` looked covered by the single-slug tests, but only a two-slug fixture — one old artefact per slug
  directory — makes `removed = count` change the result from 2 to 1. The single-slug cases pass under both.
- **A `continue` that follows every element the test counts cannot be told from `break`; put a skipped element first.**
  `usedRequestCount`'s guard looked covered, but the test's skippable destinations were after the counted ones, so a
  `break` still summed them. A loop with two `continue` guards (`secretFindings`: a missing env-var and an underivable
  host) needs a skipped-first row for each.
- **A resolved-pointer replacement is subsumed by a pointer-set fallback; verify byte-equality across escaping and delete
  the lookup.** `envsecret.setEntry` looked up the existing entry's node pointer before `Document.Set`, but
  `Set(oneyaml.Pointer(key), value)` resolves the same node — output was byte-identical for keys needing `~`/`/` escaping
  and for empty, pre-existing, and multi-entry documents — so the lookup and its `else if found` return were redundant.
  The lookup survives only for `RemoveSecretSpec`, whose escaping test covers it.
- **A `!found` guard before a format check is redundant when the format's zero value passes the check.** `configDirEditable`
  returned true for "no config file", but `FormatFor("")` yields `FormatYAML` (the zero value), so the fall-through
  returned true too; delete the guard rather than record it.
- **`if x, ok := v.(string); ok && x != ""` has a redundant `ok`: a failed assertion zeroes `x`.** Delete `ok` (and the
  `&&` family). The same shape removes `key != "" && Contains(keys, normalize(key))` (the empty token matches no key) and
  `if err != nil || n.Hostname() == "" { return "" }; return n.Hostname()` (the fall-through returns the empty host).
- **A tuple element the caller discards on the error path needs a direct unit test.** `parseSecretDocument`'s `existed`
  flag is read only on success, yet every error return carries it; a test through `WriteSecretSpec`/`RemoveSecretSpec`
  cannot see a flipped `existed`, so call the reader directly.
- **An error re-wrapped with `%w` still satisfies `errors.Is` to its inner sentinel, so an "unwrapped return" contract
  needs a different assertion.** `readSecretFileAt` promises a guard refusal and an absent file are returned unwrapped;
  `errors.Is` accepts the re-wrapped form too, so pin the wrapper's absence (the message no longer starts with `read `).
- **A zero-value return on a row decision can be equivalent through its caller's rewrite.** `rowTable.decide` turns an
  `Allow` returned at a `saveLeftOut` row into the same unreviewed left-out decision it leaves a returned `unreviewed()`
  at (its `case Allow` builds that decision from `unreviewed()` itself), so pi's left-out rows' write-back
  `unreviewed()` returns cannot change any decided value under `RETURN_ZERO`; record them naming the caller's rewrite,
  after hand-applying the mutant and confirming the package's tests pass. Pin the branch's visible outcomes — the seed
  refusal beside a `nil` context and the left-out mark beside a write-back context — so the branch keeps its direct
  tests and later sweeps report on it.
- **A walk's own tier-value check repeats a row's refusal, so an equivalent surface test cannot separate them.** The
  transfer visitor's unreviewed-value handling refuses a reference (`ReasonUnauthorizedReference`) the same way a row's
  `refuseNonString` does, so pi's project-trust row's `holdsReference` removal survived a seed test asserting that very
  refusal — under the mutant the walk still refused the leaf, one branch later. Assert the row decision itself (the
  reference refuses before any baseline lookup, instead of falling to `unreviewed()`), and keep the surface refusal only
  as documentation.
- **A stopping guard whose rejection the caller re-derives later is flow-equivalent; kill its unit in-package with the
  competing state placed before the call.** `reviewedFinding` re-plans an accepted egress carve and stops on a refusal or
  a read error, but the caller's second planning (`writeAcceptedFinding`) reproduces the same refusal with the same
  `stopPlanning` note, and `Apply`-flow tests cannot separate the outcomes. The in-package test calls `reviewedFinding`
  directly with the sabotage already in place — a project layer owning the key (refusal → `OutcomeSkipped` with its
  note), an unreadable policy (error → `OutcomeFailed`), asserting `ok == false` and no planned writes left. Parent
  guidance: check whether a subsequent step already throws the mutant's effect away before spending on a flow test.

- **A stdlib argument's mutants can be deleted by hiding the constant in the stdlib's own wrapper.**
  `strconv.ParseFloat(s, 64)` parses any bitSize but 32 as 64 (probed on Go 1.27), so the 63/65 integer mutants are
  equivalent; a same-line `disable-next-line` would also suppress the killable `value <= 0` sibling beside it, so
  swap the call to `json.Number(s).Float64()` — documented as `ParseFloat(s, 64)` — and the family is gone at once.
- **A field production never locates is pinnable by the writer's own unit test, not recorded.** A synthetic
  `providers` member whose `KeyOffset: -1` marks "written, never located" keeps no surface or copy assertion that can
  see it; a direct in-package call compared with `cmp.Diff` against the exact appended member kills the sign flip and
  its ±1 integer mutants instead of recording three equivalents.

### Operational

- A cold `FULL=1` run of one package (`internal/agent`, ~320 mutants) exceeds 15 minutes in a fresh worktree; reruns
  resume from `.gomutants-cache.json` and are much faster. Run it in the background.
- **Scope a branch or PR sweep with `SINCE=<base ref>`, not the release-tag default.** The spec documents the default
  and the CI scoping; use `SINCE=origin/main` locally to match a PR. Measured on `internal/sandbox/image` (cold
  `.gomutants-cache.json` each run, warm Go build cache): the default `SINCE=v0.6.0` found 42 mutants in 45s,
  `SINCE=origin/main` found 3 in 19s, and `SINCE=HEAD` found 0 and paid a ~7s floor — discovery and the coverage
  pass are package-scoped, so the module-wide floor the CI job pays is larger than this single-package one. Reserve the
  bare default for the release sweep.
- **A mutant that removes loop progress hangs; it reports `TIMED OUT`, not `LIVED`.** `STATEMENT_REMOVE` on a loop's
  `i++` or `i = f(...)` never advances, so the package's test run never returns (locally the worker hits the 2048 MiB
  cap and is killed — same symptom). No assertion can catch it; leave it and read `LIVED`, not `TIMED OUT`, as the
  survivor count.
- A mutant can make a test write into the package directory (a mutated config dir that resolves to `""` wrote
  `internal/sandbox/resourceproposal/config.yaml`). Check `git status` after a sweep and delete such leftovers.
- `make mutation FULL=1 PKG=./internal/agent/` writes `mutation-report.json` (gitignored) plus the cache into the
  worktree. Read the result with `jq`:
  `jq -r '[.files[] as $f | $f.mutations[] | select(.status=="LIVED") | "\($f.file_name):\(.line) \(.type)"] | .[]'`.
