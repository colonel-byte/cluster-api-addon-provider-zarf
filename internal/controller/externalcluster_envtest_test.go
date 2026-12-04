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

//go:build envtest

package controller

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
	"github.com/colonel-byte/cluster-api-addon-provider-zarf/internal/envtest"
)

// TestExternalClusterTargets walks the external (non-CAPI) target lifecycle against a real API
// server: a typed <name>-admin-cred secret stamps a secret-owned release carrying
// credentialSecretRef, an untyped secret does not match, a CAPI Cluster shadows a same-name
// secret, label un-match deletes the release, and a gone secret lets the removal finalizer go
// without an uninstall (§7C mirror).
func TestExternalClusterTargets(t *testing.T) {
	c := envtest.Client(t)
	ctx := t.Context()

	newProxy := func(t *testing.T, ns string) (*addonsv1alpha1.ZarfPackageProxy, func(t *testing.T)) {
		t.Helper()
		proxy := &addonsv1alpha1.ZarfPackageProxy{
			ObjectMeta: metav1.ObjectMeta{Name: "ext", Namespace: ns},
			Spec: addonsv1alpha1.ZarfPackageProxySpec{
				ClusterSelector:  metav1.LabelSelector{MatchLabels: map[string]string{"tier": "edge"}},
				ExternalClusters: true,
				Package: &addonsv1alpha1.ZarfPackageSource{
					Repository: "registry.internal/zarf/baseline",
					Version:    "1.0.0",
				},
			},
		}
		if err := c.Create(ctx, proxy); err != nil {
			t.Fatalf("unable to create the proxy: %v", err)
		}
		r := &ZarfPackageProxyReconciler{Client: c}
		req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "ext"}}
		return proxy, func(t *testing.T) {
			t.Helper()
			if _, err := r.Reconcile(ctx, req); err != nil {
				t.Fatalf("Reconcile: %v", err)
			}
		}
	}
	newCredSecret := func(t *testing.T, ns, name string, secretType corev1.SecretType) *corev1.Secret {
		t.Helper()
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{"tier": "edge"}},
			Type:       secretType,
			Data:       map[string][]byte{kubeconfigSecretKey: envtest.Kubeconfig(t)},
		}
		if err := c.Create(ctx, secret); err != nil {
			t.Fatalf("unable to create the secret %s: %v", name, err)
		}
		return secret
	}

	t.Run("typed admin-cred secret stamps a secret-owned release", func(t *testing.T) {
		ns := envtest.Namespace(t, c)
		proxy, reconcile := newProxy(t, ns)
		secret := newCredSecret(t, ns, "edge-x-admin-cred", externalCredentialType)
		// An untyped look-alike must not become a target.
		newCredSecret(t, ns, "edge-y-admin-cred", corev1.SecretTypeOpaque)

		reconcile(t)
		release := &addonsv1alpha1.ZarfPackageRelease{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: "ext-edge-x"}, release); err != nil {
			t.Fatalf("expected a stamped release for the external target: %v", err)
		}
		if release.Spec.CredentialSecretRef == nil || release.Spec.CredentialSecretRef.Name != secret.Name {
			t.Fatalf("credentialSecretRef = %+v, want %s", release.Spec.CredentialSecretRef, secret.Name)
		}
		owner := metav1.GetControllerOf(release)
		if owner == nil || owner.Kind != "Secret" || owner.Name != secret.Name || owner.UID != secret.UID {
			t.Fatalf("release controller owner = %+v, want the credential Secret", owner)
		}
		if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: "ext"}, proxy); err != nil {
			t.Fatalf("re-reading the proxy: %v", err)
		}
		if !slices.Contains(proxy.Status.MatchingClusters, "edge-x") {
			t.Fatalf("status.matchingClusters = %v, want edge-x", proxy.Status.MatchingClusters)
		}
		if slices.Contains(proxy.Status.MatchingClusters, "edge-y") {
			t.Fatalf("an Opaque secret matched: %v", proxy.Status.MatchingClusters)
		}

		// Un-label the secret; the release un-matches and starts deleting.
		before := secret.DeepCopy()
		secret.Labels = nil
		if err := c.Patch(ctx, secret, client.MergeFrom(before)); err != nil {
			t.Fatalf("unable to relabel the secret: %v", err)
		}
		reconcile(t)
		if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: "ext-edge-x"}, release); err != nil {
			t.Fatalf("reading the un-matched release: %v", err)
		}
		if release.DeletionTimestamp.IsZero() {
			t.Fatal("expected the un-matched release to be deleting")
		}

		// Delete the secret while the removal finalizer holds the release: §7C teardown,
		// the finalizer lets go without a removal Job.
		if err := c.Delete(ctx, secret); err != nil {
			t.Fatalf("deleting the secret: %v", err)
		}
		reconcile(t)
		reconcile(t)
		if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: "ext-edge-x"}, release); !apierrors.IsNotFound(err) {
			t.Fatalf("expected the release gone once its secret is, got err=%v finalizers=%v", err, release.Finalizers)
		}
	})

	t.Run("a CAPI Cluster shadows a same-name credential secret", func(t *testing.T) {
		ns := envtest.Namespace(t, c)
		_, reconcile := newProxy(t, ns)
		newCredSecret(t, ns, "edge-1-admin-cred", externalCredentialType)
		cluster := &clusterv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "edge-1", Namespace: ns, Labels: map[string]string{"tier": "edge"}},
			Spec:       clusterv1.ClusterSpec{Paused: ptr.To(false)},
		}
		if err := c.Create(ctx, cluster); err != nil {
			t.Fatalf("unable to create the Cluster: %v", err)
		}
		before := cluster.DeepCopy()
		cluster.Status.Initialization = clusterv1.ClusterInitializationStatus{ControlPlaneInitialized: ptr.To(true)}
		if err := c.Status().Patch(ctx, cluster, client.MergeFrom(before)); err != nil {
			t.Fatalf("marking the control plane initialized: %v", err)
		}

		reconcile(t)
		releases := &addonsv1alpha1.ZarfPackageReleaseList{}
		if err := c.List(ctx, releases, client.InNamespace(ns)); err != nil {
			t.Fatalf("listing releases: %v", err)
		}
		if len(releases.Items) != 1 {
			t.Fatalf("got %d releases, want 1 (the Cluster shadows the secret)", len(releases.Items))
		}
		release := &releases.Items[0]
		if release.Spec.CredentialSecretRef != nil {
			t.Fatalf("credentialSecretRef = %+v, want nil for the Cluster-backed release", release.Spec.CredentialSecretRef)
		}
		if owner := metav1.GetControllerOf(release); owner == nil || owner.Kind != "Cluster" {
			t.Fatalf("release controller owner = %+v, want the Cluster", owner)
		}
	})

	t.Run("without the opt-in a typed secret does not match", func(t *testing.T) {
		ns := envtest.Namespace(t, c)
		proxy, reconcile := newProxy(t, ns)
		before := proxy.DeepCopy()
		proxy.Spec.ExternalClusters = false
		if err := c.Patch(ctx, proxy, client.MergeFrom(before)); err != nil {
			t.Fatalf("unable to clear the opt-in: %v", err)
		}
		newCredSecret(t, ns, "edge-z-admin-cred", externalCredentialType)

		reconcile(t)
		if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: "ext"}, proxy); err != nil {
			t.Fatalf("re-reading the proxy: %v", err)
		}
		if len(proxy.Status.MatchingClusters) != 0 {
			t.Fatalf("status.matchingClusters = %v, want none without the opt-in", proxy.Status.MatchingClusters)
		}
	})
}
