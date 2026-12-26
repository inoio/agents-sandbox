---
description: 'Contract for leaving parts of a host config out of the strict seed: the plugin questions, and the walk''s omission of whole entries.'
read_if: 'Changing SeedOptions.SelectPlugin, transfer.ReviewPlugins/OmittableEntries/TransferRequest.Omit, or how a plugin or entry is left out of an import.'
---

# Leaving out entries from an import

The user chooses what to leave out in the [import summary](config-transfer.md#import-summary) and, for plugins, one by
one (below).

`transfer.OmittableEntries` still names the whole entries that `RemoveUntransferred` and the hook fingerprint use. The
walk's `TransferRequest.Omit` and `OmitPaths`, with the reason `omitted-entry-referenced`, have no production caller
since the summary replaced the omission offer.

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
  it: both spellings kept, or a list in each of two files. Then no later question is asked, and the refusal names the kept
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
- **Import summary.** It never lists a plugin list the questions cover, nor one the policy admits. It does list a list
  without a question that the policy does not admit: an empty one, or the reviewed plugin twice.
- **Lock.** Whenever plugins can be asked about, every file's two lists are fingerprinted, also without a question; a
  changed list refuses the unit (`omitted-entry-changed`). A list the answers empty is removed.
- **Named packages.** Only `@mohak34/opencode-notifier` gets a note (npm, read 2026-12-25: a plugin for desktop
  notifications and sounds): the launcher can raise such alerts itself, which are off by default, so the note says how
  to turn them on (`--notify desktop` or the `notify` setting). Other packages get no judgement.
