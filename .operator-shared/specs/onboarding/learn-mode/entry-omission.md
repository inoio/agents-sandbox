---
description: 'Contract for the strict seed''s offer to import a host config without the whole entries (MCP servers, formatter table) that refuse it: what may be left out, how omissions are found, and what keeps the import refused.'
read_if: 'Changing SeedOptions.OmitEntries, transfer.OmittableEntries/TransferRequest.Omit, the omission prompt, or how a refused entry is left out of an import.'
---

# Leaving out whole entries from an import

One unsupported entry refuses the whole transfer unit. In an interactive seed the user may import the rest without it.

- **What may be left out.** Only whole entries the policy names (`transfer.OmittableEntries`): for opencode2 the MCP servers,
  `mcp.<id>` or `mcp.servers.<id>`, and the `formatter` table; for claude-code the credential helpers and `env.ANTHROPIC_CUSTOM_HEADERS` (refused
  outright) and `hooks`, `statusLine` and each `mcpServers.<id>` (left to the user tier). Nothing smaller: dropping one header, a permission rule, or any restriction could widen
  access. Plugins are not omittable: a plugin can reject a tool call or a permission request, and a `-name` entry of
  `plugin`/`plugins` switches a plugin off, so dropping one can widen access.
- **Formatter table.** It is offered only as a whole and only when no formatter in it sets `disabled` (to anything but
  `false`) and every member is an object. opencode2 runs no formatter without a `formatter` key, so the omission only
  takes programs away; with another layer switching them on, a dropped `disabled` entry would run that formatter again.
  Another unit member that sets `formatter` counts as a reference and blocks the offer; the word in a name or text
  does not, since `formatter` is a config key and nothing refers to it. The prompt says that the formatters do not run
  in the sandbox.
- **Finding them.** For each refused member, an entry is offered when omitting it alone removes at least one of its refusals, whether or not a user
  pattern could clear it, and omitting all offered entries leaves only refusals the declare offer can still clear. An entry
  that only needs declaring is therefore offered both ways: the omission comes first, and declining it leaves the declare offer. A member the omission
  cannot fix is not offered. The omission runs before the declare offer, which then sees the reduced document.
- **Walk.** `TransferRequest.Omit` removes the entries from the parsed document before the walk, so the installed copy
  (re-encoded from the tree) lacks them. A key or string value that holds a dropped entry's name as a whole word (`jira_*`,
  `jira`, text mentioning it) refuses the file, in every member of the unit, copied or not, with the reason `omitted-entry-referenced`; only keys and string values count: matching ignores case and reads any character outside
  `a-z0-9_` as `_`, as a tool name does (a character outside the basic plane counts as two, as in a UTF-16 harness; both spellings are checked). A setting that may refer to a dropped server keeps the import refused. An empty id is
  never omittable. Each offered entry shows the reason of the refusals its own omission clears; an entry whose omission only leaves a reference refusing is not offered. The result reports omissions only when the import installed something. An omission names one host file's entry; a same-named server in another file is not dropped with it.
- **Prompt.** `SeedOptions.OmitEntries` (interactive only) lists each entry by location and reason, never a value; an id shows
  only when it fits the server-name grammar and does not read as a secret. Declining or a non-interactive run refuses as
  before.
- **Same entry at the lock.** Each accepted entry carries a fingerprint of its value at offer time. The locked walk removes it only while the value still matches; a changed entry refuses the unit (`omitted-entry-changed`), and one that vanished is neither removed nor reported. The result lists only the entries the locked walk removed.
- **References elsewhere.** Before offering, every other member is checked for a setting that refers to a dropped entry, whether or not that member refuses for other reasons.
- **Lock and write-back.** The omission list applies on the walk under the lock. The write-back compares the managed copy
  with its baseline, so an entry the copy never held is neither removed nor re-added. The host config is never edited, and a
  later seed does not run while the managed copy exists.
