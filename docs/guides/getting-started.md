# Getting started

What you end up with: this provider running in a Cluster API management cluster, and one Zarf package deployed to a workload cluster because you declared that it should be.

<!-- x-release-please-start-version -->
Every command here was run against `v0.10.0`.
<!-- x-release-please-end-version -->

Nothing in this guide reaches the public internet from the workload cluster. The packages come from a registry you stage them in, which is the point of the thing.

## What you need first

- A **Cluster API management cluster** with core Cluster API installed and at least one `Cluster` whose control plane is up. `clusterctl init` is what puts core Cluster API there; this provider installs beside it.
- **An OCI registry** the management cluster and the workload clusters can both reach, holding the packages you want to deploy. In an air gap this is the registry you staged everything into.
- **A Zarf-initialized workload cluster**, or a plan for getting one - read [Bootstrap order](bootstrap-order.md) before you deploy anything real, because the order is the part that bites.

## Install the provider

`clusterctl` learns about a provider it does not ship with from your own configuration file. Add this provider to `~/.config/cluster-api/clusterctl.yaml`:

<!-- x-release-please-start-version -->
```yaml
providers:
  - name: zarf
    url: https://github.com/colonel-byte/cluster-api-addon-provider-zarf/releases/v0.10.0/addon-components.yaml
    type: AddonProvider
```
<!-- x-release-please-end-version -->

Then install it:

<!-- x-release-please-start-version -->
```sh
clusterctl init --addon zarf:v0.10.0
```
<!-- x-release-please-end-version -->

`clusterctl` fetches `addon-components.yaml` and `metadata.yaml` from that release, so pinning the version in the URL and on the command line is what keeps an install reproducible. To check what it would apply without applying it:

<!-- x-release-please-start-version -->
```sh
clusterctl generate provider --addon zarf:v0.10.0
```
<!-- x-release-please-end-version -->

Confirm the controller is up:

```sh
kubectl -n caapz-system wait --for=condition=Available deploy/caapz-controller-manager --timeout=180s
```

### Air-gapped installs

The release also publishes the same component manifest as an OCI artifact and as a Zarf package, so the install itself can cross an air gap the same way everything else does. [Rancher Turtles](rancher-turtles.md) covers the OCI artifact path.

## Declare a package

A `ZarfPackageProxy` says *what* should be deployed and *where*. The controller matches it against `Cluster` objects by label, and stamps one `ZarfPackageRelease` per matching cluster to track that cluster's own outcome.

```yaml
apiVersion: addons.colonel-byte.dev/v1alpha1
kind: ZarfPackageProxy
metadata:
  name: podinfo
  namespace: default
spec:
  clusterSelector:
    matchLabels:
      zarf: enabled
  package:
    repository: registry.internal/packages/podinfo
    version: "1.0.0"
    api: v1beta1
```

Label a cluster to opt it in:

```sh
kubectl label cluster my-cluster zarf=enabled
```

