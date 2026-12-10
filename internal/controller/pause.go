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

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
)

// Pause is Cluster API's contract for "hands off" (architecture.md §9): `clusterctl move` pauses
// every Cluster before it copies and force-deletes their objects, and a controller that keeps
// acting meanwhile re-adds the finalizers clusterctl strips - which here ends in a removal Job
// uninstalling a package from a cluster that was only changing management clusters.
//
// Written out rather than imported from sigs.k8s.io/cluster-api/util/annotations: that is the
// main CAPI module, which docs/agent/choice-capi-client.md keeps out of the vendor tree.

// paused reports whether obj carries the cluster.x-k8s.io/paused annotation. On a proxy it holds
// the whole proxy; on an external credential Secret it holds that one target.
func paused(obj metav1.Object) bool {
	_, ok := obj.GetAnnotations()[clusterv1.PausedAnnotation]
	return ok
}

// clusterPaused reports whether cluster is paused, by spec.paused or by the annotation. A
// Cluster synthesized from an external credential Secret carries the Secret's annotations.
func clusterPaused(cluster *clusterv1.Cluster) bool {
	return ptr.Deref(cluster.Spec.Paused, false) || paused(cluster)
}

// releaseHeld reports whether release's target - its Cluster, or its credential Secret - is
// paused. A target that is gone holds nothing: §7C's teardown rules decide that case.
func (r *ZarfPackageProxyReconciler) releaseHeld(ctx context.Context, release *addonsv1alpha1.ZarfPackageRelease) (bool, error) {
	key := client.ObjectKey{Namespace: release.Namespace, Name: release.Spec.ClusterRef.Name}
	if ref := release.Spec.CredentialSecretRef; ref != nil {
		secret := &corev1.Secret{}
		key.Name = ref.Name
		if err := r.Get(ctx, key, secret); err != nil {
			return false, client.IgnoreNotFound(err)
		}
		return paused(secret), nil
	}
	cluster := &clusterv1.Cluster{}
	if err := r.Get(ctx, key, cluster); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	return clusterPaused(cluster), nil
}
