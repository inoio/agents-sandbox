---
description: Reproduction boundary for Qwen Code's missing TUI redraw when two sessions are active in one sandbox VM.
read_if: Diagnosing a Qwen `core-session` reply timeout, a reply present in the Qwen transcript but absent from the TUI, or concurrent Qwen clients in an msb VM.
---

# Qwen TUI concurrency

The `core-session` journey starts a second `agents-sandbox run` while the first Qwen TUI remains open. After the second session replies, the journey switches back to the first and sends another prompt before closing the second client. On KVM, that third reply reaches the stub and is recorded as assistant text in Qwen's transcript, while the first TUI stays at its empty prompt. Closing the second TUI makes the reply render. The journey's reply assertion observes a real missing render.

The trigger requires two active Qwen TUIs in the same VM in the tested setup. A second `agents-sandbox shell` client alone passes the journey. Starting both Qwen processes directly from VM shells still reproduces the issue; a fresh HOME for the second Qwen and a `/tmp` workspace do not remove it. The same two-client CLI sequence on the host passes with Qwen Code 0.29.0 and 0.29.1.

This narrows the failure to Qwen's TUI in the guest/PTY environment or its interaction with the VM PTY relay. The evidence does not assign ownership to Qwen or the relay. See [agents-sandbox #881](https://github.com/inoio/agents-sandbox/issues/881) and [Qwen Code #18693](https://github.com/QwenLM/qwen-code/issues/18693) for the current reports.
