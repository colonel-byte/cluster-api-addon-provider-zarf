// Copyright 2026 colonel-byte
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package controller

import (
	"context"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
)

// The reconciler works on one in-memory type for both proxy kinds: a ClusterZarfPackageProxy is
// carried as a ZarfPackageProxy with an empty namespace, which no stored ZarfPackageProxy can
// have. That makes the empty namespace the discriminator everywhere - in a reconcile request, in
// a proxy key, in a peer listing - and keeps the kind out of every signature. Only the functions
// in this file touch the API server on a proxy's behalf, so only they know there are two kinds.

// clusterScoped reports whether proxy stands for a ClusterZarfPackageProxy.
func clusterScoped(proxy *addonsv1alpha1.ZarfPackageProxy) bool {
	return proxy.Namespace == ""
}

// dependencyNamespace is the namespace proxy's dependsOn entry resolves in: empty, meaning the
// ClusterZarfPackageProxies, when the entry names that kind, and otherwise proxy's own - which
// for a cluster-scoped proxy is empty too, so it can never reach a namespaced proxy.
//
// That last case also reads kind ZarfPackageProxy on a cluster-scoped proxy as a
// ClusterZarfPackageProxy. Admission refuses that spelling now, but v0.9.0 stamped it as the
// default on every entry, so objects stored then still carry it and keep resolving here.
// TODO: drop this support in a later release and hold such an entry with a named error
// instead, once stored v0.9.0 objects have had their kind removed or corrected.
func dependencyNamespace(proxy *addonsv1alpha1.ZarfPackageProxy, entry addonsv1alpha1.DependencyReference) string {
	if entry.Kind == addonsv1alpha1.DependencyKindClusterPackageProxy {
		return ""
	}
	return proxy.Namespace
}

// refScope is where a set of references resolves by default, and whether they may name another
// namespace - which only a ClusterZarfPackageProxy's may (docs/dev/architecture.md §2C).
type refScope struct {
	namespace string
	cross     bool
}

func (s refScope) key(ref addonsv1alpha1.NamespacedReference) (types.NamespacedName, error) {
	return ref.Key(s.namespace, s.cross)
}

// packageScope is the scope of the references that belong to the package rather than to any one
// cluster - the signing key and registry access, resolved once per proxy. A cluster-scoped proxy
// has no namespace of its own, so they default to the controller's.
func (r *ZarfPackageProxyReconciler) packageScope(proxy *addonsv1alpha1.ZarfPackageProxy) refScope {
	if clusterScoped(proxy) {
		return refScope{namespace: r.Namespace, cross: true}
	}
	return refScope{namespace: proxy.Namespace}
}

// clusterScope is the scope of the references resolved per target cluster - valuesFrom and
// setFrom: the cluster's namespace, which for a namespaced proxy is its own.
func clusterScope(proxy *addonsv1alpha1.ZarfPackageProxy, clusterNamespace string) refScope {
	return refScope{namespace: clusterNamespace, cross: clusterScoped(proxy)}
}

// realizes reports whether release realizes the proxy proxyKey names.
func realizes(release *addonsv1alpha1.ZarfPackageRelease, proxyKey types.NamespacedName) bool {
	return proxyKeyOf(release) == proxyKey
}

// proxyKeyOf is the key of the proxy release realizes; an empty namespace is a
// ClusterZarfPackageProxy.
func proxyKeyOf(release *addonsv1alpha1.ZarfPackageRelease) types.NamespacedName {
	key := types.NamespacedName{Namespace: release.Namespace, Name: release.Spec.PackageProxyRef.Name}
	if release.Spec.PackageProxyRef.Kind == addonsv1alpha1.ProxyKindCluster {
		key.Namespace = ""
	}
	return key
}

// stored is the object proxy is persisted as.
func stored(proxy *addonsv1alpha1.ZarfPackageProxy) client.Object {
	if !clusterScoped(proxy) {
		return proxy
	}
	return &addonsv1alpha1.ClusterZarfPackageProxy{ObjectMeta: proxy.ObjectMeta, Spec: proxy.Spec, Status: proxy.Status}
}

// absorb copies back what a write through stored changed on the server's copy.
func absorb(proxy *addonsv1alpha1.ZarfPackageProxy, written client.Object) {
	if cluster, ok := written.(*addonsv1alpha1.ClusterZarfPackageProxy); ok {
		proxy.ObjectMeta, proxy.Spec, proxy.Status = cluster.ObjectMeta, cluster.Spec, cluster.Status
	}
}

// getProxy reads the proxy key names into proxy.
func (r *ZarfPackageProxyReconciler) getProxy(ctx context.Context, key types.NamespacedName, proxy *addonsv1alpha1.ZarfPackageProxy) error {
	if key.Namespace != "" {
		return r.Get(ctx, key, proxy)
	}
	cluster := &addonsv1alpha1.ClusterZarfPackageProxy{}
	if err := r.Get(ctx, key, cluster); err != nil {
		return err
	}
	absorb(proxy, cluster)
	return nil
}

// listProxies lists a proxy's peers: the ZarfPackageProxies of namespace, or every
// ClusterZarfPackageProxy when namespace is empty.
func (r *ZarfPackageProxyReconciler) listProxies(ctx context.Context, namespace string) ([]addonsv1alpha1.ZarfPackageProxy, error) {
	if namespace != "" {
		proxies := &addonsv1alpha1.ZarfPackageProxyList{}
		err := r.List(ctx, proxies, client.InNamespace(namespace))
		return proxies.Items, err
	}
	clusters := &addonsv1alpha1.ClusterZarfPackageProxyList{}
	if err := r.List(ctx, clusters); err != nil {
		return nil, err
	}
	proxies := make([]addonsv1alpha1.ZarfPackageProxy, len(clusters.Items))
	for i := range clusters.Items {
		absorb(&proxies[i], &clusters.Items[i])
	}
	return proxies, nil
}

// proxiesReaching lists every proxy that can reach into namespace: the ZarfPackageProxies in it
// and every ClusterZarfPackageProxy.
func (r *ZarfPackageProxyReconciler) proxiesReaching(ctx context.Context, namespace string) ([]addonsv1alpha1.ZarfPackageProxy, error) {
	proxies, err := r.listProxies(ctx, namespace)
	if err != nil {
		return nil, err
	}
	clusters, err := r.listProxies(ctx, "")
	return append(proxies, clusters...), err
}

func (r *ZarfPackageProxyReconciler) updateProxy(ctx context.Context, proxy *addonsv1alpha1.ZarfPackageProxy) error {
	obj := stored(proxy)
	if err := r.Update(ctx, obj); err != nil {
		return err
	}
	absorb(proxy, obj)
	return nil
}

func (r *ZarfPackageProxyReconciler) patchProxyStatus(ctx context.Context, proxy, before *addonsv1alpha1.ZarfPackageProxy) error {
	obj := stored(proxy)
	if err := r.patchStatus(ctx, obj, stored(before)); err != nil {
		return err
	}
	absorb(proxy, obj)
	return nil
}
