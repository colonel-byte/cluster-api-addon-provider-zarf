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
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
	"github.com/colonel-byte/cluster-api-addon-provider-zarf/internal/envtest"
	"github.com/colonel-byte/cluster-api-addon-provider-zarf/internal/resolver"
)

// TestPauseHoldsTheController replays what `clusterctl move` does to the source management
// cluster - pause the Cluster, strip a release's finalizers, delete it - and asserts the
// controller does not fight any step of it. The failure this guards is not cosmetic: re-adding
// the removal finalizer between clusterctl's strip and its delete uninstalls the package.
func TestPauseHoldsTheController(t *testing.T) {
	c := envtest.Client(t)
	ns := envtest.Namespace(t, c)
	ctx := t.Context()

	cluster := &clusterv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "edge-1", Namespace: ns, Labels: map[string]string{"tier": "edge"}},
		Spec:       clusterv1.ClusterSpec{Paused: ptr.To(false)},
	}
	if err := c.Create(ctx, cluster); err != nil {
		t.Fatalf("creating the Cluster: %v", err)
	}
	clusterBefore := cluster.DeepCopy()
	cluster.Status.Initialization = clusterv1.ClusterInitializationStatus{ControlPlaneInitialized: ptr.To(true)}
	if err := c.Status().Patch(ctx, cluster, client.MergeFrom(clusterBefore)); err != nil {
		t.Fatalf("marking the control plane initialized: %v", err)
	}
	setPaused := func(t *testing.T, value bool) {
		t.Helper()
		before := cluster.DeepCopy()
		cluster.Spec.Paused = ptr.To(value)
		if err := c.Patch(ctx, cluster, client.MergeFrom(before)); err != nil {
			t.Fatalf("setting spec.paused=%t: %v", value, err)
		}
	}

	// The default deletionPolicy is Delete, so every release owes a removal.
	proxy := &addonsv1alpha1.ZarfPackageProxy{
		ObjectMeta: metav1.ObjectMeta{Name: "held", Namespace: ns},
		Spec: addonsv1alpha1.ZarfPackageProxySpec{
			ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"tier": "edge"}},
			Package: &addonsv1alpha1.ZarfPackageSource{
				Repository: "registry.internal/zarf/held",
				Version:    "1.0.0",
			},
		},
	}
	if err := c.Create(ctx, proxy); err != nil {
		t.Fatalf("creating the proxy: %v", err)
	}
	r := &ZarfPackageProxyReconciler{
		Client:      c,
		Resolver:    &stubResolver{result: resolver.Result{Digest: "sha256:aaaa", Name: "held", APIVersion: "v1beta1"}, tagDigest: "sha256:aaaa"},
		DeployImage: "registry.internal/caapz:test",
		CachePath:   "/var/lib/caapz/cache",
	}
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(proxy)}
	reconcile := func(t *testing.T) {
		t.Helper()
		for range 2 {
			if _, err := r.Reconcile(ctx, req); err != nil {
				t.Fatalf("reconciling: %v", err)
			}
		}
	}
	releaseKey := types.NamespacedName{Namespace: ns, Name: "held-edge-1"}

	reconcile(t)
	release := &addonsv1alpha1.ZarfPackageRelease{}
	if err := c.Get(ctx, releaseKey, release); err != nil {
		t.Fatalf("reading the stamped release: %v", err)
	}
	if len(release.Finalizers) == 0 {
		t.Fatal("the release carries no removal finalizer, so this test would prove nothing")
	}

	t.Run("a paused cluster's release is not re-finalized, removed, or re-stamped", func(t *testing.T) {
		setPaused(t, true)
		before := release.DeepCopy()
		release.Finalizers = nil
		if err := c.Patch(ctx, release, client.MergeFrom(before)); err != nil {
			t.Fatalf("stripping the release's finalizers: %v", err)
		}
		reconcile(t)
		if err := c.Get(ctx, releaseKey, release); err != nil {
			t.Fatalf("re-reading the release: %v", err)
		}
		if len(release.Finalizers) != 0 {
			t.Fatalf("the controller re-added %v to a paused cluster's release", release.Finalizers)
		}

		if err := c.Delete(ctx, release); err != nil {
			t.Fatalf("deleting the release: %v", err)
		}
		reconcile(t)
		if err := c.Get(ctx, releaseKey, release); !apierrors.IsNotFound(err) {
			t.Fatalf("the release was re-stamped for a paused cluster (err=%v)", err)
		}
		jobs := &batchv1.JobList{}
		if err := c.List(ctx, jobs, client.InNamespace(ns)); err != nil {
			t.Fatalf("listing Jobs: %v", err)
		}
		if len(jobs.Items) != 0 {
			t.Fatalf("the controller ran %s toward a paused cluster", jobs.Items[0].Name)
		}
	})

	t.Run("unpausing resumes", func(t *testing.T) {
		setPaused(t, false)
		reconcile(t)
		if err := c.Get(ctx, releaseKey, release); err != nil {
			t.Fatalf("the release was not re-stamped after unpausing: %v", err)
		}
	})

	t.Run("a paused proxy is left alone", func(t *testing.T) {
		if err := c.Get(ctx, req.NamespacedName, proxy); err != nil {
			t.Fatalf("re-reading the proxy: %v", err)
		}
		before := proxy.DeepCopy()
		proxy.Annotations = map[string]string{clusterv1.PausedAnnotation: ""}
		proxy.Finalizers = nil
		if err := c.Patch(ctx, proxy, client.MergeFrom(before)); err != nil {
			t.Fatalf("pausing the proxy: %v", err)
		}
		reconcile(t)
		if err := c.Get(ctx, req.NamespacedName, proxy); err != nil {
			t.Fatalf("re-reading the proxy: %v", err)
		}
		if len(proxy.Finalizers) != 0 {
			t.Fatalf("the controller re-added %v to a paused proxy", proxy.Finalizers)
		}
	})
}
