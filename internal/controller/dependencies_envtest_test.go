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
	"fmt"
	"slices"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
	"github.com/colonel-byte/cluster-api-addon-provider-zarf/internal/envtest"
)

// newTestProxy creates a proxy selecting tier=edge clusters.
// proxyRefs turns names into dependency references of the default kind - a peer of the
// referring proxy.
func proxyRefs(names ...string) []addonsv1alpha1.DependencyReference {
	refs := make([]addonsv1alpha1.DependencyReference, 0, len(names))
	for _, name := range names {
		refs = append(refs, addonsv1alpha1.DependencyReference{Name: name})
	}
	return refs
}

func newTestProxy(t *testing.T, c client.Client, ns, name string, dependsOn []addonsv1alpha1.DependencyReference) {
	t.Helper()
	proxy := &addonsv1alpha1.ZarfPackageProxy{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: addonsv1alpha1.ZarfPackageProxySpec{
			ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"tier": "edge"}},
			Package: &addonsv1alpha1.ZarfPackageSource{
				Repository: "registry.internal/zarf/" + name,
				Version:    "1.0.0",
			},
			DependsOn: dependsOn,
		},
	}
	if err := c.Create(t.Context(), proxy); err != nil {
		t.Fatalf("unable to create proxy %s: %v", name, err)
	}
}

// newInitializedCluster creates a tier=edge cluster with its control plane marked initialized.
func newInitializedCluster(t *testing.T, c client.Client, ns, name string) {
	t.Helper()
	cluster := &clusterv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{"tier": "edge"}},
		Spec:       clusterv1.ClusterSpec{Paused: ptr.To(false)},
	}
	if err := c.Create(t.Context(), cluster); err != nil {
		t.Fatalf("unable to create the Cluster: %v", err)
	}
	before := cluster.DeepCopy()
	cluster.Status.Initialization = clusterv1.ClusterInitializationStatus{ControlPlaneInitialized: ptr.To(true)}
	if err := c.Status().Patch(t.Context(), cluster, client.MergeFrom(before)); err != nil {
		t.Fatalf("unable to mark the control plane initialized: %v", err)
	}
}

// TestDependencyReferenceAdmission drives the CEL rules on a dependsOn entry against a real API
// server: exactly one of name and selector, and matchPolicy only beside selector.
func TestDependencyReferenceAdmission(t *testing.T) {
	c := envtest.Client(t)
	ns := envtest.Namespace(t, c)

	selector := &metav1.LabelSelector{MatchLabels: map[string]string{"addon.zarf.dev/role": "csi"}}
	tests := []struct {
		name    string
		entry   addonsv1alpha1.DependencyReference
		invalid bool
	}{
		{
			name: "a name entry",
			entry: addonsv1alpha1.DependencyReference{
				Name: "csi",
			},
		},
		{
			name: "the cluster proxy kind",
			entry: addonsv1alpha1.DependencyReference{
				Kind: addonsv1alpha1.DependencyKindClusterPackageProxy,
				Name: "csi",
			},
		},
		{
			name: "a kind outside the enum",
			entry: addonsv1alpha1.DependencyReference{
				Kind: "ZarfPackageBundle",
				Name: "csi",
			},
			invalid: true,
		},
		{
			name: "a selector entry",
			entry: addonsv1alpha1.DependencyReference{
				Selector: selector,
			},
		},
		{
			name: "a selector entry with a match policy",
			entry: addonsv1alpha1.DependencyReference{
				Selector:    selector,
				MatchPolicy: addonsv1alpha1.DependencyMatchAll,
			},
		},
		{
			name: "name and selector together",
			entry: addonsv1alpha1.DependencyReference{
				Name:     "csi",
				Selector: selector,
			},
			invalid: true,
		},
		{
			name:    "neither name nor selector",
			entry:   addonsv1alpha1.DependencyReference{},
			invalid: true,
		},
		{
			name: "a match policy on a name entry",
			entry: addonsv1alpha1.DependencyReference{
				Name:        "csi",
				MatchPolicy: addonsv1alpha1.DependencyMatchAny,
			},
			invalid: true,
		},
	}

	for i, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			proxy := &addonsv1alpha1.ZarfPackageProxy{
				ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("admission-%d", i), Namespace: ns},
				Spec: addonsv1alpha1.ZarfPackageProxySpec{
					ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"tier": "edge"}},
					Package: &addonsv1alpha1.ZarfPackageSource{
						Repository: "registry.internal/zarf/admission",
						Version:    "1.0.0",
					},
					DependsOn: []addonsv1alpha1.DependencyReference{test.entry},
				},
			}
			err := c.Create(t.Context(), proxy)
			if test.invalid && !apierrors.IsInvalid(err) {
				t.Fatalf("create = %v, want an Invalid rejection", err)
			}
			if !test.invalid && err != nil {
				t.Fatalf("create: %v", err)
			}
		})
	}
}

