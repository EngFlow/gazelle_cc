# EngFlow Cloud Bridge

These files let Bazel in a Claude Code cloud session use the EngFlow cluster
`regolith.cluster.engflow.com`. The cluster fetches dependencies, caches results, runs actions,
and keeps build results. Claude can read those results with the cluster's MCP
tools.

They change nothing for Bazel on other machines. The hook runs only in cloud
sessions, and Bazel reads the flags only after the hook turns them on.

## Why

A cloud session can download archives only from the GitHub repos that are
attached to it. Other GitHub archive downloads get `403 Forbidden`, and the
network settings do not change this. Most Bazel repos fetch rules from GitHub.
Bazel's own implicit `platforms` dependency comes from GitHub too. Thus, Bazel
cannot fetch dependencies in a cloud session. With the bridge, the cluster
downloads the archives, and Bazel reads them from the cluster.

## Files

| File | Purpose |
|---|---|
| `bazelrc` | The Bazel flags, with a comment for each flag. It defines the `engflow_cloud` config. |
| `session_start.sh` | The Claude Code SessionStart hook. It prepares the cloud VM (see below). |
| `forwarder.py` | Optional. Keeps TLS end to end between Bazel and the cluster (see Network path). |

The bridge also adds two entries outside this directory:

- `.claude/settings.json`: the SessionStart hook, and `engflow` in
  `enabledMcpjsonServers`, so that the session does not ask to approve the
  server.
- `.mcp.json`: the `engflow` MCP server at `https://regolith.cluster.engflow.com/mcp`, with
  `Authorization: Bearer ${ENGFLOW_JWT:-}`. A network secret replaces this
  header (see Authentication).

## What the hook does

In a cloud session only, `session_start.sh` does these steps:

1. If Bazel is missing, it installs Bazelisk with npm. The cloud VM image has
   no Bazel.
2. It downloads `ef` (the EngFlow CLI) to `~/.local/bin`.
3. If `ENGFLOW_JWT` is set, it stores the token with `ef import`.
4. It adds `try-import` for `bazelrc` and `common --config=engflow_cloud` to
   `~/.bazelrc`.
5. It runs `git fetch` and tells Claude if the branch is behind its upstream
   (see Known issues).

You can run the hook again at any time with
`CLAUDE_CODE_REMOTE=true .engflow/cloud-bridge/session_start.sh`.

To build without the bridge, run `bazel --nohome_rc ...`.

## Authentication

Bazel and the MCP server get their credentials in different ways.

**Bazel** gets its credentials from `ef` (`--credential_helper=regolith.cluster.engflow.com=ef`).
`ef` reads a token from `~/.config/engflow_auth`. There are two ways to put a
token there:

- **`ef login` (no secret in the environment):** if there is no token, the
  hook tells Claude to run `ef login -store=file https://regolith.cluster.engflow.com`. Claude
  shows you a URL. Open it in your browser and log in to the cluster. The
  token is in the VM only, and a new session needs a new login.
- **`ENGFLOW_JWT`:** set this environment variable in the cloud environment
  to a token from the cluster's Getting Started page. Use a short-lived token.
  All users of the cloud environment can read it.

A network secret does not work for Bazel. For a host with a network secret,
the session proxy changes connections to HTTP/1.1, and Bazel's gRPC client
needs HTTP/2.

**The MCP server** uses one of these:

- **A network secret (recommended):** in the cloud environment, add a network
  secret for `regolith.cluster.engflow.com` with header `Authorization`, prefix `Bearer `, and a
  token from the cluster's Getting Started page. The session proxy adds the
  header to each MCP request, and replaces the header from `.mcp.json`. The
  token is not in the VM.
- **`ENGFLOW_JWT`:** Claude Code expands `${ENGFLOW_JWT}` in `.mcp.json` when
  the session starts.

`ef login` does not help MCP: in cloud sessions, Claude Code does not run a
`headersHelper` from the repo's `.mcp.json`, so it cannot read the token that
`ef` stored. Without a secret or `ENGFLOW_JWT`, the MCP server fails with
`401` and its tools are missing. EngFlow plans OAuth support for its MCP
server, which will remove this requirement.

## Network path to the cluster

Bazel's gRPC client (remote cache, remote downloader, remote execution, build
events) ignores `HTTPS_PROXY`, so it connects to the cluster directly. In a
cloud session, Anthropic's egress gateway receives direct connections. It
lets a connection through only if the host is in the allowed domains, so
`regolith.cluster.engflow.com` must be there.

