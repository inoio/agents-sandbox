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
  and no FFI-library materialization (SDK-backed completion proceeds only when
  the private home already holds the cached library for the linked SDK version,
  otherwise it returns no candidates). Backing listings are best-effort: an
  unavailable listing returns no candidates rather than an error.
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
- provision the microsandbox runtime, refresh the runner-image cache, or extract
  and write the embedded FFI library;
- print warnings, prompts, or progress to stdout or stderr.

Completion therefore works from any directory, including a non-git directory,
and its stdout contains only the completion protocol output.

## Value sources

Each dynamic value class has one source and one shared completer used by every
call site:

| Value class | Source | Notes |
| --- | --- | --- |
| Agent profiles | registered agent profile names (`agent.Names()`) | `stop`/`kill` also accept removed profile names that can still own a legacy VM |
| Sandbox names | local read-only sandbox listing | never creates or starts a sandbox; includes task sandboxes only where the command accepts them (`sandbox inspect`, `sandbox remove --force`) |
| Project targets | the project slugs and `<slug>-<agent>` keys the purge engine accepts | excludes the implicit current-checkout default |
| Volume names | local read-only managed-volume listing | matches the names `volume inspect`/`remove`/ops accept |
| Image references | private-home catalog read-only listing | only launcher-owned runner image references; scoped to the private microsandbox home, not the process-global `MSB_HOME` |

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
- An empty cache returns no candidates from dynamic completers and writes no
  library files into the private home.
- Image completion reads the private home catalog, not a different default
  microsandbox home, and creates no SQLite sidecar files.
- Rendered `completion bash` and `completion zsh` output is covered, and the
  existing `cli_*_test.go` suite still passes.
- `docs/commands.md`'s `completion` section describes the dynamic value
  completion.

## Out of scope

Carapace and extra shells; descriptions/styling; dynamic config-key completion
(no `config get`/`config set` command exists); freeform values such as sizes,
timeouts, ports, labels, proxies, agent versions, version pins, layer counts,
and worktree names; remote lookups; and guest-side `vm:` path completion.
