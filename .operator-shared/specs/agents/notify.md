---
description: 'Contract for the notify event watcher on opencode2 - the agent owns the harness JSON via `EventStreamSpec.Parse`/`SessionListSpec`, `notify` keeps only SSE framing; a session''s own state is live from busy to settle, a subagent (`parentID` non-empty) never notifies except for input, and a top-level `session.execution.succeeded` is classified by subtree-wide pending reasons (`subagents`, `commands`) that gate the done alert.'
read_if: 'Changing claude-code, codex, grok-build, kimi-code, mistral-vibe, or qwen-code session alerts (`agent.HookReporter`, the baked hook files, `notify-hook`), `notify-send` forwarding from the VM (guest shim, notification spool, `notify.NewRelay`), changing notify for opencode2, the event-stream decode seam (`agent.EventStreamSpec`/`StreamRequest`/`Parse`/`SessionListSpec`/`SessionRef`, `notify.StreamOpener`/`SandboxStreamOpener`), the subtree done classification (`DoneReasons`, `SubtreeDoneStates`, `notify.on-done-subagents-running`, `notify.on-done-commands-running`), the tracker (`Seed`, `ResetTransient`, parent links, running shells), the message format, or the per-request dedup; or diagnosing "notify does nothing on opencode2", a done firing while a subagent runs, a blocked subagent that never alarms, or a done that stays silent after a reconnect.'
---

# notify: opencode2 event stream and subtree-aware done

The watcher runs only when the agent implements `agent.EventStreamProvider`: `session/run.go` reads `provider.EventStream()` into a `streamSpec`, and a nil spec makes `startNotifyWatcher` a no-op. Only `opencode2` implements it; `pi`/`claude-code` and the other profiles do not.

The channels (`desktop`, `audio: system|bell|off`), the trigger toggles, the wording, and the cross-client dedup are unchanged except where this file says otherwise. The opencode2 done model is **subtree-aware**.

## Decoder seam: the harness shape lives in the agent

`internal/notify` keeps only SSE **framing** (block assembly, `data:` extraction, comment skipping) and calls `spec.Parse(payload)`; nothing in `notify` knows a harness's JSON. Its local `Event` type was replaced by `agent.StreamEvent`. A payload with no type is not an event; a payload with a type but no session id (e.g. v2's `server.connected`) is still decoded and the tracker neither panics nor notifies for it.

```go
type StreamEvent struct {
    Type            string
    SessionID       string
    ParentID        string // non-empty for a subagent (child) session
    EventID         string // envelope id (opencode2 top-level .id)
    Title           string // session title, from a lifecycle event
    ShellID         string // sh_… id from a shell event (session.shell.*, shell.created/shell.exited)
    ShellBackground bool   // true when the started shell counts as a running command (a background command, or a tool shell resource)
}

type EventStreamSpec struct {
    StreamRequest     guest.HTTPRequest
    BusyEvents        []string
    AwaitingInput     []string
    IdleEvents        []string
    ErrorEvents       []string
    StickyErrorEvents []string // subset that latches the session error for the watcher's lifetime; empty = none latch
    SessionEvents     []string // lifecycle types whose payload may carry a parent link or title
    // SubtreeDoneStates opts into the subtree-aware done model below.
    SubtreeDoneStates bool
    ShellStartedEvents []string // types carrying a background shell's start
    ShellEndedEvents   []string // types carrying a shell's end
    InterruptedEvents  []string // types that settle a session without an alert
    SessionList       *SessionListSpec // seeds sessions created before (re)connect; nil disables
    Parse             func(payload []byte) (StreamEvent, bool)
    Name              string // the agent's identity; not read for message text
}

// SessionRef is one session from the seed list. The parser returns every
// session, not children only: a top-level title must be learnable from the
// seed, and child links come from ParentID.
type SessionRef struct { ID, ParentID, Title string }

// SessionListSpec pairs a one-shot session-list HTTP request with the parser for
// its response body. Both fields unexported so an incomplete pair is
// unrepresentable; NewSessionList panics on an empty URL or nil parser.
type SessionListSpec struct { request guest.HTTPRequest; parse func([]byte) []SessionRef }
```

