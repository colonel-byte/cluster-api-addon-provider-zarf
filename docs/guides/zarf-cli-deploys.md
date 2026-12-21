# Deploying with the stock zarf CLI

How to make a proxy's deploy Jobs run the stock `zarf` binary from an upstream image instead of this project's built-in deploy subcommand, and what you give up by doing so. If the default deploy path works for you, you do not need this page - the built-in subcommand is the default for a reason, and everything here is opt-in.

## When to reach for it

The controller's own image embeds the Zarf SDK, so every deploy normally runs at the SDK version this project vendors. `spec.deployJob.zarf` decouples the two: the Job drives whatever `zarf` binary the pod image carries, so the deploying Zarf version becomes an operator choice per proxy. That matters when:

- **A package needs a different Zarf version than the vendored SDK** - newer for a feature, or older for a cluster whose packages predate it. The e2e suite proves the span: a package deploys through `zarf` v0.89.0, a major behind the vendored SDK.
- **You want the deploy pod to carry nothing but zarf** - an image like `ghcr.io/zarf-dev/zarf/agent:v1.2.0` holds a single static binary, which is a smaller surface than the controller image inside the Job's blast radius.

The controller side is unchanged: it still resolves the declared tag to a digest, verifies the Cosign signature before any Job exists, and the Job still deploys `repository@digest` - never a tag. Only the process inside the pod changes.

## The shape

```yaml
apiVersion: addons.colonel-byte.dev/v1alpha1
kind: ZarfPackageProxy
metadata:
  name: app-via-cli
  namespace: default
spec:
  clusterSelector:
    matchLabels:
      env: production
  package:
    repository: registry.internal/packages/app
    version: 0.1.0
    api: v1alpha1
  set:
    DOMAIN: example.com
  deployJob:
    # An image that carries the zarf binary, staged into your internal registry like every
    # other image in the air gap. Upstream's ghcr.io/zarf-dev/zarf/agent is the smallest one
    # published - mirror it; the management cluster cannot pull ghcr.io directly.
    image: registry.internal/zarf/agent:v1.2.0
    # Presence of this block is the switch. Empty is fine. image is required with it -
    # admission refuses the pair apart, since the controller's own image carries no zarf.
    zarf: {}
```

`deployJob.zarf.path` names where the binary sits inside the image when it is not `/zarf` - every image upstream publishes keeps it there, so a custom image is the only reason to set it:

```yaml
  deployJob:
    image: registry.internal/tooling/zarf-custom:1.2.3
    zarf:
      path: /usr/local/bin/zarf
```

## What the controller renders for the CLI

Everything the stock CLI needs beyond the package reference travels as a `zarf-config.yaml` the controller renders into the release's existing deploy-spec Secret, next to the deploy-spec document. The Job points `ZARF_CONFIG` at it, which is zarf's own mechanism for file-borne configuration, and `DOCKER_CONFIG` at the mount directory so the CLI pulls with the same registry credentials the controller resolved with.

| Proxy field                           | zarf-config key                    |
| ------------------------------------- | ---------------------------------- |
| `spec.architecture` (when set)        | `architecture`                     |
| `spec.set` (after cluster templating) | `package.deploy.set`               |
| `spec.components`                     | `package.deploy.components`        |
| the source's `insecureSkipTLSVerify`  | `insecure_skip_tls_verify`         |
| the manager's `--registry-plain-http` | `plain_http`                       |
| the manager's `--cache-path`          | `zarf_cache` and `tmp_dir` beneath |

Those keys, plus an emptyDir the controller mounts at `/tmp` automatically in either mode (the CLI writes scratch outside `tmp_dir` too), are what keep the CLI working under the deploy pod's default read-only root filesystem - declare your own volume mounted at `/tmp` in `deployJob.volumeMounts` to replace the emptyDir. The container runs `zarf package deploy oci://<repository@digest> --confirm`; a removal under `deletionPolicy: Delete` runs `zarf package remove <name> --confirm` the same way.

**A private registry CA works, with one mechanism worth knowing.** When the package source declares one - `caBundleSecretRef`, `caBundleConfigMapRef`, or `fromZarfState` - the controller mounts the bundle beside the config and points `SSL_CERT_FILE` at it, which is how a Go binary like zarf trusts a CA no flag or config key can name. That variable *replaces* the image's root store for the pod: fine against an internal registry, but it means a CLI-mode pod trusts your declared CA and nothing else.

**The pod does not re-verify the Cosign signature, on purpose.** Verification happened in the controller before the Job existed, and the digest in the deploy command pins the verified bytes - the same trust model as the default path. The zarf CLI may log a "signature not verified; continuing" style warning; that is this design working, not a gap.

`spec.values` (v1beta1 packages) travels the same way but not inside the config - zarf's config file has no key for values, so the controller renders the document to its own key in the Secret and the Job passes `--values` pointing at the mounted file. The flag is marked beta in zarf v1.0 and does not exist before v1 - which costs nothing in practice, because a pre-1.0 binary cannot deploy the v1beta1 packages that values belong to either way.

`{{ .Cluster... }}` templating in `spec.set` works exactly as on the default path - rendering happens in the controller, before the config is written, so the pod still reads only files.

## What does not work under the knob

Admission or spec rendering refuses each of these rather than deploying something quietly different:

| Declared with `deployJob.zarf` | What happens                                                                                                                              |
| ------------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------- |
| `spec.init`                    | Rejected at admission. Auto-init's registry mode, port, and injector settings are SDK-level; initialize the cluster with a separate proxy |
| A component `flavor`           | The spec refuses to render - flavors are a create-time concept in the CLI                                                                 |
| A `ZarfInitConfig` package     | The spec refuses to render, for the same reason `spec.init` is rejected                                                                   |

Four softer differences worth knowing:

- **`status.deployedDigest` stays unset.** The built-in subcommand reports the deployed package back through the pod termination message; the stock CLI writes none, so the release still reaches `Deployed` from the Job's completion but without the digest echo. The digest that ran is still pinned in the Job's own args.
- **A failure reports the CLI's last output, not a structured error.** CLI-mode containers carry `terminationMessagePolicy: FallbackToLogsOnError`, so the tail of zarf's output lands in the release's `Ready` condition message - enough to tell a pull failure from a Helm timeout without racing the Job's garbage collection for pod logs.
- **The cluster must already be zarf-initialized.** True of every deploy - the init-first gate holds a release with `WaitingForZarfState` either way - but with `spec.init` rejected under this knob, the init has to come from somewhere else: another proxy, or `zarf init` by hand.
- **`options.ociChunkSizeBytes` needs a CLI that knows `--oci-chunk-size`.** zarf v1.2.0 has the flag; an older image in `deployJob.zarf` fails the deploy Job with an unknown-flag error rather than uploading unchunked. The other forwarded options predate it, so this is the one option whose presence constrains the image version.
