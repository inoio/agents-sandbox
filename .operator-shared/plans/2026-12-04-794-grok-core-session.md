---
description: Plan for the grok-build core-session slice of #794 - add the adapter, classify its second-client behavior on a real VM, and add it only if each client owns a session (like opencode2) rather than viewing one shared session.
read_if: Working on grok-build's core-session coverage (#794); touching harness_grok.go, the core-session harness list, or grok's stub config.
---

# grok-build core-session (#794)

## Decision rule

Add grok-build to `core-session` only if its second client owns a session, as opencode2's does
(one server, one session per client). If a second client can only view or share the first
client's session, do not add a knob that weakens assertion E: keep the exemption, name the
second-client behaviour in it, and file a finding against the multi-client promise.

Leader mode is opt-in and default-off, so the journey may be running two independent grok
processes. The classification therefore needs three facts from a real run, not inference:

1. whether `~/.grok/leader.sock` exists while both clients run;
2. whether client 2 created its own session or opened client 1's;
3. whether the reply text reached client 2's terminal buffer at all.

The runner already prints every client's output on failure; `Driving.ReplyDiagnostics` adds the
leader socket and session store.

## Tasks

1. Add `harness_grok.go`: a `config-journeys.toml` snippet declaring the `stub` and `stub-title`
   models at the stub, with `stub` as `[models] default` and `stub-title` as
   `models.session_summary`; `write` with `file_path`; resume args; reply diagnostics naming the
   leader socket and session store. (done)
2. Register grok in `Harnesses` and in `coreSessionJourney.Harnesses`; regenerate
   `JOURNEYS.md` and update the coverage paragraph in `specs/testing/msb-journeys.md`. (done)
3. Unit-test the config and tool schema (`harness_grok_test.go`). (done)
4. Run `make test-msb-journeys-in-vm JOURNEY=core-session HARNESS=grok-build` and classify. (done: comparable)
5. If comparable: keep the adapter, remove the core-session exemption (it disappears with the
   harness now driven), and record the outcome. If different: revert the adapter, keep the
   exemption with the second-client reason and the finding number, and record the finding. (done)
6. `make fmt`, `make lint`, `make test`, `make check`; a changelog fragment. (done)

## Outcome

Grok's second client is comparable to opencode2's: the run passed the full journey, including client 2's own
turn and reply, with no shared-session knob. Leader mode stayed off. Two adapter facts made it pass:
`--model stub` pins the selection (the merged `[models] default` alone did not win in the TUI), and
`models.session_summary = "stub-title"` keeps grok's tool-bearing title request a side request instead of
letting it consume the armed write call. `core-session` now covers grok-build; the exemption is gone.
