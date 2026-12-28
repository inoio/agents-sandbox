---
title: How learn mode flows
description: "Diagrams of the typical learn mode flows: what runs on your host, what runs in the sandbox, and where settings and keys are stored."
layout: default
parent: Get started
nav_order: 55
---

# How learn mode flows

This page shows the typical learn mode flows as diagrams, one per flow, so you can see what happens on your host, what
happens in the sandbox, and where settings and keys end up. The steps and the rules are in
[Letting agents-sandbox learn your setup]({% link learn-your-setup.md %}).

> **Experimental:** Learn mode is experimental. The diagrams assume that the first-run menu is on
> (`experimental.learn-mode: true`), that `experimental.strict-config-transfer` is `true`, and that
> `provision-host-config` keeps its default, `false`.

The diagrams use these names:

| Name | Where it is |
| --- | --- |
| Your host config | Your agent's own files on your host, such as `~/.claude`. agents-sandbox never changes them. |
| agents-sandbox config | `~/.config/agents-sandbox`, on your host. |
| Secrets | `env.secret.yaml` files, on your host. |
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
    participant H as Your host config
    participant L as agents-sandbox
    participant C as agents-sandbox config
    participant K as Secrets
    end
    box Sandbox
    participant V as Home volume and agent
    end
    H->>L: Read and check the config
    L->>You: This can be taken over. What do you want?
    You->>L: Your choice, and a yes for each skill with scripts
    L->>K: Keys
    L->>C: Settings, with a placeholder instead of each key
    L->>C: Instruction files and skills
    C->>V: Start the sandbox with config and instructions
    K-->>V: Placeholders only
    Note over You,V: Continues like way B from "You work"
```

The real key stays on your host.

## Way B: learn by using it

This way applies when you set the agent up inside the sandbox. Your host config is not copied. When you exit,
agents-sandbox offers to save what the session needed.

```mermaid
sequenceDiagram
    actor You
    box Your host
    participant H as Your host config
    participant L as agents-sandbox
    participant C as agents-sandbox config
    participant K as Secrets
    end
    box Sandbox
    participant V as Home volume and agent
    end
    C->>V: Start the sandbox (often with little config)
    You->>V: You work: sign in, pick a model, change settings
    V->>L: Network requests pass through a proxy that records them
    V->>L: The session ends
    L->>You: Save what agents-sandbox learned?
    alt Review and save, or Save all
        V->>L: Read what changed
        L->>You: Proposals: config, secrets, network rules
        You->>L: Answer the proposals
        L->>K: Keys
        L->>C: Settings and network rules
    else Not now (preselected)
        L->>L: Delete the session record and the network record
        Note over V: Your changes stay in the home volume
    end
```

"Review and save" asks about each proposal. "Save all" saves them, and still asks about changes that need your explicit
consent. For Codex, no setting is saved, only secrets and network rules. A sign-in you make in the sandbox stays in the
home volume as a real token.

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

Saving after a session has no choice per setting. One question covers the config changes and their keys, and a removed
permission rule that restricts the agent can block saving them. The details are in
[What it proposes]({% link learn-your-setup.md %}#what-it-proposes).
