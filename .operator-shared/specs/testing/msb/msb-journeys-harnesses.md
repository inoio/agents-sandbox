---
description: 'Per-harness adapter facts and per-journey contracts for the msb-tagged harness journeys: each harness''s stub route, readiness, write tool and resume, and every journey area.'
read_if: 'Adding or changing a harness adapter, a per-journey section (`core-session`, `harness-login`, `mcp-oauth-login`, `home-hook`, `agent-config-merge`, `serve-only`, `worktree-session`, `docker-in-sandbox`, `notify`), or the production-closure test.'
---

# Harness journeys (msb) — harnesses and journey areas

The per-harness adapter facts and per-journey sections of the journeys design; the suite's intent, model, rules, run report and promotion flow are in [msb-journeys](msb-journeys.md).

## Adapter facts per harness

- **kimi-code:** an OpenAI provider and model in a `config*.toml` snippet, `Write` with `path`, `--auto`
  for unattended tool approval, and `--continue`; the snippet disables automatic session titles, so
  observed model requests are main-model turns with tools. It reuses the smoke's workspace-trust seed.
- **opencode2:** a provider file through `home:` (`opencode.json`), `write` with `path`, `--continue`; a
  `small_model` for side requests; the S1-verified learn profile (SQLite credential probe). A session
  created before the server has loaded the directory gets opencode2's built-in default model
  (`opencode/big-pickle`); the launcher loads the directory before the attach, best effort
  (`specs/agents/opencode2.md`, "Directory load before an attach"). The journeys enable only the stub provider, so
  a turn on that model still fails at once with "Model unavailable" in the diagnostics instead of retrying an
  unreachable provider.
- **claude-code:** the environment (`ANTHROPIC_BASE_URL`, a dummy auth token) through the env file, since
  `settings.json` is reserved; `--permission-mode acceptEdits`; `Write` with `file_path`; resumes the last saved
  session.
- **codex:** a Responses provider in a `config*.toml` snippet (it ignores `OPENAI_BASE_URL`, and `-c` switches it
  to embedded mode), a dummy `auth.json` past its sign-in screen; `exec_command` with a quoted shell line;
  `resume --last`; its title is a tool-less main-model request. Its startup draft paints a provisional composer
  before the live status line appears; an Enter there only records a submission intent and keeps the text,
  which blocks Ctrl-D, so `Drive.ReadyMarker` waits for the status line's `· /workspace` item before a journey
  types a prompt. Its logins are the login journey's (below).
- **pi:** a `models.json` provider through `home:`, `--model stub/stub`, `write` with `path`, `--continue`.
  A `settings-journeys.json` launcher snippet sets `radiusIntroShown`, so pi 1.9.1's one-time full-screen Pi → Radius
  intro does not take the keyboard on a fresh home and hide the stub's reply. Its screen is up before its startup ends, and a prompt submitted then gets "Startup is still in progress"
  with the text kept; `Drive.StartupBusyMarker` makes the prompt step press Enter again while the notice
  shows and no turn arrived, ending on a turn at the stub or a screen quiet for a few scaled rechecks. Its MCP
  OAuth server is in the user-level `mcp.json` and signs in through `pi mcp login`. In learn journeys the seedable
  host config is `settings.json` (with `radiusIntroShown`); its key stays in `models.json`, which the read-back reads
  but neither seed nor write-back copies.
- **oh-my-pi:** pi's adapter with `models.yml`, plus a snippet that turns off the setup wizard, forked titles,
  and predictions (they would take numbered replies); `smol` on the stub's small model; its status line as the
  readiness marker. In learn journeys its wizard is turned off by a `home:`-provisioned overlay the run loads with a
  repeated `--config` (a launcher snippet would be a managed layer and suppress the first-run menu), so a fresh home
  keeps a model and reaches the stub; `Drive.Setup` stays as the fallback if the wizard shows anyway. Its key lives
  in `models.yml`, which the read-back reads but neither seed nor write-back copies
  (`Learn.ManagedConfigHoldsCredential` false,
  so UC4 covers the copy of a credential-free settings file and its dotenv fixture guards the store exclusion).
  Its MCP OAuth server is in the user-level `mcp.json` and signs in through `omp -p '/mcp reauth <name>'`. Its MCP
  sign-in callback defaults to host port 3000, so `MCP.PinsCallbackPort` makes the journey choose a free host loopback
  port and `MCP.HomeFiles` pins that port's `oauth.callbackPort` on the server's `mcp.json` entry;
  `StepAssertLoginLinkOpened` requires the opened link to name that port.
