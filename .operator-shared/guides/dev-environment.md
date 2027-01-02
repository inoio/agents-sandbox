---
description: 'The development VM''s installed CLI tools, its `GOCACHE` placement, how to obtain the microsandbox runtime source for the pinned tag, how its Operator preamble version is chosen, how a user-level skill shadows a repo one, the in-sandbox `msb` suite path (nested-virt), the build-time CA trust, how to build and inspect the docs site in a container, and the standing environment limitations (remote git over SSH, CI trigger behavior on conflicted PRs, a project Dockerfile body that cannot verify HTTPS during image builds, and the group-writable-ancestor storage-root refusal).'
read_if: 'Choosing a CLI tool for a task; reading the microsandbox Rust runtime (the proxy handler, TLS interception, the shared secret model) rather than the Go SDK; running `make test-msb` in the VM; building or inspecting the docs site locally; or hitting an environment limitation such as an unusable SSH remote, an absent CI run on a conflicted PR, a project Dockerfile body that cannot verify HTTPS, or a "catalog ancestor ... permits path substitution" storage-root refusal on the launcher''s private runtime home; questioning why `GOCACHE` is not on the home volume; asking which Operator preamble (v2.0 or v2.1) a dev VM gets, or pinning it with `settings.json` in `~/.operator`; or a loaded repo skill that looks short or lacks a section the repo file has (user-level skill shadowing).'
---

# Development environment

Reference for the project's agents-sandbox VM that does not need to sit in `AGENTS.md` on every
turn. The toolchain and the common `make` commands stay in `AGENTS.md` → Project toolchain.

## System tools

Prefer these installed CLI tools over other tools or custom solutions:

| When you need to...                        | Use                                             |
|--------------------------------------------|-------------------------------------------------|
| Search file contents                       | `rg` (recursive by default)                     |
| Find files by name/pattern                 | `fdfind` (also reachable as `fd`)               |
| Parse/transform JSON or YAML               | `jq` / `yq` (never brittle text parsing)        |
| Transform text streams, perform mass edits | `awk` / `sed` / `iconv`                         |
| Run independent commands in parallel       | `parallel`                                      |
| Hit HTTP endpoints / download              | `curl` / `wget`                                 |
| Inspect network/ports/sockets              | `ip` / `ss` / `nc` (no `netstat`/`ifconfig`)    |
| Resolve DNS / check connectivity           | `dig` / `nslookup` / `ping`                     |
| Capture / inspect network packets          | `tcpdump`                                       |
| Find what holds a port or file             | `lsof` (or `fuser`, `ss -p`)                    |
| Inspect a file or tree                     | `file` / `tree`                                 |
| Sync directories/files                     | `rsync`                                         |
| Read docs / manuals                        | `man`                                           |
| Create/extract archives                    | `tar` / `zip` / `unzip` / `xz` / `lz4` / `zstd` |
| Inspect a SQLite database                  | `sqlite3`                                       |
| Search or rewrite code by structure (AST)  | `ast-grep`                                      |
| Debug a failing syscall / namespace setup  | `strace`                                        |
| Inspect a TLS certificate or trust chain   | `openssl` (`s_client`, `x509`)                  |
| Add an apt key / verify a signature        | `gpg`                                           |
| Create a Python environment                | `python3 -m venv`                               |
| Drive a child VM's TUI or script a prompt  | `tmux`, `python3-pexpect`                       |
| Go: navigate, find references, rename      | `gopls` (`definition`, `references`, `rename`)  |
| Go: add/remove imports after a move        | `goimports`                                     |
| Wait for PR checks to finish               | `scripts/devtool.sh wait-for-checks <n> <sha>` (binds head and base; ruleset required contexts including unreported pending; retries failures with backoff) |
| Wait for a CI run to finish                | `gh run watch --compact -i 30` |

`~/go/bin` (GOBIN) is on `PATH`, so a `go install`ed tool is runnable in a later
shell.

`gh api --jq` takes a jq filter only; to use `--arg` or variables, pipe the response to `jq`.

Wait for a run with `gh run watch <id> --compact --exit-status -i 30`: `--compact` prints only the relevant
and failed steps, and a coarse `-i` cuts redraws. A bare `gh run watch` redraws the whole job graph every few
seconds — thousands of lines over a long run — which buries the outcome when the output is a background log.

## Build cache

