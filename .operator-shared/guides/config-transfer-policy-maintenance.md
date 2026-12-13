# Maintaining an automatic config-transfer policy

A transfer policy is the reviewed authorization table that lets a harness's agent config cross between the host and
the sandbox. The normative contract is [automatic config transfer](../specs/onboarding/learn-mode/config-transfer.md);
this guide is the maintainer procedure that keeps it current. The adversarial questions for reviewing one policy
decision are in [Reviewing the automatic config-transfer boundary](config-transfer-policy-review.md).

## What a policy is and where it lives

A policy is one Go table (`internal/sandbox/readback/opencode2_policy.go` for the first one) registered by harness name
in `transferPolicyFactories`. It answers four questions per decoded path: is the path authorized, and in which domain
(`Decides`); is it held fixed on the write-back (`Compare`); does a write-back change need individual consent
(`Consent`); and which v1/v2 spellings are one path (`SpellingPairs`). The seed, the write-back, and the spellings
scan all read that one table; there is no second implementation and no heuristic fallback.

`PolicyFor` is the registry. A harness without an entry runs tier-only: the run reports once that automatic config
transfer is not available for that harness (the `harness-unsupported` message, not a refusal code) and only a path the
user declared transfers. Do not add a policy that merely removes refusals — a row states a domain, a transformation,
and its limits.

## Revision identity

Each policy has a stable revision id, `harness/date` (`opencode2/2026-12-03`). A change to any row, spelling pair, or
comparison group is a new revision with a new date, even when the harness version is unchanged. The revision id appears
in refusal diagnostics (`(policy <id>)`, so a user can report which table refused a file) and nowhere else; it is not an
acceptance check. The reviewed harness version and evidence date are recorded in the policy's leading comment and in the
evidence record, not read at run time.

## Evidence provenance

Each revision cites the harness build it was probed against and the snapshot it reads. The first policy's evidence is
the [Task 0 record](../plans/2026-12-03-strict-transfer-task0.md): probe results per input, the per-field treatment
opencode2 gives each probe, the observed permission action vocabulary, and the measured real config. New evidence goes
into the policy's fixtures (`internal/sandbox/readback/transfer_opencode2_test.go` and the shared matrix), so a re-probe
is a test run rather than a fresh investigation. Do not record values from a real config; a structural path summary is
enough.

## Probing a new harness binary

1. Read the upstream changelog for added, removed, or re-typed config fields and changed validation.
2. Run the harness in a network-less container with a fresh, isolated `HOME` per case, and ask it what it accepted
   (`opencode debug config`, `opencode debug agents`). Running it on the host can collide with a host-side server port.
3. Probe at least: comments and trailing commas; duplicate keys; trailing data and a second document; a leading BOM; a
   final line comment with no newline; an unquoted key; a single-quoted string; a hex number; a reference
   (`${…}`, `{env:…}`, `{file:…}`) inside an otherwise ordinary string; a reference inside a key; every member shape
   the table would accept, with an in-domain and an out-of-domain value.
4. Record what the binary does with an input it cannot validate (drop the field, drop the rule, drop the whole file,
   keep a cached document). A field the binary silently drops must be refused, not carried.
5. Re-run the previous revision's fixtures against the new binary. A new field or action is refused until a row is
   reviewed; a changed value domain is a new row, not an extension of the old one.

The current opencode2 evidence was probed on v2.2.5; the tree's fixture is 2.2.6. Re-probe the current release before
reusing a claim, and update the policy's reviewed version only after steps 1–5.

## Refreshing the models.dev snapshot

The opencode2 policy checks a provider id's character class in code (`^[a-z][a-z0-9.-]{0,63}$`, anchored on a letter
so the derived `<ID>_API_KEY` is an identifier). Model ids, model families, and `npm` package names are validated
against an embedded extract of `https://models.dev/api.json`, and a provider reference must also be known to that
extract or to the candidate document. The `baseURL` host is deliberately unconstrained;
a provider's snapshot `api` host is used only to scope that provider's credential (D6a), not to bound the endpoint.
Regenerate the extract with:

```console
make modelsdev-catalogue
```

The launcher never fetches the feed at run time; a refresh is an ordinary PR whose diff is reviewed. The snapshot
records the fetch time and the source SHA-256.

**What a refresh may do.** It may widen an existing id, host, path, family, or `npm` domain, because the row already
authorizes that kind of value and the snapshot is the row's named source.

**What it may not do.** It authorizes no new path, no new reference form, and no new role. Adding a provider to the
snapshot does not authorize a new top-level member, a new MCP endpoint path, or a new permission action. If a diff
would change a domain's *kind* (for example, a provider whose API path is a bare key-like segment), review the row, not
just the snapshot.

## Review checklist for a new policy row

- **Context and path.** Which harness/schema context and which exact structural path does the row authorize? Does it
  name dynamic-key restrictions (provider id, model id, MCP server name) with a grammar, and state the grammar as a
  limitation?
- **Domain.** Which types and values are accepted, with their bounds and cited sources? A finite enum or a bounded
  integer is not enough on its own: a credential can equal an enum member, and a PIN fits a bound.
- **Credential safety.** Could the path hold a credential? If so, it is excluded or transformed, never authorized as an
  ordinary leaf. The row must not let a shape-recognizable credential through the tier.
- **Transformation.** What does the transfer write, and in which form (`${<ENVVAR>}` today)? Is the declaration
  host-scoped to this provider's endpoint? Does a sibling setting have to change with it?
- **Write-back.** Is the path held fixed (`Compare`), a consent subject (`Consent`), or free? A new provider entry or
  key must need individual consent, not `Save all`. A reordered permission group is a change, not a no-op.
- **Evidence.** Positive whole-config fixture, negative cases per rejected form, and a probe against the named binary.
  A passing leaf test is not feature evidence.
- **Revision.** New date, reviewed version, and a changelog entry if the change is user-visible.

Run `make check` after the change. The `brain-check` gate fails a new guide without a catalog entry, and the docs gate
fails a link that does not resolve.
