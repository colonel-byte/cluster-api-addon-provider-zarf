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
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
)

func TestProxyDependencies(t *testing.T) {
	// The proxies a selector entry resolves against: two CSI backends sharing a role label, and
	// one unlabeled bystander. They carry no namespace, which makes them
	// ClusterZarfPackageProxies - peers of the namespace-less proxy most cases use.
	namespaceProxies := []addonsv1alpha1.ZarfPackageProxy{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "csi-rook-ceph",
				Labels: map[string]string{"addon.zarf.dev/role": "csi"},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "csi-ebs",
				Labels: map[string]string{"addon.zarf.dev/role": "csi"},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "logging",
			},
		},
	}
	csiSelector := &metav1.LabelSelector{MatchLabels: map[string]string{"addon.zarf.dev/role": "csi"}}

	tests := []struct {
		name      string
		namespace string
		dependsOn []addonsv1alpha1.DependencyReference
		want      []string
		// wantNamespace is the namespace every edge resolves in; empty is cluster-scoped.
		wantNamespace string
		wantErr       bool
	}{
		{
			name: "the cluster kind on a cluster-scoped proxy is a peer edge",
			dependsOn: []addonsv1alpha1.DependencyReference{
				{
					Kind: addonsv1alpha1.DependencyKindClusterPackageProxy,
					Name: "baseline",
				},
			},
			want: []string{"baseline"},
		},
		{
			name:      "the cluster kind on a namespaced proxy is an edge out of its namespace",
			namespace: "tenant",
			dependsOn: []addonsv1alpha1.DependencyReference{
				{
					Kind: addonsv1alpha1.DependencyKindClusterPackageProxy,
					Name: "baseline",
				},
			},
			want: []string{"baseline"},
		},
		{
			name:      "a namespaced proxy's default kind stays in its namespace",
			namespace: "tenant",
			dependsOn: []addonsv1alpha1.DependencyReference{
				{
					Name: "baseline",
				},
				{
					Selector: csiSelector,
				},
			},
			wantNamespace: "tenant",
			// The selector matches only cluster-scoped candidates, which this entry cannot see.
			want: []string{"baseline"},
		},
		{
			name:      "a cluster kind selector on a namespaced proxy matches cluster-scoped proxies",
			namespace: "tenant",
			dependsOn: []addonsv1alpha1.DependencyReference{
				{
					Kind:     addonsv1alpha1.DependencyKindClusterPackageProxy,
					Selector: csiSelector,
				},
			},
			want: []string{"csi-rook-ceph", "csi-ebs"},
		},
		{
			name: "an empty kind is a proxy, so a bare name still works",
			dependsOn: []addonsv1alpha1.DependencyReference{
				{
					Name: "baseline",
				},
			},
			want: []string{"baseline"},
		},
		{
			name: "an explicit proxy kind",
			dependsOn: []addonsv1alpha1.DependencyReference{
				{
					Kind: addonsv1alpha1.DependencyKindPackageProxy,
					Name: "baseline",
				},
			},
			want: []string{"baseline"},
		},
		{
			name: "a kind this controller does not resolve is not a proxy edge",
			dependsOn: []addonsv1alpha1.DependencyReference{
				{
					Kind: "ZarfPackageBundle",
					Name: "bootstrap",
				},
				{
					Name: "baseline",
				},
			},
			// Only the proxy edge: the cycle walk and the watch fan-out must not follow a
			// name through the wrong kind.
			want: []string{"baseline"},
		},
		{
			name:      "nothing declared",
			dependsOn: nil,
			want:      []string{},
		},
		{
			name: "a selector entry resolves to every matching proxy",
			dependsOn: []addonsv1alpha1.DependencyReference{
				{
					Selector: csiSelector,
				},
			},
			want: []string{"csi-rook-ceph", "csi-ebs"},
		},
		{
			name: "a selector matching nothing resolves to no edge",
			dependsOn: []addonsv1alpha1.DependencyReference{
				{
					Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"addon.zarf.dev/role": "dns"}},
				},
			},
			want: []string{},
		},
		{
			name: "name and selector entries mix",
			dependsOn: []addonsv1alpha1.DependencyReference{
				{
					Name: "baseline",
				},
				{
					Selector: csiSelector,
				},
			},
			want: []string{"baseline", "csi-rook-ceph", "csi-ebs"},
		},
		{
			name: "an invalid selector is an error, not a silent skip",
			dependsOn: []addonsv1alpha1.DependencyReference{
				{
					Selector: &metav1.LabelSelector{
						MatchExpressions: []metav1.LabelSelectorRequirement{
							{
								Key:      "addon.zarf.dev/role",
								Operator: "NoSuchOperator",
							},
						},
					},
				},
			},
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			proxy := &addonsv1alpha1.ZarfPackageProxy{}
			proxy.Namespace = test.namespace
			proxy.Spec.DependsOn = test.dependsOn
			keys, err := proxyDependencies(proxy, namespaceProxies)
			got := make([]string, 0, len(keys))
			for _, key := range keys {
				if key.Namespace != test.wantNamespace {
					t.Fatalf("edge %v resolves in namespace %q, want %q", key, key.Namespace, test.wantNamespace)
				}
				got = append(got, key.Name)
			}
			if test.wantErr {
				if err == nil {
					t.Fatalf("want an error, got %v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("proxyDependencies: %v", err)
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("want %v, got %v", test.want, got)
			}
		})
	}
}

func TestDependencyReferenceProxyKind(t *testing.T) {
	tests := []struct {
		name string
		kind addonsv1alpha1.DependencyKind
		want bool
	}{
		{
			name: "empty defaults to a proxy",
			kind: "",
			want: true,
		},
		{
			name: "the proxy kind",
			kind: addonsv1alpha1.DependencyKindPackageProxy,
			want: true,
		},
		{
			name: "the cluster proxy kind",
			kind: addonsv1alpha1.DependencyKindClusterPackageProxy,
			want: true,
		},
		{
			name: "any other kind",
			kind: "ZarfPackageBundle",
			want: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ref := addonsv1alpha1.DependencyReference{Kind: test.kind, Name: "x"}
			if got := ref.ProxyKind(); got != test.want {
				t.Fatalf("want %t, got %t", test.want, got)
			}
		})
	}
}