`GOCACHE` is `/var/tmp/go-build`, set in `.agents-sandbox/env`. The home volume
(`/home/dev`) is virtiofs, where small-file metadata operations run an order of
magnitude slower than the VM's overlay root — measured (2026-11-20) ~9× on create,
~17× on stat/read, ~10× on unlink, and ~23–33× tmpfs on the same ops — and the Go build
cache is thousands of small object files (ours had grown to 27 GB). Large sequential IO
is fine (virtiofs wrote a 512 MiB file faster than the overlay root), and a cold
`go build` is CPU-bound, so a cache on `/home/dev` cost only ~5–15% more wall time in a
direct test; the wins are bounding the cache against the home volume's disk and sparing
that small-file IO.
`/var/tmp` is on the local root disk and is ephemeral, so the cache rebuilds when the VM
is recreated; Go itself only prunes entries older than five days, so the location is
what bounds it, not a size cap.

## microsandbox runtime source

The Go module cache carries the Go SDK and the prebuilt FFI library, not the Rust runtime they drive
(`crates/network/lib/engine/...`, `packages/microsandbox-types/rust/lib/...`). Read the runtime from a checkout
of the pinned tag; the tag is the module version `go.mod` pins:

```console
version="$(go list -m -f '{{.Version}}' github.com/superradcompany/microsandbox/sdk/go)"
runtime_src="$(mktemp -d "${TMPDIR:-/tmp}/microsandbox.XXXXXX")"
git clone --depth 1 --branch "$version" --filter=blob:none --sparse https://github.com/superradcompany/microsandbox.git "$runtime_src"
git -C "$runtime_src" sparse-checkout set crates/network/lib packages/microsandbox-types/rust/lib
```

The sparse set carries the network engine (secret substitution, TLS interception, the egress policy) and the shared
model crate that validates secret entries, which is what most launcher questions need. `runtime_src` is a fresh
directory each time, so a bumped pin never reuses the previous tag's checkout. A bump of the pin changes
`version` and nothing else in the recipe. The module cache holds no copy of these paths, so do not search the
filesystem for one.

## Current limitations

- No SSH keys in the VM, and no SSH client by default (`openssh-client` is not
  installed). **HTTPS remotes work** (`git fetch`, `git push`, and `gh` are
  authenticated); SSH remotes fail both for want of a client and of keys. Prefer
  `gh` for GitHub operations. Authentication comes from the project's `GH_TOKEN`
  secret: the startup hook stores it in gh's `hosts.yml` for processes that
  start without the variable, and the launcher's release lookups and the `msb`
  prebuild read `GH_TOKEN`/`GITHUB_TOKEN` from their own environment. Without
  it those lookups fall back to GitHub's anonymous 60-requests/hour limit.
- GitHub only runs `pull_request` workflows when the PR is mergeable. While a PR has merge
  conflicts, the `ci` workflows (`lint`, `test`, codecov) silently do **not** run — they are
  absent, not failed. Rebase to resolve the conflict and they trigger on the next push.
- The VM and host carry different git configs, so a host-only test failure can name a setting the
  sandbox does not have (for example `README.md: merge: mergiraf`). Do not scan the filesystem for
  the driver: inspect the sandbox with `git check-attr merge -- <paths>`, `git config
  --show-origin --list | grep -i merge`, and `git ls-files '*gitattributes*'`, and read the test
  isolation path (`testutil.GitIsolationEnvironment`); if the sandbox does not have the setting,
  report the host-side cause to the user. Likewise avoid `find /` and recursive grep under
  `/home/dev/go/pkg/mod`; a root scan takes 30–120s and rarely contains the answer.
- microsandbox injects a TLS cert into the VM for egress inspection. The launcher trusts the CA the
  sandbox publishes in the runner image's tool stages (the agent, Node, and Docker installs)
  automatically, and trusts any extra CA files listed in `build-ca-certificates`, so `build` and
  `make test-msb` work without patching a base image; the CA trust is not installed in the final image. A
  **project Dockerfile body** or `docker run` that reaches HTTPS still fails certificate verification
  and needs a derived CA-trusting base — see `docs/recipes/docker-ca-trust.md`.