- **goose:** the OpenAI provider configured entirely through the launcher env file, which outranks `config.yaml`:
  the startup smoke's goose snippet selects a local Ollama provider, so a provider of the journey's own in a snippet
  would lose `GOOSE_PROVIDER` to it. `GOOSE_MODE: auto` approves the `write` tool (path/content), session naming is
  off so the only request is the turn, and `session --resume` continues the most recently created session, so the
  adapter sets `ResumeHolder: 2`.
- **hermes:** a `custom` OpenAI-compatible provider in a `config*.yaml` snippet, `write_file` with `path`,
  `--continue`; the hint row under its input line as the readiness marker (its banner precedes input); it probes
  `GET /v1/models` and `POST /api/show` before its first turn. It dominates core-session's wall time. Its MCP OAuth
  server is in a `mcp_servers` YAML snippet and signs in through `hermes mcp login`.
- **grok-build:** a `config*.toml` snippet declares `[model.stub]` and `[model.stub-title]` at the stub, selects
  `stub` as `[models] default` and `stub-title` as `models.session_summary`, and sets
  `[ui] permission_mode = "always-approve"`; `--model stub` pins the selection, `write` takes `file_path`, and
  `--continue` resumes. Its title request declares the `session_title` tool, so only the summary-model setting keeps
  it a side request.
- **mistral-vibe:** an OpenAI-style provider in a `config*.toml` snippet whose `api_key_env_var` names a dummy key in
  the launcher env file, with that model active; `write_file` with `path`/`content`, `default_approval_policy:
  auto-approve`, and `--continue`. It requires a usage chunk in a streamed chat completion, which the stub now sends.
- **qwen-code:** an OpenAI model provider in a `settings*.json` snippet whose `envKey` names a dummy key in the
  launcher env file, with that provider selected; `write_file` with `file_path`, `--approval-mode yolo` for the
  write, and `--continue`. No title or model probe reaches the stub. Follow-up suggestions and managed memory are on by
  default and send tool-bearing background requests after a turn, so the snippet turns them off; otherwise each takes
  a numbered reply and counts as submit evidence.

## The core-session journey

`core-session` is the regression spine every harness is meant to pass: it chains the #783 promotion bar's
first run (A), real turn (C), second client (E), and persistence (D) over one project and two boots.

- **A:** the harness starts on a fresh home whose launcher env file is seeded (`StepConfigureLauncherEnv`), so
  the launcher counts it as configured and offers no first-run menu; the launcher prints the experimental notice
  exactly when the profile is experimental; the project gets no `.agents-sandbox` scaffolding. Core-session does
  **not** cover the first-run menu on any harness; the learn-mode journeys do.
- **C:** the stub answers the first turn with the harness's own write-file tool call (the adapter's
  `WriteFileCall`, e.g. opencode2's `write` with `path`/`content`), then with its text reply; the file
  appears in the project on the host, owned by the host user, and the reply shows. A stale fixture from
  a previous run cannot satisfy C: the current run must write it anew even on a reused suite root.
  Fixture cleanup is confined to the journey's project. The stub numbers its
  replies (`stub-reply-1`, …), and a reply check accepts only a reply sent after the client's last prompt and
  shown after it, so a repainted earlier reply cannot pass. Any reply sent since the prompt is accepted, because
  the numbering is shared by all clients and the newest reply may answer a background request, this client's or
  another's.
- **E:** a second `run` attaches to the same VM while the first runs; it gets no reconfig prompt, and both
  clients complete a turn.
