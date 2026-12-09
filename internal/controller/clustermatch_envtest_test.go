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
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
	"github.com/colonel-byte/cluster-api-addon-provider-zarf/internal/envtest"
)

// TestClusterMatching drives Reconcile against a real API server and checks what lands in
// status.matchingClusters. Each case gets its own namespaces, which is what isolates it.
func TestClusterMatching(t *testing.T) {
	c := envtest.Client(t)

	newCluster := func(t *testing.T, ns, name string, labels map[string]string) {
		t.Helper()
		cluster := &clusterv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels},
			Spec:       clusterv1.ClusterSpec{Paused: ptr.To(false)},
		}
		if err := c.Create(t.Context(), cluster); err != nil {
			t.Fatalf("unable to create Cluster %s/%s: %v", ns, name, err)
		}
	}
	tier := func(v string) map[string]string { return map[string]string{"tier": v} }

	tests := []struct {
		name string
		// selector applied to the proxy; nil means match-everything.
		selector map[string]string
		// clusterScoped runs the case as a ClusterZarfPackageProxy.
		clusterScoped bool
		// clusters to create: namespace ("own"/"other"), name, labels.
		clusters []struct {
			ns     string
			name   string
			labels map[string]string
		}
		// want are the expected status entries, with "own/" and "other/" standing for the two
		// namespaces created for the case.
		want []string
	}{
		{
			name:     "label match in own namespace",
			selector: tier("edge"),
			clusters: []struct {
				ns     string
				name   string
				labels map[string]string
			}{
				{
					ns:     "own",
					name:   "edge-1",
					labels: tier("edge"),
				},
				{
					ns:     "own",
					name:   "core-1",
					labels: tier("core"),
				},
			},
			want: []string{"edge-1"},
		},
		{
			name:     "empty selector matches every cluster in scope",
			selector: nil,
			clusters: []struct {
				ns     string
				name   string
				labels map[string]string
			}{
				{
					ns:     "own",
					name:   "a",
					labels: nil,
				},
				{
					ns:     "own",
					name:   "b",
					labels: tier("edge"),
				},
			},
			want: []string{"a", "b"},
		},
		{
			name:     "another namespace is out of a namespaced proxy's reach",
			selector: tier("edge"),
			clusters: []struct {
				ns     string
				name   string
				labels map[string]string
			}{
				{
					ns:     "other",
					name:   "edge-1",
					labels: tier("edge"),
				},
			},
			want: []string{},
		},
		{
			name:          "a cluster-scoped proxy reaches every namespace",
			selector:      tier("edge"),
			clusterScoped: true,
			clusters: []struct {
				ns     string
				name   string
				labels map[string]string
			}{
				{
					ns:     "own",
					name:   "edge-1",
					labels: tier("edge"),
				},
				{
					ns:     "other",
					name:   "edge-2",
					labels: tier("edge"),
				},
				{
					ns:     "other",
					name:   "core-1",
					labels: tier("core"),
				},
			},
			want: []string{"own/edge-1", "other/edge-2"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			own := envtest.Namespace(t, c)
			other := envtest.Namespace(t, c)
			resolve := func(ns string) string {
				if ns == "other" {
					return other
				}
				return own
			}

			// The cluster-scoped case must only see its own namespaces; scope its selector with
			// a label unique to this test run, which the namespace generateName already is.
			selector := metav1.LabelSelector{MatchLabels: tt.selector}
			for _, cl := range tt.clusters {
				labels := map[string]string{"test-run": own}
				for k, v := range cl.labels {
					labels[k] = v
				}
				newCluster(t, resolve(cl.ns), cl.name, labels)
			}
			if tt.selector != nil {
				selector.MatchLabels = map[string]string{"test-run": own}
				for k, v := range tt.selector {
					selector.MatchLabels[k] = v
				}
			}

			spec := addonsv1alpha1.ZarfPackageProxySpec{
				ClusterSelector: selector,
				Package: &addonsv1alpha1.ZarfPackageSource{
					Repository: "registry.internal/zarf/podinfo",
					Version:    "1.0.0",
				},
			}
			r := &ZarfPackageProxyReconciler{Client: c}
			// An empty request namespace is what names a ClusterZarfPackageProxy.
			req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: own, Name: "match-test"}}
			var obj client.Object = &addonsv1alpha1.ZarfPackageProxy{
				ObjectMeta: metav1.ObjectMeta{Name: req.Name, Namespace: own},
				Spec:       spec,
			}
			if tt.clusterScoped {
				req = ctrl.Request{NamespacedName: types.NamespacedName{Name: "match-test-" + own}}
				obj = &addonsv1alpha1.ClusterZarfPackageProxy{
					ObjectMeta: metav1.ObjectMeta{Name: req.Name},
					Spec:       spec,
				}
			}
			if err := c.Create(t.Context(), obj); err != nil {
				t.Fatalf("unable to create the proxy: %v", err)
			}
			if _, err := r.Reconcile(t.Context(), req); err != nil {
				t.Fatalf("Reconcile: %v", err)
			}

			proxy := &addonsv1alpha1.ZarfPackageProxy{}
			if err := r.getProxy(t.Context(), req.NamespacedName, proxy); err != nil {
				t.Fatalf("unable to re-read the proxy: %v", err)
			}
			want := make([]string, 0, len(tt.want))
			for _, w := range tt.want {
				if rest, ok := strings.CutPrefix(w, "other/"); ok {
					w = other + "/" + rest
				}
				if rest, ok := strings.CutPrefix(w, "own/"); ok {
					w = own + "/" + rest
				}
				want = append(want, w)
			}
			// Namespaces are generated, so which of the two sorts first is not fixed.
			slices.Sort(want)
			got := proxy.Status.MatchingClusters
			if got == nil {
				got = []string{}
			}
			if !slices.Equal(got, want) {
				t.Errorf("status.matchingClusters = %v, want %v", got, want)
			}
			if proxy.Status.ObservedGeneration != proxy.Generation {
				t.Errorf("status.observedGeneration = %d, want %d", proxy.Status.ObservedGeneration, proxy.Generation)
			}
		})
	}
}
