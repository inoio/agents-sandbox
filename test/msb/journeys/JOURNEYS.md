# msb journeys

Generated from the journey table (`Journeys`, `Exemptions`) by `TestJourneyCatalogueIsCurrent`; do not edit. Steps marked `# check` are recorded on failure and the journey goes on.
Run `go test -tags microsandbox_ffi_path ./test/msb/journeys/ -run TestJourneyCatalogueIsCurrent -args -update-catalogue` to regenerate it. See `.operator-shared/specs/testing/msb/msb-journeys.md`.

## uc1-learn-by-using

Runs on: opencode2, pi, oh-my-pi, codex

Not yet:

- claude-code: learn mode on this harness waits for the product (the strict seed has its own journeys): its read-back reads only the OAuth login store and withholds settings.json, which only the strict first-run seed reviews (#821)
- goose, grok-build, hermes, kimi-code, mistral-vibe, qwen-code: learn mode on this harness lands with the full rollout, #794

```gherkin
Scenario: uc1-learn-by-using
  Given a harness that writes its provider config gets a project of its own (uc1)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on
  And the provider is configured inside the VM
  When the user runs `agents-sandbox run`
  Then the first-run menu offers learn-by-using
  When the user chooses learn-by-using in the first-run menu
  When the user switches the raw host-config copy off for learning
  And the user declines a new home volume, if the launcher offers one
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  When the user sends the prompt "hello"
  And the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Save all, accepting the secret host question if asked
  # check
  Then the secret host question named the stub host, only on codex
  # check
  And the per-slug scope holds the learned credential
  # check
  And no project scaffolding appears
  # check
  And the first-run decision is recorded
```

## uc4-learn-from-host

Runs on: opencode2, pi, oh-my-pi, codex

Not yet:

- claude-code: learn mode on this harness waits for the product (the strict seed has its own journeys): its read-back reads only the OAuth login store and withholds settings.json, which only the strict first-run seed reviews (#821)
- goose, grok-build, hermes, kimi-code, mistral-vibe, qwen-code: learn mode on this harness lands with the full rollout, #794

```gherkin
Scenario: uc4-learn-from-host
  Given a harness that writes its provider config gets a project of its own (uc4)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on, except on codex
  And the host holds the harness's own config
  When the user runs `agents-sandbox run`
  Then the first-run menu offers learn-from-host
  When the user chooses learn-from-host in the first-run menu
  When the user switches the raw host-config copy off for learning
  And the user answers what a strict import asks, if the harness has one, except on codex
  And the user declines a new home volume, if the launcher offers one
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  When the user sends the prompt "hello"
  And the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Save all, accepting the secret host question if asked
  # check
  Then the secret host question named the stub host, only on pi
  # check
  And the secret host question named the stub host, only on oh-my-pi
  # check
  And the per-slug scope holds the learned credential
  # check
  And the per-slug scope excludes the host login store
```

## strict-upgrade-from-default-copy

Runs on: opencode2

Network profile: `host`

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: the journey drives opencode2's default-copy to strict-write-back transition; the other agents need their own journeys (#1455)

```gherkin
Scenario: strict-upgrade-from-default-copy
  Given the journey runs on a project of its own (upgrade)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the host holds the harness's own config
  And the provider comes only from the host's config
  When the user runs `agents-sandbox run`
  Then the first-run menu offers learn-from-host
  When the user chooses learn-from-host in the first-run menu
  When the user switches the raw host-config copy off for learning
  And the user declines a new home volume, if the launcher offers one
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  When the user sends the prompt "hello"
  Then the stub provider served the turn
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Save all
  # check
  Then the per-slug scope holds the learned credential
  When the strict config transfer is on
  And the user runs `agents-sandbox run --learn`
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  When the user sends the prompt "journeys upgrade turn"
  Then the stub provider served the turn
  # check
  And the harness shows the stub's reply
  When the user turns compaction off and adds an unreviewed setting in the agent's config
  And the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt and accepts the managed config selection
  # check
  Then the per-slug scope holds the learned credential
  # check
  And the per-slug managed config holds the changed setting
  # check
  And the per-slug managed config leaves out the unreviewed setting
```

## config-learn-replay

Runs on: pi, oh-my-pi, codex

Not yet:

- claude-code: learn mode on this harness waits for the product (the strict seed has its own journeys): its read-back reads only the OAuth login store and withholds settings.json, which only the strict first-run seed reviews (#821)
- goose, grok-build, hermes, kimi-code, mistral-vibe, qwen-code: learn mode on this harness lands with the full rollout, #794
- opencode2: opencode2's real Later session replay is driven by later-config-learn

```gherkin
Scenario: config-learn-replay
  Given a harness that writes its provider config gets a project of its own (replay)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on
  And the provider is configured inside the VM
  And the user runs `agents-sandbox run --learn`
  And the user switches the raw host-config copy off for learning
  And the user declines a new home volume, if the launcher offers one
  And the user leaves the harness's own setup, if it shows one
  And the harness TUI comes up
  And the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Discard
  And a recorded learning session whose launcher is gone
  When the user runs `agents-sandbox config learn`
  And the user applies every proposal
  # check
  Then the secret host question named the stub host
  # check
  And the per-slug scope holds the learned credential
  # check
  And the per-slug scope holds no managed agent config
  # check
  And the learn artefact is deleted
  # check
  And the learn session record is cleared
```

## later-config-learn

Runs on: opencode2

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: the Later-then-`config learn` journey drives opencode2; the other harnesses replay through config-learn-replay

```gherkin
Scenario: later-config-learn
  Given a harness that writes its provider config gets a project of its own (later)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on
  And the provider is configured inside the VM
  When the user runs `agents-sandbox run --learn`
  And the user switches the raw host-config copy off for learning
  And the user declines a new home volume, if the launcher offers one
  And the per-slug scope is recorded before the learning write
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  When the user quits the harness and the learn exit prompt appears
  Then a learning session with its capture is recorded for review
  When the user answers the exit prompt with Discard
  # check
  Then the learn session record is cleared
  # check
  And the learn artefact is deleted
  # check
  And the credential value is absent from every config scope
  # check
  And the per-slug scope holds no managed agent config
  # check
  And the per-slug scope is unchanged
  When the user runs `agents-sandbox config learn`
  # check
  Then config learn reports no learning session to review
  When the user runs `agents-sandbox run --learn`
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Later
  Then a learning session with its capture is recorded for review
  When the user runs `agents-sandbox config learn`
  And the user applies every proposal
  # check
  Then the per-slug scope holds the learned credential
  # check
  And the per-slug scope holds no managed agent config
  # check
  And the learn artefact is deleted
  # check
  And the learn session record is cleared
```

## attribution-observed-pair

Runs on: opencode2, pi, oh-my-pi, codex

Network profile: `host`

Not yet:

- claude-code: learn mode on this harness waits for the product (the strict seed has its own journeys): its read-back reads only the OAuth login store and withholds settings.json, which only the strict first-run seed reviews (#821)
- goose, grok-build, hermes, kimi-code, mistral-vibe, qwen-code: learn mode on this harness lands with the full rollout, #794

```gherkin
Scenario: attribution-observed-pair
  Given the journey runs on a project of its own (attribution)
  And a fresh isolated home
  And the stub provider is provisioned into the VM on a route through the learn proxy
  And the experimental learn gate is on
  And the strict config transfer is on
  And the provider is configured inside the VM
  And the host configures the harness's key as a secret for the stub
  When the user runs `agents-sandbox run --learn`
  When the user switches the raw host-config copy off for learning
  And the user declines a new home volume, if the launcher offers one
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  When the user sends the prompt "hello"
  Then the stub provider served the turn
  # check
  And the harness shows the stub's reply
  When the user quits the harness and the learn exit prompt appears
  # check
  Then the learn proxy attributed the real credential to the stub's host
  When the host removes the secret declaration the session started with
  When the user answers the exit prompt with Save all, accepting the secret host question if asked
  # check
  Then the copy-off save asks no secret host question, only on opencode2
  # check
  And the per-slug scope holds the learned credential
  # check
  And the learned network policy is no wider than the run's
  # check
  And the learned network policy locks egress and keeps the stub
```

## strict-config-write-back

Runs on: opencode2

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: the journey drives opencode2's JSON/JSONC write-back; claude-code and Codex have dedicated save journeys (#1151, #1459)

```gherkin
Scenario: strict-config-write-back
  Given the journey runs on a project of its own (strictwriteback)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on
  And the launcher merges the agent's config snippets
  When the user runs `agents-sandbox run --learn`
  When the user switches the raw host-config copy off for learning
  And the user declines a new home volume, if the launcher offers one
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  When the user turns compaction off and adds an asked provider
  And the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt and accepts the managed config selection
  # check
  Then the per-slug managed config holds only the changed setting
  And the old home holds a reset sentinel
  When the user stops the project VM
  And the user resets the home volume
  And the user runs `agents-sandbox run`
  Then the harness TUI comes up
  # check
  And the VM's new home has no old-home sentinel and holds the saved compaction setting
  When the user quits the harness and the launcher exits 0
```

## strict-config-seed

Runs on: opencode2

Not yet:

- claude-code, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: the strict-seed journey drives opencode2; claude-code has its own (strict-claude-seed)
- codex: strict-codex-seed drives codex's seed

```gherkin
Scenario: strict-config-seed
  Given the journey runs on a project of its own (strictseed)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on
  And the host holds the harness's own config
  And the host environment sets JOURNEYS_GITHUB_PAT
  When the user runs `agents-sandbox run`
  Then the first-run menu offers learn-from-host
  When the user chooses learn-from-host in the first-run menu
  When the user switches the raw host-config copy off for learning
  # check
  Then the seed offers the secret by variable, host and header, never by value
  When the user lets the seed create the secret
  # check
  Then the seed asks about the plugin and says what leaving it out loses
  When the user leaves the plugin out
  # check
  Then the user accepts the import summary, which names mcp.servers.context7, mcp.servers.github, Leave out:, your formatters do not run in the sandbox
  And the user declines a new home volume, if the launcher offers one
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  # check
  And the per-slug scope holds the servers, the reference and the scoped secret
  # check
  And the VM's variable JOURNEYS_GITHUB_PAT holds a value other than the host's
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Save all
```

## strict-opencode2-commands

Runs on: opencode2

Network profile: `host`

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: the journey drives opencode2's local MCP command seed; the other harnesses have no reviewed local MCP command policy under opencode2's config seed (#1407)

```gherkin
Scenario: strict-opencode2-commands
  Given the journey runs on a project of its own (strictcommands)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on
  And the host holds the harness's own config
  When the user runs `agents-sandbox run`
  Then the first-run menu offers learn-from-host
  When the user chooses learn-from-host in the first-run menu
  When the user switches the raw host-config copy off for learning
  # check
  Then the seed offers the local MCP server commands
  When the user imports the commands one by one, declining one
  And the user declines a new home volume, if the launcher offers one
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  # check
  And the per-slug managed config holds only the accepted commands
  # check
  And opencode2 lists the accepted local MCP servers in /api/mcp
  # check
  And the imported sleep command runs in the VM with its cwd and environment
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Save all
  And the per-slug scope is recorded before the learning write
  When the user runs `agents-sandbox run`
  Then the harness TUI comes up
  # check
  And the later run asks no command question
  # check
  And the per-slug scope is unchanged
  When the user quits the harness and the launcher exits 0
```

## strict-claude-seed

Runs on: claude-code

Network profile: `host`

Not yet:

- codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode2, pi, qwen-code: the journey drives claude-code's settings.json seed; opencode2 and codex have journeys of their own (strict-config-seed, strict-codex-seed), and the other harnesses have no reviewed seed policy (#873)

```gherkin
Scenario: strict-claude-seed
  Given the project holds no Dockerfile left by a previous run
  And the journey runs on a project of its own (strictclaudeseed)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on
  And the host holds the harness's own config
  When the user runs `agents-sandbox run`
  Then the first-run menu offers learn-from-host
  When the user chooses learn-from-host in the first-run menu
  When the user switches the raw host-config copy off for learning
  # check
  Then the seed offers only the hook that can run in the sandbox
  When the user imports all hooks but one, asked one by one
  # check
  Then the seed offers to add node to the image
  When the user adds node to the image
  When the user switches on statusLine in the import summary
  # check
  Then the user accepts the import summary, which names model, ANTHROPIC_API_KEY, stored as a secret for api.anthropic.com, copies its script ~/.claude/hooks/journeys-status.sh
  And the user declines a new home volume, if the launcher offers one
  And the user leaves the harness's own setup, if it shows one
  # check
  Then the harness takes the moved key without asking
  # check
  And the per-slug scope holds the model, the key's placeholder and the scoped secret
  # check
  And the VM's key variable is the placeholder, not the key
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Save all
  And the user stops the project VM
  And the launcher is configured with the harness's stub settings
  And the project holds no journeys-hook.txt left by a previous run
  And the project holds no journeys-declined.txt left by a previous run
  And the project holds no journeys-allowed.txt left by a previous run
  And the project holds no journeys-forbidden.txt left by a previous run
  And the project holds no journeys-status.txt left by a previous run
  And the project's own settings check commands with a program the sandbox lacks
  And the project holds no journeys-node.txt left by a previous run
  And the project's image is built with the added node
  And the stub answers the next turn by writing "journeys-hook-turn.txt"
  And the host's desktop notifier is a recorder (hook)
  When the user runs `agents-sandbox run --notify desktop`
  # check
  Then the harness takes the moved key without asking
  When the user sends the prompt "journeys strict seed turn"
  Then the stub provider served the turn
  # check
  And the turn carries the moved key's secret
  # check
  And the model receives the session-start hook's context
  # check
  And "journeys-hook-turn.txt" is in the project on the host, owned by the host user
  # check
  And "journeys-hook.txt" is in the project on the host, owned by the host user
  # check
  And "journeys-node.txt" is in the project on the host, owned by the host user
  # check
  And the project holds no "journeys-declined.txt"
  # check
  And "journeys-status.txt" is in the project on the host, owned by the host user
  # check
  And the hook notifier shows "agents-sandbox: journeys-hook"
  # check
  And the harness shows the stub's reply
  When the stub answers the next turn by running "touch journeys-forbidden.txt"
  And the user sends the prompt "journeys forbidden command turn"
  # check
  Then the harness shows the stub's reply
  # check
  And the model receives the guard's refusal
  # check
  And the project holds no "journeys-forbidden.txt"
  When the stub answers the next turn by running "touch journeys-allowed.txt"
  And the user sends the prompt "journeys allowed command turn"
  # check
  Then the harness shows the stub's reply
  # check
  And "journeys-allowed.txt" is in the project on the host, owned by the host user
  # check
  And the missing program is reported
  When the user quits the harness and the launcher exits 0
```

## strict-claude-subscription-seed

Runs on: claude-code

Network profile: `host`

Not yet:

- codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode2, pi, qwen-code: the journey drives claude-code's settings.json seed; opencode2 and codex have journeys of their own (strict-config-seed, strict-codex-seed), and the other harnesses have no reviewed seed policy (#873)

```gherkin
Scenario: strict-claude-subscription-seed
  Given the journey runs on a project of its own (strictclaudesub)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on
  And the host holds the harness's own config
  When the user runs `agents-sandbox run`
  Then the first-run menu offers learn-from-host
  When the user chooses learn-from-host in the first-run menu
  When the user switches the raw host-config copy off for learning
  # check
  Then the user accepts the import summary, which names model
  And the user declines a new home volume, if the launcher offers one
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  # check
  And the per-slug scope holds the model, no key and no login store
  # check
  And the VM holds no copy of the host's login
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Save all
```

## strict-pi-seed

Runs on: pi

Network profile: `host`

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode2, qwen-code: the strict-pi-seed journey drives pi's settings.json, models.json and mcp.json seed (#1461)

```gherkin
Scenario: strict-pi-seed
  Given the journey runs on a project of its own (strictpiseed)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on
  And the host holds the harness's own config
  And the host environment sets JOURNEYS_ACME_API_KEY
  When the user runs `agents-sandbox run`
  Then the first-run menu offers learn-from-host
  When the user chooses learn-from-host in the first-run menu
  When the user switches the raw host-config copy off for learning
  # check
  Then the seed offers the secret by variable, host and header, never by value
  When the user lets the seed create the secret
  # check
  When the user accepts the import summary, which names providers.acme.baseUrl, providers.acme.apiKey, providers.ollama-host.baseUrl, providers.ollama-host.apiKey, providers.acme.models, Leave out:, providers.acme.headers.Cookie, providers.acme.compat, providers.ollama-local.baseUrl, providers.ollama-local.apiKey, providers.ollama-local.models, mcpServers.docs, mcpServers.local, packages, httpProxy, runs a program, runs pi packages; install them in the sandbox, sends model requests and keys through a proxy
  When the user takes over defaultProvider
  When the user takes over an endpoint the question warns about
  When the user takes over the host-gateway endpoints of ollama-host, stub
  And the user declines a new home volume, if the launcher offers one
  Then the harness TUI comes up
  # check
  And the per-slug scope holds the imported settings and providers without pi's state or the left-out settings
  # check
  And the VM's variable JOURNEYS_ACME_API_KEY holds a value other than the host's
  When the user sends the prompt "journeys pi strict-seed turn"
  # check
  Then the harness shows the stub's reply
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Discard
```

## strict-pi-save

Runs on: pi

Network profile: `host`

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode2, qwen-code: the strict-pi-save journey saves pi's settings.json write-back; the other harnesses have their own save journeys (#1461)

```gherkin
Scenario: strict-pi-save
  Given the journey runs on a project of its own (strictpisave)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on
  And the host holds the harness's own config
  And the launcher is configured with the harness's stub settings
  When the user runs `agents-sandbox run`
  Then the first-run menu offers learn-from-host
  When the user chooses learn-from-host in the first-run menu
  When the user switches the raw host-config copy off for learning
  # check
  Then the seed offers the secret by variable, host and header, never by value
  When the user lets the seed create the secret
  # check
  When the user accepts the import summary, which names providers.acme.baseUrl, providers.acme.apiKey, providers.ollama-host.baseUrl, providers.ollama-host.apiKey, providers.acme.models, mcpServers.docs, mcpServers.local, Leave out:, packages, httpProxy
  When the user takes over defaultProvider
  When the user takes over an endpoint the question warns about
  When the user takes over the host-gateway endpoints of ollama-host, stub
  And the user declines a new home volume, if the launcher offers one
  Then the harness TUI comes up
  # check
  And the per-slug scope holds the imported settings and providers without pi's state or the left-out settings
  When the guest edits the managed files
  And the user sends the prompt "journeys pi save settings"
  # check
  Then the harness shows the stub's reply
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Discard
  # check
  Then the per-slug settings hold the seed's theme after the decline
  When the user stops the project VM
  When the user runs `agents-sandbox run --learn`
  And the user declines a new home volume, if the launcher offers one
  When the guest edits the managed files
  And the user sends the prompt "journeys pi save settings"
  # check
  Then the harness shows the stub's reply
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt and accepts the managed config selection
  # check
  Then the per-slug scope holds the saved theme and the seed's provider and MCP values
  # check
  And the save names the provider and MCP changes per file
  And the old home holds a reset sentinel
  When the user stops the project VM
  And the user resets the home volume
  And the user runs `agents-sandbox run`
  Then the harness TUI comes up
  # check
  And the reset home holds no old-home sentinel and the saved theme
  When the user quits the harness and the launcher exits 0
```

## run-setup-instructions

Runs on: claude-code

Network profile: `public`

Not yet:

- codex: codex follows the claude-code J5 `run --setup` journey
- goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: the `run --setup` instruction-import journey starts with claude-code; other harnesses need separate adapter coverage
- opencode2: opencode2 follows the claude-code J5 `run --setup` journey

```gherkin
Scenario: run-setup-instructions
  Given the journey runs on a project of its own (run-setup-instructions)
  And a fresh isolated home
  And Claude Code's startup state is provisioned through the home manifest
  And the experimental learn gate is on
  And the strict config transfer is on
  And the user sets `provision-host-config: false`
  When the user runs `agents-sandbox run`
  Then the first-run menu offers learn-by-using
  When the user chooses learn-by-using in the first-run menu
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Save all
  # check
  Then the first-run decision is recorded
  And the host holds instruction files and two scripted skills
  When the user runs `agents-sandbox run`
  Then the harness TUI comes up
  When the user quits the harness and the launcher exits 0
  When the user runs `agents-sandbox run --setup`
  Then the first-run menu offers learn-from-host
  When the user chooses learn-from-host in the first-run menu
  And the user answers yes to one scripted skill and no to another
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  # check
  And a shell verifies the setup import was provisioned to the VM, but the declined skill was not
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Discard
```

## strict-claude-save

Runs on: claude-code

Network profile: `host`

Not yet:

- codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode2, pi, qwen-code: the journey saves claude-code's settings.json; strict-config-write-back drives opencode2's write-back and strict-codex-save drives Codex

```gherkin
Scenario: strict-claude-save
  Given the journey runs on a project of its own (strictclaudesave)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on
  And the launcher is configured with the harness's stub settings
  When the user runs `agents-sandbox run --learn`
  When the user switches the raw host-config copy off for learning
  And the user declines a new home volume, if the launcher offers one
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  When the user runs /model claude-opus-5-5
  And the user runs /effort high
  And the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt and accepts the managed config selection
  # check
  Then the per-slug managed settings hold the model and its effort level
  And the old home holds a reset sentinel
  When the user stops the project VM
  And the user resets the home volume
  And the user runs `agents-sandbox run`
  Then the harness TUI comes up
  # check
  And the VM's new home has no old-home sentinel and holds the saved model and effort level
  When the user quits the harness and the launcher exits 0
```

## review-and-save

Runs on: claude-code

Network profile: `host`

Not yet:

- codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode2, pi, qwen-code: the Review-and-save journey offers claude-code's settings write-back and login-key proposal; only claude-code has both proposals to review (#1542)

```gherkin
Scenario: review-and-save
  Given the journey runs on a project of its own (reviewsave)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on
  And the launcher is configured with the harness's stub settings
  And the harness's login store holds a plain-text API key
  When the user runs `agents-sandbox run --learn`
  When the user switches the raw host-config copy off for learning
  And the user declines a new home volume, if the launcher offers one
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  When the user runs /model claude-opus-5-5
  And the user runs /effort high
  And the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Review and save
  And the user accepts the proposal to save the changed settings and declines the proposal to move the login key into a secret
  # check
  Then the per-slug managed settings hold the model and its effort level
  # check
  And the credential value is absent from every config scope
```

## strict-codex-seed

Runs on: codex

Network profile: `host`

Not yet:

- claude-code, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode2, pi, qwen-code: the journey drives the import of codex's hooks and config; claude-code's travel in its settings (strict-claude-seed), and the other harnesses have journeys of their own or no reviewed seed policy (#873)

```gherkin
Scenario: strict-codex-seed
  Given the journey runs on a project of its own (strictcodexseed)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on
  And the host holds the harness's own config
  And the host environment sets JOURNEYS_GATEWAY_KEY
  And the project holds no journeys-codex-hook.txt left by a previous run
  And the project holds no journeys-codex-declined.txt left by a previous run
  And the project holds no journeys-codex-allowed.txt left by a previous run
  And the project holds no journeys-codex-forbidden.txt left by a previous run
  And the project holds no journeys-codex-restarted.txt left by a previous run
  When the user runs `agents-sandbox run`
  Then the first-run menu offers learn-from-host
  When the user chooses learn-from-host in the first-run menu
  When the user switches the raw host-config copy off for learning
  # check
  Then the seed offers the hooks of both codex files
  When the user imports all hooks but one, asked one by one
  # check
  Then the seed offers the secret by variable, host and header, never by value
  When the user lets the seed create the secret
  # check
  Then the user accepts the import summary, which names Leave out:, mcp_servers.journeys-docs, runs a program
  When the user takes over an endpoint the question warns about
  And the user takes over an endpoint the question warns about
  And codex asks to review the hooks, and the user trusts them
  And the user declines a new home volume, if the launcher offers one
  Then the harness TUI comes up
  # check
  And the per-slug scope holds the chosen hooks, and a config without hooks, trust or the MCP server
  # check
  And env.secret.yaml scopes the gateway's key to its host
  # check
  And the VM's variable JOURNEYS_GATEWAY_KEY holds a value other than the host's
  When the stub answers the next turn by running "touch journeys-codex-allowed.txt && sed -i '1i model_verbosity = \"low\"' ~/.codex/config.toml"
  And the user sends the prompt "journeys codex allowed command turn"
  # check
  Then the harness shows the stub's reply
  # check
  And "journeys-codex-allowed.txt" is in the project on the host, owned by the host user
  # check
  And "journeys-codex-hook.txt" is in the project on the host, owned by the host user
  When the stub answers the next turn by running "touch journeys-codex-forbidden.txt"
  And the user sends the prompt "journeys codex forbidden command turn"
  # check
  Then the harness shows the stub's reply
  # check
  And the model receives the guard's refusal
  # check
  And the project holds no "journeys-codex-forbidden.txt"
  # check
  And the project holds no "journeys-codex-declined.txt"
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Save all
  # check
  Then the per-slug config saves the session's plain setting
  # check
  And the per-slug scope holds the chosen hooks, and a config without hooks, trust or the MCP server
  When the user stops the project VM
  And the project holds no journeys-codex-hook.txt left by a previous run
  And the stub answers the next turn by running "touch journeys-codex-restarted.txt"
  And the user runs `agents-sandbox run`
  Then the harness TUI comes up
  When the user sends the prompt "journeys codex turn after the restart"
  # check
  Then the harness shows the stub's reply
  # check
  And "journeys-codex-restarted.txt" is in the project on the host, owned by the host user
  # check
  And "journeys-codex-hook.txt" is in the project on the host, owned by the host user
  # check
  And codex does not ask to review the hooks again
  And the user quits the harness and the launcher exits 0
```

## strict-codex-save

Runs on: codex

Network profile: `host`

Not yet:

- claude-code, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode2, pi, qwen-code: the journey saves a reviewed plain setting from Codex config.toml; the other harnesses have their own save journeys or no reviewed write-back policy (#1459)

```gherkin
Scenario: strict-codex-save
  Given the journey runs on a project of its own (strictcodexsave)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on
  And the launcher is configured with the harness's stub settings
  When the user runs `agents-sandbox run --learn`
  When the user switches the raw host-config copy off for learning
  And the user declines a new home volume, if the launcher offers one
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  When the stub answers the next turn by running "sed -i '1i model_verbosity = \"high\"' ~/.codex/config.toml"
  And the user sends the prompt "journeys codex save plain setting"
  # check
  Then the harness shows the stub's reply
  And the stub provider served the turn
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Review and save
  And the user accepts the managed config selection
  # check
  Then the per-slug config holds Codex's saved plain setting
  And the old home holds a reset sentinel
  When the user stops the project VM
  And the user resets the home volume
  And the user runs `agents-sandbox run`
  Then the harness TUI comes up
  # check
  And the VM's new home has no old-home sentinel and holds Codex's saved plain setting
  When the user quits the harness and the launcher exits 0
```

## strict-new-provider

Runs on: claude-code, codex

Network profile: `host`

Not yet:

- goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode2, pi, qwen-code: the journey saves a new provider with its key and model for claude-code and codex; the other harnesses have no reviewed write-back policy (#1459)

```gherkin
Scenario: strict-new-provider
  Given the journey runs on a project of its own (strictnewprovider)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on
  And the launcher is configured with the harness's stub settings
  When the user runs `agents-sandbox run --learn`
  When the user switches the raw host-config copy off for learning
  And the user declines a new home volume, if the launcher offers one
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  When the session configures a new provider with its key and model
  And the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt and saves the new provider selection
  # check
  Then the per-slug config holds the new provider, its key and its model
  And the old home holds a reset sentinel
  When the user stops the project VM
  And the user resets the home volume
  And the user runs `agents-sandbox run`
  Then the harness TUI comes up
  # check
  And the VM's new home has no old-home sentinel and holds the saved new provider config
  When the user quits the harness and the launcher exits 0
```

## imported-key-upstream

Runs on: opencode2, claude-code, codex

Network profile: `host`

Not yet:

- goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: only opencode2, claude-code and codex have a strict import that creates a provider's secret (#1454)

```gherkin
Scenario: imported-key-upstream
  Given the journey runs on a project of its own (upstreamauth)
  And a fresh isolated home
  And a stub stands in for the provider, and the sandbox reaches nothing else
  And the experimental learn gate is on
  And the strict config transfer is on
  And the host holds a config with a provider key
  When the user runs `agents-sandbox run`
  Then the first-run menu offers learn-from-host
  When the user chooses learn-from-host in the first-run menu
  When the user switches the raw host-config copy off for learning
  And the user accepts what the import asks
  And the user declines a new home volume, if the launcher offers one
  Then the harness TUI comes up
  # check
  And the imported secret is limited to the provider's host and headers
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Save all
  And the user stops the project VM
  And later runs may reach public hosts
  And the harness's state is no longer provisioned from the host
  And the user runs `agents-sandbox run`
  Then the harness TUI comes up
  # check
  And the VM's variable for the secret holds a value other than the key
  # check
  And the VM's config names the key by reference and nothing there holds it
  When the user sends the prompt "journeys imported key turn"
  # check
  Then the harness shows the stub's reply
  # check
  And the provider's host receives the turn with the real key in its header
  # check
  And the VM home and environment hold no copy of the imported host credential
```

## learning-gate-keeps-the-copy-on

Runs on: opencode2

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: the declined #1525 copy-off question is harness-independent: one answer proves the refusal, and the learning journeys drive a learning run (#1525)

```gherkin
Scenario: learning-gate-keeps-the-copy-on
  Given the journey runs on a project of its own (gateno)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  When the user runs `agents-sandbox run --learn`
  When the user declines switching the raw host-config copy off for learning
  Then the harness TUI comes up
  When the user quits the harness and the launcher exits 0
  # check
  Then the declined question wrote nothing to the per-slug scope
  When the user runs `agents-sandbox config learn`
  # check
  Then config learn reports no learning session to review
  When the user runs `agents-sandbox run --learn`
  When the user declines switching the raw host-config copy off for learning
  Then the harness TUI comes up
  When the user quits the harness and the launcher exits 0
  # check
  Then the declined question wrote nothing to the per-slug scope
```

## core-session

Runs on: opencode2, claude-code, codex, pi, oh-my-pi, hermes, kimi-code, qwen-code, goose, mistral-vibe, grok-build

Network profile: `host`

```gherkin
Scenario: core-session
  Given the journey runs on a project of its own (core)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the launcher is configured with the harness's stub settings
  And the stub answers the next turn by writing "journeys-core.txt"
  When the user runs `agents-sandbox run`
  Then the harness TUI comes up
  # check
  And the experimental notice matches the harness's profile
  # check
  And no project scaffolding appears
  When the user sends the prompt "journeys core first turn"
  Then the stub provider served the turn
  # check
  And "journeys-core.txt" is in the project on the host, owned by the host user
  # check
  And the harness shows the stub's reply
  When another client runs `agents-sandbox run` on the same project
  Then the harness TUI comes up
  # check
  And no reconfig prompt appears
  When the user sends the prompt "journeys core second client"
  # check
  Then the harness shows the stub's reply
  When the user switches to the client whose session the resume picks
  And the user sends the prompt "journeys core first client again"
  # check
  Then the harness shows the stub's reply
  When every other client quits first
  And the user switches to the client whose session the resume picks
  And the user quits the harness and the launcher exits 0
  And the user stops the project VM
  When the user runs the harness again, resuming the last session
  Then the harness TUI comes up
  # check
  And the launcher boots the stopped VM again
  # check
  And the resumed session shows "journeys core first client again"
  When the user quits the harness and the launcher exits 0
```

## harness-login

Runs on: codex, claude-code, opencode2, pi, oh-my-pi

Network profile: `none`

Harnesses run serially (shared host callback ports).

Not yet:

- goose, grok-build, hermes, kimi-code, mistral-vibe, qwen-code: the provider-login journey covers loopback browser flows in the current adapter set; other auth modes remain in the harness rollout (#794, #875)

```gherkin
Scenario: harness-login
  Given the journey runs on a project of its own (login)
  And a fresh isolated home
  And the launcher is configured
  And the host's browser is a recorder
  When the user starts the harness's browser login
  Then the host's browser opens the login link, which names a callback in the VM
  When the browser returns to the callback after the sign-in
  # check
  Then the callback reaches the harness in the VM, behind the host boundary
  And the login command ends
  When the user stores a harness login from the shell (when the adapter can store a login)
  And the user stops the project VM (when the adapter can store a login)
  # check
  Then the harness reports the stored login from the shell (when the adapter can store a login)
  When the user runs `agents-sandbox run` (when the adapter can store a login)
  Then the harness TUI comes up (when the adapter can store a login)
  # check
  And the harness starts signed in (when the adapter can store a login)
  When the user quits the harness and the launcher exits 0 (when the adapter can store a login)
```

## mcp-oauth-login

Runs on: codex, claude-code, opencode2, pi, oh-my-pi, hermes

Network profile: `host`

Not yet:

- goose, grok-build, kimi-code, mistral-vibe, qwen-code: the MCP-OAuth journey covers remote OAuth flows in the current adapter set; other harnesses remain in the rollout (#794, #875)

```gherkin
Scenario: mcp-oauth-login
  Given the journey runs on a project of its own (mcp)
  And a fresh isolated home
  And the host's browser is a recorder
  And an MCP server behind an OAuth authorization server is declared for the harness
  And the stub provider is provisioned into the VM
  And the launcher is configured with the harness's stub settings
  When the user signs the harness in to the MCP server
  Then the host's browser opens the login link, which names a callback in the VM
  When the user signs in at the authorization server in the browser
  Then the MCP sign-in completes with a token exchange in the VM
  When the user stops the project VM
  And only MCP calls after the VM stop count as persistence evidence
  And the user runs `agents-sandbox run`
  Then the harness TUI comes up
  # check
  And the launcher boots the stopped VM again
  When the harness checks the MCP connection when startup is lazy
  # check
  And the harness calls the MCP server with the sign-in's token
  # check
  And claude mcp list shows the launcher's MCP server, only on claude-code
  When the user quits the harness and the launcher exits 0
```

## proxy-observes-the-stub

Runs on: opencode2

Network profile: `host`

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: whether a stub route passes the learn proxy does not depend on the harness; one answers it (#955)

```gherkin
Scenario: proxy-observes-the-stub
  Given the journey runs on a project of its own (proxy)
  And a fresh isolated home
  And the stub provider is provisioned into the VM on a route through the learn proxy
  And the experimental learn gate is on
  When the user runs `agents-sandbox run --learn`
  When the user switches the raw host-config copy off for learning
  And the user declines a new home volume, if the launcher offers one
  Then the harness TUI comes up
  When the user sends the prompt "hello"
  Then the stub provider served the turn
  # check
  And the harness shows the stub's reply
  When the user quits the harness and the learn exit prompt appears
  # check
  Then the learn proxy observed the stub's host
  When the user answers the exit prompt with Save all
```

## learn-exposed-login-key

Runs on: codex, claude-code

Not yet:

- goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode2, pi, qwen-code: learn mode inspects only codex's and claude-code's login stores for a plain-text API key (#873, #892)

```gherkin
Scenario: learn-exposed-login-key
  Given a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on
  And the harness's login store holds a plain-text API key
  When the user runs `agents-sandbox run --learn`
  When the user switches the raw host-config copy off for learning
  And the user declines a new home volume, if the launcher offers one
  Then the harness TUI comes up
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Save all
  # check
  Then the per-slug scope holds the key as a secret
  # check
  And the VM's login store holds the placeholder, not the key
  # check
  And a later renewing login survives provisioning
  When the user resets the provisioned login's home volume
  # check
  Then the VM's login store holds the placeholder, not the key
```

## learn-login-key-env-route

Runs on: claude-code

Network profile: `public,host`

Not yet:

- codex: codex reads its moved key from the provisioned auth.json, which learn-exposed-login-key covers; only claude-code reads it from its environment (#873, #892)
- goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode2, pi, qwen-code: learn mode inspects only codex's and claude-code's login stores for a plain-text API key (#873, #892)

```gherkin
Scenario: learn-login-key-env-route
  Given the journey runs on a project of its own (envkey)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the strict config transfer is on
  And the harness's login store holds a plain-text API key
  When the user runs `agents-sandbox run --learn`
  When the user switches the raw host-config copy off for learning
  And the user declines a new home volume, if the launcher offers one
  Then the harness TUI comes up
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Save all
  # check
  Then the per-slug scope holds the key as a secret
  When the user drops the stored login key, as the follow-up asks
  And the harness reaches the stub with the moved key as its only credential
  And the user runs `agents-sandbox run`
  # check
  Then the harness takes the moved key without asking
  When the user sends the prompt "journeys moved login key turn"
  Then the stub provider served the turn
  # check
  And the harness shows the stub's reply
  # check
  And the turn carries the moved key's secret
  When the user quits the harness and the launcher exits 0
```

## secret-substitution-spike

Runs on: opencode2

Network profile: `host`

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: the secret-substitution route spike starts with opencode2 (#794)

```gherkin
Scenario: secret-substitution-spike
  Given the run opts in with AGENTS_SANDBOX_JOURNEYS_SECRET_SPIKE
  And the journey runs on a project of its own (secret)
  And a fresh isolated home
  And the HTTPS stub uses a host-scoped env secret instead of a plain key
  And the launcher is configured with the harness's stub settings
  When the user runs `agents-sandbox run`
  Then the harness TUI comes up
  # check
  And the VM environment holds only the secret placeholder
  When the user sends the prompt "journeys secret substitution turn"
  Then the stub provider served the turn
  # check
  And the harness shows the stub's reply
  # check
  And the HTTPS model turn carries the substituted secret, not its placeholder
  When the user quits the harness and the launcher exits 0
```

## home-hook

Runs on: opencode2

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: the home-hook journey drives opencode2; the startup-hook and provisioning contract is harness-independent (#791)

```gherkin
Scenario: home-hook
  Given the journey runs on a project of its own (hook)
  And a fresh isolated home
  And the launcher provisions home files and a startup hook
  And the launcher is configured
  And the project holds no journeys-home-hook.txt left by a previous run
  When the user runs `agents-sandbox run`
  Then the harness TUI comes up
  # check
  And the launcher streams the startup hook's output
  # check
  And "journeys-home-hook.txt" is in the project on the host, owned by the host user
  When the user quits the harness and the launcher exits 0
```

## host-copy-switch-off

Runs on: opencode2

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: the host-copy switch-off journey drives opencode2; the question about the home volume is harness-independent

```gherkin
Scenario: host-copy-switch-off
  Given the journey runs on a project of its own (switch-off)
  And a fresh isolated home
  And the host holds the harness's own config
  And the launcher copies the host config into the sandbox
  And the launcher is configured
  When the user works in a sandbox that holds the copy
  And the user stops the project VM
  And the user sets `provision-host-config: false`
  Then the user confirms a new home volume, and the old one is kept
```

## agent-config-merge

Runs on: opencode2

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: the agent-config merge journey drives opencode2; the snippet-over-drop-in merge contract is harness-independent (#791, #794)

```gherkin
Scenario: agent-config-merge
  Given the journey runs on a project of its own (merge)
  And a fresh isolated home
  And the launcher provisions home files and a startup hook
  And the host holds the harness's own config
  And the launcher merges the agent's config snippets
  And the launcher is configured
  # check
  And the VM file /home/dev/.journeys/home-note.txt holds the expected values
  # check
  And the VM file /home/dev/.config/opencode/dropin-note.txt holds the expected values
  # check
  And the agent's merged config in the VM holds the snippet's values
```

## serve-only

Runs on: opencode2

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: the serve-only journey drives opencode2, the profile with a serve daemon; serve-only is a launcher-level mode (#791)

```gherkin
Scenario: serve-only
  Given the journey runs on a project of its own (serve)
  And a fresh isolated home
  And the launcher is configured
  When the user runs `agents-sandbox run --serve-only`
  Then the launcher publishes a serve-only URL
  # check
  And the serve-only URL answers on the host
  # check
  And the serve-only URL refuses a client without the printed credential and accepts it
  When the user stops serving with Ctrl-C and the launcher exits 0
  When the user runs `agents-sandbox run --serve-only`
  Then the launcher publishes a serve-only URL
  When the user stops serving with Ctrl-D and the launcher exits 0
  When the user runs `agents-sandbox run --serve-only`
  Then the launcher publishes a serve-only URL
  When the user stops serving with SIGTERM and the launcher exits 0
```

## worktree-session

Runs on: opencode2

Network profile: `host`

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: `--worktree` needs a daemon-based agent; the other profiles run through the interactive TUI (#791)

```gherkin
Scenario: worktree-session
  Given the journey selects its own project (worktree)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the launcher is configured with the harness's stub settings
  And the project is a git checkout with a commit
  And the selected project's runner image is prebuilt
  And the stub answers the next turn by writing "journeys-worktree.txt" relative to the agent's directory
  When the user runs `agents-sandbox run --worktree <name>`
  Then the launcher reports it created the worktree
  # check
  And the host checkout's git dir registers the guest worktree
  Then the harness TUI comes up
  When the user sends the prompt "journeys worktree turn"
  Then the stub provider served the turn
  # check
  And the harness shows the stub's reply
  # check
  And "journeys-worktree.txt" is in the agent's worktree and not in the host project
  When the user quits the harness and the launcher exits 0
  And the stub answers the next turn by writing "journeys-worktree-relaunch.txt" relative to the agent's directory
  And the user runs `agents-sandbox run --worktree <name>`
  Then the launcher reports it reuses the worktree
  Then the harness TUI comes up
  When the user sends the prompt "journeys worktree relaunch turn"
  # check
  Then the harness shows the stub's reply
  # check
  And "journeys-worktree-relaunch.txt" is in the agent's worktree and not in the host project
  When the user quits the harness and the launcher exits 0
  And the user removes the worktree from a shell in the VM
  # check
  Then the host checkout's git dir no longer registers the worktree
  Given the user adds a worktree of the project on the host under .worktrees
  And the stub answers the next turn by writing "journeys-host-worktree.txt" relative to the agent's directory
  When the user runs `agents-sandbox run` from a subdirectory of the host worktree
  Then the harness TUI comes up
  When the user sends the prompt "journeys host worktree turn"
  # check
  Then the harness shows the stub's reply
  # check
  And "journeys-host-worktree.txt" is in the host worktree's subdirectory the user launched from
  # check
  And the guest starts in the host worktree's subdirectory below /workspace, where git resolves the worktree
  When the user quits the harness and the launcher exits 0
```

## docker-in-sandbox

Runs on: opencode2

Network profile: `host`

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: the Docker-in-sandbox journey drives opencode2; Docker is a launcher-level capability (#791)

```gherkin
Scenario: docker-in-sandbox
  Given the journey runs on a Docker-enabled project of its own (docker)
  And the project holds no .docker-cli-probes left by a previous run
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the launcher is configured with the harness's stub settings
  And the host prepares a fresh Docker run ID and guest script
  When the user runs `agents-sandbox run --docker`
  Then the harness TUI comes up
  When the stub asks opencode2 to run the guest Docker script
  And the user sends the prompt "journeys build and run Docker inside the sandbox"
  Then the stub provider served the turn
  # check
  And the harness shows the stub's reply
  # check
  And the guest Docker image ran and reported its version to the host
  When the user quits the harness and the launcher exits 0
  # check
  Then the launcher never ran the guest docker CLI for its probes
```

## notify

Runs on: opencode2, claude-code, grok-build, kimi-code, mistral-vibe, qwen-code

Network profile: `host`

Not yet:

- codex: codex has no signal for a failed turn; notify-without-error covers it
- goose, hermes, oh-my-pi, pi: the agent has no session alerts yet (#1401)

```gherkin
Scenario: notify
  Given the journey runs on a project of its own (notify)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the launcher is configured with the harness's stub settings
  And the host's desktop notifier is a recorder (notifying client)
  When the user runs `agents-sandbox run --notify desktop`
  Then the harness TUI comes up
  When the user sends the prompt "journeys notify done turn"
  # check
  Then the harness shows the stub's reply
  # check
  And the notifying client notifier shows "agents-sandbox: agent done"
  When the stub answers the next turn by asking "Journeys notify question?"
  And the user sends the prompt "journeys notify input turn"
  # check
  Then the notifying client notifier shows "agents-sandbox: input requested"
  When the user answers "Journeys notify question?"
  # check
  Then the harness shows the stub's reply
  # check
  And the notifying client notifier shows "agents-sandbox: agent done"
  When the stub fails the turns
  And the user sends the prompt "journeys notify error turn"
  # check
  Then the notifying client notifier shows "agents-sandbox: session error"
  And the stub answers turns again
  Given the host's desktop notifier is a recorder (quiet client)
  When another client runs `agents-sandbox run` on the same project
  Then the harness TUI comes up
  When the user switches to client 1
  And the user quits the harness and the launcher exits 0
  And the user switches to client 2
  And the user sends the prompt "journeys notify quiet client turn"
  # check
  Then the harness shows the stub's reply
  # check
  And the quiet client notifier shows nothing
  When the user quits the harness and the launcher exits 0
```

## notify-without-error

Runs on: codex

Network profile: `host`

Not yet:

- claude-code, grok-build, kimi-code, mistral-vibe, opencode2, qwen-code: it reports failed turns, which notify covers
- goose, hermes, oh-my-pi, pi: the agent has no session alerts yet (#1401)

```gherkin
Scenario: notify-without-error
  Given the journey runs on a project of its own (notify-without-error)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the launcher is configured with the harness's stub settings
  And the host's desktop notifier is a recorder (notifying client)
  When the user runs `agents-sandbox run --notify desktop`
  Then the harness TUI comes up
  When the user sends the prompt "journeys notify done turn"
  # check
  Then the harness shows the stub's reply
  # check
  And the notifying client notifier shows "agents-sandbox: agent done"
  When the stub answers the next turn by asking "Journeys notify question?"
  And the user sends the prompt "journeys notify input turn"
  # check
  Then the notifying client notifier shows "agents-sandbox: input requested"
  When the user answers "Journeys notify question?"
  # check
  Then the harness shows the stub's reply
  # check
  And the notifying client notifier shows "agents-sandbox: agent done"
  Given the host's desktop notifier is a recorder (quiet client)
  When another client runs `agents-sandbox run` on the same project
  Then the harness TUI comes up
  When the user switches to client 1
  And the user quits the harness and the launcher exits 0
  And the user switches to client 2
  And the user sends the prompt "journeys notify quiet client turn"
  # check
  Then the harness shows the stub's reply
  # check
  And the quiet client notifier shows nothing
  When the user quits the harness and the launcher exits 0
```

## curl-less-worktree-session

Runs on: opencode2

Network profile: `host`

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: the curl-less custom-base acceptance rerun drives opencode2's guest HTTP/SSE paths (#263)

```gherkin
Scenario: curl-less-worktree-session
  Given the journey selects its own project (curl-less-worktree)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the launcher is configured with the harness's stub settings
  And the project is a git checkout with a commit
  And the selected project's runner image is prebuilt
  And the stub answers the next turn by writing "journeys-worktree.txt" relative to the agent's directory
  When the user runs `agents-sandbox run --worktree <name>`
  Then the launcher reports it created the worktree
  # check
  And the host checkout's git dir registers the guest worktree
  Then the harness TUI comes up
  When the user sends the prompt "journeys worktree turn"
  Then the stub provider served the turn
  # check
  And the harness shows the stub's reply
  # check
  And "journeys-worktree.txt" is in the agent's worktree and not in the host project
  When the user quits the harness and the launcher exits 0
  And the stub answers the next turn by writing "journeys-worktree-relaunch.txt" relative to the agent's directory
  And the user runs `agents-sandbox run --worktree <name>`
  Then the launcher reports it reuses the worktree
  Then the harness TUI comes up
  When the user sends the prompt "journeys worktree relaunch turn"
  # check
  Then the harness shows the stub's reply
  # check
  And "journeys-worktree-relaunch.txt" is in the agent's worktree and not in the host project
  When the user quits the harness and the launcher exits 0
  And the user removes the worktree from a shell in the VM
  # check
  Then the host checkout's git dir no longer registers the worktree
  Given the user adds a worktree of the project on the host under .worktrees
  And the stub answers the next turn by writing "journeys-host-worktree.txt" relative to the agent's directory
  When the user runs `agents-sandbox run` from a subdirectory of the host worktree
  Then the harness TUI comes up
  When the user sends the prompt "journeys host worktree turn"
  # check
  Then the harness shows the stub's reply
  # check
  And "journeys-host-worktree.txt" is in the host worktree's subdirectory the user launched from
  # check
  And the guest starts in the host worktree's subdirectory below /workspace, where git resolves the worktree
  When the user quits the harness and the launcher exits 0
  # check
  Then the launcher output never reports a missing curl command
```

## curl-less-notify

Runs on: opencode2, claude-code, grok-build, kimi-code, qwen-code

Network profile: `host`

Not yet:

- codex, goose, hermes, oh-my-pi, pi: the curl-less custom-base acceptance rerun drives opencode2's guest HTTP/SSE paths (#263)
- mistral-vibe: it exits on a base without CA certificates, which the fixture lacks

```gherkin
Scenario: curl-less-notify
  Given the journey selects its own project (curl-less-notify)
  And the selected project's runner image is prebuilt
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the launcher is configured with the harness's stub settings
  And the host's desktop notifier is a recorder (notifying client)
  When the user runs `agents-sandbox run --notify desktop`
  Then the harness TUI comes up
  When the user sends the prompt "journeys notify done turn"
  # check
  Then the harness shows the stub's reply
  # check
  And the notifying client notifier shows "agents-sandbox: agent done"
  When the stub answers the next turn by asking "Journeys notify question?"
  And the user sends the prompt "journeys notify input turn"
  # check
  Then the notifying client notifier shows "agents-sandbox: input requested"
  When the user answers "Journeys notify question?"
  # check
  Then the harness shows the stub's reply
  # check
  And the notifying client notifier shows "agents-sandbox: agent done"
  When the stub fails the turns
  And the user sends the prompt "journeys notify error turn"
  # check
  Then the notifying client notifier shows "agents-sandbox: session error"
  And the stub answers turns again
  Given the host's desktop notifier is a recorder (quiet client)
  When another client runs `agents-sandbox run` on the same project
  Then the harness TUI comes up
  When the user switches to client 1
  And the user quits the harness and the launcher exits 0
  And the user switches to client 2
  And the user sends the prompt "journeys notify quiet client turn"
  # check
  Then the harness shows the stub's reply
  # check
  And the quiet client notifier shows nothing
  When the user quits the harness and the launcher exits 0
  # check
  Then the launcher output never reports a missing curl command
```

## no-coreutils-custom-base

Runs on: opencode2

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: the no-coreutils custom-base acceptance journey drives opencode2's guest helper paths (#263)

```gherkin
Scenario: no-coreutils-custom-base
  Given the journey runs on a Docker-enabled project of its own (no-coreutils)
  And a fresh isolated home
  And the launcher provisions home files and a startup hook
  And the launcher is configured
  When the user runs `agents-sandbox shell --docker`
  Then the no-coreutils base has helper-prepared home and Docker state
  When the user stops the project VM
  And the no-coreutils project Dockerfile is present for the volume command
  When the user migrates the home volume
  # check
  Then the migrated home volume keeps the marker on the no-coreutils base
```

## hermes-tool-ownership

Runs on: hermes

Not yet:

- claude-code, codex, goose, grok-build, kimi-code, mistral-vibe, oh-my-pi, opencode2, pi, qwen-code: the ownership contract is Hermes's: Hermes declares OwnedToolPaths, and Docker's bin ownership is covered by the image integration tests

```gherkin
Scenario: hermes-tool-ownership
  Given the journey runs on a project of its own (hermes-tool-ownership)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the launcher is configured with the harness's stub settings
  When the user runs `agents-sandbox run`
  Then the harness TUI comes up
  # check
  And the checkout and tool store are dev-writable while the tool bin and launchers refuse a dev write
  When the user quits the harness and the launcher exits 0
```
