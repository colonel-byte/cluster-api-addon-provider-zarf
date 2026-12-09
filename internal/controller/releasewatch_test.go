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
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
)

func TestReleaseToProxy(t *testing.T) {
	tests := []struct {
		name          string
		refKind       string
		wantNamespace string
	}{
		{
			name:          "an empty kind is a ZarfPackageProxy in the release's namespace",
			refKind:       "",
			wantNamespace: "fleet-default",
		},
		{
			name:          "a ZarfPackageProxy resolves in the release's namespace",
			refKind:       "ZarfPackageProxy",
			wantNamespace: "fleet-default",
		},
		{
			name:          "a ClusterZarfPackageProxy routes with no namespace",
			refKind:       addonsv1alpha1.ProxyKindCluster,
			wantNamespace: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			release := &addonsv1alpha1.ZarfPackageRelease{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "example-security-baseline",
					Namespace: "fleet-default",
				},
				Spec: addonsv1alpha1.ZarfPackageReleaseSpec{
					ClusterRef: corev1.LocalObjectReference{Name: "example-cluster"},
					PackageProxyRef: addonsv1alpha1.ProxyReference{
						Kind: tt.refKind,
						Name: "security-baseline",
					},
				},
			}
			reqs := releaseToProxy(context.Background(), release)
			if len(reqs) != 1 {
				t.Fatalf("releaseToProxy() returned %d requests, want 1", len(reqs))
			}
			if reqs[0].Namespace != tt.wantNamespace || reqs[0].Name != "security-baseline" {
				t.Errorf("releaseToProxy() = %s/%s, want %s/security-baseline", reqs[0].Namespace, reqs[0].Name, tt.wantNamespace)
			}
		})
	}

	if reqs := releaseToProxy(context.Background(), &addonsv1alpha1.ZarfPackageProxy{}); reqs != nil {
		t.Errorf("releaseToProxy() on a non-release = %v, want nil", reqs)
	}
}

func TestProxyReferencesObject(t *testing.T) {
	spec := func(valuesFrom []addonsv1alpha1.ValuesSource, setFrom []addonsv1alpha1.SetSource) addonsv1alpha1.ZarfPackageProxySpec {
		return addonsv1alpha1.ZarfPackageProxySpec{
			Package:    &addonsv1alpha1.ZarfPackageSource{Repository: "r", Version: "1.0.0", API: addonsv1alpha1.PackageAPIV1Alpha1},
			ValuesFrom: valuesFrom,
			SetFrom:    setFrom,
		}
	}
	literal := spec([]addonsv1alpha1.ValuesSource{
		{Kind: addonsv1alpha1.ValuesReferenceKindSecret, Name: "app-values"},
		{Kind: addonsv1alpha1.ValuesReferenceKindConfigMap, Name: "shared-cm", Namespace: "shared"},
	}, nil)
	templated := spec(nil, []addonsv1alpha1.SetSource{
		{Variable: "TLS", Kind: addonsv1alpha1.ValuesReferenceKindSecret, Name: "tls-{{ .Cluster.metadata.name }}", Key: "tls.key"},
	})
	namespaced := func(spec addonsv1alpha1.ZarfPackageProxySpec) *addonsv1alpha1.ZarfPackageProxy {
		return &addonsv1alpha1.ZarfPackageProxy{
			ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "fleet-default"},
			Spec:       spec,
		}
	}
	// No namespace is how the reconciler carries a ClusterZarfPackageProxy.
	clusterWide := func(spec addonsv1alpha1.ZarfPackageProxySpec) *addonsv1alpha1.ZarfPackageProxy {
		return &addonsv1alpha1.ZarfPackageProxy{
			ObjectMeta: metav1.ObjectMeta{Name: "app"},
			Spec:       spec,
		}
	}
	tests := []struct {
		name    string
		proxy   *addonsv1alpha1.ZarfPackageProxy
		kind    addonsv1alpha1.ValuesReferenceKind
		ns      string
		objName string
		want    bool
	}{
		{
			name:    "same-namespace secret match",
			proxy:   namespaced(literal),
			kind:    addonsv1alpha1.ValuesReferenceKindSecret,
			ns:      "fleet-default",
			objName: "app-values",
			want:    true,
		},
		{
			name:    "wrong kind",
			proxy:   namespaced(literal),
			kind:    addonsv1alpha1.ValuesReferenceKindConfigMap,
			ns:      "fleet-default",
			objName: "app-values",
			want:    false,
		},
		{
			name:    "a namespaced proxy never reaches another namespace",
			proxy:   namespaced(literal),
			kind:    addonsv1alpha1.ValuesReferenceKindConfigMap,
			ns:      "shared",
			objName: "shared-cm",
			want:    false,
		},
		{
			name:    "a same-named secret in another namespace is not the namespaced proxy's",
			proxy:   namespaced(literal),
			kind:    addonsv1alpha1.ValuesReferenceKindSecret,
			ns:      "other-ns",
			objName: "app-values",
			want:    false,
		},
		{
			name:    "unrelated secret",
			proxy:   namespaced(literal),
			kind:    addonsv1alpha1.ValuesReferenceKindSecret,
			ns:      "fleet-default",
			objName: "other",
			want:    false,
		},
		{
			name:    "templated name in the proxy's namespace",
			proxy:   namespaced(templated),
			kind:    addonsv1alpha1.ValuesReferenceKindSecret,
			ns:      "fleet-default",
			objName: "tls-edge-1",
			want:    true,
		},
		{
			name:    "templated name in another namespace",
			proxy:   namespaced(templated),
			kind:    addonsv1alpha1.ValuesReferenceKindSecret,
			ns:      "other-ns",
			objName: "tls-edge-1",
			want:    false,
		},
		{
			name:    "a cluster-scoped proxy's unqualified reference matches in any cluster namespace",
			proxy:   clusterWide(literal),
			kind:    addonsv1alpha1.ValuesReferenceKindSecret,
			ns:      "cluster-pluto",
			objName: "app-values",
			want:    true,
		},
		{
			name:    "a cluster-scoped proxy may name another namespace",
			proxy:   clusterWide(literal),
			kind:    addonsv1alpha1.ValuesReferenceKindConfigMap,
			ns:      "shared",
			objName: "shared-cm",
			want:    true,
		},
		{
			name:    "a cluster-scoped proxy's qualified reference matches only there",
			proxy:   clusterWide(literal),
			kind:    addonsv1alpha1.ValuesReferenceKindConfigMap,
			ns:      "cluster-pluto",
			objName: "shared-cm",
			want:    false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := proxyReferencesObject(tt.proxy, tt.kind, tt.ns, tt.objName); got != tt.want {
				t.Errorf("proxyReferencesObject() = %v, want %v", got, tt.want)
			}
		})
	}
}