The gateway ends the TLS connection and opens a new one to the cluster. Bazel
accepts the gateway's certificate. Thus:

- Anthropic's gateway can read the requests, including the token.
- mTLS client certificates do not work on this path. Use a token, or the
  forwarder.

To keep TLS end to end, Bazel can connect through the session proxy with
`forwarder.py`. It listens on a unix socket and tunnels each connection to
`regolith.cluster.engflow.com:443` with HTTP CONNECT. It copies bytes and does not read them. To
use it:

1. In `session_start.sh`, before the `~/.bazelrc` lines, start it:

   ```bash
   nohup python3 -I "$here/forwarder.py" "$state/regolith.cluster.engflow.com.sock" "regolith.cluster.engflow.com:443" \
     >> "$state/forwarder.log" 2>&1 < /dev/null &
   ```

2. In `bazelrc`, add these lines:

   ```text
   common:engflow_cloud --remote_proxy=unix:/tmp/engflow-cloud-bridge/regolith.cluster.engflow.com.sock
   common:engflow_cloud --bes_proxy=unix:/tmp/engflow-cloud-bridge/regolith.cluster.engflow.com.sock
   ```

With the forwarder, Bazel can also use an mTLS client certificate. Add
`--tls_client_certificate=<file>` and `--tls_client_key=<file>` to the
`engflow_cloud` config, and put the files in the VM. All users of the cloud
environment can read them.

The forwarder does not work if `regolith.cluster.engflow.com` has a network secret. For a host
with a network secret, the session proxy changes connections to HTTP/1.1, and
Bazel's gRPC client needs HTTP/2. Remove the secret, and give the MCP server
its token with `ENGFLOW_JWT`. The MCP client cannot send a
client certificate, so on a cluster that requires mTLS for all requests, the
MCP tools do not work.

Downloads from `bcr.bazel.build`, `releases.bazel.build`, and the MCP server
use `HTTPS_PROXY`, as usual.

## Cloud environment settings

At `claude.ai/code`, edit the environment:

- Network access: **Limited**, with **Allow package managers** on, and these
  allowed domains:
  - `regolith.cluster.engflow.com`: the cluster.
  - `releases.bazel.build`: Bazelisk downloads Bazel from it.
  - `bcr.bazel.build`: the Bazel Central Registry.
  - `storage.googleapis.com`: the hook downloads `ef` from it.
- Network secret for `regolith.cluster.engflow.com`, for the MCP server (see Authentication).
- Environment variable `ENGFLOW_JWT`: optional (see Authentication).

## Known issues

- Cloud sessions can start at an older commit of the branch, also new
  sessions. The hook then warns that the branch is behind. Run `git pull`,
  then run the hook again. Claude Code reads `.mcp.json` before the hook
  runs, so if `.mcp.json` changed, reconnect the `engflow` server with `/mcp`
  or start a new session.
- The remote execution image must match the CPU type of the pool's workers.
  A mismatch gives `Exec format error`.
- A repository rule that runs `curl`, `wget`, or a script to download a
  GitHub archive still gets `403`, because it does not use Bazel's
  downloader. Use `http_archive`, or change the rule to use `rctx.download`
  or `rctx.download_and_extract`. If you cannot change the rule, vendor the
  repo with `bazel vendor --vendor_dir=<dir> --repo=@<name>`, commit `<dir>`,
  and add it to `.bazelignore`. `git_repository` and build actions that
  download files work.
- Private downloads, such as images from ECR, fail with `401` or `403`,
  because the cluster has no credentials for them. Uncomment one of
  the two lines in `bazelrc`:
  - `--experimental_remote_downloader_propagate_credentials` (recommended):
    Bazel sends the credentials that it has for the URL (credential helper,
    `.netrc`, or the rule's `auth`) with the download request, and the
    cluster uses them to download the file. Know these limits:
    - Do not put credentials in the URL, for example
      `https://user:token@registry.example.com/v2/...` or
      `https://registry.example.com/blob?token=...`. The cluster stores the
      URL with the download, so it also stores the credentials in it.
      Credentials from a credential helper, `.netrc`, or `auth` go only with
      the download request.
    - Anthropic's egress gateway can read them (see Network path).
  - `--experimental_remote_downloader_local_fallback`: the VM downloads the
    file when the cluster fails. The host must be in the allowed domains, and
    the cluster does not cache the file.
- Logs are in `/tmp/engflow-cloud-bridge/`.

## Remove the bridge

Delete `.engflow/cloud-bridge/`, the hook and the `engflow` entry in
`.claude/settings.json`, and the `engflow` server in `.mcp.json`.
