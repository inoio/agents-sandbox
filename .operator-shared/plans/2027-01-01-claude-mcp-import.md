---
description: 'Plan for #1772: import the user-scope MCP servers of the host ~/.claude.json into a launcher-owned claude/mcp.json and merge them into the VM ~/.claude.json.'
read_if: 'Working on #1772, claude-code MCP servers, the host import reading ~/.claude.json, or a launcher write into the VM ~/.claude.json.'
---

# claude-code: import the MCP servers of `~/.claude.json`

Issue: #1772.

## Facts (Claude Code documentation, read 2027-01-01, not checked against the 2.1.358 binary)

- User scope is the top-level `mcpServers` of `~/.claude.json`. Local scope, the default of `claude mcp add`, is
  `projects[<path>].mcpServers` in the same file. Project scope is `.mcp.json` in the project, which the VM already sees
  through `/workspace`. On a name collision local wins over project, project over user.
- `${VAR}` and `${VAR:-default}` expand in `command`, `args`, `env`, `url` and `headers`, also for entries in
  `~/.claude.json`. An unset variable without a default stays as text and the server still loads. Some credential
  variables read as empty in a remote server's `url` and `headers`.
- Types are `stdio`, `http` (alias `streamable-http`), `sse`, `ws`. `headersHelper` runs a command; `oauth` holds
  client settings.
- Unknown: whether a host `CLAUDE_CONFIG_DIR` moves `.claude.json`.

## Approach

The seed reads `~/.claude.json`, keeps only the top-level `mcpServers`, reviews that projection with the claude-code
strict policy and writes it to `<per-slug scope>/claude/mcp.json` as `{"mcpServers": {...}}`. Each run merges the
`mcp.json` of all config scopes (later scope wins per server name) into `mcpServers` of the VM `~/.claude.json`.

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

- Only the top-level `mcpServers` leaves the file. Nothing else is copied, logged, shown or hashed.
- The file is read through the in-home symlink rule with a size bound of its own (project history makes it larger than
  `readback.MaxHashedBytes`). An unreadable or invalid file imports no server and says so.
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

- The menu offers "Learn from my host setup" also when the only host config is a non-empty `mcpServers`. The source
  hash covers the canonical `mcpServers` only, so Claude Code's own state writes do not change it.
- The import summary lists one line per server, with the command or the URL. Programs the image lacks and the Node
  question come from the existing `seed_programs.go` checks.
- The report names the imported servers, the stored header tokens and the left-out servers with the reason.
- `/mcp` in the VM shows them as user-scope servers.

## Steps (one PR each, tests first)

1. **Say it is not copied.** When a claude-code host import runs and `~/.claude.json` has user-scope servers, the report
   says: "Your MCP servers in ~/.claude.json were not copied. To add one, run `claude mcp add --scope user` in the
   sandbox." Tests: present, absent, invalid file, no other content of the file in the output.
2. **Launcher `mcp.json`.** Scope merge, write into `~/.claude.json`, base and removal, no mirroring; usable by hand,
   with docs. Tests: unit tests of the merge (foreign keys, numbers, replace, remove, invalid file, no change no write),
   a flow test of provisioning, and one `msb` check that `claude mcp list` shows a server.
3. **Host import without header credentials.** Projection, policy rows, summary, managed `mcp.json`, menu offer and
   hash; replaces the message of step 1. Servers needing a secret are left out. Start by confirming that a projected
   document can join the claude-code walk and summary without becoming a `ConfigUnit` file; if it cannot, it gets its
   own summary.
4. **Header tokens.** Literal and `${NAME}` headers become scoped secrets. An `msb` journey checks that the VM holds
   only the placeholder and that the request header is substituted after Claude Code's expansion.

Each PR carries its changelog fragment and `docs/` change. Step 3 folds the contract into `config-transfer.md`; the last
step deletes this plan.

Not planned: saving servers added in the VM back to the host, local-scope import, OAuth, import without the strict
switch, a host `CLAUDE_CONFIG_DIR`.

## Open decisions

| Decision | Recommendation |
| --- | --- |
| VM target: merge into `~/.claude.json` or `--mcp-config` | Merge: it works for every `claude` start. |
| Ownership: re-apply and remove (base), or add only when the name is missing | Base, like the main config. Add-only is smaller but never delivers a changed or removed server. |
| Local scope of this project (the `claude mcp add` default) | Do not import. Extend the step-1 message to name these servers, so their absence is visible; it reads only their names. |
| Import with `strict-config-transfer` off | No: `settings.json` is not imported there either. Keep the step-1 message. |
| Literal `env` credentials of stdio servers | Leave the server out. An automatic secret would need a host the user has not named. |
