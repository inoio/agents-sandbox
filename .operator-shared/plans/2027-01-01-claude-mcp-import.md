---
description: 'Plan for #1772: import the user- and local-scope MCP servers of the host ~/.claude.json into a launcher-owned claude/mcp.json and merge them into the VM ~/.claude.json.'
read_if: 'Working on #1772, claude-code MCP servers, the host import reading ~/.claude.json, or a launcher write into the VM ~/.claude.json.'
---

# claude-code: import the MCP servers of `~/.claude.json`

Issue: #1772.

## Facts (checked on Claude Code 2.1.358, 2027-01-01)

- User scope is the top-level `mcpServers` of `~/.claude.json`. Local scope, the default of `claude mcp add`, is
  `projects[<root>].mcpServers` in the same file. `<root>` is the directory of the main checkout: linked worktrees share
  it, and for a bare `.git` with worktrees it is the directory holding `.git`. Project scope is `<project>/.mcp.json`,
  which the VM already sees through `/workspace`.
- Claude Code does not read `mcpServers` from `settings.json` (#1800): the claude-code settings.json policy refuses
  that table, so step 3's projection needs its own rows.
- `${VAR}` and `${VAR:-default}` expand in `args`, `env`, `url` and `headers` (`command` from the documentation, not
  checked).
- A host `CLAUDE_CONFIG_DIR` moves the file to `$CLAUDE_CONFIG_DIR/.claude.json`.
- From the documentation only: on a name collision local wins over project, project over user; types are `stdio`,
  `http` (alias `streamable-http`), `sse`, `ws`; `headersHelper` runs a command; `oauth` holds client settings; some
  credential variables read as empty in a remote server's `url` and `headers`.

## Approach

The seed reads `~/.claude.json` (under `CLAUDE_CONFIG_DIR` when set) and keeps only the top-level `mcpServers` and the
`mcpServers` of this project's `<root>`, local winning per name. It reviews that projection with the claude-code
strict policy and writes it to `<per-slug scope>/claude/mcp.json` as `{"mcpServers": {...}}`. Each run merges the
`mcp.json` of all config scopes (later scope wins per server name) into `mcpServers` of the VM `~/.claude.json`.
In the VM they are user-scope servers: the VM and its config are per project, so no guest project key is needed.

Writing the VM state file:

- The launcher owns only the server entries it writes, each as a whole. Every other key of the file stays, including
  servers added in the VM under other names. Entries are never merged field by field.
- It records the written names and entries as a base on the home volume, as for the
  [main config](../specs/configuration/main-config-ownership.md), so a server dropped from `mcp.json` is removed.
- It writes only when the result differs, by rename, mode 0600, numbers preserved. A file that cannot be read or is not
  a JSON object is left alone with a warning. `StateDefaults` already has this handling.
- `mcp.json` is not mirrored to `~/.claude/`.
- A running Claude Code writes the same file. The PR that adds the write checks on the real binary what happens to an
  attached second client; the write happens only when the servers changed.

Alternative: mirror `mcp.json` into the VM and start the agent with `--mcp-config=<file>`. It never touches the state
file and needs no base, but a `claude` started from `shell` does not see the servers. `--mcp-config` is variadic, so
argument order needs care.

Ruled out: `/etc/claude-code/managed-mcp.json` takes exclusive control of MCP, and the `managedMcpServers` setting
accepts only HTTP/SSE servers without `${VAR}`.

## Security rules

- Only those two `mcpServers` objects leave the file; no other project's entry is read into the projection. Nothing else is copied, logged, shown or hashed.
- The file is read with a plain host read that follows the path, size-bounded to the untrusted-config bound (project
  history makes the file larger than `readback.MaxHashedBytes`). A missing file reads as nothing, wherever
  `CLAUDE_CONFIG_DIR` points; a relative one resolves against the directory agents-sandbox was launched in, as Claude
  Code does, not against the home. An unreadable, over-bound or not-JSON file imports no server and says so.
- `~/.claude.json` never becomes a read-back or write-back path.
- Each server is taken over or left out in the import summary. A `command` runs a program and is never preselected.
- Admitted members are `type`, `command`, `args`, `env`, `url`, `headers`. A server with any other member
  (`headersHelper`, `oauth`, unknown ones) is left out and named.
- Literal header credential: the rules of the
  [OpenCode 2 MCP header tokens](../specs/onboarding/learn-mode/config-transfer.md#opencode-2-mcp-header-tokens)
  (secret scoped to host and header, HTTPS only), with the file holding `${NAME}`.
- `${NAME}` in a header follows the declared-secret and secret-offer flow. In `env` it stays and resolves from the
  sandbox environment. In `url`, `command` or `args`, and any `${VAR:-default}` or `{env:NAME}`, leaves the server out.
- A literal credential in `env`, `url` or `args` leaves the server out: no host to scope it to. The message names
  `env.secret.yaml` and `${NAME}`.
- Literal credentials of the projection join the [screened values](../specs/onboarding/learn-mode/config-transfer.md#screened-values).
- An existing managed `mcp.json` is never overwritten.

## What the user sees

- The menu offers "Learn from my host setup" also when the only host config is a server in either scope. The source
  hash covers the canonical projection only, so Claude Code's own state writes do not change it.
- The import summary lists one line per server, with the scope, the command or the URL. Programs the image lacks and the Node
  question come from the existing `seed_programs.go` checks.
- The report names the imported servers, the stored header tokens and the left-out servers with the reason.
- `/mcp` in the VM shows them as user-scope servers.

## Steps (one PR each, tests first)

1. **Say it is not copied.** When a claude-code host import runs and `~/.claude.json` has user- or local-scope servers, the report
   says: "Your MCP servers in ~/.claude.json were not copied. To add one, run `claude mcp add --scope user` in the
   sandbox." Tests: present, absent, invalid file, no other content of the file in the output. (Done on this branch;
   the message is one line per server, a secret-shaped name withheld, and an import that returns an error reports no
   line.)
2. **Launcher `mcp.json`.** Scope merge, write into `~/.claude.json`, base and removal, no mirroring; usable by hand,
   with docs. Tests: unit tests of the merge (foreign keys, numbers, replace, remove, invalid file, no change no write),
   a flow test of provisioning, and one `msb` check that `claude mcp list` shows a server. (Built on this branch.)
3. **Host import without header credentials.** Projection, policy rows, summary, managed `mcp.json`, menu offer and
   hash; replaces the message of step 1. Servers needing a secret are left out. Start by confirming that a projected
   document can join the claude-code walk and summary without becoming a `ConfigUnit` file; if it cannot, it gets its
   own summary.
4. **Header tokens.** Literal and `${NAME}` headers become scoped secrets. An `msb` journey checks that the VM holds
   only the placeholder and that the request header is substituted after Claude Code's expansion.

Step 3 extracts the URL check of `codexMCPServerURL` into a shared `remoteMCPHost` for codex and claude-code: https,
a literal DNS name, no userinfo, query, fragment or dollar expansion. Claude-code adds only its own handling of
`${NAME}`. No further shared MCP abstraction before this second case shows what is common.

Each PR carries its changelog fragment and `docs/` change. Step 3 folds the contract into `config-transfer.md`; the last
step deletes this plan.

Not planned: saving servers added in the VM back to the host, OAuth, import without the strict
switch.

## Decisions (maintainer, 2027-01-01)

- Merge into the VM `~/.claude.json`, not `--mcp-config`: it works for every `claude` start.
- A base records what the launcher wrote, so changed and removed servers follow, like the main config.
- Local-scope servers of this project are imported.
- No import with `strict-config-transfer` off; the step-1 message stays.
- A stdio server with a literal `env` credential is left out.

## Decisions (review of step 1, 2027-01-01)

- The state file is read with a plain host read that follows the path, not the in-home `os.Root` read; only a missing
  file reads as silence.
- The decode is the standard library's strict JSON into the two tables, server values kept as raw JSON.
- The note is one entry per server name, so the report's per-file bound applies; a name that looks like a secret is
  withheld.
- The not-imported report's footer yields to a line's own advice ("unless its line already says how").
- An import that returns an error reports no state-file note.

## Decisions (review of step 2, 2027-01-01)

- A launcher `mcp.json` that exists but cannot be read or decoded holds the table's merge and its base off for that
  run; only a run whose every present launcher file was read removes or replaces. An invalid file never drops servers
  the launcher wrote before.
- One apply code path serves Provision and Materialize over the shared `mainConfigStore` (as the main config does),
  and a state default's base path is derived once, when the defaults are resolved.

## Decisions (adversarial review of step 2, 2027-01-01)

- The launcher table reads through `projectguard.ReadFile`, so a project-scope `mcp.json` changed since the approval
  holds the merge off like an unreadable one.
- The owned table's base is part of the bind-mount checks, as the main config's base is: it is resolved with the
  other provisioning paths, and a state file or its base at or beneath a mount is left untouched.
- A launcher file with input trailing its first JSON value, or empty or whitespace-only, is invalid like an
  undecodable one; a state file with trailing input is left alone; an empty state file is `{}`.