- The launcher's private runtime home is `~/.local/share/agents-sandbox/msb`
  (`$XDG_DATA_HOME/agents-sandbox/msb`), or the shortened `~/.asb/msb` when the
  default path is too long for sandbox sockets and `XDG_DATA_HOME` is unset.
  microsandbox refuses a storage root that
  has a group- or other-writable ancestor, and this VM runs with `umask 002`, so
  `~/.local/share` can be group-writable and the launcher then fails with
  `catalog ancestor ... permits path substitution`. Fix with
  `chmod g-w ~/.local/share` or run under `umask 022`. The default `~/.microsandbox`
  home used by a bare `msb` is unaffected (its ancestors are not group-writable).
  See `docs/troubleshooting.md` → Microsandbox runtime.
- The VM's standalone `msb` CLI can lag the runtime the module pins (0.7.6 here against `go.mod`'s
  0.8.7), and it refuses a catalog a newer runtime wrote: a bare `msb sandbox list` fails with
  `database schema is newer than this msb binary or has an unknown migration prefix`, against the
  default home and the `/opt/asb-reuse` suite roots alike. The suites are unaffected — they drive the
  built launcher, which links the pinned SDK — and so is the launcher's own home, which it opens
  through the SDK rather than the CLI. The launcher's commands are no substitute for reading those
  other catalogs, though: they resolve the private home (`~/.local/share/agents-sandbox/msb`, or
  `~/.asb/msb` when shortened), so
  `agents-sandbox sandbox list` reports the launcher's sandboxes, not the ones under `~/.microsandbox`
  or a suite root. The CLI does select a catalog, through `MSB_HOME` (not `XDG_DATA_HOME`):
  `MSB_HOME=<root>/smoke/data/agents-sandbox/msb msb sandbox list` reads a suite root's runtime home.
  Selecting it does not cure the refusal — a catalog written by 0.8.7 still fails an older CLI — so
  inspecting one needs the runtime the module pins, installed the way
  `.github/workflows/msb-suite.yml` does (the pinned installer, verified against its SHA-256), or a dev
  VM recreated once the image's `msb` moves forward.
