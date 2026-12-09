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
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
	"github.com/colonel-byte/cluster-api-addon-provider-zarf/internal/deployspec"
	"github.com/colonel-byte/cluster-api-addon-provider-zarf/internal/envtest"
	"github.com/colonel-byte/cluster-api-addon-provider-zarf/internal/resolver"
)

// TestClusterScopedProxy walks architecture.md §2C's split for a ClusterZarfPackageProxy: the
// release and its deploy spec land in the Cluster's namespace, values resolve there too, and the
// package's own references - the pull secret here - default to the controller's namespace and
// travel to the cluster's inside the deploy spec.
func TestClusterScopedProxy(t *testing.T) {
	c := envtest.Client(t)
	controllerNS := envtest.Namespace(t, c)
	clusterNS := envtest.Namespace(t, c)

	cluster := &clusterv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "pluto", Namespace: clusterNS, Labels: map[string]string{"test-run": clusterNS}},
		Spec:       clusterv1.ClusterSpec{Paused: ptr.To(false)},
	}
	if err := c.Create(t.Context(), cluster); err != nil {
		t.Fatalf("creating Cluster: %v", err)
	}
	before := cluster.DeepCopy()
	cluster.Status.Initialization = clusterv1.ClusterInitializationStatus{ControlPlaneInitialized: ptr.To(true)}
	if err := c.Status().Patch(t.Context(), cluster, client.MergeFrom(before)); err != nil {
		t.Fatalf("patching Cluster status: %v", err)
	}

	if err := c.Create(t.Context(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "registry-creds", Namespace: controllerNS},
		Type:       corev1.SecretTypeDockerConfigJson,
		Data:       map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{"registry.internal":{"auth":"cGxhdGZvcm0="}}}`)},
	}); err != nil {
		t.Fatalf("creating the pull secret: %v", err)
	}
	if err := c.Create(t.Context(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "app-values", Namespace: clusterNS},
		Data:       map[string]string{"values.yaml": "planet: pluto-only\n"},
	}); err != nil {
		t.Fatalf("creating the values ConfigMap: %v", err)
	}

	// Cluster-scoped objects outlive the test's namespaces, so the name is unique to the run
	// and the selector reaches only this run's Cluster.
	name := "fleet-" + clusterNS
	created := &addonsv1alpha1.ClusterZarfPackageProxy{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: addonsv1alpha1.ZarfPackageProxySpec{
			ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"test-run": clusterNS}},
			Package: &addonsv1alpha1.ZarfPackageSource{
				Repository:    "registry.internal/zarf/app",
				Version:       "1.0.0",
				PullSecretRef: &addonsv1alpha1.NamespacedReference{Name: "registry-creds"},
			},
			ValuesFrom: []addonsv1alpha1.ValuesSource{
				{
					Kind: addonsv1alpha1.ValuesReferenceKindConfigMap,
					Name: "app-values",
				},
			},
		},
	}
	if err := c.Create(t.Context(), created); err != nil {
		t.Fatalf("creating the cluster-scoped proxy: %v", err)
	}

	stub := &stubResolver{
		result:    resolver.Result{Digest: "sha256:feed", APIVersion: "v1beta1"},
		tagDigest: "sha256:feed",
	}
	r := &ZarfPackageProxyReconciler{Client: c, Resolver: stub, Namespace: controllerNS}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: name}}
	for range 2 {
		if _, err := r.Reconcile(t.Context(), req); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
	}

	if err := c.Get(t.Context(), req.NamespacedName, created); err != nil {
		t.Fatalf("re-reading the proxy: %v", err)
	}
	if !meta.IsStatusConditionTrue(created.Status.Conditions, addonsv1alpha1.ConditionPackageResolved) {
		t.Fatalf("PackageResolved = %+v, want True",
			meta.FindStatusCondition(created.Status.Conditions, addonsv1alpha1.ConditionPackageResolved))
	}
	if len(stub.lastOpts.DockerConfigJSON) == 0 {
		t.Fatal("resolution ran without the pull secret from the controller's namespace")
	}
	if want := []string{clusterNS + "/pluto"}; len(created.Status.MatchingClusters) != 1 || created.Status.MatchingClusters[0] != want[0] {
		t.Fatalf("status.matchingClusters = %v, want %v", created.Status.MatchingClusters, want)
	}

	release := &addonsv1alpha1.ZarfPackageRelease{}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: clusterNS, Name: name + "-pluto"}, release); err != nil {
		t.Fatalf("the release is not in the Cluster's namespace: %v", err)
	}
	if ref := release.Spec.PackageProxyRef; ref.Kind != addonsv1alpha1.ProxyKindCluster || ref.Name != name {
		t.Fatalf("packageProxyRef = %+v, want %s/%s", ref, addonsv1alpha1.ProxyKindCluster, name)
	}

	specSecret := &corev1.Secret{}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: clusterNS, Name: release.Name + "-deploy-spec"}, specSecret); err != nil {
		t.Fatalf("the deploy spec is not in the Cluster's namespace: %v", err)
	}
	if doc := string(specSecret.Data[deployspec.FileName]); !strings.Contains(doc, "pluto-only") {
		t.Fatalf("deploy spec carries no values from the Cluster's namespace:\n%s", doc)
	}
	if !strings.Contains(string(specSecret.Data[deployspec.DockerConfigFileName]), "registry.internal") {
		t.Fatal("deploy spec carries no registry credentials, so the pod could not pull what the controller resolved")
	}

	// Deletion runs through the proxy finalizer on the stored kind, and takes the release along.
	if err := c.Delete(t.Context(), created); err != nil {
		t.Fatalf("deleting the proxy: %v", err)
	}
	for range 3 {
		if _, err := r.Reconcile(t.Context(), req); err != nil {
			t.Fatalf("Reconcile on deletion: %v", err)
		}
	}
	if err := c.Get(t.Context(), req.NamespacedName, created); client.IgnoreNotFound(err) != nil || err == nil {
		t.Fatalf("the proxy outlived its deletion: err=%v finalizers=%v", err, created.Finalizers)
	}
}
