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
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
)

// externalCredentialType is the Secret type that enrolls an external (non-CAPI) cluster as a
// deploy target - the type, not the name, is the gate, so an unrelated secret can never become
// a target by naming accident. Mirrors CAPI's own cluster.x-k8s.io/secret typing.
const externalCredentialType corev1.SecretType = "creds.addons.colonel-byte.dev/zarf"

// externalCredentialSuffix is the naming convention for external credential secrets; the
// cluster name is the secret name with this suffix trimmed.
const externalCredentialSuffix = "-admin-cred"

// annotationExternalCredential marks a Cluster synthesized from an external credential Secret
// and carries the secret's name. In-memory only, between matchClusters and stampReleases - it
// is never written to the API server.
const annotationExternalCredential = "addons.colonel-byte.dev/internal.credential-secret"

// matchClusters lists the Clusters the proxy's selector currently matches, in name order.
//
// The selection scope is the proxy's own namespace plus whatever --cluster-namespaces permits
// (docs/dev/architecture.md §2C): the flag widens where the selector reaches, so a namespace the
// flag does not name simply is not searched - there is no per-proxy way to ask for more, which is
// why no CrossNamespaceNotEnabled condition arises here. An empty selector matches every Cluster
// in scope, the usual Kubernetes convention.
func (r *ZarfPackageProxyReconciler) matchClusters(ctx context.Context, proxy *addonsv1alpha1.ZarfPackageProxy) ([]clusterv1.Cluster, error) {
	selector, err := metav1.LabelSelectorAsSelector(&proxy.Spec.ClusterSelector)
	if err != nil {
		return nil, err
	}

	namespaces := r.selectionNamespaces(proxy.Namespace)

	var matched []clusterv1.Cluster
	list := func(opts ...client.ListOption) error {
		clusters := &clusterv1.ClusterList{}
		if err := r.List(ctx, clusters, append(opts, client.MatchingLabelsSelector{Selector: selector})...); err != nil {
			return err
		}
		matched = append(matched, clusters.Items...)
		return nil
	}
	if namespaces == nil {
		if err := list(); err != nil {
			return nil, err
		}
	} else {
		for _, ns := range namespaces {
			if err := list(client.InNamespace(ns)); err != nil {
				return nil, err
			}
		}
	}

	if proxy.Spec.ExternalClusters {
		external, err := r.matchExternalClusters(ctx, selector, namespaces)
		if err != nil {
			return nil, err
		}
		// A real Cluster and a same-name credential secret dedupe with the Cluster winning.
		capi := map[string]bool{}
		for _, cluster := range matched {
			capi[cluster.Namespace+"/"+cluster.Name] = true
		}
		for _, cluster := range external {
			if capi[cluster.Namespace+"/"+cluster.Name] {
				ctrl.LoggerFrom(ctx).Info("a CAPI Cluster shadows an external credential secret",
					"cluster", cluster.Namespace+"/"+cluster.Name,
					"secret", cluster.Annotations[annotationExternalCredential])
				continue
			}
			matched = append(matched, cluster)
		}
	}

	// The proxy's own namespace sorts first - its entries read bare in status.matchingClusters,
	// so they lead - then the rest by namespace.
	slices.SortFunc(matched, func(a, b clusterv1.Cluster) int {
		if a.Namespace != b.Namespace {
			switch proxy.Namespace {
			case a.Namespace:
				return -1
			case b.Namespace:
				return 1
			}
			return strings.Compare(a.Namespace, b.Namespace)
		}
		return strings.Compare(a.Name, b.Name)
	})
	return matched, nil
}

// selectionNamespaces is where a proxy's selector reaches: its own namespace plus whatever
// --cluster-namespaces permits; nil means every namespace, one unscoped list.
func (r *ZarfPackageProxyReconciler) selectionNamespaces(proxyNamespace string) []string {
	namespaces := []string{proxyNamespace}
	for _, ns := range r.ClusterNamespaces {
		if ns == "*" {
			return nil
		}
		if ns != proxyNamespace {
			namespaces = append(namespaces, ns)
		}
	}
	return namespaces
}

// matchExternalClusters lists the external credential Secrets the selector matches and
// synthesizes an in-memory Cluster per secret, so the rest of the pipeline keeps its
// []clusterv1.Cluster currency. The synthesized Cluster carries the secret's labels and
// annotations, its UID (for the release's owner reference), a true control-plane-initialized
// flag (there is no CAPI status to wait for), and the marker annotation naming the secret.
func (r *ZarfPackageProxyReconciler) matchExternalClusters(ctx context.Context, selector labels.Selector, namespaces []string) ([]clusterv1.Cluster, error) {
	var matched []clusterv1.Cluster
	list := func(opts ...client.ListOption) error {
		secrets := &corev1.SecretList{}
		if err := r.List(ctx, secrets, append(opts, client.MatchingLabelsSelector{Selector: selector})...); err != nil {
			return err
		}
		for i := range secrets.Items {
			secret := &secrets.Items[i]
			if secret.Type != externalCredentialType {
				continue
			}
			clusterName, ok := strings.CutSuffix(secret.Name, externalCredentialSuffix)
			if !ok || clusterName == "" {
				ctrl.LoggerFrom(ctx).Info("ignoring an external credential secret not named <cluster>-admin-cred",
					"secret", secret.Namespace+"/"+secret.Name)
				continue
			}
			annotations := map[string]string{annotationExternalCredential: secret.Name}
			for k, v := range secret.Annotations {
				annotations[k] = v
			}
			matched = append(matched, clusterv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name:              clusterName,
					Namespace:         secret.Namespace,
					UID:               secret.UID,
					Labels:            secret.Labels,
					Annotations:       annotations,
					DeletionTimestamp: secret.DeletionTimestamp,
				},
				Status: clusterv1.ClusterStatus{
					Initialization: clusterv1.ClusterInitializationStatus{
						ControlPlaneInitialized: ptr.To(true),
					},
				},
			})
		}
		return nil
	}
	if namespaces == nil {
		if err := list(); err != nil {
			return nil, err
		}
		return matched, nil
	}
	for _, ns := range namespaces {
		if err := list(client.InNamespace(ns)); err != nil {
			return nil, err
		}
	}
	return matched, nil
}

// clusterToProxies maps a Cluster event to every proxy whose selector could reach it: proxies in
// the Cluster's namespace always, and proxies elsewhere only when --cluster-namespaces lets them
// select into it. Routing only - the actual match re-runs in Reconcile.
func (r *ZarfPackageProxyReconciler) clusterToProxies(ctx context.Context, obj client.Object) []reconcile.Request {
	crossNamespace := false
	for _, ns := range r.ClusterNamespaces {
		if ns == "*" || ns == obj.GetNamespace() {
			crossNamespace = true
			break
		}
	}

	proxies := &addonsv1alpha1.ZarfPackageProxyList{}
	opts := []client.ListOption{}
	if !crossNamespace {
		opts = append(opts, client.InNamespace(obj.GetNamespace()))
	}
	if err := r.List(ctx, proxies, opts...); err != nil {
		return nil
	}

	requests := make([]reconcile.Request, 0, len(proxies.Items))
	for _, proxy := range proxies.Items {
		requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{
			Namespace: proxy.Namespace,
			Name:      proxy.Name,
		}})
	}
	return requests
}
