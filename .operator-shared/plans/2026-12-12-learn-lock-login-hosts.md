---
description: Plan for #1123 — the learned egress lock keeps the agent's login and token-refresh hosts; the verified per-harness hosts and their evidence, and the remaining manual verification.
read_if: Executing or resuming #1123; re-verifying or extending an agent's `LoginHosts`; running the manual forced-refresh test under a learned lock.
---

# Learned lock keeps the agent's login hosts (#1123)

Decision (2026-12-12, maintainer): each agent profile declares, per login provider, the hosts its token renewal
reaches (`agent.LoginHostsDescriber`), and a learned lock keeps them; the contract is in
`specs/onboarding/learn-mode/findings-and-apply.md` and the provider naming in `home-read-back.md`. The cross-agent
case (a lock learned with one agent restricts the checkout's other agents) is out of scope.

## Verified hosts (2026-12-12, strings in the built artefacts)

| Agent (version) | Provider → renewal host | Evidence |
|---|---|---|
| claude-code 2.1.346 | `claude-code` → `platform.claude.com` | `https://platform.claude.com/v1/oauth/token`; no `console.anthropic.com` |
| codex 0.172.0 | `codex` → `auth.openai.com` | `https://auth.openai.com/oauth/token` in the musl binary |
| opencode2 (runner image 2026-12-09) | `openai` → `auth.openai.com`, `xai` → `auth.x.ai`, `google-ai-plan` → `oauth2.googleapis.com`, `opencode` → `opencode.ai`; `github-copilot`, `poe`, `gitlab` → none | each integration's `refresh:` in the bundle: Copilot has none, Poe's API key expires without renewal, GitLab renews at its instance; Anthropic goes through the Claude Code CLI, not an opencode2 credential; `snowflake-cortex` is per-account and stays unknown |
| pi 1.8.0 | `anthropic` → `platform.claude.com`, `openai`/`openai-codex` → `auth.openai.com`, `github-copilot` → `api.github.com`, `xai` → `auth.x.ai`, `kimi-coding` → `auth.kimi.com`, `meta` → `api.meta.ai`; `openrouter` → none | `pi-ai/dist/auth/oauth/*.js`; enterprise Copilot domains and `radius` gateways stay unknown |
| kimi-code (runner image) | `kimi-code` → `auth.kimi.com` | `KIMI_CODE_FLOW_CONFIG.oauthHost` |
| qwen-code 0.29.5 | `qwen-code` → `chat.qwen.ai`, `qwen-code-subscription` → `auth.qwen.ai`; `qwen-code-mcp` unknown | `QWEN_OAUTH_TOKEN_ENDPOINT`; `QwenSubscriptionOAuthClient` at `auth.qwen.ai/api/oauth/*` |
| grok-build (runner image) | `grok-build` → `auth.x.ai` | OIDC issuer `auth.x.ai`; its discovery names `https://auth.x.ai/oauth2/token` |

## Verified end to end (2026-12-12, host, real logins)

- claude-code (subscription login): a learning session with a valid token proposed `+ platform.claude.com (kept for
  the agent's login)`; under the applied lock an expired `expiresAt` renewed (new access and refresh token). With
  fake tokens the proxy observed the refresh at `platform.claude.com`; with the host removed from the lock the renewal
  never reached the server and the report-only warning named it.
- codex 0.177.3 (ChatGPT login): the lock kept `auth.openai.com`; under it an access token whose JWT `exp` was past
  renewed. An old `last_refresh` alone does not make codex renew.
- The run also showed the out-of-scope cross-agent case: claude-code's lock in the per-slug scope blocked codex.
- No journey covers the kept-host path: keeping a login host needs a policy that admits public hosts, and under one the
  learn proxy cannot route a turn to the journeys' host-side stub (a proxied stub works only under `host`), so a turn
  would need public egress, which the suite rules out. The unit tests and this run cover it.

## Remaining

- None.