// TestClusterProxyDependencyKindAdmission drives the rule only a ClusterZarfPackageProxy
// carries: it cannot name a namespaced ZarfPackageProxy, and an entry with no kind is stored
// without one rather than stamped with a default the rule would then refuse.
func TestClusterProxyDependencyKindAdmission(t *testing.T) {
	c := envtest.Client(t)
	ns := envtest.Namespace(t, c)

	tests := []struct {
		name    string
		kind    addonsv1alpha1.DependencyKind
		invalid bool
	}{
		{
			name: "no kind",
			kind: "",
		},
		{
			name: "its own kind",
			kind: addonsv1alpha1.DependencyKindClusterPackageProxy,
		},
		{
			name:    "the namespaced kind",
			kind:    addonsv1alpha1.DependencyKindPackageProxy,
			invalid: true,
		},
	}

	for i, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Cluster-scoped objects outlive the test's namespace, so the name is unique to
			// the run; the selector matches no Cluster.
			proxy := &addonsv1alpha1.ClusterZarfPackageProxy{
				ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("admission-%d-%s", i, ns)},
				Spec: addonsv1alpha1.ZarfPackageProxySpec{
					ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"test-run": ns}},
					Package: &addonsv1alpha1.ZarfPackageSource{
						Repository: "registry.internal/zarf/admission",
						Version:    "1.0.0",
					},
					DependsOn: []addonsv1alpha1.DependencyReference{
						{
							Kind: test.kind,
							Name: "csi",
						},
					},
				},
			}
			err := c.Create(t.Context(), proxy)
			if test.invalid {
				if !apierrors.IsInvalid(err) {
					t.Fatalf("create = %v, want an Invalid rejection", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			if got := proxy.Spec.DependsOn[0].Kind; got != test.kind {
				t.Fatalf("stored kind = %q, want %q", got, test.kind)
			}
		})
	}
}

