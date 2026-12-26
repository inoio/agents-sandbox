---
description: 'Contract for the strict seed''s offer to import a host config without the whole entries (MCP servers, formatter table) that refuse it: what may be left out, how omissions are found, and what keeps the import refused.'
read_if: 'Changing SeedOptions.OmitEntries, transfer.OmittableEntries/TransferRequest.Omit, the omission prompt, or how a refused entry is left out of an import.'
---

# Leaving out whole entries from an import

One unsupported entry refuses the whole transfer unit. In an interactive seed the user may import the rest without it.

- **What may be left out.** Only whole entries the policy names (`transfer.OmittableEntries`): for opencode2 the MCP servers,
  `mcp.<id>` or `mcp.servers.<id>`, and the `formatter` table; for claude-code the credential helpers and `env.ANTHROPIC_CUSTOM_HEADERS` (refused
  outright) and `hooks`, `statusLine` and each `mcpServers.<id>` (left to the user tier); for codex `notify`, `plugins`, `marketplaces`, `otel` and each `mcp_servers.<id>`. Nothing smaller: dropping one header, a permission rule, or any restriction could widen
  access. opencode2's plugin lists are not omittable as a whole; their entries are chosen one by one (below).
- **Formatter table.** It is offered only as a whole and only when no formatter in it sets `disabled` (to anything but
  `false`) and every member is an object. opencode2 runs no formatter without a `formatter` key, so the omission only
  takes programs away; with another layer switching them on, a dropped `disabled` entry would run that formatter again.
  The prompt says that the formatters do not run in the sandbox.
- **Finding them.** For each refused member, an entry is offered when omitting it alone removes at least one of its refusals, whether or not a user
  pattern could clear it, and omitting all offered entries leaves only refusals the declare offer can still clear. An entry
  that only needs declaring is therefore offered both ways: the omission comes first, and declining it leaves the declare offer. A member the omission
  cannot fix is not offered. The omission runs before the declare offer, which then sees the reduced document.
- **Walk.** `TransferRequest.Omit` removes the entries from the parsed document before the walk, so the installed copy
  (re-encoded from the tree) lacks them. A key or string value that holds a dropped entry's name as a whole word (`jira_*`,
  `jira`, text mentioning it) refuses the file, in every member of the unit, copied or not, with the reason `omitted-entry-referenced`; only keys and string values count: matching ignores case and reads any character outside
  `a-z0-9_` as `_`, as a tool name does (a character outside the basic plane counts as two, as in a UTF-16 harness; both spellings are checked). A setting that may refer to a dropped server keeps the import refused.
  A dropped top-level setting (`formatter`, `hooks`, `statusLine`) is a config key that nothing refers to, so only the
  same key in another unit member counts as a reference; its word in a name, a rule or text does not. For codex, a
  server id counts only in values no policy row decides (those of the user tier, other servers included, but not their
  ids), since a reviewed setting or a provider id refers to no server. An empty id is
  never omittable. Each offered entry shows the reason of the refusals its own omission clears; an entry whose omission only leaves a reference refusing is not offered. The result reports omissions only when the import installed something. An omission names one host file's entry; a same-named server in another file is not dropped with it.
- **Credentials of an omitted entry.** A possible credential of it that stands in a copied setting refuses the unit
  ([removed credentials](config-transfer.md#removed-credentials)).
- **Prompt.** `SeedOptions.OmitEntries` (interactive only) lists each entry by location and reason, never a value; an id shows
  only when it fits the server-name grammar and does not read as a secret. Declining or a non-interactive run refuses as
  before.
- **Same entry at the lock.** Each accepted entry carries a fingerprint of its value at offer time. The locked walk removes it only while the value still matches; a changed entry refuses the unit (`omitted-entry-changed`), and one that vanished is neither removed nor reported. The result lists only the entries the locked walk removed.
- **References elsewhere.** Before offering, every other member is checked for a setting that refers to a dropped entry, whether or not that member refuses for other reasons.
- **Lock and write-back.** The omission list applies on the walk under the lock. The write-back compares the managed copy
  with its baseline, so an entry the copy never held is neither removed nor re-added. The host config is never edited, and a
  later seed does not run while the managed copy exists.

## Plugins, one by one

- **Why a plugin may be left out.** A plugin can reject a tool call or a permission request, and its code does not show
  whether it does, so leaving one out can drop a safeguard. It is still allowed, as for claude-code hooks: refusing
  keeps the whole config out, permission rules included, which protects less than importing them without the guard.
  Consent is per plugin, and each question that can leave one out says such a check is then missing in the sandbox.
- **Questions.** `SeedOptions.SelectPlugin` (interactive only) asks about every entry of an unadmitted list
  (`transfer.ReviewPlugins`), once the install would succeed with every entry asked about left out,
  by the same dry run as the hook and secret offers (`dryRunInstall`). The plugin the policy
  reviewed (`@fro.bot/opencode-plugin` at the admitted version) is kept without a question.
  A registry name or `name@x.y.z` can be imported unchanged, unreviewed, with consent. A local path, an entry with
  options, or any other selector has no import answer: the question says why, and declining to leave it out, like a
  prompt that fails, ends the import: no later offer is made, and the refusal names the plugin. An entry is shown by name only when that is a package selector or a local path, short and not
  secret-shaped, else as "entry N"; an entry that cannot be shown has no import answer either.
- **Kept plugins that refuse the import.** The unit is dry-run again with the answers. A kept plugin can still refuse
  it: both spellings kept, a list in each of two files, or a name that refers to an entry the omission would leave out
  (`opencode-jira` beside a refused server `jira`). Then no later question is asked, and the refusal names the kept
  plugins as one reason, unless the refusal is `omitted-entry-changed`. It does not promise that the import works
  without them: the config, a secret or the managed scope can change before the lock.
- **No split.** A list holding a `-name` item (it switches a plugin off) or a `{` (a reference could expand to one) is
  not reviewed, so no answer can change which plugins are off. Every kept entry is an addition the user chose, so no
  other file or spelling of the list is switched back on by an omission.
- **Patterns and later seeds.** A path pattern covers a list, not a plugin. An imported entry saves `plugin.**` or
  `plugins.**`, which the write-back needs to hold the list fixed. Every seed ignores a saved or hand-written pattern
  below `plugin` or `plugins` (`transfer.ConsentedPerImport`, as for `hooks`), so a plugin is imported only on an answer
  given in that import: not when the questions stop, not from a list that appears after them, not in a non-interactive
  run. A left-out entry is recorded nowhere.
- **Declare offer.** It never covers a list the questions cover. It still covers a list without a question that the
  policy does not admit: an empty one, or the reviewed plugin twice.
- **Lock.** Whenever plugins can be asked about, every file's two lists are fingerprinted, also without a question; a
  changed list refuses the unit (`omitted-entry-changed`). A list the answers empty is removed.
- **Named packages.** Only `@mohak34/opencode-notifier` gets a note (npm, read 2026-12-25: a plugin for desktop
  notifications and sounds): the launcher can raise such alerts itself, which are off by default, so the note says how
  to turn them on (`--notify desktop` or the `notify` setting). Other packages get no judgement.
