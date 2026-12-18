# Copyright 2026 colonel-byte
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# syntax=docker/dockerfile:1
FROM cgr.dev/chainguard/wolfi-base:latest@sha256:a3d83c66a74e1b56efd55040a69a92e1f7b6d23176636e404379be291b7902f2

ARG TARGETPLATFORM

# Provide the stock zarf CLI on PATH so Zarf's actionCmdMutation (which rewrites "./zarf "
# to "zarf " when ActionsUseSystemZarf is true) resolves without embedding Zarf's CLI tree.
# This tag must track go.mod's github.com/zarf-dev/zarf version - the vendored SDK and this
# CLI share state and package formats; renovate.json5's zarf group bumps both in one PR.
COPY --from=ghcr.io/zarf-dev/zarf/agent:v1.1.1@sha256:2c680d2675f3a4677111d5d381578b78d878609f4ba8ef4942691e3152b56dd2 /zarf /usr/local/bin/zarf

# Renamed to /manager to match the controller image's entrypoint layout.
COPY ${TARGETPLATFORM}/cluster-api-addon-provider-zarf /manager

USER 65532:65532

ENTRYPOINT ["/manager"]
