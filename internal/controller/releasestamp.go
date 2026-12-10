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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
)

// stampReleases converges the proxy's releases onto its matched clusters: one release per
// stampable cluster, in the cluster's namespace, controller-owned by the Cluster (never the
// proxy - §8B: GC deletes a dependent only when all owners are gone, so a second owner would
// stop Cluster deletion from collecting releases). Releases whose cluster no longer matches are
// deleted; §8's finalizer machinery (finalizeReleases) decides uninstall-vs-orphan from the
// proxy's deletionPolicy.
func (r *ZarfPackageProxyReconciler) stampReleases(ctx context.Context, proxy *addonsv1alpha1.ZarfPackageProxy, matched []clusterv1.Cluster) error {
	log := ctrl.LoggerFrom(ctx)

	// Existing releases realizing this proxy, keyed by cluster namespace/name. Found by their
	// spec, not by a name convention, so a hand-renamed release still counts (state-keyed).
	releases := &addonsv1alpha1.ZarfPackageReleaseList{}
	if err := r.List(ctx, releases); err != nil {
		return err
	}
	existing := map[string]*addonsv1alpha1.ZarfPackageRelease{}
	for i := range releases.Items {
		release := &releases.Items[i]
		if !realizes(release, client.ObjectKeyFromObject(proxy)) {
			continue
		}
		existing[release.Namespace+"/"+release.Spec.ClusterRef.Name] = release
	}

	for _, cluster := range matched {
		if !cluster.DeletionTimestamp.IsZero() {
			// §7A: never act toward a deleting cluster; its releases garbage-collect
			// through the Cluster ownerReference.
			delete(existing, cluster.Namespace+"/"+cluster.Name)
			continue
		}
		if !ptr.Deref(cluster.Status.Initialization.ControlPlaneInitialized, false) {
			// §6 step 1: stamp only once the control plane is initialized. The Cluster
			// watch re-enqueues this proxy when the status flips.
			delete(existing, cluster.Namespace+"/"+cluster.Name)
			continue
		}
		if clusterPaused(&cluster) {
			// Neither stamped nor un-matched while paused (pause.go).
			delete(existing, cluster.Namespace+"/"+cluster.Name)
			continue
		}
		if _, ok := existing[cluster.Namespace+"/"+cluster.Name]; ok {
			delete(existing, cluster.Namespace+"/"+cluster.Name)
			continue
		}

		release := &addonsv1alpha1.ZarfPackageRelease{
			ObjectMeta: metav1.ObjectMeta{
				// The removal finalizer rides along from birth where a removal is owed, so
				// a release deleted before its second reconcile still uninstalls (§8B).
				Finalizers: finalizersFor(proxy),
				// shortcut: <proxy>-<cluster> is not hash-truncated and can collide
				// ("a-b"+"c" vs "a"+"b-c"); adoption is spec-keyed so only creation
				// cares - add hashing when a fleet hits a 253-byte or colliding name.
				Name:      proxy.Name + "-" + cluster.Name,
				Namespace: cluster.Namespace,
			},
			Spec: addonsv1alpha1.ZarfPackageReleaseSpec{
				ClusterRef: corev1.LocalObjectReference{Name: cluster.Name},
				PackageProxyRef: addonsv1alpha1.ProxyReference{
					Name: proxy.Name,
				},
			},
		}
		if clusterScoped(proxy) {
			release.Spec.PackageProxyRef.Kind = addonsv1alpha1.ProxyKindCluster
		}
		// An external target's release records its credential secret and is owned by it, so
		// deleting the secret garbage-collects the release just as Cluster deletion does.
		// shortcut: a target flipping between CAPI- and secret-backed under one name keeps
		// its stale credentialSecretRef - the dedupe in matchClusters prevents coexistence;
		// handle migration if a fleet ever flips a live target.
		var owner client.Object = &cluster
		if secretName := cluster.Annotations[annotationExternalCredential]; secretName != "" {
			release.Spec.CredentialSecretRef = &corev1.LocalObjectReference{Name: secretName}
			owner = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
				Name:      secretName,
				Namespace: cluster.Namespace,
				UID:       cluster.UID, // the synthesized Cluster carries the secret's UID
			}}
		}
		if err := controllerutil.SetControllerReference(owner, release, r.Scheme()); err != nil {
			return err
		}
		if err := r.Create(ctx, release); err != nil {
			if apierrors.IsAlreadyExists(err) {
				// A release by this name realizes a different proxy or cluster; stamping
				// it would hijack it. Surface rather than overwrite.
				log.Info("release name already taken", "release", client.ObjectKeyFromObject(release))
				continue
			}
			return err
		}
		before := release.DeepCopy()
		release.Status.Phase = addonsv1alpha1.PhasePending
		if err := r.patchStatus(ctx, release, before); err != nil {
			return err
		}
		log.Info("stamped release", "release", client.ObjectKeyFromObject(release), "cluster", cluster.Name)
	}

	// Whatever is left no longer corresponds to a matched, stampable cluster. Deleting-cluster
	// and uninitialized entries were removed above, so this is the un-match path only.
	for _, release := range existing {
		if !release.DeletionTimestamp.IsZero() {
			continue
		}
		if err := r.Delete(ctx, release); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		log.Info("deleted un-matched release", "release", client.ObjectKeyFromObject(release))
	}
	return nil
}