// TestDependencyVerdicts drives the §5B verdict table against a real API server: one initialized
// cluster, one dependent proxy, and a dependency walked through absent → non-matching → pending →
// deployed.
func TestDependencyVerdicts(t *testing.T) {
	c := envtest.Client(t)
	ns := envtest.Namespace(t, c)

	cluster := &clusterv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "edge-1", Namespace: ns, Labels: map[string]string{"tier": "edge"}},
		Spec:       clusterv1.ClusterSpec{Paused: ptr.To(false)},
	}
	if err := c.Create(t.Context(), cluster); err != nil {
		t.Fatalf("unable to create the Cluster: %v", err)
	}
	before := cluster.DeepCopy()
	cluster.Status.Initialization = clusterv1.ClusterInitializationStatus{ControlPlaneInitialized: ptr.To(true)}
	if err := c.Status().Patch(t.Context(), cluster, client.MergeFrom(before)); err != nil {
		t.Fatalf("unable to mark the control plane initialized: %v", err)
	}

	newTestProxy(t, c, ns, "logging", proxyRefs("csi"))

	r := &ZarfPackageProxyReconciler{Client: c}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "logging"}}
	verdict := func(t *testing.T) *metav1.Condition {
		t.Helper()
		if _, err := r.Reconcile(t.Context(), req); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
		release := &addonsv1alpha1.ZarfPackageRelease{}
		key := types.NamespacedName{Namespace: ns, Name: "logging-edge-1"}
		if err := c.Get(t.Context(), key, release); err != nil {
			t.Fatalf("unable to read the dependent release: %v", err)
		}
		condition := meta.FindStatusCondition(release.Status.Conditions, addonsv1alpha1.ConditionDependenciesSatisfied)
		if condition == nil {
			t.Fatal("no DependenciesSatisfied condition on the dependent release")
		}
		return condition
	}

	// The dependency proxy does not exist.
	if got := verdict(t); got.Status != metav1.ConditionFalse || got.Reason != addonsv1alpha1.ReasonDependencyNotFound {
		t.Fatalf("verdict = %s/%s, want False/%s", got.Status, got.Reason, addonsv1alpha1.ReasonDependencyNotFound)
	}

	// It exists but its selector never matches this cluster.
	csi := &addonsv1alpha1.ZarfPackageProxy{
		ObjectMeta: metav1.ObjectMeta{Name: "csi", Namespace: ns},
		Spec: addonsv1alpha1.ZarfPackageProxySpec{
			ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"tier": "core"}},
			Package: &addonsv1alpha1.ZarfPackageSource{
				Repository: "registry.internal/zarf/csi",
				Version:    "1.0.0",
			},
		},
	}
	if err := c.Create(t.Context(), csi); err != nil {
		t.Fatalf("unable to create the csi proxy: %v", err)
	}
	if got := verdict(t); got.Status != metav1.ConditionFalse || got.Reason != addonsv1alpha1.ReasonDependencyNotApplicable {
		t.Fatalf("verdict = %s/%s, want False/%s", got.Status, got.Reason, addonsv1alpha1.ReasonDependencyNotApplicable)
	}

	// It matches, but its release is pending.
	beforeSelector := csi.DeepCopy()
	csi.Spec.ClusterSelector = metav1.LabelSelector{MatchLabels: map[string]string{"tier": "edge"}}
	if err := c.Patch(t.Context(), csi, client.MergeFrom(beforeSelector)); err != nil {
		t.Fatalf("unable to relabel the csi selector: %v", err)
	}
	csiReq := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "csi"}}
	if _, err := r.Reconcile(t.Context(), csiReq); err != nil {
		t.Fatalf("Reconcile csi: %v", err)
	}
	if got := verdict(t); got.Status != metav1.ConditionFalse || got.Reason != addonsv1alpha1.ReasonWaitingForDependency {
		t.Fatalf("verdict = %s/%s, want False/%s", got.Status, got.Reason, addonsv1alpha1.ReasonWaitingForDependency)
	}

	// Its release deploys; the dependent is satisfied.
	csiRelease := &addonsv1alpha1.ZarfPackageRelease{}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "csi-edge-1"}, csiRelease); err != nil {
		t.Fatalf("unable to read the csi release: %v", err)
	}
	beforePhase := csiRelease.DeepCopy()
	csiRelease.Status.Phase = addonsv1alpha1.PhaseDeployed
	if err := c.Status().Patch(t.Context(), csiRelease, client.MergeFrom(beforePhase)); err != nil {
		t.Fatalf("unable to mark the csi release deployed: %v", err)
	}
	if got := verdict(t); got.Status != metav1.ConditionTrue || got.Reason != addonsv1alpha1.ReasonDependenciesSatisfied {
		t.Fatalf("verdict = %s/%s, want True/%s", got.Status, got.Reason, addonsv1alpha1.ReasonDependenciesSatisfied)
	}
}

