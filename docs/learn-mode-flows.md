---
title: How learn mode flows
description: "Diagrams of the typical learn mode flows: what runs on your host, what runs in the sandbox, and where settings and keys are stored."
layout: default
parent: Get started
nav_order: 55
---

# How learn mode flows

This page shows the typical learn mode flows as diagrams, one per flow, so you can see what happens on your host, what
happens in the sandbox, and where settings and keys end up. The steps and the rules of what you can use today are in
[Letting agents-sandbox learn your setup]({% link learn-your-setup.md %}).

> **Note:** The diagrams show where learn mode is going. A step or choice marked **(plan, issue N)** or
> **(wip, issue N)** is not in agents-sandbox yet; "wip" means that someone is building it now. N is the number of the
> GitHub issue.

> **Experimental:** Learn mode is experimental. Today you turn on the first-run menu with `experimental.learn-mode: true`
> and the per-setting transfer with `experimental.strict-config-transfer: true`. Both are to be on by default
> (planned: [#1528](https://github.com/inoio/agents-sandbox/issues/1528), [#1227](https://github.com/inoio/agents-sandbox/issues/1227)). The diagrams assume that `provision-host-config` keeps its default, `false`, so your host files are not
> copied into the sandbox.

The diagrams use these names:

| Name | Where it is |
| --- | --- |
| Your host config | Your agent's own files on your host, such as `~/.claude`. agents-sandbox never changes them. |
| agents-sandbox config | `~/.config/agents-sandbox`, on your host. |
| Secrets | The `env.secret.yaml` files in the agents-sandbox config, on your host. |
| Home volume | The sandbox's home directory. It keeps what you and the agent change there. |

## First start: which way?

On the first run in a checkout that has no agents-sandbox config for the agent, a menu asks how to set up the sandbox.
`agents-sandbox run --setup` opens the menu again later.

```mermaid
flowchart TD
    A["agents-sandbox run"] --> B{"Already set up?"}
    B -- yes --> N["Normal start"]
    B -- no --> M{"Menu: how to set up?"}
    M -- "Learn from my host setup" --> H["Way A"]
    M -- "Learn by using it" --> U["Way B"]
    M -- "Configure it myself" --> C["Way C"]
```

"Learn from my host setup" is offered only when your host has a config or instruction files for the agent, and it is
then the recommended choice.

## Way A: learn from your host setup

This way applies when you already use the agent on your host. agents-sandbox checks your config and copies what you
choose into its own config, and keys into its secrets. The sandbox is set up from that copy. The per-setting choice
exists for opencode2, Claude Code, and Codex.

```mermaid
sequenceDiagram
    actor You
    box Your host
    participant H as Your host<br/>config
    participant L as agents-<br/>sandbox
    participant C as Config and<br/>secrets
    end
    box Sandbox
    participant V as Home volume<br/>and agent
    end
    H->>L: Read and check
    L->>You: What do you want to take over?
    You->>L: Your choice
    L->>C: Settings, instructions, skills, keys
    opt Host copy was switched on (plan, issue 1525)
        L->>You: Switch the host copy off? (plan, issue 1525)
        L->>You: Start with a new home volume? (wip, issue 1524)
    end
    C->>V: Start: config and instructions
    C-->>V: Keys as placeholders only
    Note over You,V: Continues like way B from "You work"
```

Not built yet:

- Offer to switch the host copy off after an import (planned): [#1525](https://github.com/inoio/agents-sandbox/issues/1525)
- New home volume when the host copy is switched off (in progress): [#1524](https://github.com/inoio/agents-sandbox/issues/1524)

A skill with scripts is copied only after a separate yes. Sign-ins are not copied: you sign in again inside the sandbox.
The old home volume may still hold host credentials, which is why a new one is offered.

## Way B: learn by using it

This way applies when you set the agent up inside the sandbox. When you exit, agents-sandbox offers to save what the
session needed.

```mermaid
sequenceDiagram
    actor You
    box Your host
    participant L as agents-<br/>sandbox
    participant C as Config and<br/>secrets
    end
    box Sandbox
    participant V as Home volume<br/>and agent
    end
    C->>V: Start (often with little config)
    You->>V: You work: sign in, change settings
    V->>L: Network requests, recorded by a proxy if it starts
    V->>L: The session ends
    L->>You: Save what agents-sandbox learned?
    alt Review and save (default, wip, issue 1542), or Save all
        V->>L: Read what changed
        L->>You: Choose setting by setting (plan, issue 1459)
        You->>L: Your answers
        L->>C: Settings, keys, network rules
    else Later (wip, issue 1542)
        L->>L: Keep the session for config learn (wip, issue 1542)
    else Discard (wip, issue 1542)
        L->>L: Forget the session (wip, issue 1542)
    end
```

Not built yet:

- "Review and save" as the default, "Later", and "Discard" (in progress): [#1542](https://github.com/inoio/agents-sandbox/issues/1542)
- Choosing setting by setting when you save (planned): [#1459](https://github.com/inoio/agents-sandbox/issues/1459)

Today the choices are "Review and save", "Save all" and "Not now". "Not now" is preselected and forgets the session.

What you changed stays in the home volume whatever you answer, but a later start puts back the settings your
agents-sandbox config holds. An OAuth sign-in you make in the sandbox stays there as a real token; an API key you accept becomes a secret.
For Codex, only secrets and network rules are saved today.

## Way C: configure it yourself

This way has no learning session. You write the agents-sandbox config yourself. agents-sandbox asks whether to copy your
host config files into the sandbox, and the default answer is no. A yes counts for this run.

```mermaid
flowchart LR
    subgraph Host["Your host"]
        H["Your host config"]
        C["agents-sandbox config"]
        K["Secrets"]
    end
    subgraph VM["Sandbox"]
        V["Home volume and agent"]
    end
    C -- always --> V
    K -. "placeholders only" .-> V
    H -- "only if you say yes: unchanged, keys included" --> V
```

## Every later start

The agents-sandbox config is the source for the sandbox. Your host config is not copied into it.

```mermaid
flowchart LR
    subgraph Host["Your host"]
        H["Your host config<br/>(not copied)"]
        C["agents-sandbox config"]
        K["Secrets"]
        P["Secret proxy"]
    end
    subgraph VM["Sandbox"]
        V["Home volume and agent"]
    end
    W["Host allowed<br/>for the secret"]
    C --> V
    K --> P
    V -- "request with placeholder" --> P
    P -- "request with real key" --> W
    H ~~~ V
```

Not built yet:

- If the home volume may hold host files from an earlier host copy, agents-sandbox asks to start with a new one (in
  progress): [#1524](https://github.com/inoio/agents-sandbox/issues/1524)

`agents-sandbox run --learn` starts a new learning session at any time. It follows way B.

## What the host import takes over

This applies to way A, for opencode2, Claude Code, and Codex. The strict config transfer decides for each setting.

```mermaid
flowchart TD
    A["A setting"] --> B{"What kind?"}
    B -- "harmless or restricting" --> T["Preselected"]
    B -- "loosens the agent<br/>or runs a program" --> W["Not preselected,<br/>you can switch it on"]
    B -- "not reviewed" --> F["You are asked"]
    B -- "cannot be taken over" --> R["Left out, with the reason"]
```

One kind of loosening is preselected, because you wrote it for that purpose: Claude Code's `permissions.allow` rules and
its `acceptEdits` mode.

## What a session saves

This applies to way B, for opencode2, Claude Code, and Codex. Today one question covers all config changes, and
Codex settings are not saved.

```mermaid
flowchart TD
    A["A change from the session"] --> B{"What kind?"}
    B -- "model, display and<br/>other harmless settings" --> S["Preselected (plan, issue 1459)"]
    B -- "widens what the agent may do,<br/>or a new provider with its key" --> Q["You are asked"]
    B -- "not reviewed" --> U["Offered one by one,<br/>not preselected (plan, issue 1459)"]
    B -- "runs a program" --> P["Add it by hand"]
    B -- "removes a restriction, or changes<br/>an existing endpoint or key" --> R["Nothing is saved"]
```

Not built yet, all planned in [#1459](https://github.com/inoio/agents-sandbox/issues/1459):

- A numbered list in which you choose setting by setting, with harmless settings preselected
- Settings that are not reviewed, offered one by one
- Saving Codex settings
- Saving a new provider with its key for Claude Code and Codex

opencode2's reviewed MCP
servers and plugins are the exception among programs: you are asked about them. The rules that apply today are in
[What it proposes]({% link learn-your-setup.md %}#what-it-proposes).
