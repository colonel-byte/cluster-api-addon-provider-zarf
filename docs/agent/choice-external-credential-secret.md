# External credential secrets are typed, and named `-admin-cred` rather than `-kubeconfig`

A cluster provisioned outside the CAPI lifecycle is enrolled as a deploy target by a Secret of type `creds.addons.colonel-byte.dev/zarf`, named `<cluster-name>-admin-cred`, holding an admin kubeconfig under the `value` key. Decided 2026-12-04, with the `spec.externalClusters` opt-in. The user-facing contract is `docs/dev/architecture.md` §2D; this file is the why behind the two naming decisions, both of which look reversible from the code alone.

## Why the Secret `type` is the gate, not the name

The first design matched any label-selected secret with the `-admin-cred` suffix. The operator proposed the custom type instead, and it won:

- **A name is something any secret can drift into; a type is an explicit act.** With name-only gating, a proxy carrying `externalClusters: true` and a broad selector turns every coincidentally-suffixed secret in scope into a cluster credential and a deploy target. The type must be written at creation (it is immutable after), so enrollment can never happen by naming accident.
- **It mirrors CAPI's own convention.** CAPI marks its kubeconfig secrets `type: cluster.x-k8s.io/secret`; a first-class type is how this ecosystem already says "this secret participates in machinery".
- **It keeps the watch cheap.** The data-change predicate (`sourceDataChanged`) must pass label updates for enrollment secrets - labels are what the selector matches - but only for them. Filtering on the type keeps CAPI kubeconfig rotations and the controller's own deploy-spec writes out of the enqueue path.

The name suffix still exists, but only as the convention the cluster name is derived from (`<cluster-name>-admin-cred`, suffix trimmed). A secret carrying the type without the suffix is skipped with a log line rather than guessed at.

## Why `-admin-cred` and not `<cluster>-kubeconfig`

Reusing CAPI's `<cluster>-kubeconfig` name was considered - it would collapse `kubeconfigSecretName` to one expression and make the deploy Job mount read identically for both target kinds. It was rejected because `<cluster>-kubeconfig` is CAPI's reserved slot, and sharing it fails silently in the one scenario that matters:

- **Credential cross-wiring on name collision.** Enroll external cluster `prod-1`, then later create a CAPI Cluster `prod-1` in the same namespace. CAPI treats a pre-existing `prod-1-kubeconfig` as a user-provided kubeconfig and uses it - so the new CAPI cluster's deploys would run against the *external* cluster's credentials, silently. With distinct names the two coexist, and `matchClusters`'s dedupe logs "a CAPI Cluster shadows an external credential secret" instead - the failure is loud and the CAPI Cluster wins.
- **Deletion intent stays unambiguous.** Deleting an `-admin-cred` secret means "un-enroll this cluster": the release it owns garbage-collects, and the removal finalizer treats the missing secret as §7C teardown. Deleting a `<cluster>-kubeconfig` secret breaks CAPI's own machinery. Keeping the destructive actions under different names keeps `kubectl delete secret` from meaning two very different things depending on who owns the cluster.
- **The enrollment roster is greppable.** `kubectl get secrets -A | grep admin-cred` (or a field selector on the type) lists exactly the externally-enrolled fleet; mixed in with CAPI's kubeconfigs it is not a roster at all.

The symmetry argument only ever saved a two-branch helper (`kubeconfigSecretName` in `internal/controller/workload.go`); the release's `spec.credentialSecretRef` field is needed regardless, because gates, finalization, and ownership all branch on secret-backed versus Cluster-backed. Do not unwind the distinct name to simplify that helper.

One caveat recorded rather than verified: CAPI's exact behavior on finding a pre-existing, differently-typed `<cluster>-kubeconfig` secret (adopt versus error) was not traced through the vendored version. The ambiguity is itself the argument - a name whose collision semantics depend on another controller's adoption logic is not a name to share.