- **`make docs-serve` cannot install Jekyll in this VM.** The image's Ruby lacks the
  development headers, so `bundle install` fails on the native gems (`eventmachine`,
  `http_parser.rb`). Build the site in a container instead — see
  [Building the docs site](#building-the-docs-site).
- **Sweep mutants in this VM only through `make mutation`, and only a small scope.** Its
  `MEMORY_CAP`/`WORKERS` defaults keep the sweep inside the VM's memory (three workers here), but
  a whole package takes hours; a bare `go run gomutants` uses one worker per vCPU and OOMs the VM,
  which has no swap. For a package-sized sweep use the host or the advisory `mutation` CI job's
  sticky PR comment. See `specs/ci/mutation-testing.md`.

## Building the docs site

`make docs-serve` fails in this VM (see the limitation above). Build into a throwaway
directory with the official Ruby image. Generate the diagram SVGs first: the build resolves
`{% link diagrams/*.svg %}` against them. Chain the two with `&&`: a failed render after an
earlier successful one leaves the old SVGs in place, and an unchained build would copy them.

```sh
mkdir -p /tmp/agents-sandbox-docs
make docs-diagrams && docker run --rm \
  -v "$PWD/docs":/src:ro \
  -v /tmp/agents-sandbox-docs:/out \
  -v /etc/ssl/certs/ca-certificates.crt:/etc/ssl/certs/ca-certificates.crt:ro \
  -e SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt \
  -w /build ruby:4.0 bash -c '
    apt-get update -qq && apt-get install -y -qq libssl-dev zlib1g-dev libyaml-dev >/dev/null
    cp -a /src/. /build/
    cd /build
    bundle config set --local path vendor/bundle
    gem install bundler --no-document
    bundle install
    bundle exec jekyll build -d /out/_site'
```

Two details carry the command: the mounted CA bundle lets the container verify rubygems.org
through microsandbox's TLS interception, and copying the source to `/build` keeps Bundler's
`chmod` off the read-only bind mount, where it fails with `Read-only file system`. The build
needs the network to fetch the remote theme.

The output is not directly browsable: `docs/_config.yml` sets `baseurl: /agents-sandbox`, so
the page assets and links resolve only under that prefix (the site root's own pages carry other
prefixes and 404 under it). The VM has no browser and no screen, and microsandbox does not forward
the port to the host, so serve `_site` under the prefix and fetch it from inside the VM. Lay the
tree out as `/agents-sandbox/` and serve it from the parent directory:

```sh
mkdir -p /tmp/agents-sandbox-docs/serve
rm -rf /tmp/agents-sandbox-docs/serve/agents-sandbox
cp -a /tmp/agents-sandbox-docs/_site /tmp/agents-sandbox-docs/serve/agents-sandbox
cd /tmp/agents-sandbox-docs/serve
python3 -m http.server 8000 --bind 127.0.0.1
```

Removing the destination first keeps a repeat inspection on the current build: `cp -a` into an
existing directory copies the source *inside* it, so a second run would leave the new pages at
`agents-sandbox/_site/` and keep serving the previous build from `agents-sandbox/`.

Start that server in a second shell (or background it) and fetch
`http://localhost:8000/agents-sandbox/`. To inspect a page as text, run `w3m` from a container in
the dev VM joined to its network namespace, so it reaches the server on `localhost`; `w3m` is not
installed in the dev image:

```sh
docker run --rm --network host \
  -v /etc/ssl/certs/ca-certificates.crt:/etc/ssl/certs/ca-certificates.crt:ro \
  -e SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt \
  debian:bookworm-slim sh -c '
    apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends w3m >/dev/null
    w3m -dump -cols 100 http://localhost:8000/agents-sandbox/'
```

For a whole-site check, `curl` alone catches what a browser would: a page missing from the
`/agents-sandbox/` tree, a link that escapes the baseurl, or an asset that 404s. The crawl below
walks every page it reaches, following links from page to page until the queue is empty, and failed
on none of the 48 targets the built site links to:

```sh
python3 - <<'EOF'
import re, urllib.request, urllib.parse
base = "http://localhost:8000"
root = base + "/agents-sandbox/"
seen, bad = set(), []
queue = [root]
while queue:
    url = queue.pop()
    try:
        html = urllib.request.urlopen(url, timeout=5).read().decode("utf-8", "replace")
    except Exception as error:
        bad.append((url, str(error)))
        continue
    for href in re.findall(r'(?:href|src)="([^"]+)"', html):
        if href.startswith(("http", "mailto:", "#", "data:", "javascript:")):
            continue
        full = urllib.parse.urljoin(url, href.split("#")[0])
        if not full.startswith(base + "/agents-sandbox"):
            bad.append((url, "outside baseurl: " + href))
        elif full in seen:
            continue
        seen.add(full)
        try:
            urllib.request.urlopen(full, timeout=5)
        except Exception as error:
            bad.append((full, str(error)))
            continue
        if full.endswith("/") or full.endswith(".html"):
            queue.append(full)
print(f"{len(seen)} targets, {len(bad)} bad")
for entry in bad:
    print("BAD", entry)
EOF
```

The page test matters as much as the walk: `just-the-docs` writes pages as both `/section/` and
`/section/page.html`, so a crawl that only re-walks directory URLs never sees the assets of a page
reached through its `.html` path, and a broken image there reports 0 bad.

To look at it in a real browser instead, copy the tree to the host through the `/workspace` bind
mount. The host needs the same `/agents-sandbox/` layout the in-VM server uses, so copy the site
into a `docs-site-preview/agents-sandbox` child. Git does not ignore that directory; delete the
child when you are done. Replace only the child: removing the whole `docs-site-preview` deletes the
running server's working directory, and it cannot serve the rebuilt preview until restarted. On a
fresh checkout the parent does not exist yet, so create it before the copy.

```sh
mkdir -p /workspace/docs-site-preview
rm -rf /workspace/docs-site-preview/agents-sandbox
cp -a /tmp/agents-sandbox-docs/serve/agents-sandbox/. /workspace/docs-site-preview/agents-sandbox/
```

On the host, run the equivalent of the in-VM server from the checkout root, so the server's working
directory is `docs-site-preview`:

```sh
cd docs-site-preview
python3 -m http.server 8000 --bind 127.0.0.1
```

That working directory is what places the site at `http://localhost:8000/agents-sandbox/`. A server
rooted at the checkout or at the `docs-site-preview/agents-sandbox` child answers 404 on
`/agents-sandbox/` (the child serves the site at `/`), and `file://` cannot resolve the baseurl at
all.

Stop any server you started with `pkill -f 'http.server 8000'`.

## Operator preamble version

The dev image ships the operator-helper CLI. The Operator plugin of each harness injects one of two Operator
preambles; v2.1 differs from v2.0 only in its Project Index wording, which maps project content rather than only
code. The Claude Code and Codex plugins call `operator-helper preamble`, so the version pinned by
`ARG OPERATOR_HELPER_VERSION` decides for them. The opencode, opencode-v2, and pi plugins render the preamble
in-process from the `@aerovato/operator-core` they bundle, so the plugin version decides. The repo does not pin
it: it comes from the harness config on the home volume (typically `@latest`) and the copy the harness has
cached there. `@aerovato/operator-opencode-v2` 2.5.0 carries the same rules as the CLI. 2.3.0 ignores
`settings.json` and chooses between v1.1 and v2.0: `OPERATOR_PREAMBLE_BETA=1` forces v2.0, otherwise the
machine-id hash puts 20% on v2.0 and the rest, or a missing id, on v1.1. The opencode and pi plugins are
unchecked. The rules, as checked against CLI 1.14.1 and
opencode-v2 2.5.0 (recheck them when either moves):

- A `settings.json` in `~/.operator` with `{"preamble":{"beta":true}}` selects v2.1. No setting selects v2.0.
- Otherwise a SHA-256 of `/etc/machine-id` puts 20% of machines on v2.1. A missing, malformed, or all-zero id
  selects v2.0.

`default-jre` pulls `systemd` into the dev image, and the `systemd` package's install writes `/etc/machine-id`
when the image is built, so every dev VM from one build shares the id. Under the rules above, and unless
`settings.json` selects v2.1, those VMs therefore share their rollout version, and a `system` stage that re-runs
(not served from the layer cache) draws a new id that can switch it. A package change that stops pulling in
`systemd` removes the id and moves them to v2.0. microsandbox does not create the id at boot, so an image
without one, such as the `debian:forky-slim` base, has no id either. A harness on an older plugin, such as
opencode-v2 2.3.0, applies its own rules to the same id.

The dev VM does not seed `settings.json`, and a missing file is normal: `operator-helper memory check` neither
creates nor reports it. The file is user state on the home volume, the two versions differ in one passage, and a
seeding path would have to track a schema that operator-helper owns. To pin v2.1 in a VM, write the snippet
above to `settings.json` in `~/.operator`. operator-helper rewrites a parseable file without unknown keys and
wrongly typed values, so `"beta": "true"` (a string) is dropped and the rollout applies. It leaves an
unparseable file untouched, uses the default settings, adds a warning to every session's preamble, and reports
`Settings: Error` in `operator-helper memory check`.

## Skill shadowing

Skills under `~/.config/opencode/skills/` shadow a repo `.agents/skills/` skill of the same name. Seeding
them is the `provision-host-config` drop-in's job, and that is opt-in and off by default -
`.agents-sandbox/config.yaml` does not enable it - so a copy there is a leftover from an earlier opt-in
run, not something a current run keeps in sync. A leftover outlives a repo change: this VM carried a stale
19-line `handle-pr-feedback` that replaced the repo's 176-line version - its churn protocol, `--watch` rule,
and `implementer-senior` dispatch - for a whole PR session. A loaded repo skill that looks short, or lacks a
section the repo file has, is worth comparing with `.agents/skills/<name>/SKILL.md`; the durable fix is
deleting the host copy, and the VM's copy can be removed directly.

## Running the msb suites in this VM

The dev VM is provisioned with `nested-virt: true`, and the launcher opens `/dev/kvm` to the sandbox
user at boot, so the suites run in-sandbox on a host with nested virtualization. The standing
`/opt/asb-reuse` root is created by the startup hook. The image also carries `tmux` and
`python3-pexpect`, so an agent can drive a child sandbox's TUI interactively — the release surface
sweep's `tmux -L <journey>` pattern — rather than only through the test driver's Go pty.

Run the same targets here as on a host: `make test-msb`, `make test-msb-startup`,
`make test-msb-journeys`. Narrow a suite to one test with `TEST='^TestName$'` on `make test-msb`,
`make test-msb-startup`, or `make test-msb-sdk`; the target still sets the reuse root, disk budget, and run
lock:

```sh
make test-msb-sdk TEST='^TestName$'
```

A direct `go test -tags msb` run sets the same variables the target does and bypasses the run lock, so do not
start one while another msb suite holds it:

```sh
AGENTS_SANDBOX_MSB_TEST_HOME=/opt/asb-reuse/msb \
AGENTS_SANDBOX_SMOKE_ROOT=/opt/asb-reuse/smoke \
AGENTS_SANDBOX_MSB_DISK_BUDGET=30G \
  go test -tags msb -count=1 -timeout 60m -run '^TestName$' ./internal/sandbox/msb/...
```

Swap the package for `./test/msb/startup/...` to target the startup suite. The SDK tests reuse and converge the
runtime at `$AGENTS_SANDBOX_MSB_TEST_HOME/bin/msb` (the home must end in `msb`); it is not on `PATH` and is not
found by searching `/tmp`. The startup suite reuses `AGENTS_SANDBOX_SMOKE_ROOT` and caps that root with
`AGENTS_SANDBOX_MSB_DISK_BUDGET`. The nested tuning is not in the targets; it comes from
`AGENTS_SANDBOX_MSB_*` in this VM's `.agents-sandbox/env` — a per-VM vCPU cap, the readiness/quit
timeout factor, and the parallel count sized to the VM's memory. The repo's tracked env ships
`AGENTS_SANDBOX_MSB_PARALLEL=2` for its 8 GiB config default; on a 16 GiB VM raise it to 6. That pin sets the
cap: it is not a promise of that many harnesses, because each is still admitted by the suite's memory gate, which
can grant fewer when the VM's available memory is short. The gate grants a slot only while the available memory
fits another smoke VM's 1.5 GiB working set after the 2 GiB host reserve and one working set for each slot
already held, so six slots need 11,264 MiB available, and it keeps a held VM's full working set reserved even
while the sample shows only its current use. 12 GiB VMs can admit fewer than 6. The measured rationale for these
numbers lives in the env comment. The launcher bakes these values into a VM when it is created, and it reads them
from the bare root's project config: `/workspace/.agents-sandbox/env`, which this layout symlinks to the `config`
worktree's copy — not from the worktree you launch in. Put the values in that file first, then recreate
the VM (or let the launcher replace it); end any other attached client first, since the launcher then
prompts and its default keeps the current VM with its old tuning. A dev VM started before this change,
or recreated while that file lacks the values, keeps host defaults and can oversubscribe its few vCPUs.
Nested guests are slower than host KVM. The resource-bound make targets (`test-msb*`, `test-msb-journeys`,
`mutation`, `test-integration`) take a shared per-checkout lock (`specs/testing/run-lock.md`), so a host run
and an in-sandbox run of one checkout cannot contend; a direct `go test -tags msb` (or `-tags integration`)
run is not locked. A held lock fails fast with `Error 75`, naming the owner.

## Reused journey cache on a KVM host

If a journey fails before attaching with `volume setup failed: create prefill sandbox` and a Docker Hub
`Not authorized` error naming the locally built project image, the reused suite root is stale — and the
launcher now repairs it itself. The reused journey/smoke root (`AGENTS_SANDBOX_SMOKE_ROOT`) is the launcher's
private home, reached through `XDG_DATA_HOME=<root>/data` (`<root>/data/agents-sandbox/msb`), so the first
`run`/`shell` preflight re-loads the stale runner images once — the multi-GB reload — and records the runtime
that did it, after which the check is a cheap no-op. Let a stale root self-heal rather than reaching for a
fresh one, and keep the failing root for diagnosis instead of deleting another session's shared cache.

The SDK v0.8 migration (`07c2cd1b`/`f00c5e11`, 2026-11-27) is the common cause: an image cached by the v0.7
runtime has no `pull_auth` field in its cached manifest, so v0.8's create path treats the local reference as
remote and pulls it — normalizing the ref to `docker.io/library/<slug>` — where the locally built image does
not exist. `EnsureLoaded` still reports the cache current and skips the load, so the prefill sandbox's
`CreateSandbox` is the first thing to pull and fail. See `specs/runner-image/image-cache-refresh.md`. The
pre-v0.8 `/opt/asb-reuse` is only half-usable: agents whose content changed since reload (a new docker image
→ a fresh load) run, older ones fail.

A fresh `MSB_REUSE_ROOT` therefore remains the workaround only for (a) a pre-fix binary, or (b) the
SDK-direct `AGENTS_SANDBOX_MSB_TEST_HOME` home the `internal/sandbox/msb` `msb`-tagged tests use, whose
runtime is converged on the SDK pin by `msbtest/runtime.EnsureIsolatedRuntime` but whose image cache never
enters the launcher preflight and so is never refreshed. `build` alone does not refresh (it is
not in the preflight's predicate), so a root used only for `asb build` is repaired at the next `run`/`shell`.