// TestClusterProxyDependencyVerdicts drives the §5B verdict table for a ZarfPackageProxy waiting
// on a ClusterZarfPackageProxy: absent, pending, deployed - and the release fan-out that carries
// the cluster-scoped proxy's phase change to its namespaced dependent.
func TestClusterProxyDependencyVerdicts(t *testing.T) {
	c := envtest.Client(t)
	ns := envtest.Namespace(t, c)

	// Cluster-scoped objects outlive the test's namespace, so the name is unique to the run and
	// the selector reaches only this run's Cluster.
	fleet := "fleet-" + ns
	cluster := &clusterv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "edge-1", Namespace: ns, Labels: map[string]string{"tier": "edge", "test-run": ns}},
		Spec:       clusterv1.ClusterSpec{Paused: ptr.To(false)},
	}
	if err := c.Create(t.Context(), cluster); err != nil {
		t.Fatalf("unable to create the Cluster: %v", err)
	}
	before := cluster.DeepCopy()
	cluster.Status.Initialization = clusterv1.ClusterInitializationStatus{ControlPlaneInitialized: ptr.To(true)}
	if err := c.Status().Patch(t.Context(), cluster, client.MergeFrom(before)); err != nil {
		t.Fatalf("unable to mark the control plane initialized: %v", err)
	}

	newTestProxy(t, c, ns, "logging", []addonsv1alpha1.DependencyReference{
		{
			Kind: addonsv1alpha1.DependencyKindClusterPackageProxy,
			Name: fleet,
		},
	})

	r := &ZarfPackageProxyReconciler{Client: c, Namespace: ns}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "logging"}}
	verdict := func(t *testing.T) *metav1.Condition {
		t.Helper()
		if _, err := r.Reconcile(t.Context(), req); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
		release := &addonsv1alpha1.ZarfPackageRelease{}
		key := types.NamespacedName{Namespace: ns, Name: "logging-edge-1"}
		if err := c.Get(t.Context(), key, release); err != nil {
			t.Fatalf("unable to read the dependent release: %v", err)
		}
		condition := meta.FindStatusCondition(release.Status.Conditions, addonsv1alpha1.ConditionDependenciesSatisfied)
		if condition == nil {
			t.Fatal("no DependenciesSatisfied condition on the dependent release")
		}
		return condition
	}

	// The cluster-scoped proxy does not exist.
	if got := verdict(t); got.Status != metav1.ConditionFalse || got.Reason != addonsv1alpha1.ReasonDependencyNotFound {
		t.Fatalf("verdict = %s/%s, want False/%s", got.Status, got.Reason, addonsv1alpha1.ReasonDependencyNotFound)
	}

	// It exists and matches, but its release is pending.
	if err := c.Create(t.Context(), &addonsv1alpha1.ClusterZarfPackageProxy{
		ObjectMeta: metav1.ObjectMeta{Name: fleet},
		Spec: addonsv1alpha1.ZarfPackageProxySpec{
			ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"test-run": ns}},
			Package: &addonsv1alpha1.ZarfPackageSource{
				Repository: "registry.internal/zarf/fleet",
				Version:    "1.0.0",
			},
		},
	}); err != nil {
		t.Fatalf("unable to create the cluster-scoped proxy: %v", err)
	}
	for range 2 {
		if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: types.NamespacedName{Name: fleet}}); err != nil {
			t.Fatalf("Reconcile the cluster-scoped proxy: %v", err)
		}
	}
	if got := verdict(t); got.Status != metav1.ConditionFalse || got.Reason != addonsv1alpha1.ReasonWaitingForDependency {
		t.Fatalf("verdict = %s/%s, want False/%s", got.Status, got.Reason, addonsv1alpha1.ReasonWaitingForDependency)
	}

	// Its release, in the Cluster's namespace, is what wakes the namespaced dependent.
	fleetRelease := &addonsv1alpha1.ZarfPackageRelease{}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: fleet + "-edge-1"}, fleetRelease); err != nil {
		t.Fatalf("unable to read the cluster-scoped proxy's release: %v", err)
	}
	if got := r.releaseToProxies(t.Context(), fleetRelease); !slices.Contains(got, req) {
		t.Fatalf("release fan-out = %v, want it to include %v", got, req)
	}

	// The release deploys; the dependent is satisfied.
	beforePhase := fleetRelease.DeepCopy()
	fleetRelease.Status.Phase = addonsv1alpha1.PhaseDeployed
	if err := c.Status().Patch(t.Context(), fleetRelease, client.MergeFrom(beforePhase)); err != nil {
		t.Fatalf("unable to mark the release deployed: %v", err)
	}
	if got := verdict(t); got.Status != metav1.ConditionTrue || got.Reason != addonsv1alpha1.ReasonDependenciesSatisfied {
		t.Fatalf("verdict = %s/%s, want True/%s", got.Status, got.Reason, addonsv1alpha1.ReasonDependenciesSatisfied)
	}
}