Per-profile decoders:

- `parseOpencodeV2Event`: type = top-level `.type`; sessionID = `.data.sessionID`, falling back to `.data.form.sessionID` (`form.created` nests it in `form`) and `.data.info.metadata.sessionID` (the shell tool's `shell.created`); parentID = `.data.parentID`, falling back to `.data.info.parentID`; title = `.data.title`. Shell resources come in two shapes: `session.shell.started`/`session.shell.ended` carry `.data.sessionID` and `.data.shell.id`/`.data.shell.metadata.background`; the agent's shell **tool** emits `shell.created` with `.data.info.id` and `.data.info.metadata.sessionID` (decoded as `ShellID`/`SessionID`, `ShellBackground` true) and `shell.exited` with `.data.id` and **no** session id (`ShellID` only).

The spec's `reflect.DeepEqual` assertion cannot compare a non-nil func, so compare a copy with `Parse` nilled and test the decoder separately.

## Tracker

The tracker consumes `agent.StreamEvent` and keeps, per session: its `state` (`idle`/`busy`/`awaitingInput`/`error`), its `parentOf` link, its `title`, its running background `shells`, and `lastInput` (session → last input event id).

1. Record `titles[e.SessionID]` when the event carries a `Title`, and `parentOf[e.SessionID] = e.ParentID` when it carries a `ParentID` on a `SessionEvents` type. Do **not** early-return: a lifecycle event can also be a busy event and must keep marking busy for top-level sessions.
2. `ShellStartedEvents` with `ShellBackground` add `e.ShellID` to the session's shell set; `ShellEndedEvents` remove it. A shell end may carry no session id (the shell tool's `shell.exited`), so it is handled before the empty-session-id guard and removes the id from **every** session's set — a shell id is unique, so the scan is unambiguous.
3. `InterruptedEvents` settle the session (`stateIdle`) with **no** alert: an interrupted child must settle or the parent's done never drains.
4. A **child** session (non-empty `parentOf` chain) never notifies for its own done/error/interrupt. Under the subtree model the one exception is **input**: an `AwaitingInput` event for a child walks `parentOf` to its top-level ancestor and returns an input notification attributed to that ancestor (session id = the ancestor, `EventID` = the child's request id). Being needed is the whole tree blocking on the user.
5. The awaiting-input arm notifies from busy or idle as before, and from awaiting input only when `e.EventID` is new for the session; it records `lastInput[e.SessionID] = e.EventID` and carries the id on the notification, so a second request in the same step notifies while a replayed event does not. From `stateError` nothing fires.
6. The error arm is unchanged: a `StickyErrorEvents` type latches `stateError`, any other error type sets `stateIdle` and notifies once.

### Subtree-aware done (`SubtreeDoneStates` on)

Every top-level `execution.succeeded` is classified by the **pending set** — the reasons the tree is not quiet:

- **`subagents`** — a descendant session (a session whose `parentOf` chain reaches this one) is live: busy or awaiting input.
- **`commands`** — at least one background shell (`ShellBackground`) is running **for the top-level session itself**.

The tracker sets `Notification.DoneReasons` to the present reasons and always emits `TriggerDone` (never holds or synthesizes). The alert fires when **any enabled reason is present**; `on-done` gates the empty set, and either of the two reason toggles gates its reason. A done with both reasons is one alert naming both, gated by either toggle. Both toggles default off, so under the default config a classified done (any pending reason) is silent and only the genuinely-quiet done alerts — it arrives as a later, real `execution.succeeded`, because the daemon wakes the parent after each subagent round and, observed on v2.3.0, after a background command exits (see "Verified event facts").


## Seeding and reconnect

`watchOnce` takes a `StreamOpener` and the spec. It opens the stream with `streams.OpenStream(ctx, spec.StreamRequest)`; before reading the stream, when `spec.SessionList != nil`, it runs `streams.Do(ctx, spec.SessionList.Request())`, hands the response body to `spec.SessionList.Parse`, and calls `tracker.Seed(refs)`. Seeding is best-effort: a helper error, non-2xx status, or unreadable body is ignored and does not abort the stream (new children are still learned from `session.created`). Running it per-connect closes the gap for a child created while the watcher was disconnected.

`Seed(refs []SessionRef)` marks every ref with a non-empty `ParentID` as a child (the empty id is skipped, so a malformed seed can never mark the empty session id a child) and records every ref's `Title`.

A fresh stream has no replay, so in-flight subtree state from before a gap is unreliable. Each (re)connect therefore calls `tracker.ResetTransient()` before seeding: it clears the state of every child session and every running shell. Top-level session states persist across a reconnect. The bounded cost is a single plain done if a child was already live at reconnect — **never** a permanently silent done; `/api/session`'s `outcome` cannot substitute for a live signal (it is the *last* execution's outcome, and a running session reports `succeeded`).

