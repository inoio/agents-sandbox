---
description: 'Contract for Cobra-native argument and flag value completion in cmd/agents-sandbox: dynamic sources, flag value domains, preflight isolation, best-effort behavior, and test requirements for #1605.'
read_if: 'Working on shell completion (`completion`, `__complete`, `ValidArgsFunction`, `RegisterFlagCompletionFunc`) in cmd/agents-sandbox; adding a command or flag whose value should complete; completion output, file fallback, or preflight side effects.'
---

# Shell completion

## Contract

The CLI completes argument and flag **values** using Cobra's native completion
mechanisms (`ValidArgsFunction` / `RegisterFlagCompletionFunc`). It keeps the
generated `completion` command for bash, zsh, fish, and powershell as the only
shell-script entry point.

- Completion is additive: command behavior, flag parsing, defaults, and
  validation are unchanged.
- Completers are optional hints. A completer never fails the command, never
  writes to stderr, and never blocks on a prompt.
- Completion callbacks are read-only and side-effect-free: no state mutation,
  no network call, no runtime provisioning, no image build or cache refresh,
  and no SDK or FFI-library loading or materialization. Backing listings are
  best-effort: an unavailable listing returns no candidates rather than an error.
- Non-path value completers return `ShellCompDirectiveNoFileComp` so shells do
  not fall back to host filenames. Path completers use the appropriate Cobra
  file/directory directive.
- A completion returns plain candidate tokens; no descriptions, ANSI styling,
  or shell-specific formatting.

Carapace is not part of this contract: no carapace dependency, no hidden
`_carapace` command, and no `carapace-spec` file. Existing Cobra completion
functions remain usable if carapace is ever layered on later.

## Preflight isolation

The completion entry points (`completion <shell>`, `__complete`, and
`__completeNoDesc`) bypass the launcher's root preflight. They must not:

- resolve the project identity or require a git checkout;
- run the project-config trust gate, config resolver, CLI settings application,
  or setup validation;
- provision the microsandbox runtime, refresh the runner-image cache, or load,
  extract, or write the embedded FFI library;
- print warnings, prompts, or progress to stdout or stderr.

Completion therefore works from any directory, including a non-git directory,
and its stdout contains only the completion protocol output.

## Value sources

Each dynamic value class has one source and one shared completer used by every
call site:

| Value class | Source | Notes |
| --- | --- | --- |
| Agent profiles | registered agent profile names (`agent.Names()`) | `stop`/`kill` also accept removed profile names that can still own a legacy VM |
| Sandbox names | private-home catalog read-only listing | never creates or starts a sandbox; includes task sandboxes only where the command accepts them (`sandbox inspect`, `sandbox remove --force`) |
| Project targets | the project slugs and `<slug>-<agent>` keys the purge engine accepts | excludes the implicit current-checkout default; runtime artifacts are read from the private-home catalog |
| Volume names | private-home catalog read-only listing | matches the names `volume inspect`/`remove`/ops accept |
| Image references | private-home catalog read-only listing | only launcher-owned runner image references |

Every catalog-backed listing is scoped to the private microsandbox home, not the
process-global `MSB_HOME`, and opens the SQLite catalog through a read-only VFS
that creates no database, WAL, shared-memory, or migration-lock files. A live
WAL is read with in-memory shared memory so uncheckpointed entries remain
visible; if the read-only constraint prevents reading the catalog, completion
returns no candidates.

Multi-value flags and variadic positionals do not suggest a candidate already
present for the same flag or argument list.

## Completable surface

### Agent profiles

`--agent` on:

- `run` (including root-implied `run` and `sandbox run`) and `shell` (including
  `sandbox shell`);
- `stop` and `kill` (including `sandbox stop` and `sandbox kill`);
- `build`, `image build`, `build dockerfile`, and `image build dockerfile`;
- `config agent` and `config provision` (both the flag and positional `[name]`);
- `config learn`;
- `volume migrate`, `volume reset`, and `volume edit`;
- `copy` and `sandbox copy`.

### Sandbox names

- `sandbox inspect <name>`;
- `sandbox remove [name]` without `--purge` (task sandboxes only with `--force`);
- `sandbox compact [name]`.

### Project targets

- `prune [target]` with `--purge`;
- `prune --purge=<target>`;
- `sandbox remove --purge [name]`.

### Volume names

- `volume inspect <name>`;
- `volume remove <name>...`;
- `volume migrate [volume-name]`, `volume reset [volume-name]`, and
  `volume edit [volume-name]`.

### Image references

- `image inspect <ref>`;
- `image remove <ref>...`.

### Enumerated flag values

- `--log-level` (persistent): `error`, `warning`, `info`, `verbose`;
- `--format`: `json` wherever the flag is defined (`list`, `df`, `prune`,
  `image prune`, `volume prune`, `sandbox prune`, `sandbox compact`,
  `image list`, `volume list`, and the inspect commands);
- `--network` on `run`/`shell`: `public`, `private`, `host`, `none`,
  completing the token being typed for comma-separated/repeated values;
- `--notify` on `run`: `on`, `off`, `desktop`, `audio`;
- `--channel` on `upgrade`: `stable`, `canary`.

### Path values

- `config provision --target`: host directory completion;
- `copy` / `sandbox copy` operands: host file completion for the operand
  without a `vm:` prefix; the `vm:` guest operand offers no suggestions;
- `sandbox compact --disk`: known guest disk mount paths (at least `/`) when a
  cheap local source exists; otherwise no suggestions.

## Testing

- Every completion class and enumerated flag has a `__complete` test asserting
  the candidate set and the no-file-completion directive.
- A preflight-isolation test runs completion from a non-git directory with an
  untrusted project config and asserts no prompt, warning, or preflight error,
  and clean stdout.
- A failing backing listing yields no candidates and a successful exit.
- An absent catalog returns no candidates from the catalog-backed completers
  (sandbox, volume, image) and writes no library or catalog files into the
  private home. Project targets can still come from project state and adoption
  claims, and agent profiles are independent of the catalog.
- With no cached FFI library, a seeded private-home catalog completes sandbox,
  volume, project-target, and image names without loading a native library or
  creating SQLite sidecar files, and reads that home's catalog rather than a
  different default microsandbox home.
- With no catalog, sandbox, volume, and image completion return successfully
  without creating the catalog database, WAL, shared-memory, or migration-lock
  files; project-target completion may still return candidates from project
  state and adoption claims.
- Rendered `completion bash` and `completion zsh` output is covered, and the
  existing `cli_*_test.go` suite still passes.
- `docs/commands.md`'s `completion` section describes the dynamic value
  completion.

## Out of scope

Carapace and extra shells; descriptions/styling; dynamic config-key completion
(no `config get`/`config set` command exists); freeform values such as sizes,
timeouts, ports, labels, proxies, agent versions, version pins, layer counts,
and worktree names; remote lookups; and guest-side `vm:` path completion.