// TestSelectorDependencyVerdicts drives the §5B verdict table for a selector entry: no matching
// proxy, matches that never apply to this cluster, Any progression once one backend deploys, and
// All holding until every applicable backend has.
func TestSelectorDependencyVerdicts(t *testing.T) {
	c := envtest.Client(t)
	ns := envtest.Namespace(t, c)
	newInitializedCluster(t, c, ns, "edge-1")

	csiSelector := &metav1.LabelSelector{MatchLabels: map[string]string{"addon.zarf.dev/role": "csi"}}
	newTestProxy(t, c, ns, "postgres", []addonsv1alpha1.DependencyReference{
		{
			Selector: csiSelector,
		},
	})

	r := &ZarfPackageProxyReconciler{Client: c}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "postgres"}}
	verdict := func(t *testing.T) *metav1.Condition {
		t.Helper()
		if _, err := r.Reconcile(t.Context(), req); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
		release := &addonsv1alpha1.ZarfPackageRelease{}
		key := types.NamespacedName{Namespace: ns, Name: "postgres-edge-1"}
		if err := c.Get(t.Context(), key, release); err != nil {
			t.Fatalf("unable to read the dependent release: %v", err)
		}
		condition := meta.FindStatusCondition(release.Status.Conditions, addonsv1alpha1.ConditionDependenciesSatisfied)
		if condition == nil {
			t.Fatal("no DependenciesSatisfied condition on the dependent release")
		}
		return condition
	}
	newBackend := func(t *testing.T, name, tier string) *addonsv1alpha1.ZarfPackageProxy {
		t.Helper()
		backend := &addonsv1alpha1.ZarfPackageProxy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: ns,
				Labels:    map[string]string{"addon.zarf.dev/role": "csi"},
			},
			Spec: addonsv1alpha1.ZarfPackageProxySpec{
				ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"tier": tier}},
				Package: &addonsv1alpha1.ZarfPackageSource{
					Repository: "registry.internal/zarf/" + name,
					Version:    "1.0.0",
				},
			},
		}
		if err := c.Create(t.Context(), backend); err != nil {
			t.Fatalf("unable to create backend %s: %v", name, err)
		}
		return backend
	}
	deployBackend := func(t *testing.T, name string) {
		t.Helper()
		if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: name}}); err != nil {
			t.Fatalf("Reconcile %s: %v", name, err)
		}
		release := &addonsv1alpha1.ZarfPackageRelease{}
		if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: name + "-edge-1"}, release); err != nil {
			t.Fatalf("unable to read the %s release: %v", name, err)
		}
		before := release.DeepCopy()
		release.Status.Phase = addonsv1alpha1.PhaseDeployed
		if err := c.Status().Patch(t.Context(), release, client.MergeFrom(before)); err != nil {
			t.Fatalf("unable to mark the %s release deployed: %v", name, err)
		}
	}

	// Nothing carries the role label.
	if got := verdict(t); got.Status != metav1.ConditionFalse || got.Reason != addonsv1alpha1.ReasonDependencyNotFound {
		t.Fatalf("verdict = %s/%s, want False/%s", got.Status, got.Reason, addonsv1alpha1.ReasonDependencyNotFound)
	}

	// A backend matches the selector, but its clusterSelector never matches this cluster.
	ebs := newBackend(t, "csi-ebs", "core")
	if got := verdict(t); got.Status != metav1.ConditionFalse || got.Reason != addonsv1alpha1.ReasonDependencyNotApplicable {
		t.Fatalf("verdict = %s/%s, want False/%s", got.Status, got.Reason, addonsv1alpha1.ReasonDependencyNotApplicable)
	}

	// It applies here, but its release is pending.
	beforeSelector := ebs.DeepCopy()
	ebs.Spec.ClusterSelector = metav1.LabelSelector{MatchLabels: map[string]string{"tier": "edge"}}
	if err := c.Patch(t.Context(), ebs, client.MergeFrom(beforeSelector)); err != nil {
		t.Fatalf("unable to retarget csi-ebs: %v", err)
	}
	if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "csi-ebs"}}); err != nil {
		t.Fatalf("Reconcile csi-ebs: %v", err)
	}
	if got := verdict(t); got.Status != metav1.ConditionFalse || got.Reason != addonsv1alpha1.ReasonWaitingForDependency {
		t.Fatalf("verdict = %s/%s, want False/%s", got.Status, got.Reason, addonsv1alpha1.ReasonWaitingForDependency)
	}

	// Any: one deployed backend satisfies the entry, even beside a second pending one.
	deployBackend(t, "csi-ebs")
	newBackend(t, "csi-rook-ceph", "edge")
	if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "csi-rook-ceph"}}); err != nil {
		t.Fatalf("Reconcile csi-rook-ceph: %v", err)
	}
	if got := verdict(t); got.Status != metav1.ConditionTrue || got.Reason != addonsv1alpha1.ReasonDependenciesSatisfied {
		t.Fatalf("verdict = %s/%s, want True/%s", got.Status, got.Reason, addonsv1alpha1.ReasonDependenciesSatisfied)
	}

	// All: the pending backend holds the entry until it too deploys.
	postgres := &addonsv1alpha1.ZarfPackageProxy{}
	if err := c.Get(t.Context(), req.NamespacedName, postgres); err != nil {
		t.Fatalf("unable to read the dependent proxy: %v", err)
	}
	beforePolicy := postgres.DeepCopy()
	postgres.Spec.DependsOn[0].MatchPolicy = addonsv1alpha1.DependencyMatchAll
	if err := c.Patch(t.Context(), postgres, client.MergeFrom(beforePolicy)); err != nil {
		t.Fatalf("unable to set matchPolicy All: %v", err)
	}
	if got := verdict(t); got.Status != metav1.ConditionFalse || got.Reason != addonsv1alpha1.ReasonWaitingForDependency {
		t.Fatalf("verdict = %s/%s, want False/%s", got.Status, got.Reason, addonsv1alpha1.ReasonWaitingForDependency)
	}
	deployBackend(t, "csi-rook-ceph")
	if got := verdict(t); got.Status != metav1.ConditionTrue || got.Reason != addonsv1alpha1.ReasonDependenciesSatisfied {
		t.Fatalf("verdict = %s/%s, want True/%s", got.Status, got.Reason, addonsv1alpha1.ReasonDependenciesSatisfied)
	}
}

