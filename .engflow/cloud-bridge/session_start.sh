#!/usr/bin/env bash
# Claude Code SessionStart hook of the EngFlow Cloud Bridge. It runs only in
# cloud sessions, and changes only the VM, not the repo. See README.md.
set -euo pipefail
[[ "${CLAUDE_CODE_REMOTE:-}" == "true" ]] || exit 0

cluster="regolith.cluster.engflow.com"
ef_version="v0.4.0"
here="$(cd "$(dirname "$0")" && pwd)"
state=/tmp/engflow-cloud-bridge
mkdir -p "$state" "$HOME/.local/bin"
chmod 700 "$state"
log="$state/session_start.log"
export PATH="$HOME/.local/bin:$PATH"
[[ -n "${CLAUDE_ENV_FILE:-}" ]] && echo "export PATH=\"$HOME/.local/bin:\$PATH\"" >> "$CLAUDE_ENV_FILE"

# The cloud VM image has no Bazel. npm is on the package manager allowlist.
if ! command -v bazel > /dev/null; then
  npm install --global --silent --prefix "$HOME/.local" @bazel/bazelisk >> "$log" 2>&1
fi

if ! command -v ef > /dev/null; then
  case "$(uname -m)" in aarch64 | arm64) arch=arm64 ;; *) arch=amd64 ;; esac
  if curl --fail --silent --show-error --location --output "$HOME/.local/bin/ef" \
    "https://storage.googleapis.com/engflow-release-public/ef/$ef_version/linux-$arch/ef" >> "$log" 2>&1; then
    chmod +x "$HOME/.local/bin/ef"
  else
    echo "EngFlow Cloud Bridge: could not download ef. Add storage.googleapis.com to the allowed domains. See $log."
  fi
fi

# -store=file keeps the token in ~/.config/engflow_auth. The keyring can hang
# on a VM without a desktop session.
if [[ -n "${ENGFLOW_JWT:-}" ]]; then
  printf '%s' "$ENGFLOW_JWT" | ef import -jwt -store=file -server="grpcs://$cluster" >> "$log" 2>&1 \
    || echo "EngFlow Cloud Bridge: ef could not import ENGFLOW_JWT. See $log."
fi

# Cloud sessions can start at an older commit of the branch. This hook and
# .mcp.json then come from that commit.
repo="$(cd "$here/../.." && pwd)"
if GIT_TERMINAL_PROMPT=0 timeout 20 git -C "$repo" fetch --quiet >> "$log" 2>&1; then
  behind="$(git -C "$repo" rev-list --count HEAD..@{upstream} 2> /dev/null || echo 0)"
  if (( behind > 0 )); then
    cat << EOF
EngFlow Cloud Bridge: this branch is $behind commit(s) behind its upstream. Run
'git pull', then '$here/session_start.sh' with CLAUDE_CODE_REMOTE=true. If
.mcp.json changed, reconnect the engflow MCP server or start a new session.
EOF
  fi
fi

for line in "try-import $here/bazelrc" "common --config=engflow_cloud"; do
  grep --quiet --fixed-strings --line-regexp "$line" "$HOME/.bazelrc" 2> /dev/null \
    || echo "$line" >> "$HOME/.bazelrc"
done

echo "EngFlow Cloud Bridge: Bazel uses $cluster. Run 'bazel --nohome_rc ...' to build without it."
if [[ ! -s "${XDG_CONFIG_HOME:-$HOME/.config}/engflow_auth/tokens/$cluster" ]]; then
  cat << EOF
EngFlow Cloud Bridge: there are no credentials for $cluster. Before you run
Bazel, run 'ef login -store=file https://$cluster' in the background, show the
user the URL that it prints, and wait until it exits. The URL expires after 5
minutes.
EOF
fi
if [[ -z "${ENGFLOW_JWT:-}" ]]; then
  cat << EOF
EngFlow Cloud Bridge: ENGFLOW_JWT is not set. If the engflow MCP tools are
missing (401), tell the user to add a network secret for $cluster to the cloud
environment: header 'Authorization', prefix 'Bearer ', and a token from
https://$cluster/gettingstarted. Then start a new session. 'ef login' gives
credentials to Bazel only.
EOF
fi