The list's JSON shape lives in the agent (`SessionListSpec.parse`), like the event decoder: opencode2's `/api/session` wraps sessions under `data`, and the parser keeps every session (child links come from `parentID`). Both the stream and the seed request are typed `guest.HTTPRequest`s run by the bundled `agents-sandbox-guest` helper, so neither `curl` nor `jq` is required in a custom base on current images; a retained pre-upgrade image without the helper falls back to its `curl`.

## Profile event lists

**opencode2** (`opencode2Name`):

```
StreamRequest:     GET http://127.0.0.1:4096/api/event (Basic auth, no timeout, fail-on-status off)
BusyEvents:        {"session.execution.started", "session.step.started"}
AwaitingInput:     {"permission.asked", "form.created"}
IdleEvents:        {"session.execution.succeeded"}
ErrorEvents:       {"session.error", "session.execution.failed"}
StickyErrorEvents: {}                    // both error events are turn-scoped
SessionEvents:     {"session.created", "session.renamed"}
SubtreeDoneStates: true
ShellStartedEvents:{"session.shell.started", "shell.created"}
ShellEndedEvents:  {"session.shell.ended", "shell.exited"}
InterruptedEvents: {"session.execution.interrupted"}
SessionList: NewSessionList(GET http://127.0.0.1:4096/api/session (Basic auth, 30s, fail-on-status on), parseOpencodeV2SessionList)
Parse: parseOpencodeV2Event
```


## Messages and config

Title: a fixed `agents-sandbox: ` prefix (the product name; the agent name is dropped), then `agent done` / `input requested` / `session error`. A done with pending work appends the reasons, e.g. `agents-sandbox: agent done (2 subagents, 1 command running)`. Body: `in session '<title>'`, falling back to the original sentence (`The agent finished.` / `The agent is waiting for your input.` / `The session reported an error.`) when the title is unknown. Wording applies to opencode2.

Config keys (defaults in parentheses): `notify.on-input` (true), `notify.on-done` (true), `notify.on-error` (true), `notify.on-done-subagents-running` (**false**), `notify.on-done-commands-running` (**false**). Both reason defaults are deliberate: only a main session fully at rest notifies, so a done with a live subagent or a running background command stays silent until the tree is quiet, and the genuinely-quiet done arrives as the later real `execution.succeeded`. Enabling a reason toggle lets that done alert, distinguished by the appended reason. The trigger defaults hold whether or not any `notify.*` key is set (`notify.DefaultConfig`): `--notify` or `AGENTS_SANDBOX_NOTIFY` over an empty notify section turns a channel on and delivers every trigger. Env vars follow the mechanical convention (`AGENTS_SANDBOX_NOTIFY_ON_DONE_SUBAGENTS_RUNNING`, …). `--notify`/`AGENTS_SANDBOX_NOTIFY` still set channels only.

## Verified event facts

