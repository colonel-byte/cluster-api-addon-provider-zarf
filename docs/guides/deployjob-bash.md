# Deploying packages whose actions need bash

Why the release ships a second deploy-Job image, `cluster-api-addon-provider-zarf-deployjob-bash`, and when to point a proxy at it.

## The problem

Every deploy runs in a Job pod, and the default pod image - `ghcr.io/colonel-byte/cluster-api-addon-provider-zarf-deployjob`, set by the manager's `--deploy-image` flag - is built on `wolfi-base`: it carries the stock `zarf` binary and a busybox `sh`, and nothing more. That is enough for Zarf's default action shell, which is `sh` on Linux.

It is not enough for a package that hard-codes bash. A component action that sets `shell.linux: bash`, or whose `cmd` invokes `bash` directly, fails on the default image the moment the action runs:

```
exec: "bash": executable file not found in $PATH
```

The failure surfaces as the action failing inside the deploy Job's log, not as anything wrong with the package or the cluster - and since the package's actions are upstream's choice, not yours, rebuilding the package to use `sh` is usually not an option.

## The fix

The release builds a second deploy-Job image for exactly this case: same `zarf` binary, same entrypoint, but based on `cgr.dev/chainguard/bash` so `bash` is on `PATH`. It ships inside every component of the air-gapped Zarf package, so it is already staged in your internal registry alongside the default image.

Point the proxy at it with `spec.deployJob.image`:

<!-- x-release-please-start-version -->
```yaml
spec:
  deployJob:
    image: registry.internal/colonel-byte/cluster-api-addon-provider-zarf-deployjob-bash:0.10.0
```
<!-- x-release-please-end-version -->

The tag must match the controller's own version - both images are built from the same binary per release. Rather than pinning it by hand, write the literal `{{ .Meta.version }}` and the controller expands it to its own version when it stamps the Job, so the proxy tracks the operator across upgrades with no edit:

```yaml
spec:
  deployJob:
    image: registry.internal/colonel-byte/cluster-api-addon-provider-zarf-deployjob-bash:{{ .Meta.version }}
```

Only the proxies whose packages need bash should carry this; the default image stays the default for the same reason the controller image carries no shell at all: a smaller surface inside the Job's blast radius.

To switch the whole fleet instead of one proxy, set the manager's `--deploy-image` flag to the bash image - but prefer the per-proxy field, which keeps the wider shell scoped to the packages that asked for it.
