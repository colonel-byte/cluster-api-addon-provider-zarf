# cluster-api-addon-provider-zarf
[![Latest Release](https://img.shields.io/github/v/release/colonel-byte/cluster-api-addon-provider-zarf)](https://github.com/colonel-byte/cluster-api-addon-provider-zarf/releases)
[![Build Status](https://img.shields.io/github/actions/workflow/status/colonel-byte/cluster-api-addon-provider-zarf/release.yaml)](https://github.com/colonel-byte/cluster-api-addon-provider-zarf/actions/workflows/release.yaml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/colonel-byte/cluster-api-addon-provider-zarf/badge)](https://securityscorecards.dev/viewer/?uri=github.com/colonel-byte/cluster-api-addon-provider-zarf)

A Cluster API add-on provider for [Zarf](https://github.com/zarf-dev/zarf) packages (CAAPZ). It automates the deployment, day-2 lifecycle, and one-time initialization ("seed") of self-contained Zarf packages onto CAPI workload clusters in air-gapped enterprise environments - the Zarf analogue of [cluster-api-addon-provider-helm](https://github.com/kubernetes-sigs/cluster-api-addon-provider-helm), whose `HelmChartProxy` / `HelmReleaseProxy` split it follows.

> **Status: pre-1.0.** Releases are published, but the API is `v1alpha1` and can still change between minor versions - check the [releases page](https://github.com/colonel-byte/cluster-api-addon-provider-zarf/releases) before upgrading.

## How it works

CAAPZ runs as a controller in the management cluster. A platform team declares a `ZarfPackageProxy` naming a package in an internal OCI registry and a `clusterSelector`; for every matching CAPI `Cluster`, the controller resolves the package to a digest, verifies its Cosign signature, and stamps a deploy Job that mounts the cluster's kubeconfig secret, pulls the verified digest, and deploys it over the wire via Zarf's Go SDK - the result is recorded in a per-cluster `ZarfPackageRelease` owned by that `Cluster`. The controller itself never pulls or deploys a package. The full design - dependency ordering, `ApplyOnce` seed packages, auto-init, non-blocking cluster deletion - is in [`docs/dev/architecture.md`](docs/dev/architecture.md).

## Custom resources

| Kind                      | Written by     | What it is                                                                            |
| ------------------------- | -------------- | ------------------------------------------------------------------------------------- |
| `ZarfPackageProxy`        | Platform team  | The desired package state across every cluster in its namespace matching its selector |
| `ClusterZarfPackageProxy` | Platform team  | The same, cluster-scoped: it matches clusters in every namespace                      |
| `ZarfPackageRelease`      | The controller | One cluster's deployment of one proxy - its phase, deployed version, conditions       |

```yaml
apiVersion: addons.colonel-byte.dev/v1alpha1
kind: ZarfPackageProxy
metadata:
  name: security-baseline
spec:
  clusterSelector:
    matchLabels:
      environment: production
  package:
    repository: registry.internal.example.com/packages/security-baseline
    version: "1.4.2"
    signatureKeySecretRef:
      name: cosign-pubkey
  strategy: Reconcile
```

A `ZarfPackageProxy` reaches only the clusters, secrets and config maps in its own namespace. `ClusterZarfPackageProxy` takes the same spec with no namespace and matches clusters everywhere; each cluster's release, deploy Jobs and `valuesFrom`/`setFrom` references live in that cluster's namespace, while the signing key and registry references default to the namespace the controller runs in. Creating one takes cluster-level RBAC, which is what gates fleet-wide reach.

```yaml
apiVersion: addons.colonel-byte.dev/v1alpha1
kind: ClusterZarfPackageProxy
metadata:
  name: security-baseline
spec:
  clusterSelector:
    matchLabels:
      environment: production
  package:
    repository: registry.internal.example.com/packages/security-baseline
    version: "1.4.2"
    signatureKeySecretRef:
      name: cosign-pubkey
```

`strategy: Reconcile` keeps matching clusters converged on the declared version; `strategy: ApplyOnce` deploys exactly once per cluster and never re-executes, for bootstrap and seed payloads.

`deletionPolicy: Delete` (the default) uninstalls the package from each cluster when its release is deleted - a proxy deletion or a selector un-match; `deletionPolicy: Retain` orphans it there, left running and operator-owned. ApplyOnce proxies always behave as `Retain` - a seed cannot be un-run. Note the default's reach: deleting a `Delete` proxy uninstalls its package fleet-wide.

`externalClusters: true` additionally targets clusters provisioned outside CAPI: enroll one by loading its admin kubeconfig into the management cluster as a secret named `<cluster-name>-admin-cred`, of type `creds.addons.colonel-byte.dev/zarf`, and the same `clusterSelector` matches against that secret's labels. Deleting the secret un-enrolls the cluster.

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: edge-site-7-admin-cred
  labels:
    environment: production
type: creds.addons.colonel-byte.dev/zarf
stringData:
  value: |
    # the cluster's admin kubeconfig, same shape as CAPI's <name>-kubeconfig secret
```

A proxy can also declare an ordered multi-stage bootstrap - the same package deployed more than once with a different component selection each pass, interleaved with other packages - through `spec.packages` and `spec.stages`, with zarf-state initialization settings (registry mode, injector, agent mutation policy) on `spec.init`. See [the staged packages guide](docs/guides/staged-packages.md) and the runnable sample at [`config/samples/staged-rook-ceph.yaml`](https://github.com/colonel-byte/cluster-api-addon-provider-zarf/blob/main/config/samples/staged-rook-ceph.yaml).

The rest of the spec is covered task by task in the guides: [getting started](docs/guides/getting-started.md), [ordering packages with `dependsOn` and `waitForWorkers`](docs/guides/bootstrap-order.md), [sourcing values and variables from Secrets and ConfigMaps](docs/guides/values-and-secrets.md), and [deploying with the stock zarf CLI](docs/guides/zarf-cli-deploys.md). JSON Schemas for the three CRDs are in [`schema/`](https://github.com/colonel-byte/cluster-api-addon-provider-zarf/tree/main/schema).

## Installation

Each release publishes the provider three ways, all carrying the same component manifest:

- **clusterctl**: `addon-components.yaml` and `metadata.yaml` on the release page, fetched by name.
- **Rancher Turtles / Cluster API Operator**: a `CAPIProvider` of type `addon`, from the release page, from in-cluster ConfigMaps, or from the OCI artifact at `ghcr.io/colonel-byte/turtle/addon-zarf` - see [the Rancher Turtles guide](docs/guides/rancher-turtles.md), or [the Cluster API Operator guide](docs/guides/sig-operator.md) for the operator without Turtles.
- **Air-gapped**: a Zarf package at `ghcr.io/colonel-byte/zarf/cluster-api-addon-provider-zarf`, carrying the controller and deploy-Job images and the manifest, cosign-signed. Every component is optional, so name the ones to deploy - its `addon-provider` component is the plain install. Its optional `rancher-turtle-artifacts` and `sig-operator-artifacts` components pre-render the install for Rancher Turtles and the plain Cluster API Operator respectively.

The controller image is `ghcr.io/colonel-byte/cluster-api-addon-provider-zarf-controller`. Deploy Jobs run a separate image, `ghcr.io/colonel-byte/cluster-api-addon-provider-zarf-deployjob`, with a `-deployjob-bash` variant for packages whose actions need bash - see [the deploy-Job bash guide](docs/guides/deployjob-bash.md). Everything is verifiable against [`cosign.pub`](https://github.com/colonel-byte/cluster-api-addon-provider-zarf/blob/main/cosign.pub) at the repository root.

## Development

Build and generator targets run through mage; the build is vendored and works offline.

```sh
go build ./cmd/...                          # build the manager
go run ./magefiles/core -l                  # list every mage target
go run ./magefiles/core dev:vendor          # go mod tidy, then go mod vendor
go run ./magefiles/core generate:document   # regenerate the mdBook pages
```

See [`AGENTS.md`](https://github.com/colonel-byte/cluster-api-addon-provider-zarf/blob/main/AGENTS.md) for the repository rules and [`docs/dev/`](docs/dev/README.md) for developer notes.