- **D:** both clients quit and `agents-sandbox stop` stops the VM; the next run boots it again (asserted from
  the launcher's "started existing project VM"), and with the adapter's `ResumeArgs` (opencode2: `--continue`) it
  shows the last session's message, so the session survived in the home volume, not in a live server. The client
  the adapter's `ResumeHolder` names (the first by default) sends the last prompt and quits last, so the resume
  lands on the session holding it: opencode2 continues the last active session, claude-code the last saved one,
  and goose the most recently created one. The other clients quit before the holder, so quitting order never
  decides the session.

A wrong tool argument is a tool error the harness reports back to the model and the turn survives, so only
the file check notices it: the adapter's tool call is pinned by a unit test to the argument keys the
harness's tool schema names (read from a recorded request). The journey runs on its own project (`StepOwnProject`), because it restarts and attaches twice, and
under the `host` profile the stub route needs. Per-journey projects stay opt-in: the read-back learn journeys
run in seconds on the shared project and assert only state in their own HOME.

## Secret-substitution spike (#794)

`secret-substitution-spike` (opencode2) asks whether the host-gateway route can support promotion check B.
It is opt-in through `AGENTS_SANDBOX_JOURNEYS_SECRET_SPIKE=1`: the KVM-host probe on msb 0.8.3 completes a real HTTPS turn
and verifies the guest placeholder, but the stub receives that unchanged placeholder, not the key. Thus
the host-gateway route does not establish substitution: the stub listens on an ephemeral port, and the runtime
intercepts only 443. [`imported-key-upstream`](#imported-key-upstream-1454) takes an intercepted route. The spike runs on its
own project because secrets and interception are creation-time settings; it does not change core-session.

- The key is synthetic and lives only in the isolated host's `env.secret.yaml`, scoped to the gateway and
  `authorization`. The provider config reads an env var, not a plain key. An explicit placeholder makes
  the guest-side comparison independent of the runtime's default placeholder spelling.
- A startup hook combines the runtime interception CA and the stub's test CA before the harness starts.
  The test never disables certificate verification. Keeping both CAs avoids a false failure from replacing
  the runtime's trust with the stub's trust.
- A shell client compares the VM env var to the configured placeholder without printing its value or
  sending the key to the VM. The model turn must complete over HTTPS and the stub must receive the key,
  not the placeholder. Model probes, title requests, and a mixture of substituted and unsubstituted turns
  cannot satisfy that assertion. Neither a successful TLS connection nor a displayed reply alone proves B.

## Imported key upstream (#1454)

`imported-key-upstream` (opencode2, claude-code, codex) proves that the secret the strict import creates authenticates
at the provider. opencode2 imports a literal `provider.anthropic` key and claude-code a literal
`ANTHROPIC_API_KEY` (both for `api.anthropic.com`, header `x-api-key`); codex imports an `env_key` provider on
`api.openai.com` (`authorization: Bearer`), whose secret the seed creates from the host variable.

- **A stand-in under the provider's name.** `StepSeedProviderStandIn` serves the stub over TLS with a certificate for
  the provider's host and makes a loopback CONNECT proxy the sandbox's outbound proxy. The proxy answers every
  tunnel to port 443 with the stub and refuses other ports, so the harness's own config keeps the real host name. The
  runtime intercepts the connection, substitutes the key, and verifies the stub against `SSL_CERT_FILE`, set in the
  launcher's environment to the stub's CA alone. The VM gets neither that CA nor the stub's address.
- **The journey resolves the provider's name itself.** The runtime substitutes a key only while the DNS answer that
  named the destination lives, which a client's address cache can outlast. `network.dns-servers` therefore
  points at a loopback stub that answers for the provider's host alone, with a one-hour TTL and a TEST-NET address.
- **Nothing reaches a provider.** A connection that missed the proxy fails the runtime's upstream handshake, before
  any request. The import's own session runs under `hostNetwork`, which the provider is outside of.
- **The turn is sent by a later run.** The session after "Learn from my host setup" is a learning session, whose
  observation proxy replaces the configured outbound proxy, so the journey quits it, stops the VM, and runs again
  under the `public` profile.
- **The harness's state is seeded once.** The startup smoke's seeds are `home:` files, which the launcher writes again
  for every client that attaches. Before the later run the journey drops them, so the launcher's provisioning cannot
  overwrite what the harness recorded in its own state file since. The key's approval does not ride on those seeds:
  the launcher pre-approves the placeholder unconditionally in its own provisioning of claude-code's state file, and
  it never rewrites an answer claude-code stored there.
- **Evidence.** The VM's variable does not hold the key; the managed config the harness reads names it by reference
  (the placeholder, for codex the variable's name), and the post-turn closing check finds no raw host key in the VM's
  home volume or environment. The earlier config check also covers the VM's system config. Credential-bearing shell
  checks disable history and terminal echo before typing the synthetic key, so `.bash_history` remains part of the
  home-volume scan. Every turn the stub received came over TLS with the provider's name as SNI and `Host` and carried
  the key in the provider's header; `env.secret.yaml` limits the secret to that host and its key headers.

## The login journeys (#875)

Two journeys cover a harness's own logins through the sandbox without a real account; a real provider login
stays in the exploratory tier. Each runs on its own project, so the logins it stores stay out of the shared
home volume. The journey's launcher finds a fake host opener first on `PATH` (named like the opener's command:
`xdg-open`, `open` on macOS) that records links instead of opening them, so no run opens a real browser; each
login link must reach it unchanged and name a loopback `redirect_uri`.

**`harness-login`** (codex, claude-code, opencode2, pi, oh-my-pi; `Login` facts) runs without egress. Each adapter
asserts its authorization link reaches the fake browser unchanged, names a loopback callback, and returns to the
harness through the host forwarder. The stored-login persistence checks run for codex and claude-code, whose
adapters provide the shell command that stores a login, a status command, and a sign-in marker:

- **Invoke the CLI, not its TUI.** `Login.BrowserCommand` runs from `agents-sandbox shell`; neither the adapter's
  model-selection flags nor OpenCode's `AttachCommand` may prefix an auth subcommand. opencode2's shell login
  explicitly connects to the launcher's server on port 4096 instead of discovering a separate background service,
  once that server has loaded the directory (`opencode2OnLoadedServer`; the same for its MCP sign-in).
  oh-my-pi's ChatGPT subscription login uses its `openai-codex` OAuth provider.
- **Return leg.** The journey requests the provider login's callback on the host's loopback with the link's
  `state`, a dummy code, and any `Login.CallbackParameters` the provider expects (Pi's OpenAI flow requires an
  issued `client_id`, supplied as a dummy since there is no provider). The answer must be the harness's own page
  (`Login.CallbackMarker`, which the
  forwarder's own answers lack) behind the host boundary: a sandboxing CSP and no `Set-Cookie`. It does not
  complete a provider token exchange; the journey stops a manual-code fallback after this check where needed.
  Claude Code holds the response through the failed token exchange, so its expected marker is the provider's
  failure page, not its MCP success page. Page provenance is the assertion, not a successful provider login.
- **Login persistence.** A login stored from `agents-sandbox shell` (`Login.StoreLogin`) lands in the VM's
  home, outside the `home:` manifest, which would re-provision it and mask a loss. After `agents-sandbox stop`,
  the harness reports the login (`Login.Status`, exit 0) and starts without its sign-in screen
  (`Login.SignInMarker`). The conditional persistence steps retain their action/check kinds: a failed status check
  does not prevent the independent sign-in-screen check or the normal quit. Without the login both checks fail,
  which is how they were validated.
- **The stored login is the harness's own store.** codex stores it through `codex login --with-api-key`.
  claude-code has no shell command for it, so the journey writes what its Console `/login` leaves (verified on
  2.1.334 with a real account): an OAuth token profile under `~/.config/anthropic/` (`active_config`,
  `configs/default.json`, `credentials/default.json`) beside the onboarding state in `~/.claude.json`, not
  `primaryApiKey`. Offline, a synthetic unexpired token there makes `claude auth status` report `oauth_token` and
  the start screen drop "Not logged in"; without the profile files the token alone does not count.

**`mcp-oauth-login`** (codex, claude-code, opencode2, pi, oh-my-pi, hermes; `MCP` facts) runs under `host`, which admits only the host
gateway (disjoint from `public`), so no connection reaches a real provider (DNS queries still resolve upstream):

- **A full OAuth login.** A stub authorization server on the host (`StubOAuthServer`) guards a stub MCP server
  the harness's way declares (`MCP.HomeFiles`, `MCP.Snippets`, `MCP.LauncherFiles`, or `MCP.ProjectFiles`;
  claude-code reads its servers from its launcher `claude/mcp.json`, merged into the VM's user-scope
  `~/.claude.json`, and its cell checks that `claude mcp list` shows the server). The harness's sign-in runs the whole flow: the MCP endpoint's 401 names the
  protected-resource metadata, the harness registers a client, the opener hands the authorize link to the fake
  browser, which follows the server's redirect to the callback on the host loopback, the forwarder replays it
  into the VM, and the harness exchanges the code with its PKCE verifier (the stub issues a token only for a
  matching one, and refreshes only a refresh token it issued). The fake browser follows only a link on the
  stub's origin. The stub accepts only HTTP callback URIs with a loopback host and explicit port, rejecting
  other redirect targets before returning a code.
- **Every endpoint is on the host gateway's origin** (codex refuses an authorize endpoint on another origin); the
  opener takes that name for a remote host, and only the fake browser resolves it to the host loopback.
- **TLS where the harness insists.** claude-code, opencode2, and Pi send OAuth credentials only over HTTPS (loopback
  exempt), so for them (`MCP.TLS`) the stub serves HTTPS with a fresh test CA: the journey provisions the CA
  through the `home:` manifest and points `NODE_EXTRA_CA_CERTS` (Node and Bun) at it through the env file, and
  the fake browser trusts it too. The current OpenCode, Codex, oh-my-pi, and Hermes cells use the plain-HTTP
  stub.
- **Harness-specific declarations and commands.** OpenCode uses a merged config snippet; Pi and oh-my-pi use their
  user-level `mcp.json` files through `MCP.HomeFiles`; Hermes uses a YAML config snippet. `MCP.LoginArgs` invokes
  Codex's auth subcommand through `run`. `MCP.LoginCommand` invokes Claude Code, opencode2, Pi, oh-my-pi, and Hermes from `agents-sandbox shell`, where their commands are available without changing the attach
  command's arguments. opencode2 explicitly targets the launcher's server on port 4096. `stubSeeds` includes
  `MCP.HomeFiles` only when the OAuth server is present, so core-session
  does not inherit these MCP declarations.
- **Triggering a browser in headless Hermes.** Hermes checks for `DISPLAY`/`WAYLAND_DISPLAY` before it consults
  `BROWSER`. Its test login command supplies a dummy `DISPLAY`, so Python's browser opener reaches the runner's
  `BROWSER=xdg-open` spool shim. No display socket is mounted or contacted. This verifies the transport when
  Hermes attempts to open a browser, not automatic opening under its default headless behavior.
- **The token persists.** After `agents-sandbox stop` the next run calls the MCP server with a token the
  sign-in issued. The request history is cleared after the stop and before the next launch, so an earlier daemon
  request cannot satisfy the assertion; the next launch must also report that it restarted the existing VM.
  A harness that starts from its cached tool catalogue without a live connection declares `MCP.CallPrompt`:
  oh-my-pi runs `/mcp test` in its TUI after restart (print mode dispatches only `/mcp reauth`, not `/mcp test`).
  The positive token assertion still requires a
  live request from that harness, so a warm catalogue cannot hide a lost credential.

## Home provisioning and startup hooks (#791)

`home-hook` (opencode2) is the first of #791's sibling areas: it drives the launcher's `home:`
provisioning together with a `hook: startup` entry. `StepSeedHomeManifest` writes the manifest through
`driver.SeedLauncherConfig` and rewrites each named target into the mapping form with `hook: startup`.
The journey provisions two VM-home files and asserts the launcher-observable effect: the hook, running
before the agent session, reads the provisioned file and writes it plus a marker into the workspace the
host sees. The hook script's `set -eu` makes a failed `cat` skip the write, so one workspace file proves
both halves. The journey also checks that the launcher streamed the hook's own output into the session.
It runs on its own project, because a startup hook runs only on VM boot, never on an ordinary attach to a
running VM without a pending mount record, and it clears the workspace file first, so a reused project cannot
satisfy the assertion by itself. The hook contract is harness-independent: the journey drives opencode2, and
every other harness carries an exemption saying so.

## Agent-config merge (#791, #794 G)

`agent-config-merge` (opencode2) drives the launcher's three config routes at once: a host drop-in
copied by the provision rules, a `home:`-manifest file, and a launcher agent-config snippet. It reads
each file back through a shell client (`StepAssertGuestFileContents`), so the assertions are on what
the VM holds, not on a host-side fixture. Two facts the run pinned:

- The snippet reaches the agent's merged config: the merged file holds the snippet's value.
- The launcher writes its merged config at the agent's config path (`ConfigMerger.VMConfigPath`), which
  is also the drop-in's destination, so a host drop-in file there does not survive: the merged file
  holds neither the drop-in's overridden value nor a key only the drop-in set. The drop-in copy itself
  does reach the VM — a second drop-in file is asserted by content — which is what tells the two apart.

The journey needs its own project because the VM must boot under its own provisioning. It drives
opencode2 as the suite's harness driver; the merge contract is harness-independent. Every provisioned
value carries a token unique to the suite run, so a previous run's files in the reused home volume
cannot satisfy an assertion for a run whose provisioning did nothing.

## Serve-only (#791)

`serve-only` (opencode2) drives `run --serve-only`: the launcher boots the project VM, starts the
agent's serve daemon, publishes its guest port on the host loopback, and prints the URL and the credential a
client connects with. The journey asserts the launcher-observable effect end to end:

- the printed message carries the daemon's own auth hint, and the URL answers from the host (any HTTP
  answer proves the port is published; a connection error is the failure);
- opencode2's guarded server-info route refuses a request without a credential (401) and accepts the
  credential the message names (200), so the message hands a client exactly what the daemon accepts;
- each documented stop leaves the launcher with exit 0 and no reap failure, sent while the run is still
  serving. Ctrl-C stops the launch that booted the VM, because the terminal delivers it to that launch's
  whole process group, where a runtime the launcher spawned would sit; Ctrl-D and SIGTERM stop
  relaunches. SIGTERM goes to the launcher alone, as a supervisor sends it.

`serveOnlyURL` reads the ANSI-stripped output rather than `driver.MarkerText`, which drops every whitespace
character and would run the URL into the line that follows it. The mode is launcher-level, so the journey
drives opencode2, the profile with a serve daemon, and every other harness carries that exemption.

## Worktree session (#791)

`worktree-session` (opencode2) drives `run --worktree <name>` on a project the journey makes a git checkout
with one commit (through go-git; no host `git` binary). It selects its own project, initializes the checkout,
and only then prebuilds its runner image, so the prebuild and subsequent `run --no-rebuild` resolve the same
checkout identity. The launcher-observable effects it asserts:

- the launcher reports the created worktree and its guest directory, and a relaunch with the same name
  reports reusing that same directory and works in it again;
- the host checkout's git dir registers the guest worktree, its `gitdir` pointing at the guest directory
  (the side effect `specs/worktrees/worktree-layout.md` documents);
- because the guest can write the shared checkout, the host inspection stays rooted at the checkout and trusts only
  regular `gitdir` metadata: it caps each file at 16 KiB and the scan at 1,024 registrations. After listing, it resolves
  registration children and their `gitdir` files only through pinned directory roots, refuses symlinks and non-directories
  as registrations, and rechecks each child against its pinned identity after reading its metadata. `.git/worktrees`
  and `gitdir` count as absent only if missing at their first lookup; a missing `gitdir` also requires the child to
  still match. If either path disappears between lookup and open, or a listed child disappears or changes identity,
  the check fails. The scan also fails closed on a directory listing error or if `.git/worktrees` disappears or changes
  identity before its final recheck. Before go-git opens an existing `.git`, the host rejects gitfiles, symlinks, and special
  files throughout that tree, refuses `.git/objects/info/alternates` case-insensitively, and caps the recursive scan at
  4,096 entries and the cumulative size of its regular files at 16 MiB. A bare repository at the project root is
  refused rather than wrapped in a new nested `.git` checkout.
  Only `plumbing.ErrReferenceNotFound` means the checkout has no HEAD commit; other HEAD errors are returned without
  seeding the project.
- the agent's tool write to a **relative** path lands in the guest worktree, read through a shell client,
  and not in the host project. The harness resolves a relative path against its working directory, so this
  is what shows the attach target is the worktree, not `/workspace`. The shell client is a check's aside:
  the journey's active client is restored after it;
- removing the worktree from a shell in the VM, the cleanup the docs direct, drops the host registration too.
- a worktree the user then adds on the host, nested in the checkout under `.worktrees` with relative paths, is driven
  from a subdirectory (the `/workspace` bind rule of `specs/worktrees/worktree-layout.md`): the agent's relative write
  lands on the host in that subdirectory, and a shell client launched there starts in
  `/workspace/.worktrees/<name>/<subdir>`, so `/workspace` is the checkout, and resolves the worktree with the guest's
  git (which needs git 2.48 or later, `specs/runner-image/image-composition.md`).

The guest has written the checkout by the time the host worktree is added, and host git follows what the checkout's
git dir and config say (a `commondir`, a promisor remote's lazy fetch, an environment `GIT_COMMON_DIR`). So the
journey runs no host git: it writes the layout `git worktree add --no-checkout --relative-paths --detach` writes
(the worktree's `.git` pointer, the registration's `commondir`, `gitdir` and `HEAD`, and
`extensions.relativeWorktrees` in `.git/config`) through an `os.Root` on the project, creating every file exclusively,
after the git-dir inspection the checkout seed runs. The cleanup removes it the same way; a cleanup that fails fails
the journey. The checkout seed removes a leftover extension; other leftovers of an interrupted run are not repaired.
An `integration`-tagged test (`steps_host_worktree_integration_test.go`) pins the layout to the one host git writes
for the same add, and has host git resolve and list the step's worktree.

The suite first tries a 10-minute `sandbox list -q` under the isolated home to warm the microsandbox runtime. A failed
warmup is logged and leaves runtime provisioning to the image prebuild; the best-effort sweep is followed by a short
fail-closed list check when warmup succeeded, and always by another sweep and check after prebuild. Fresh roots capture
the worktree project's runner-image tag after the checkout identity exists and register that immutable tag for cleanup
before the image build, so cleanup never rereads guest-writable `.git`; reused roots retain it. The worktree cleanup
callback is registered while waiting for the report. On a later failure it uses a guest shell to remove the worktree
and verifies the host registration is gone, recovering the complete directory from buffered launcher output if needed.
If no report was recorded, it queries `git -C /workspace worktree list --porcelain`
  through `head -c` with a 16 KiB cap and matches the generated worktree basename before shell-quoting the path. Output
  reaching the cap is treated as possibly truncated and fails closed; the bounded command preserves Git's exit status,
  and only newline-terminated porcelain records are accepted. Cleanup errors are logged without replacing the journey
  failure; if the cleanup shell cannot start, the host registration check still runs. The normal host unregistration
  assertion marks this cleanup complete.

The worktree name is generated per run, at the first launch, because the guest worktree lives in the reused
home volume; the name stays out of the step names, which the catalogue records. `--worktree` needs a
daemon-based agent, so the TUI-only profiles carry that exemption.

## Docker in the sandbox (#791)

`docker-in-sandbox` exercises the in-VM Docker path through an opencode2 bash tool call, not through a
host shell attach. Its own project builds and runs with `--docker`. The host prepares a guest script in
the bound project; that script builds a `FROM scratch` image from the guest's statically linked
`dockerd`, runs it, and only then writes a random per-run ID and Docker version into the workspace. The
host reads a regular marker file through the suite-rooted project handle with a 1 KiB bound and checks
both values, so a symlink, special file, oversized result, stale marker, or stub reply cannot pass for a
successful container run. The project image also shadows `/usr/local/bin/docker` with a shim that records and
refuses `info` and `ps` with a short or long quiet flag (`-q`, `--quiet`, including combined short flags),
passing other commands through to the real CLI; the journey asserts that log is absent after quit, so a
launcher probe cannot bypass the API path through the Docker CLI.
The image uses no registry, and the journey needs no real provider or registry credentials. The
launcher capability is harness-independent; opencode2 drives it, with the other profiles exempted.
Other host assertions of guest-written project files use the same suite-rooted, symlink-rejecting reader
with a 1 MiB bound (including the Docker CLI probe log); the Docker result uses its narrower limit.

## Notifications (#791)

`notify` drives `run --notify desktop` and asserts what the launcher asks the host to show. A
fake desktop notifier, named like the launcher's command (`notify-send`, `osascript` on macOS), is first on
each launcher's `PATH` and records title and body instead of showing them; each client gets its own, so a
check reads one client's notifications. A check matches the title from `specs/agents/notify.md` alone: the
body names the session once the watcher learned its title, and a new session's first done can come before
that. The journey runs with no `notify.*` key configured, so `--notify` alone must deliver every trigger.

- **done:** a plain turn's reply is followed by `agent done`; so is the answered question's turn below,
  which also drains that done before the error turn.
- **input:** the stub answers a turn with the adapter's `QuestionCall`. opencode2's `question` tool opens a
  form, `form.created` is an input event, and the launcher shows `input requested`. The journey answers in
  the TUI (Enter takes the first option), and the turn ends with a reply.
- **error:** the stub fails a turn with a 400 (`ScriptTurnFailure`). opencode2 does not retry a client
  error and ends the execution with `session.execution.failed`, so the launcher shows `session error`.
- **off:** a second client attaches without `--notify`, the first one quits, and the second sends a
  turn; its notifier shows nothing within a settle after the reply. The first client must quit first:
  every client of a project competes for one claim per event (`internal/notify` dedup), so a watcher
  still running there could win the claim and hide a notification the second client wrongly shows.

The probes behind these choices ran against opencode2 v2.4.5: its default permissions run a `shell` tool
call without asking, so a permission prompt would need a config change, while the `question` tool needs
none. The other harnesses report through hooks (`specs/agents/notify.md`); which journey each runs in is in `table.go`.

## Curl-less custom base (#263)

Two journeys rerun the `worktree-session` and `notify` flows on the curl-less custom-base
fixture (`curl-less-worktree-session`, `curl-less-notify`). The fixture (`driver.CurlLessProjectDockerfile`)
builds `FROM debian:trixie-slim` with git from `trixie-backports` (for relative worktrees) and the test
label, installing no `curl`; the steps select their own projects and prebuild those images through
`Context.ProjectDockerfile`, so the managed-base journeys stay unchanged. Both append
`StepAssertOutputOmitsMissingCurl`, which fails when any launcher client output contains
a missing-curl shell diagnostic (`curl: command not found` or `curl: not found`): the guest helper's HTTP and SSE paths
must work without a base `curl`. The
owned contract is `specs/runner-image/image-composition.md`'s guest-helper section.

The `no-coreutils-custom-base` journey builds a Docker-enabled fixture
(`driver.NoCoreutilsProjectDockerfile`) from `debian:trixie-slim` with the Docker prerequisites and `git`, leaves
`/opt/agents-sandbox` and `/opt/agents-sandbox/libexec` writable by `dev`, removes `chmod`, `chown`, `mkdir`, and `ln`, and
runs a shell in its VM.
It asserts the helper, its ancestor, and the tool root are root-owned `0755`, the helper provisioned a home file with its mode/owner and
prepared the rootless-Docker runtime directories, mode, owners, and default socket link, then stops the VM, restores the
project Dockerfile, runs `volume migrate --rm`, and checks a shell in the replacement volume keeps the copied marker on
the same coreutils-less base.

## Production-closure gate

Add `internal/testutil/production_closure_contract_test.go`: run `go list -deps ./cmd/agents-sandbox`
(no `-test`, so it is the production closure) and fail if `testing` or any test-support package
appears. A sibling check, `TestDriverClosureLinksNoTesting`, runs the same scan over `./test/msb/driver`
— the shared untagged driver the suites import — so a production package leaked into the driver fails
there, where the cmd closure cannot see it. Together they convert the "nothing test-only ships"
convention into an enforced gate. Reuses `internal/testutil`'s existing `TestMain`.

