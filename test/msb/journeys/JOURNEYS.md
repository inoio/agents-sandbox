# msb journeys

Generated from the journey table (`Journeys`, `Exemptions`) by `TestJourneyCatalogueIsCurrent`; do not edit. Steps marked `# check` are recorded on failure and the journey goes on.
Run `go test -tags microsandbox_ffi_path ./test/msb/journeys/ -run TestJourneyCatalogueIsCurrent -args -update-catalogue` to regenerate it. See `.operator-shared/specs/testing/msb-journeys.md`.

## uc1-learn-by-using

Runs on: opencode2, oh-my-pi

Not yet:

- claude-code: learn mode on this harness waits for the product: its read-back reads only the OAuth login store; settings.json, where an endpoint and key live, is neither read back nor seeded until #821
- codex: learn mode on this harness waits for the product: config.toml's inline provider token is already learned, but #849's planned strict config transfer will admit codex only once it has a reviewed key-path policy, which does not exist yet (#849, #873)
- goose, grok-build, hermes, kimi-code, mistral-vibe, opencode, qwen-code: learn mode on this harness lands with the full rollout, #794
- pi: learn mode on this harness waits for the product: its read-back withholds models.json, where a custom provider's key lives, until provider headers are classified (#820, #849)

```gherkin
Scenario: uc1-learn-by-using
  Given a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  When the user runs `agents-sandbox run`
  Then the first-run menu offers learn-by-using
  When the user chooses learn-by-using in the first-run menu
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  When the user sends the prompt "hello"
  And the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Save all
  # check
  Then the per-slug scope holds the learned credential
  # check
  And no project scaffolding appears
  # check
  And the first-run decision is recorded
```

## uc4-learn-from-host

Runs on: opencode2

Not yet:

- claude-code: learn mode on this harness waits for the product: its read-back reads only the OAuth login store; settings.json, where an endpoint and key live, is neither read back nor seeded until #821
- codex: learn mode on this harness waits for the product: config.toml's inline provider token is already learned, but #849's planned strict config transfer will admit codex only once it has a reviewed key-path policy, which does not exist yet (#849, #873)
- goose, grok-build, hermes, kimi-code, mistral-vibe, opencode, qwen-code: learn mode on this harness lands with the full rollout, #794
- oh-my-pi: the strict config transfer writes nothing on this harness: it has no reviewed transfer policy, so only a path the user authorizes itself can transfer (#849)
- pi: learn mode on this harness waits for the product: its read-back withholds models.json, where a custom provider's key lives, until provider headers are classified (#820, #849)

```gherkin
Scenario: uc4-learn-from-host
  Given a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the host holds the harness's own config
  When the user runs `agents-sandbox run`
  Then the first-run menu offers learn-from-host
  When the user chooses learn-from-host in the first-run menu
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  When the user sends the prompt "hello"
  And the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Save all
  # check
  Then the per-slug scope holds the learned credential
  # check
  And the per-slug scope excludes the host login store
```

## seed-transfers-provider-document

Runs on: opencode2

Not yet:

- claude-code: learn mode on this harness waits for the product: its read-back reads only the OAuth login store; settings.json, where an endpoint and key live, is neither read back nor seeded until #821
- codex: learn mode on this harness waits for the product: config.toml's inline provider token is already learned, but #849's planned strict config transfer will admit codex only once it has a reviewed key-path policy, which does not exist yet (#849, #873)
- goose, grok-build, hermes, kimi-code, mistral-vibe, opencode, qwen-code: learn mode on this harness lands with the full rollout, #794
- oh-my-pi: the strict config transfer writes nothing on this harness: it has no reviewed transfer policy, so only a path the user authorizes itself can transfer (#849)
- pi: learn mode on this harness waits for the product: its read-back withholds models.json, where a custom provider's key lives, until provider headers are classified (#820, #849)

```gherkin
Scenario: seed-transfers-provider-document
  Given a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the host holds the harness's own config
  When the user runs `agents-sandbox run`
  Then the first-run menu offers learn-from-host
  When the user chooses learn-from-host in the first-run menu
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  # check
  Then the per-slug scope holds the learned credential
  # check
  And the per-slug scope excludes the host login store
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Not now
```

## seed-declares-local-mcp

Runs on: opencode2

Not yet:

- claude-code: learn mode on this harness waits for the product: its read-back reads only the OAuth login store; settings.json, where an endpoint and key live, is neither read back nor seeded until #821
- codex: learn mode on this harness waits for the product: config.toml's inline provider token is already learned, but #849's planned strict config transfer will admit codex only once it has a reviewed key-path policy, which does not exist yet (#849, #873)
- goose, grok-build, hermes, kimi-code, mistral-vibe, opencode, qwen-code: learn mode on this harness lands with the full rollout, #794
- oh-my-pi: the strict config transfer writes nothing on this harness: it has no reviewed transfer policy, so only a path the user authorizes itself can transfer (#849)
- pi: learn mode on this harness waits for the product: its read-back withholds models.json, where a custom provider's key lives, until provider headers are classified (#820, #849)

```gherkin
Scenario: seed-declares-local-mcp
  Given a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the host holds the harness's own config
  When the user runs `agents-sandbox run`
  Then the first-run menu offers learn-from-host
  When the user chooses learn-from-host in the first-run menu
  And the user authorizes each path outside the reviewed policy
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  # check
  Then the per-slug scope holds the learned credential
  # check
  And the per-slug scope excludes the host login store
  # check
  And the per-slug config records the declared path
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Not now
```

## seed-reports-user-approved-path

Runs on: opencode2

Not yet:

- claude-code: learn mode on this harness waits for the product: its read-back reads only the OAuth login store; settings.json, where an endpoint and key live, is neither read back nor seeded until #821
- codex: learn mode on this harness waits for the product: config.toml's inline provider token is already learned, but #849's planned strict config transfer will admit codex only once it has a reviewed key-path policy, which does not exist yet (#849, #873)
- goose, grok-build, hermes, kimi-code, mistral-vibe, opencode, qwen-code: learn mode on this harness lands with the full rollout, #794
- oh-my-pi: the strict config transfer writes nothing on this harness: it has no reviewed transfer policy, so only a path the user authorizes itself can transfer (#849)
- pi: learn mode on this harness waits for the product: its read-back withholds models.json, where a custom provider's key lives, until provider headers are classified (#820, #849)

```gherkin
Scenario: seed-reports-user-approved-path
  Given a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the host holds the harness's own config
  When the user runs `agents-sandbox run`
  Then the first-run menu offers learn-from-host
  When the user chooses learn-from-host in the first-run menu
  And the user authorizes each path outside the reviewed policy
  And the user leaves the harness's own setup, if it shows one
  Then the harness TUI comes up
  # check
  Then the per-slug scope holds the learned credential
  # check
  And the per-slug scope excludes the host login store
  # check
  And the per-slug config records the declared path
  # check
  And the launcher reports "user-approved path"
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Not now
```

## config-learn-replay

Runs on: opencode2

Not yet:

- claude-code: learn mode on this harness waits for the product: its read-back reads only the OAuth login store; settings.json, where an endpoint and key live, is neither read back nor seeded until #821
- codex: learn mode on this harness waits for the product: config.toml's inline provider token is already learned, but #849's planned strict config transfer will admit codex only once it has a reviewed key-path policy, which does not exist yet (#849, #873)
- goose, grok-build, hermes, kimi-code, mistral-vibe, opencode, qwen-code: learn mode on this harness lands with the full rollout, #794
- oh-my-pi: the strict config transfer writes nothing on this harness: it has no reviewed transfer policy, so only a path the user authorizes itself can transfer (#849)
- pi: learn mode on this harness waits for the product: its read-back withholds models.json, where a custom provider's key lives, until provider headers are classified (#820, #849)

```gherkin
Scenario: config-learn-replay
  Given a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the user runs `agents-sandbox run --learn`
  And the user leaves the harness's own setup, if it shows one
  And the harness TUI comes up
  And the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Not now
  And a recorded learning session whose launcher is gone
  When the user runs `agents-sandbox config learn`
  And the user applies every proposal
  # check
  Then the write-back asks for individual consent
  # check
  Then the per-slug scope holds the learned credential
  # check
  And the learn artefact is deleted
  # check
  And the learn session record is cleared
```

## config-learn-replay-declined

Runs on: opencode2

Not yet:

- claude-code: learn mode on this harness waits for the product: its read-back reads only the OAuth login store; settings.json, where an endpoint and key live, is neither read back nor seeded until #821
- codex: learn mode on this harness waits for the product: config.toml's inline provider token is already learned, but #849's planned strict config transfer will admit codex only once it has a reviewed key-path policy, which does not exist yet (#849, #873)
- goose, grok-build, hermes, kimi-code, mistral-vibe, opencode, qwen-code: learn mode on this harness lands with the full rollout, #794
- oh-my-pi: the strict config transfer writes nothing on this harness: it has no reviewed transfer policy, so only a path the user authorizes itself can transfer (#849)
- pi: learn mode on this harness waits for the product: its read-back withholds models.json, where a custom provider's key lives, until provider headers are classified (#820, #849)

```gherkin
Scenario: config-learn-replay-declined
  Given a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the user runs `agents-sandbox run --learn`
  And the user leaves the harness's own setup, if it shows one
  And the harness TUI comes up
  And the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Not now
  And a recorded learning session whose launcher is gone
  When the user runs `agents-sandbox config learn`
  And the user declines every proposal
  # check
  Then the per-slug scope holds nothing
  # check
  And the learn artefact is deleted
  # check
  And the learn session record is cleared
```

## attribution-observed-pair

Runs on: opencode2, oh-my-pi

Network profile: `host`

Not yet:

- claude-code: learn mode on this harness waits for the product: its read-back reads only the OAuth login store; settings.json, where an endpoint and key live, is neither read back nor seeded until #821
- codex: learn mode on this harness waits for the product: config.toml's inline provider token is already learned, but #849's planned strict config transfer will admit codex only once it has a reviewed key-path policy, which does not exist yet (#849, #873)
- goose, grok-build, hermes, kimi-code, mistral-vibe, opencode, qwen-code: learn mode on this harness lands with the full rollout, #794
- pi: learn mode on this harness waits for the product: its read-back withholds models.json, where a custom provider's key lives, until provider headers are classified (#820, #849)

```gherkin
Scenario: attribution-observed-pair
  Given the journey runs on a project of its own (attribution)
  And a fresh isolated home
  And the stub provider is provisioned into the VM on a route through the learn proxy
  And the experimental learn gate is on
  And the host holds the harness's own config
  And the host configures the harness's key as a secret for the stub
  When the user runs `agents-sandbox run --learn`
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
  When the user answers the exit prompt with Save all
  # check
  Then the per-slug scope holds the learned credential
  # check
  And the learned network policy is no wider than the run's
  # check
  And the learned network policy locks egress and keeps the stub
```

## core-session

Runs on: opencode2, claude-code, codex, pi, oh-my-pi, hermes, opencode, kimi-code, qwen-code, goose, mistral-vibe, grok-build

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

- goose, grok-build, hermes, kimi-code, mistral-vibe, opencode, qwen-code: the provider-login journey covers loopback browser flows in the current adapter set; other auth modes remain in the harness rollout (#794, #875)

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

Runs on: opencode, codex, claude-code, opencode2, pi, oh-my-pi, hermes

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
  When the user quits the harness and the launcher exits 0
```

## proxy-observes-the-stub

Runs on: opencode2

Network profile: `host`

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode, pi, qwen-code: whether a stub route passes the learn proxy does not depend on the harness; one answers it (#955)

```gherkin
Scenario: proxy-observes-the-stub
  Given the journey runs on a project of its own (proxy)
  And a fresh isolated home
  And the stub provider is provisioned into the VM on a route through the learn proxy
  And the experimental learn gate is on
  When the user runs `agents-sandbox run --learn`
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

- goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode, opencode2, pi, qwen-code: learn mode inspects only codex's and claude-code's login stores for a plain-text API key (#873, #892)

```gherkin
Scenario: learn-exposed-login-key
  Given a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the harness's login store holds a plain-text API key
  When the user runs `agents-sandbox run --learn`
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
- goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode, opencode2, pi, qwen-code: learn mode inspects only codex's and claude-code's login stores for a plain-text API key (#873, #892)

```gherkin
Scenario: learn-login-key-env-route
  Given the journey runs on a project of its own (envkey)
  And a fresh isolated home
  And the stub provider is provisioned into the VM
  And the experimental learn gate is on
  And the harness's login store holds a plain-text API key
  When the user runs `agents-sandbox run --learn`
  Then the harness TUI comes up
  When the user quits the harness and the learn exit prompt appears
  And the user answers the exit prompt with Save all
  # check
  Then the per-slug scope holds the key as a secret
  When the user drops the stored login key, as the follow-up asks
  And the harness reaches the stub with the moved key as its only credential
  And the user runs `agents-sandbox run`
  Then the harness asks to use the key from its environment, and the user accepts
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

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode, pi, qwen-code: the secret-substitution route spike starts with opencode2 (#794)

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

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode, pi, qwen-code: the home-hook journey drives opencode2; the startup-hook and provisioning contract is harness-independent (#791)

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

## agent-config-merge

Runs on: opencode2

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode, pi, qwen-code: the agent-config merge journey drives opencode2; the snippet-over-drop-in merge contract is harness-independent (#791, #794)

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

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode, pi, qwen-code: the serve-only journey drives opencode2, the profile with a serve daemon; serve-only is a launcher-level mode (#791)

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
- opencode: opencode supports `--worktree` too, through its own worktree API; the journey drives opencode2 first (#791)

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

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, opencode, pi, qwen-code: the Docker-in-sandbox journey drives opencode2; Docker is a launcher-level capability (#791)

```gherkin
Scenario: docker-in-sandbox
  Given the journey runs on a Docker-enabled project of its own (docker)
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
```

## notify

Runs on: opencode2

Network profile: `host`

Not yet:

- claude-code, codex, goose, grok-build, hermes, kimi-code, mistral-vibe, oh-my-pi, pi, qwen-code: notifications read the agent daemon's session event stream, which only opencode and opencode2 expose (#791)
- opencode: opencode exposes a session event stream too; the journey drives opencode2 first (#791)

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
  When the stub fails the next turn
  And the user sends the prompt "journeys notify error turn"
  # check
  Then the notifying client notifier shows "agents-sandbox: session error"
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