**opencode2 (v2.0.32; shell/title/interrupt re-verified on v2.3.0):** the SSE endpoint is `GET /api/event` and requires HTTP basic auth (the fixed credential from `specs/agents/opencode2.md`). Envelope is flat: `data: {"id":…,"created":…,"type":"session.created","data":{…},"durable":{…}}`. One user turn = one `session.execution.started`/`session.execution.succeeded` pair. `session.status` and `session.idle` are defined but never appeared on the server stream, so the execution pair is the observable busy/done. Input-needed events are `permission.asked` (sessionID at `.data.sessionID`) and `form.created` (sessionID at `.data.form.sessionID`). Execution events are a terminal union: an execution starts then emits exactly one of `succeeded`/`failed`/`interrupted` (with a `reason`: user/shutdown/superseded/inactivity). Events are attributed to the session that ran (a child's execution events carry the child id). `session.created` and `session.renamed` carry `title` flat at `data.title`; `session.created` carries `parentID` for a child, a top-level session omits it. `GET /api/session` (`{data:[{id,parentID,title,outcome,…}]}`) exposes `parentID` and `title`, but `outcome` is the last execution's outcome, not a live flag. A subagent is created with `parentID`; the daemon's API documents that after each completed round the child reports to the parent's inbox and **wakes the parent**. The same parent wake was observed for a background command: a background shell's `shell.exited` is followed by a new top-level `session.execution.started`/`session.execution.succeeded` pair, so a command-running turn also gets its later, quiet done. This is observed v2.3.0 behavior, not a documented daemon contract. Shell resources appear in two shapes. The session-shell API (`POST /api/session/{id}/shell`) emits `session.shell.started`/`session.shell.ended` carrying `data.sessionID` and `data.shell` (`Shell.Info`) whose `metadata.background` is true for a background command and whose `id` is `sh_…`. The agent's `shell` **tool** instead emits `shell.created` with `data.info` = `Shell.Info` (`{id, status:"running", command, …, metadata:{sessionID}}`) and `shell.exited` with `data = {id, exit, status}` and **no** session id; the tool never emits `session.shell.*`. A tool shell still running when the top-level execution succeeds is a leave-running command, so `shell.created` is decoded as `ShellBackground` true; a foreground tool shell exits before the idle. The session-shell API emits both `shell.created` and `session.shell.started` for one shell, so an id can be added twice (the set dedups) and removed twice (the second removal is a no-op).


## notify-send from the VM

The second source of notifications is independent of the event stream and works for every agent. The guest helper,
linked as `/usr/local/bin/notify-send`, spools `{"title","body"}` to `.local/state/agents-sandbox/notify` in the home
volume (the transport and hardening of the link opener, `guides/agent-link-opening.md`) and exits 0 without waiting, so a
hook never stalls or fails on it. The launcher serves the spool only while a channel is on, unanswered, at the opener's
rate bound. The text is guest-controlled: the host drops control characters, bounds it, escapes markup and backslashes in the body on Linux (`notify-send` expands the latter there), prefixes
the title with `agents-sandbox:` and passes `--` before it. Triggers and cross-client dedup do not apply; with several
attached launchers, the atomic claim lets one show it. What is spooled right before the session ends is served once more on stop, and a host notifier or player is killed
after 10 s so it cannot hold the session. There is no `osascript` counterpart: it takes arbitrary
AppleScript.

For an agent without a daemon the notify channels therefore stay on, with a note that only `notify-send` uses them.

## claude-code: events through hooks

`claude-code` has no event stream. Its profile is an `agent.HookReporter`: the runner image carries a drop-in of the
managed settings whose hooks run `agents-sandbox-guest notify-hook done|error|input`, which spools
`{"event", "subagents", "commands"}` to the same directory as `notify-send`. The host builds title and body itself,
applies the triggers like for a watched event, and ignores any text. The helper prints nothing and exits 0, so a hook
never changes a decision.

- `Stop` is done, `StopFailure` is error; input is `PermissionRequest` and `Notification` `elicitation_dialog`.
  `PermissionRequest` also fires for `AskUserQuestion`, also with bypassed permissions (verified in a VM), so a hook on
  the tool would alert twice. `permission_prompt` is not used: it waits about six seconds. `idle_prompt` repeats a done.
- A done counts the running `background_tasks` of the hook input: `subagent` as subagents, every other type as commands.
- No session title and no `(session, trigger)` dedup. The spool's atomic claim gives each event to one attached launcher
  with a channel on, whose triggers decide, also when another attached one would have shown it.
- An event whose trigger is off is dropped before the rate bound, so it cannot crowd out a wanted one.
- Accepted limits: an alert no launcher took is still shown by one that attaches within the spool's 15 seconds; a VM older than the hooks reports nothing until recreated; server-managed organisation settings
  replace the drop-in (per the Claude Code docs, not verified here); a network prompt of claude's own sandbox raises no
  input alert (unverified); a user `Stop` hook that continues the turn yields a done per stop; a nested or headless `claude -p`
  reports too; a user hook that answers `PermissionRequest` does not suppress the input alert.

## codex and mistral-vibe: events through hooks

Both are `agent.HookReporter`s on the same helper verb and spool as claude-code; the alerts name no session and a done
counts no running work, because neither hook input carries `background_tasks`.

- **codex** (checked on 0.180.0; hooks are off by default through 0.123.0, on from 0.124.0, below the 0.156.0 `--no-daemon` needs): hook tables in
  `/etc/codex/config.toml`, the system config layer, whose hooks are managed and run without the trust prompt. They
  share the file with the launcher's defaults, so a base image's `hooks.json` is not overwritten. `Stop` is done; input
  is `PermissionRequest` and `PreToolUse` on `request_user_input(_async)`, which asks for no permission. A subagent ends
  with `SubagentStop`, so it reports no done. There is no hook for a failed turn, so codex raises no error alert.
- **codex, events the user must not see:** background memory consolidation runs system `Stop` hooks, so the helper
  drops a done whose `cwd` is under `$CODEX_HOME/memories*`. A subagent cannot ask a question (the tool errors or is
  not offered), so the helper drops a `PreToolUse` input that carries `agent_id`; its `PermissionRequest` still alerts.
- **codex limits:** with `approvals_reviewer = "auto_review"` an approval alerts although nobody is asked;
  `PermissionRequest` runs before the reviewer and its input names none. `request_user_input` is registered in every
  mode and answers with an error outside plan mode unless `default_mode_request_user_input` is on; per the source,
  `PreToolUse` runs before that, so such a call would alert (unverified).
  `/review` raises no done: codex 0.180.0 skips `Stop` hooks for it (read in the source, not run). A codex session the
  agent starts itself (`codex exec`) probably raises its own done (inferred, not run).
- **mistral-vibe** (checked on 3.2.9; managed `hooks.d` exists from 3.2.4): the drop-in `/etc/mistral-vibe/hooks.d/50-agents-sandbox.toml` with
  `notification` hooks: `turn_completed` is done, `turn_failed` error, `approval_requested` and `question_asked` input.
  Turn notifications cover the main agent only, and an interrupted turn raises none. vibe drops a hook whose name is
  taken, and managed files are read first, so the names carry an `agents-sandbox-` prefix.

## qwen-code: events through hooks

`qwen-code` (checked on 0.31.1; system hooks exist and hook timeouts are seconds from 0.24.1, older versions ignore them)
is an `agent.HookReporter` too. The hooks sit in the system settings file the launcher already owns
(`QWEN_CODE_SYSTEM_SETTINGS_PATH`), next to the switched-off update check. qwen loads system hooks without folder trust
and runs them beside the user's; no scope replaces another.

- `Stop` is done, `StopFailure` error, `PermissionRequest` input. `PermissionRequest` also covers
  `ask_user_question`, also in yolo mode. A subagent ends with `SubagentStop`, so it reports no done.
- `background_tasks` lists subagents only, without a `type`, so the helper counts a task with an `agent_type` as a
  subagent. Running background commands are not in the input.
- Limits: `disableAllHooks` turns the hooks off; a background subagent's `PermissionRequest` runs before qwen
  denies the call unasked, and its input does not say so; a headless `qwen -p` reports too.

## grok-build: events through hooks

`grok-build` (hooks docs in the 1.0.116 binary, source of 1.0.45) is an `agent.HookReporter` too. The hooks sit in
`/etc/grok/requirements.toml`, the system layer the launcher already owned to turn the auto-updater off. Hooks of all
layers add up, and those of this layer need no trust prompt. `managed_config.toml` is not used: a base image may ship one.

- `Stop` is done, `StopFailure` error; input is `Notification` `permission_prompt`, which comes at once, and
  `PreToolUse` on `ask_user_question`, which raises no notification. `idle_prompt` would repeat a done.
- The input is camel case (`backgroundTasks`, `subagentType`) except `hook_event_name`. Subagents and commands are counted.
- The helper drops what the user does not see: a done whose `reason` is not `end_turn`, because grok runs `Stop` once more
  when a session closes, and an error or question with `subagentType`.
- Limit: a headless `grok -p` reports too.

## kimi-code: events through hooks

`kimi-code` (source of 2.11.0; managed configuration exists from 2.9.0, older versions ignore it) is an
`agent.HookReporter` too: the drop-in `/etc/kimi/code/config.d/50-agents-sandbox.toml`, whose hooks run beside the user's
without a trust prompt. kimi reads it only while root owns it and nobody else can write it, and refuses to start on a
hook key it does not know, so the file holds `event`, `matcher`, `command` and `timeout` only.

- `Stop` is done, `StopFailure` error; input is `PermissionRequest`, which runs only when the user is asked, and
  `PreToolUse` on `AskUserQuestion`, which asks for no permission. An interrupted turn runs `Interrupt` instead of `Stop`.
- `agent_id` is `main` for the main agent. `Stop` and `StopFailure` run for subagents too, so the helper drops them, and a
  question, under any other id. The input lists no background work, so a done counts none.
- Limits: a question in `--auto` or `kimi -p` alerts although kimi refuses it, because `PreToolUse` runs first; a
  question of a custom subagent raises no alert; a headless `kimi -p` reports too.

## Invariants

- **The harness's JSON shape lives in the agent, not in `notify`.** The spec carries `Parse func([]byte) (StreamEvent, bool)` per profile; `notify` keeps only SSE framing. The cost is that the spec's `reflect.DeepEqual` test must exclude `Parse`.
- **Done signal = `session.execution.succeeded`**, not `session.idle`.
- **`session.execution.interrupted` is not an error trigger** (a user interrupt is not a failure worth a signal), but it settles a session so a parent's done can drain.
- **A subagent's own done/error/interrupt never notifies; under the subtree model its input surfaces as the top-level ancestor's `input`.** Child suppression keys on the event's own `sessionID`; walking `parentOf` upward is the one exception.
- **The opencode2 done is subtree-aware.** `SubtreeDoneStates` is the opt-in; the reasons are a set, so `subagents` and `commands` at once need no extra state. Nothing is held or synthesized — the daemon's parent wake produces the later, quiet `execution.succeeded`.
- **opencode2's error events are turn-scoped.** Both `session.error` and `session.execution.failed` are non-sticky; a non-sticky error sets `stateIdle`, so a same-turn `succeeded` still cannot fire a false done.
- **Reconnect resets subtree liveness and shells** (`ResetTransient`) and re-seeds, so a missed child `succeeded` cannot suppress the main session's done forever.
- **`notify.Watch`'s whole dependency on the sandbox is the two-method `StreamOpener` seam** (`OpenStream`/`Do`, each taking a typed `guest.HTTPRequest`); it never demands `msb.Sandbox`. `SandboxStreamOpener` wraps an `msb.Sandbox` and delegates to `guesthelper.OpenStream`/`Do` at the call site (`session/run.go`).
- **Cross-client dedup** (`internal/notify/dedup.go`) claims on (session, trigger, and for input the envelope id); a claim's release removes its file, so per-request tokens do not accumulate. A notification the trigger config disables is dropped **before** claiming, so a classified silent done never spends the `(session, done)` token — the later genuinely-quiet done still alerts, and two clients with different trigger configs do not contend for a token neither should deliver. `SessionBusy` releases a session's claims on the busy events. `state.AcquireClaim`'s release removes the claim file while holding the flock, with an inode check so a caller that opened a file another holder removed retries.