Only `Cluster` objects in the proxy's own namespace match. That is deliberate: a label on a cluster in another team's namespace cannot pull your package onto it. To deploy across namespaces, declare a `ClusterZarfPackageProxy` instead - see [Deploy across every namespace](#deploy-across-every-namespace).

## Deploy across every namespace

A `ZarfPackageProxy` never leaves its namespace. For a package the whole fleet gets, declare the cluster-scoped kind - same spec, no `metadata.namespace`:

```yaml
apiVersion: addons.colonel-byte.dev/v1alpha1
kind: ClusterZarfPackageProxy
metadata:
  name: security-baseline
spec:
  clusterSelector:
    matchLabels:
      zarf: enabled
  package:
    repository: registry.internal.example.com/packages/security-baseline
    version: "1.4.2"
    signatureKeySecretRef:
      name: cosign-pubkey
  valuesFrom:
    - kind: ConfigMap
      name: security-baseline-values
```

It matches `Cluster` objects in every namespace, and everything per-cluster lands beside the cluster: for a `pluto` cluster in `cluster-pluto`, the `ZarfPackageRelease` and its deploy Jobs are created in `cluster-pluto`, and `security-baseline-values` is read from `cluster-pluto` - so each cluster namespace supplies its own values under one name.

The signing key and registry references are the package's, not a cluster's, and are read from the namespace the controller runs in unless they name another. The cluster's namespace needs no copy of the registry credentials: the controller hands them to the deploy pod inside the release's deploy-spec `Secret`. That `Secret` lives in the cluster's namespace, so grant `Secret` read access there with that in mind.

Because the kind is cluster-scoped, creating one takes cluster-level RBAC - which is the control on who may deploy fleet-wide.

## Target a different architecture

Zarf packages are multi-arch OCI artifacts, and `spec.architecture` (`amd64`, the default, or `arm64`) selects which platform this proxy resolves, verifies, and deploys - the *target* clusters' architecture, which need not be the management cluster's. A mixed-architecture fleet pairs the field with the selector: label each cluster with its architecture and run one proxy per architecture with disjoint selectors.

```yaml
spec:
  architecture: arm64
  clusterSelector:
    matchLabels:
      zarf: enabled
      arch: arm64
```

Changing a proxy's `architecture` re-pins every package digest and redeploys everywhere it matches, so prefer moving clusters between proxies over flipping the field on a live fleet.

## Watch what happens

The proxy reports the fleet; each release reports what happened on its own cluster.

```sh
kubectl get zarfpackageproxy,zarfpackagerelease
```

```
NAME       READY   DEPLOYED   CLUSTERS   STATUS                 VERSION   AGE
podinfo    False   11         12         WaitingForDependency   1.0.0     4d
```

`READY` is the whole fleet: true only when every matching cluster has the package deployed. `DEPLOYED` and `CLUSTERS` are what tell one stuck cluster from a fleet that deployed nowhere - both read `READY: False`, and only the counts say which. `STATUS` is why, taken from the first cluster that has not finished, so the blocker is named on the proxy's own line rather than found by opening releases one at a time.

Three states worth recognising:

| `READY`   | Means                                                                                                 |
| --------- | ----------------------------------------------------------------------------------------------------- |
| `True`    | Every matching cluster is `Deployed`, or `Completed` for `ApplyOnce`                                  |
| `False`   | Something is holding the fleet back - `STATUS` names it, and the counts say how much of the fleet     |
| `Unknown` | The selector matches no clusters. Not success: usually a label that does not exist on any cluster yet |

One `STATUS` is worth recognising because it reads as healthy and is not quite: `Superseded` on an `ApplyOnce` proxy means every cluster has the package - so `READY` is `True` - but some were seeded with a version the spec no longer declares, and a seed is never re-run. `kubectl get -o wide` adds the count, and the release says which version each cluster actually holds.

`kubectl get -o wide` adds the strategy and the package-resolution condition, which is where to look when `STATUS` names a resolution or signature failure. The controller also records Events on every one of these transitions, so `kubectl describe` is a history rather than a snapshot:

```sh
kubectl describe zarfpackageproxy podinfo
```

```sh
kubectl get zarfpackageproxy podinfo -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}{"\n"}{end}'
```

Three things on the proxy are worth reading before anything else:

| Field                   | What it tells you                                                                                                       |
| ----------------------- | ----------------------------------------------------------------------------------------------------------------------- |
| `status.resolvedDigest` | The digest the tag resolved to, pinned on first resolution. Every pull and deploy uses this, never the tag              |
| `status.packageKind`    | `ZarfPackageConfig`, or `ZarfInitConfig` for an init package                                                            |
| `PackageResolved`       | `False` here means nothing was deployed; the message says whether the registry, the signature, or the API claim refused |

And on a release:

```sh
kubectl get zarfpackagerelease podinfo-my-cluster -o jsonpath='{.status.phase}{"\n"}'
```

| Phase       | Meaning                                                                    |
| ----------- | -------------------------------------------------------------------------- |
| `Pending`   | Waiting on something - read the `Ready` condition's reason, which names it |
| `Deploying` | A deploy Job is running                                                    |
| `Deployed`  | The declared digest is on the cluster                                      |
| `Completed` | An `ApplyOnce` package ran its one deploy                                  |
| `Failed`    | The Job failed; the `Ready` condition carries the error the pod reported   |

A `Pending` release is the normal case worth understanding rather than worrying about. The usual reasons:

| Reason                   | What to do                                                                     |
| ------------------------ | ------------------------------------------------------------------------------ |
| `WaitingForZarfState`    | The cluster is not Zarf-initialized. See [Bootstrap order](bootstrap-order.md) |
| `WaitingForActiveDeploy` | Another deploy or removal Job holds that cluster's slot; one runs at a time    |
| `WaitingForDependency`   | A `dependsOn` package has not deployed to this cluster yet                     |
| `DependencyNotFound`     | A `dependsOn` entry names no proxy of its kind - usually a typo                |

Each deploy runs in its own Job rather than in the controller, so when something fails the pod's logs are the record:

```sh
kubectl logs job/podinfo-my-cluster-deploy
```

## Verify the signature

A package's signature is only verified if you name a key to verify it against. Put the Cosign public key in a Secret and reference it:

```sh
kubectl create secret generic cosign-pubkey --from-file=cosign.pub=cosign.pub
```

```yaml
spec:
  package:
    repository: registry.internal/packages/podinfo
    version: "1.0.0"
    signatureKeySecretRef:
      name: cosign-pubkey
```

Naming a key makes verification a **precondition**: an unsigned package, a bad signature, or one that cannot be checked is refused in the controller before any Job exists, so unverified content never reaches a pod holding a cluster's kubeconfig. Verification binds to the pinned digest, so a re-pushed tag never inherits an earlier verification.

Leaving it unset verifies nothing, and the controller says so in its log rather than pretending otherwise. The `PackageSignatureVerified` condition is **absent** in that case, not `True`.

## Reach a registry that needs credentials or a private CA

An air-gapped registry usually wants both: a pull credential, and a certificate authority nothing public signed. Both are named per package, beside the repository they apply to.

```sh
kubectl create secret docker-registry registry-creds \
  --docker-server=registry.internal \
  --docker-username=zarf-pull \
  --docker-password="$REGISTRY_PASSWORD"
kubectl create configmap registry-ca --from-file=ca.crt=internal-ca.crt
```

```yaml
spec:
  package:
    repository: registry.internal/packages/podinfo
    version: "1.0.0"
    pullSecretRef:
      name: registry-creds
    caBundleConfigMapRef:
      name: registry-ca
```

| Field                   | What it names                                                                                                                   |
| ----------------------- | ------------------------------------------------------------------------------------------------------------------------------- |
| `pullSecretRef`         | A `kubernetes.io/dockerconfigjson` Secret, exactly what `kubectl create secret docker-registry` writes. Unset means anonymous   |
| `caBundleConfigMapRef`  | A ConfigMap holding PEM under `ca.crt`. A CA is not a secret, so this is the usual form                                         |
| `caBundleSecretRef`     | The same from a Secret, because cert-manager writes its CAs into Secrets. One or the other, not both                            |
| `fromZarfState`         | Both, read from this management cluster's own Zarf deployment, for the common case where the registry is the one Zarf installed |
| `insecureSkipTLSVerify` | Skips certificate verification. The escape hatch, and per-package, so one unfixable registry cannot lower the fleet's bar       |

Three things are worth knowing before you use them:

- **The CA is added to the system roots, not substituted for them.** A mirror sitting in front of a public registry keeps working.
- **Every reference resolves in the proxy's own namespace.** One naming another namespace is refused, with reason `CrossNamespaceNotAllowed`. A `ClusterZarfPackageProxy` reads them from the controller's namespace instead, or from the namespace the reference names. The exception is `dependsOn`, which may wait on a fleet-wide package with `kind: ClusterZarfPackageProxy`.
- **`fromZarfState` supplies the credentials *and* the CA**, so naming it alongside `pullSecretRef` or either CA reference is refused by the API server rather than silently half-applied.

The same fields exist on `spec.init.package`, and an init package in a different registry from the one it installs is a normal arrangement - so set them there too rather than assuming the main package's apply.

## Choose how it behaves over time

| `spec.strategy`       | Behaviour                                                                                         |
| --------------------- | ------------------------------------------------------------------------------------------------- |
| `Reconcile` (default) | Tracks the declared version. Bump `spec.package.version` and the package redeploys                |
| `ApplyOnce`           | Deploys exactly once per cluster and never re-executes, even if the spec changes later. For seeds |

| `spec.deletionPolicy` | On deleting the proxy or release                                                          |
| --------------------- | ----------------------------------------------------------------------------------------- |
| `Delete` (default)    | Runs a removal Job that uninstalls the package, then releases the finalizer               |
| `Retain`              | The release goes away immediately and the deployed package keeps running, owned by nobody |

`Retain` is the honest choice for large or foundational packages, where an orphaned-but-working package beats a half-removed one. An `ApplyOnce` package always behaves as `Retain` - a seed cannot be un-run.

**Bumping `spec.package.version` on an `ApplyOnce` proxy does not redeploy anything**, which is the contract rather than a bug - and the release says so instead of leaving you to compare fields:

```sh
kubectl get zarfpackagerelease seed-my-cluster -o jsonpath='{.status.conditions[?(@.type=="Ready")].reason}: {.status.conditions[?(@.type=="Ready")].message}{"\n"}'
```

```
AlreadySeeded: this cluster was seeded with 1.0.0 and ApplyOnce never re-executes, so the declared 2.0.0 will not deploy here - switch the strategy to Reconcile, or re-seed deliberately
```

The release says this only while the two disagree. An `ApplyOnce` release whose declared version is the one it was seeded with keeps whatever reason recorded how it completed - `AdoptedExistingRecord`, for a cluster whose package Zarf had already deployed before the proxy existed.

The proxy still re-resolves and re-pins the new version, so `status.resolvedDigest` moves while the clusters keep what they were seeded with. If you want the new version on those clusters, either switch the proxy to `Reconcile` or remove zarf's deployed-package record on the cluster deliberately.

Deleting a workload `Cluster` never waits on any of this. A cluster being torn down is infrastructure going away, so the controller drops its removal work rather than blocking the teardown on a cluster that can no longer answer.

## Pausing

To make the controller stand still, use Cluster API's own pause. There is no pause field on the proxy.

| What you pause        | How                                                                 | What stops                                                 |
| --------------------- | ------------------------------------------------------------------- | ---------------------------------------------------------- |
| One cluster           | `spec.paused: true` on the `Cluster`, or the annotation below on it | Everything every proxy would do toward that cluster        |
| One external cluster  | The annotation below on its credential Secret                       | Everything every proxy would do toward that cluster        |
| One proxy, everywhere | The annotation below on the proxy                                   | Everything that proxy does, including finishing a deletion |

```sh
kubectl annotate zarfpackageproxy my-app cluster.x-k8s.io/paused=""    # pause
kubectl annotate zarfpackageproxy my-app cluster.x-k8s.io/paused-      # resume
```

A paused cluster still counts as matched, so `status.matchingClusters` and the cluster counts do not change. What stops is the acting: no release is created or deleted, no deploy or removal Job is started, and a release deleted meanwhile waits rather than uninstalling. A Job that was already running when the pause landed runs to completion, and its result is picked up on resume. `clusterctl move` pauses each `Cluster` it moves, which is what keeps a migration from uninstalling anything - see [Migrating a management cluster](bootstrap-order.md#migrating-a-management-cluster).

## Updating a package

Edit `spec.package.version`. The controller re-resolves, re-verifies, and redeploys, and `status.resolvedDigest` moves to the new digest.

It will not move on its own. If someone re-pushes the same tag with different content, the proxy raises `TagDrift` with reason `TagContentChanged`, keeps running the digest it pinned, and waits for you - because a tag that changed under you is news, not an instruction.

## Where to go next

- [Bootstrap order](bootstrap-order.md) - the dependency order a first install has to follow, and why Zarf's own registry is the hard part
- [Rancher Turtles](rancher-turtles.md) - installing this provider through Turtles and the CAPI Operator
- [`docs/dev/architecture.md`](../dev/architecture.md) - the full design, if you want to know why any of this is shaped the way it is
