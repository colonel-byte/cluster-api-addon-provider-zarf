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

# The deploy-Job image goreleaser's dockers_v2 block builds for --deploy-image. Unlike the
# controller image (which stays shell-less on chainguard/static), deploy Jobs run on
# wolfi-base with the stock zarf binary on PATH so packages with cmd actions - including
# upstream's init package and ./zarf invocations - work out of the box.
#
# Both digests are pinned, and Renovate owns moving them.
FROM cgr.dev/chainguard/wolfi-base:latest@sha256:f451ed0bb366a673c00f8c785c525714aee443096c7e2376b7b98aa0b74c88d7

ARG TARGETPLATFORM

# Provide the stock zarf CLI on PATH so Zarf's actionCmdMutation (which rewrites "./zarf "
# to "zarf " when ActionsUseSystemZarf is true) resolves without embedding Zarf's CLI tree.
# This tag must track go.mod's github.com/zarf-dev/zarf version - the vendored SDK and this
# CLI share state and package formats; renovate.json5's zarf group bumps both in one PR.
COPY --from=ghcr.io/zarf-dev/zarf/agent:v1.0.1@sha256:81b6e798133e7ac055b2755baed93b45dfb8a38dfc075ca5a88d0501c3d701e0 /zarf /usr/local/bin/zarf

# Renamed to /manager to match the controller image's entrypoint layout.
COPY ${TARGETPLATFORM}/cluster-api-addon-provider-zarf /manager

USER 65532:65532

ENTRYPOINT ["/manager"]
