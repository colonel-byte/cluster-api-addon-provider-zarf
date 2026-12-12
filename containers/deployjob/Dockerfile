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
FROM cgr.dev/chainguard/wolfi-base:latest@sha256:bfabb3bc945076de490603cd5bd0592c5cc1ae32b5f98450816754a08bd0ab3b

ARG TARGETPLATFORM

# Provide the stock zarf CLI on PATH so Zarf's actionCmdMutation (which rewrites "./zarf "
# to "zarf " when ActionsUseSystemZarf is true) resolves without embedding Zarf's CLI tree.
# This tag must track go.mod's github.com/zarf-dev/zarf version - the vendored SDK and this
# CLI share state and package formats; renovate.json5's zarf group bumps both in one PR.
COPY --from=ghcr.io/zarf-dev/zarf/agent:v1.1.0@sha256:b993003e6a4d2958cd4bad27150e8af0e1f1f9eb91aefdaac734ff93a611f105 /zarf /usr/local/bin/zarf

# Renamed to /manager to match the controller image's entrypoint layout.
COPY ${TARGETPLATFORM}/cluster-api-addon-provider-zarf /manager

USER 65532:65532

ENTRYPOINT ["/manager"]
