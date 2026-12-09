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
	"cmp"
	"context"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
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

// matchClusters lists the Clusters the proxy's selector currently matches, in namespace then
// name order.
//
// The selection scope follows the kind (docs/dev/architecture.md §2C): a ZarfPackageProxy
// reaches its own namespace and nothing else, a ClusterZarfPackageProxy reaches every namespace.
// An empty selector matches every Cluster in scope, the usual Kubernetes convention.
func (r *ZarfPackageProxyReconciler) matchClusters(ctx context.Context, proxy *addonsv1alpha1.ZarfPackageProxy) ([]clusterv1.Cluster, error) {
	selector, err := metav1.LabelSelectorAsSelector(&proxy.Spec.ClusterSelector)
	if err != nil {
		return nil, err
	}

	// InNamespace("") is every namespace, which is exactly a cluster-scoped proxy's reach.
	scope := client.InNamespace(proxy.Namespace)

	clusters := &clusterv1.ClusterList{}
	if err := r.List(ctx, clusters, scope, client.MatchingLabelsSelector{Selector: selector}); err != nil {
		return nil, err
	}
	matched := clusters.Items

	if proxy.Spec.ExternalClusters {
		external, err := r.matchExternalClusters(ctx, selector, scope)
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

	slices.SortFunc(matched, func(a, b clusterv1.Cluster) int {
		return cmp.Or(strings.Compare(a.Namespace, b.Namespace), strings.Compare(a.Name, b.Name))
	})
	return matched, nil
}

// matchExternalClusters lists the external credential Secrets the selector matches and
// synthesizes an in-memory Cluster per secret, so the rest of the pipeline keeps its
// []clusterv1.Cluster currency. The synthesized Cluster carries the secret's labels and
// annotations, its UID (for the release's owner reference), a true control-plane-initialized
// flag (there is no CAPI status to wait for), and the marker annotation naming the secret.
func (r *ZarfPackageProxyReconciler) matchExternalClusters(ctx context.Context, selector labels.Selector, scope client.InNamespace) ([]clusterv1.Cluster, error) {
	var matched []clusterv1.Cluster
	{
		secrets := &corev1.SecretList{}
		if err := r.List(ctx, secrets, scope, client.MatchingLabelsSelector{Selector: selector}); err != nil {
			return nil, err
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
	}
	return matched, nil
}

// clusterToProxies maps a Cluster event to every proxy whose selector could reach it: the
// ZarfPackageProxies in the Cluster's namespace and every ClusterZarfPackageProxy. Routing only -
// the actual match re-runs in Reconcile.
func (r *ZarfPackageProxyReconciler) clusterToProxies(ctx context.Context, obj client.Object) []reconcile.Request {
	proxies, err := r.proxiesReaching(ctx, obj.GetNamespace())
	if err != nil {
		return nil
	}
	requests := make([]reconcile.Request, 0, len(proxies))
	for i := range proxies {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&proxies[i])})
	}
	return requests
}
