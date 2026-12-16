#!/usr/bin/env bash

# Copyright 2024 EngFlow Inc. All rights reserved.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#    http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# login.sh configures the build environment to authenticate with a
# remote execution service. It should be run in CI before any bazel command.

set -o nounset -o pipefail -o errexit
[[ "${SCRIPT_DEBUG:-"off"}" == "on" ]] && set -o xtrace

if [[ -z "${CLUSTER_HOST:-}" ]]; then
  echo "CLUSTER_HOST not set"
  exit 1
fi
if [[ -z "${ARCH:-}" ]]; then
  case "$(uname -m)" in
  aarch64|arm64)
    export ARCH=arm64
    ;;
  x86_64)
    export ARCH=amd64
    ;;
  *)
    echo >&2 "ARCH not set, and 'uname -m' returned unknown value $(uname -m)"
    exit 1
  esac
fi
if [[ -z "${OS:-}" ]]; then
  case "$(uname)" in
  Darwin)
    export OS=darwin
    ;;
  Linux)
    export OS=linux
    ;;
  MSYS*)
    export OS=windows
    ;;
  *)
    echo >&2 "OS not set, and 'uname' returned unknown value $(uname)"
    exit 1
  esac
elif [[ "$OS" == Windows_NT ]]; then
  # Windows sets OS=Windows_NT in the system environment.
  export OS=windows
fi

# Download ef to authenticate. It has superseded engflow_auth, and we want to
# use its OIDC functionality.
readonly EF_VERSION=v0.5.0
readonly TOOLS_DIR="$(pwd)/_tools"
if [[ $OS == windows ]]; then
  readonly EXE=.exe
  # On Windows, ensure ef has an .exe extension. Use an absolute
  # Windows path with forward slashes (C:/a/b), NOT a cygwin path (/c/a/b),
  # and NOT backslashes (C:\a\b). Bazel only accepts the first form.
  readonly EF_PATH="$(cygpath --mixed "${TOOLS_DIR}/ef.exe")"
else
  readonly EXE=
  readonly EF_PATH="$TOOLS_DIR/ef"
fi
readonly EF_URL="https://storage.googleapis.com/engflow-release-public/ef/$EF_VERSION/$OS-$ARCH/ef$EXE"
mkdir -p "${TOOLS_DIR}"
HTTP_STATUS=$(curl --location --write-out "%{http_code}" --output "${EF_PATH}" "${EF_URL}")
if [[ "${HTTP_STATUS}" != 200 ]]; then
  echo "curl failed with status ${HTTP_STATUS}:" >&2
  cat "${EF_PATH}" >&2
  exit 1
fi
chmod +x "${EF_PATH}"

# Configure ef to authenticate with oidc.
cat >.ef.toml <<EOF
[default]
server = "grpcs://$CLUSTER_HOST"
oidc_provider = "github"
EOF

# Configure Bazel to use ef as a credential helper.
cat >.bazelrc.user <<EOF
common --credential_helper=${CLUSTER_HOST}=${EF_PATH}
EOF
