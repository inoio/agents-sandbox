---
description: 'What issue #1605 asks for versus what the repo already has from Cobra completion, and what github.com/carapace-sh/carapace would add, replace, or cost.'
read_if: 'Working on #1605, shell completion in cmd/agents-sandbox, or evaluating the carapace dependency / carapace-spec / carapace-bin integration.'
---

# Carapace vs Cobra completion for #1605

Short answer: the repo already ships Cobra's generated `completion` command for bash/zsh/fish/powershell, and Cobra
itself already supports dynamic argument and flag-value completion. Carapace does not replace that command; it adds a
hidden `_carapace` subcommand and a richer action/completion API on top, plus additional shells and styling. For #1605
the real choice is whether the dynamic completers are worth a new module and a second shell-setup path, or whether to
implement them with Cobra's existing `ValidArgsFunction` / `RegisterFlagCompletionFunc` API with no new dependency.

## What issue #1605 requests

[#1605](https://github.com/inoio/agents-sandbox/issues/1605) asks to add `rsteube/carapace` (now
[carapace-sh/carapace](https://github.com/carapace-sh/carapace)) for shell completion of the `agents-sandbox` command
tree. Its stated premise is that Cobra "already provides `__complete`/`completion` plumbing" but the command surface has
"no generated multi-shell completion"; it wants bash/zsh/fish/powershell output and value completion for arguments
(agent profiles, project/group names, sandbox names, config keys for `config get`/`set`). Constraints:

- Investigate integrating carapace with the existing Cobra tree in `cmd/agents-sandbox`.
- Decide whether to expose a `completion` subcommand or wire carapace's spec (open question: is a `carapace-spec` file
  needed, or does the Cobra integration cover the tree?).
- Keep it additive: no change to existing command behavior or flag parsing.
- Weigh binary size / dependency weight against the value of dynamic completers.
- Decide whether to keep or replace Cobra's built-in `completion` command.
- Verify build, `cli_*_test.go`, and rendered completion output for at least bash and zsh.

Issue metadata at read time: open, labels `enhancement`, `priority:low`, `size-s`; assigned to nobody.

## What the repo has today

- `go.mod` pins `github.com/spf13/cobra v1.10.2` and `github.com/spf13/pflag v1.1.0`
  ([go.mod](https://github.com/inoio/agents-sandbox/blob/main/go.mod)).
- `buildRootCmd` does not customize completion; Cobra's default `completion` command is therefore active, with
  `bash`, `zsh`, `fish`, and `powershell` subcommands. `agents-sandbox completion --help` lists exactly those four.
- `cmd/agents-sandbox/commands.go` only references `cmdCompletion` in `commandNeedsMSBRuntime` to skip microsandbox
  runtime provisioning; there are no `ValidArgs`, `ValidArgsFunction`, `RegisterFlagCompletionFunc`, or filename
  markers anywhere in `cmd/` or `internal/`.
- `completion` is documented in [`docs/commands.md`](https://github.com/inoio/agents-sandbox/blob/main/docs/commands.md#completion).
- Cobra's completion model (`completion` generating scripts, hidden `__complete` / `__completeNoDesc` callbacks,
  `CompletionOptions`, `ValidArgs`, `ValidArgsFunction`, `RegisterFlagCompletionFunc`) is documented in
  [Cobra's completion docs](https://github.com/spf13/cobra/blob/main/site/content/completions/_index.md) and
  implemented in [completions.go](https://github.com/spf13/cobra/blob/main/completions.go).

So the issue's "no generated multi-shell completion" premise is outdated: the static command/flag completion for the
four Cobra shells exists. What is missing is **argument value completion** (the repo registers none) and shells beyond
Cobra's four.

Also note: running a completion command or `__complete` still goes through root `PersistentPreRunE`, so the current
completion path runs the project-config gate and identity/config resolver (the project-config warning is emitted to
stderr). Any new completion entry point must keep stdout clean and avoid expensive or stateful preflight.

## What carapace adds

Primary sources: [carapace README](https://github.com/carapace-sh/carapace/blob/master/README.md),
[Gen docs](https://carapace-sh.github.io/carapace/carapace/gen.html),
[command.go](https://github.com/carapace-sh/carapace/blob/master/command.go),
[complete.go](https://github.com/carapace-sh/carapace/blob/master/complete.go),
[compat.go](https://github.com/carapace-sh/carapace/blob/master/compat.go),
[storage.go](https://github.com/carapace-sh/carapace/blob/master/storage.go),
[traverse.go](https://github.com/carapace-sh/carapace/blob/master/traverse.go).

### Layering, not replacement

- `carapace.Gen(rootCmd)` calls `addCompletionCommand`, which adds a hidden `_carapace` subcommand (plus `_carapace
  spec` and `_carapace style`) when not already present. It does **not** disable or replace Cobra's `completion`
  command (`command.go`). Only the opt-in `Standalone()` option sets `CompletionOptions.DisableDefaultCmd = true`
  (`carapace.go`).
- The docs describe this as a "Hidden Subcommand" that handles script generation and callbacks; the normal
  single-completer setup requires only `carapace.Gen(rootCmd)` on the root (`Gen` docs).
- `carapace.Gen` also bridges existing Cobra completion: it wraps `ValidArgsFunction` and registers Cobra flag completion
  functions from carapace `ActionMap` entries when Cobra has none (`compat.go`, `storage.go`). Conversely, carapace
  flag/positional lookups fall back to a Cobra `GetFlagCompletionFunc` / `ValidArgsFunction` via `ActionCobra`
  (`storage.go`). So both systems can coexist in one binary.
- `_carapace spec` prints a YAML spec derived from the Cobra tree (`command.go`, `internal/spec/spec.go`), so a separate
  hand-written spec is optional for the Cobra integration.

### Shell coverage and setup

- Cobra supports Bash, Zsh, fish, PowerShell
  ([Cobra docs](https://github.com/spf13/cobra/blob/main/site/content/completions/_index.md)). Carapace supports the
  same four plus Cmd (experimental), Elvish, Nushell, Oil, Tcsh (experimental), and Xonsh
  ([carapace README](https://github.com/carapace-sh/carapace/blob/master/README.md)).
- Per-command setup without carapace-bin: source the binary's own generated snippet, e.g. Bash
  `source <(agents-sandbox _carapace)`, Zsh `source <(agents-sandbox _carapace)`, fish
  `agents-sandbox _carapace | source`, PowerShell `agents-sandbox _carapace | Out-String | Invoke-Expression`
  ([Gen docs](https://carapace-sh.github.io/carapace/carapace/gen.html)). The shell argument is optional and detected
  from the parent process name.
- PowerShell carapace setup requires `Set-PSReadlineKeyHandler -Key Tab -Function MenuComplete` (otherwise raw ANSI
  escape codes appear); Cobra's PowerShell setup only needs the generated script invoked
  ([carapace setup docs](https://carapace-sh.github.io/carapace-bin/setup.html)).
- The docs warn that directly sourcing multiple completions this way increases shell startup time and point to
  `lazycomplete` ([Gen docs](https://carapace-sh.github.io/carapace/carapace/gen.html)).

### Carapace-bin and carapace-spec are separate, optional

- **carapace** (Go library): `carapace.Gen` + actions, embedded in `agents-sandbox`; no external binary required for
  completion ([carapace README](https://github.com/carapace-sh/carapace/blob/master/README.md)).
- **carapace-bin** (separate binary, MIT): provides completions for many CLIs and loads user specs from
  `${UserConfigDir}/carapace/specs`; it is a separate install (`brew install carapace`, apt/rpm, etc.) and requires
  the user to run `carapace _carapace` in shell setup
  ([carapace-bin README](https://github.com/carapace-sh/carapace-bin/blob/master/README.md),
  [install](https://carapace-sh.github.io/carapace-bin/install.html),
  [user spec docs](https://github.com/carapace-sh/carapace-bin/blob/master/docs/src/spec/user.md)). If the goal is
  agents-sandbox completion, carapace-bin is not required; it would only be needed if users wanted one global
  completion setup covering many commands, or if an upstream agents-sandbox completer were added.
- **carapace-spec** (YAML spec format/binary): defines completions in YAML and generates shell snippets with
  `carapace-spec <file.yaml>`; carapace-bin supports macros/overrides via user specs
  ([carapace-spec README](https://github.com/carapace-sh/carapace-spec/blob/master/README.md),
  [usage docs](https://github.com/carapace-sh/carapace-spec/blob/master/docs/src/carapace-spec/usage.md),
  [carapace-bin spec docs](https://github.com/carapace-sh/carapace-bin/blob/master/docs/src/spec.md)). For a Go/Cobra
  CLI, a spec is not required: the Cobra integration derives subcommands/flags from the tree, and `_carapace spec` can
  export a spec if desired.

## What would change in command definitions

Carapace does **not** infer value completions from flag types or command args. Like Cobra, it needs explicit
registration; it supplies an action API:

- Static values: `carapace.Gen(cmd).PositionalCompletion(carapace.ActionValues(...))` and flag values via
  `FlagCompletion(carapace.ActionMap{"flag": carapace.ActionValues(...)})`
  ([PositionalCompletion](https://raw.githubusercontent.com/carapace-sh/carapace/master/docs/src/carapace/gen/positionalCompletion.md),
  [FlagCompletion](https://raw.githubusercontent.com/carapace-sh/carapace/master/docs/src/carapace/gen/flagCompletion.md),
  [ActionValues](https://raw.githubusercontent.com/carapace-sh/carapace/master/docs/src/carapace/defaultActions/actionValues.md)).
- Dynamic values: `ActionCallback`, `ActionExecCommand`, `ActionFiles`/`ActionDirectories`, `ActionMultiParts`,
  `ActionList`, etc. ([action docs tree](https://github.com/carapace-sh/carapace/tree/master/docs/src/carapace/action);
  [ActionExecCommand](https://raw.githubusercontent.com/carapace-sh/carapace/master/docs/src/carapace/defaultActions/actionExecCommand.md)).
  For example `agents-sandbox list --quiet` or internal sandbox/state lookups could back sandbox-name completion,
  `agent.Names()` could back `--agent`/agent positional completion, and config key lists could back `config get/set`.
- Existing Cobra completion functions can be reused via `carapace.ActionCobra(...)`
  ([ActionCobra](https://raw.githubusercontent.com/carapace-sh/carapace/master/docs/src/carapace/defaultActions/actionCobra.md));
  third-party `ValidArgsFunction` / `RegisterFlagCompletionFunc` registrations are bridged automatically.
- The integration point would be a single `carapace.Gen(rootCmd)` call in `buildRootCmd` in
  `cmd/agents-sandbox/commands.go`, plus per-command `PositionalCompletion` / `FlagCompletion` registrations. A
  compile-time config check `carapace.Test(t)` is available
  ([Gen docs](https://carapace-sh.github.io/carapace/carapace/gen.html)).

Two integration details from the source matter for this repo:

1. **Preflight on every completion call.** Carapace's internal traversal calls only its own `PreRun` hook and does not
   call the root Cobra `PersistentPreRunE` ([traverse.go](https://github.com/carapace-sh/carapace/blob/master/traverse.go)).
   However the hidden `_carapace` command is a normal Cobra child, so invoking `agents-sandbox _carapace ...` triggers
   the root `PersistentPreRunE` in `commands.go` before `Run`. Add `_carapace` to the preflight/runtime-skip logic
   (like `cmdCompletion` today) and make sure nothing in that path writes to stdout; otherwise completion output is
   corrupted or every Tab tries to provision microsandbox.
2. **Completion callbacks have no CLI preflight context.** Dynamic actions run during the hidden command's `Run`, not
   the normal command's `RunE`, and should not assume the resolver/runtime state set by preflight. Calling the CLI
   itself via `ActionExecCommand` would re-enter preflight; calling internal packages directly avoids that but must be
   fast, read-only, and side-effect-free.

## Costs and compatibility

Sources: [carapace go.mod](https://github.com/carapace-sh/carapace/blob/master/go.mod), GitHub repo metadata
(Apache-2.0; ~1,525 stars and active as of 2026-12-29).

- **Dependencies:** carapace requires `github.com/carapace-sh/carapace-shlex/v2`, `github.com/spf13/cobra v1.10.2`
  (already pinned here), `github.com/spf13/pflag v1.1.0` (already pinned here), `go.yaml.in/yaml/v3 v3.0.6` (the repo
  already depends on yaml v4, but v3 is an additional major), and `golang.org/x/sys v0.51.0` (already a direct
  dependency here). It targets Go 1.26.0; this repo is on Go 1.27.0, so no toolchain conflict.
- **Binary size:** no published figure for the embedded cost; it is a Go module plus shell snippet templates and
  action packages. The issue lists this as an open question; no measurement exists in the repo or upstream docs.
  Adding it is additive code (a hidden subcommand plus actions), not a separate runtime.
- **No new Go dependency alternative:** Cobra's own `ValidArgsFunction` / `RegisterFlagCompletionFunc` already support
  dynamic completion and descriptions/directives for bash/zsh/fish/powershell
  ([Cobra docs](https://github.com/spf13/cobra/blob/main/site/content/completions/_index.md)); the repo could satisfy
  the core value-completion asks with zero new dependencies, losing carapace's extra shells, richer action helpers,
  styling, and carapace-bin ecosystem.
- **Shell setup:** Cobra's generated per-shell script vs carapace's per-command `_carapace` snippet (plus optional
  carapace-bin global setup). Both require the user to add one line to shell init; carapace's PowerShell setup has the
  extra PSReadLine key-handler requirement noted above.
- **Behavioral compatibility:** registering carapace actions also populates Cobra's completion path when no Cobra
  function existed, so existing `completion bash|zsh|fish|powershell` output remains available and gets the same value
  completions where bridged. Keeping `completion` (the default) while adding `_carapace` is the additive shape; removing
  `completion` would be a breaking change and would strand users who set up Cobra's script.

## Bottom line

Issue #1605's open questions answer as follows:

- **Spec file needed?** No for the Cobra integration: `carapace.Gen(rootCmd)` covers the existing tree; `carapace-spec`
  YAML is optional (and `_carapace spec` can emit one). carapace-bin is optional too.
- **Keep or replace Cobra's `completion`?** Keep it: the normal carapace integration adds a hidden `_carapace`
  subcommand without touching the default `completion` command; only `Standalone()` disables it.
- **What it adds beyond Cobra:** explicit action-based value completers (including shell-side helpers like
  files/exec/callbacks and descriptions/styling), bridging of Cobra's `ValidArgsFunction`/`RegisterFlagCompletionFunc`,
  and more shells (Elvish, Nushell, Oil, Xonsh, Cmd, Tcsh in addition to bash/zsh/fish/powershell). It does not make
  value completion automatic.
- **What it costs:** one new Go module and its transitive deps, `_carapace` preflight/stdout guards, and an additional
  shell-setup path; binary-size impact is unmeasured. For just the #1605 candidates (agent profiles, sandbox/config
  names, config keys), implementing `ValidArgsFunction`/`RegisterFlagCompletionFunc` directly gets the same four
  shells without a new dependency; carapace's distinctive value is the extra shells, richer action ecosystem, and
  carapace-bin compatibility.
