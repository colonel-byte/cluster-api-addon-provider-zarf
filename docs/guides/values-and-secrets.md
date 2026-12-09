# Sourcing values and variables from Secrets and ConfigMaps

Inline `values` and `set` on a `ZarfPackageProxy` are stored in plaintext on the proxy manifest. When a package needs sensitive inputs (TLS keys, certificates, API tokens, credentials) or shared environment configuration managed outside the proxy, `valuesFrom` and `setFrom` read them from management-cluster `Secret` and `ConfigMap` objects at render time.

Both fields are supported on `ZarfPackageProxy.spec` (single-package proxies) and on individual `spec.stages[*]` entries (staged proxies).

## `valuesFrom`: structured YAML values

`valuesFrom` accepts an ordered list of `Secret` or `ConfigMap` keys holding YAML (or JSON) documents. Each document is parsed as a map and deep-merged in list order, and any inline `values` on the proxy or stage is deep-merged on top:

```yaml
apiVersion: addons.colonel-byte.dev/v1alpha1
kind: ZarfPackageProxy
metadata:
  name: my-app
  namespace: fleet-default
spec:
  clusterSelector:
    matchLabels:
      app: enabled
  package:
    repository: registry.example.com/packages/my-app
    version: 1.0.0
    api: v1beta1
  valuesFrom:
    - kind: ConfigMap
      name: app-defaults
      # key defaults to "values.yaml" when omitted
    - kind: Secret
      name: app-secrets
      key: secrets.yaml
  values:
    clusterName: "{{ .Cluster.metadata.name }}"
```

| Field       | Required | Default       | Meaning                                                                                            |
| ----------- | -------- | ------------- | -------------------------------------------------------------------------------------------------- |
| `kind`      | Yes      | —             | `Secret` or `ConfigMap`                                                                            |
| `name`      | Yes      | —             | Object name; supports `{{ .Cluster... }}` Go templates                                             |
| `namespace` | No       | Cluster's own | Object namespace; see [Namespaces](#namespaces) for what each kind may name                        |
| `key`       | No       | `values.yaml` | Key in `Secret.data` or `ConfigMap.data` / `ConfigMap.binaryData` holding the YAML values document |

## `setFrom`: `v1alpha1` deploy-time variables

For legacy `v1alpha1` packages, `setFrom` sources individual string variables from `Secret` or `ConfigMap` keys. Just like `spec.set`, admission requires declaring `api: v1alpha1` on the package source:

```yaml
apiVersion: addons.colonel-byte.dev/v1alpha1
kind: ZarfPackageProxy
metadata:
  name: my-legacy-app
  namespace: fleet-default
spec:
  clusterSelector:
    matchLabels:
      app: enabled
  package:
    repository: registry.example.com/packages/my-legacy-app
    version: 1.0.0
    api: v1alpha1
  setFrom:
    - variable: TLS_KEY
      kind: Secret
      name: app-tls-{{ .Cluster.metadata.name }}
      key: tls.key
    - variable: CA_CERT
      kind: ConfigMap
      name: cluster-ca
      key: ca.crt
  set:
    ENV: production
```

| Field       | Required | Meaning                                                                                        |
| ----------- | -------- | ---------------------------------------------------------------------------------------------- |
| `variable`  | Yes      | Zarf variable name to set                                                                      |
| `kind`      | Yes      | `Secret` or `ConfigMap`                                                                        |
| `name`      | Yes      | Object name; supports `{{ .Cluster... }}` Go templates                                         |
| `namespace` | No       | Object namespace; see [Namespaces](#namespaces) for what each kind may name                    |
| `key`       | Yes      | Key in `Secret.data` or `ConfigMap.data` / `ConfigMap.binaryData` holding the variable's value |

## Precedence and templating

- **Later entries win; inline wins last.** Earlier `valuesFrom` or `setFrom` entries are overridden by later ones in the list, and inline `values` or `set` always override values sourced from `valuesFrom` or `setFrom`.
- **Deep merge for `valuesFrom`.** Nested YAML maps are merged recursively; scalars and lists are replaced by the higher-precedence document.
- **Object names are templated; contents are not.** `name` supports `{{ .Cluster... }}` expressions (for example `app-tls-{{ .Cluster.metadata.name }}`) so each matched cluster can read its own `Secret` or `ConfigMap`. Data read from `Secret` and `ConfigMap` keys is **not** passed through Go templating, so literal `{{` sequences in certificates or credentials are preserved verbatim.

## Namespaces

On a `ZarfPackageProxy`, every `valuesFrom` and `setFrom` entry resolves in the proxy's own namespace. An entry naming another namespace fails rendering with `Ready: False` and `reason: CrossNamespaceNotAllowed`.

On a `ClusterZarfPackageProxy`, an entry that names no namespace resolves in the namespace of the cluster being deployed to, so each cluster namespace can hold a same-named `Secret` or `ConfigMap` with its own values. An entry may also name a namespace explicitly, for values every cluster shares.

## Staged proxies

On a staged proxy (`spec.stages`), `valuesFrom` and `setFrom` are declared on each stage (`spec.stages[*].valuesFrom` and `spec.stages[*].setFrom`) rather than at the top level of `spec`. Admission rejects top-level `setFrom` and `valuesFrom` when `spec.stages` is set.

## Reconciliation, errors, and `ApplyOnce`

- **Missing objects or keys.** If a referenced `Secret` or `ConfigMap` does not exist, lacks the requested `key`, or contains invalid/non-map YAML in `valuesFrom`, the release's `DeploySpecReady` and `Ready` conditions are set to `False` with `reason: RenderFailed` (and the proxy's `Ready` condition rolls up the failure) rather than deploying empty values.
- **Automatic redeploy on changes.** The controller watches `Secret` and `ConfigMap` resources. Updating a referenced object re-renders the release's deploy-spec `Secret` and triggers a redeploy for `Reconcile` releases and stages.
- **`ApplyOnce` immutability.** Completed `ApplyOnce` releases and stages never re-execute when a referenced `Secret` or `ConfigMap` changes.