// TestSelectorDependencyCycle checks that a selector entry matching the proxy's own labels is a
// self-edge: DependenciesValid: False and nothing stamped, the §5C contract.
func TestSelectorDependencyCycle(t *testing.T) {
	c := envtest.Client(t)
	ns := envtest.Namespace(t, c)
	newInitializedCluster(t, c, ns, "edge-1")

	proxy := &addonsv1alpha1.ZarfPackageProxy{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "db",
			Namespace: ns,
			Labels:    map[string]string{"addon.zarf.dev/role": "db"},
		},
		Spec: addonsv1alpha1.ZarfPackageProxySpec{
			ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"tier": "edge"}},
			Package: &addonsv1alpha1.ZarfPackageSource{
				Repository: "registry.internal/zarf/db",
				Version:    "1.0.0",
			},
			DependsOn: []addonsv1alpha1.DependencyReference{
				{
					Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"addon.zarf.dev/role": "db"}},
				},
			},
		},
	}
	if err := c.Create(t.Context(), proxy); err != nil {
		t.Fatalf("unable to create the proxy: %v", err)
	}

	r := &ZarfPackageProxyReconciler{Client: c}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "db"}}
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if err := c.Get(t.Context(), req.NamespacedName, proxy); err != nil {
		t.Fatalf("unable to re-read the proxy: %v", err)
	}
	condition := meta.FindStatusCondition(proxy.Status.Conditions, addonsv1alpha1.ConditionDependenciesValid)
	if condition == nil || condition.Status != metav1.ConditionFalse || condition.Reason != addonsv1alpha1.ReasonDependencyCycle {
		t.Fatalf("DependenciesValid = %+v, want False/%s", condition, addonsv1alpha1.ReasonDependencyCycle)
	}
	releases := &addonsv1alpha1.ZarfPackageReleaseList{}
	if err := c.List(t.Context(), releases, client.InNamespace(ns)); err != nil {
		t.Fatalf("unable to list releases: %v", err)
	}
	if len(releases.Items) != 0 {
		t.Fatalf("a cycle member stamped %d releases, want 0", len(releases.Items))
	}
}

// TestDependencyCycle checks §5C: a cycle member reports DependenciesValid: False and stamps no
// release, and breaking the cycle clears both.
func TestDependencyCycle(t *testing.T) {
	c := envtest.Client(t)
	ns := envtest.Namespace(t, c)

	cluster := &clusterv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "edge-1", Namespace: ns, Labels: map[string]string{"tier": "edge"}},
		Spec:       clusterv1.ClusterSpec{Paused: ptr.To(false)},
	}
	if err := c.Create(t.Context(), cluster); err != nil {
		t.Fatalf("unable to create the Cluster: %v", err)
	}
	before := cluster.DeepCopy()
	cluster.Status.Initialization = clusterv1.ClusterInitializationStatus{ControlPlaneInitialized: ptr.To(true)}
	if err := c.Status().Patch(t.Context(), cluster, client.MergeFrom(before)); err != nil {
		t.Fatalf("unable to mark the control plane initialized: %v", err)
	}

	newTestProxy(t, c, ns, "a", proxyRefs("b"))
	newTestProxy(t, c, ns, "b", proxyRefs("a"))

	r := &ZarfPackageProxyReconciler{Client: c}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "a"}}
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	proxy := &addonsv1alpha1.ZarfPackageProxy{}
	if err := c.Get(t.Context(), req.NamespacedName, proxy); err != nil {
		t.Fatalf("unable to re-read the proxy: %v", err)
	}
	condition := meta.FindStatusCondition(proxy.Status.Conditions, addonsv1alpha1.ConditionDependenciesValid)
	if condition == nil || condition.Status != metav1.ConditionFalse || condition.Reason != addonsv1alpha1.ReasonDependencyCycle {
		t.Fatalf("DependenciesValid = %+v, want False/%s", condition, addonsv1alpha1.ReasonDependencyCycle)
	}
	releases := &addonsv1alpha1.ZarfPackageReleaseList{}
	if err := c.List(t.Context(), releases, client.InNamespace(ns)); err != nil {
		t.Fatalf("unable to list releases: %v", err)
	}
	if len(releases.Items) != 0 {
		t.Fatalf("a cycle member stamped %d releases, want 0", len(releases.Items))
	}

	// Break the cycle; the condition flips and the release stamps.
	b := &addonsv1alpha1.ZarfPackageProxy{}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "b"}, b); err != nil {
		t.Fatalf("unable to read proxy b: %v", err)
	}
	beforeB := b.DeepCopy()
	b.Spec.DependsOn = nil
	if err := c.Patch(t.Context(), b, client.MergeFrom(beforeB)); err != nil {
		t.Fatalf("unable to break the cycle: %v", err)
	}
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatalf("Reconcile after break: %v", err)
	}
	if err := c.Get(t.Context(), req.NamespacedName, proxy); err != nil {
		t.Fatalf("unable to re-read the proxy: %v", err)
	}
	condition = meta.FindStatusCondition(proxy.Status.Conditions, addonsv1alpha1.ConditionDependenciesValid)
	if condition == nil || condition.Status != metav1.ConditionTrue {
		t.Fatalf("DependenciesValid after break = %+v, want True", condition)
	}
	if err := c.List(t.Context(), releases, client.InNamespace(ns)); err != nil {
		t.Fatalf("unable to list releases: %v", err)
	}
	if len(releases.Items) != 1 {
		t.Fatalf("got %d releases after the cycle broke, want 1", len(releases.Items))
	}
}
