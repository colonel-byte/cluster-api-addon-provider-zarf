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
	"testing"

	corev1 "k8s.io/api/core/v1"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
)

func TestKubeconfigSecretName(t *testing.T) {
	tests := []struct {
		name    string
		release addonsv1alpha1.ZarfPackageReleaseSpec
		want    string
	}{
		{
			name: "CAPI cluster uses the kubeconfig secret",
			release: addonsv1alpha1.ZarfPackageReleaseSpec{
				ClusterRef: corev1.LocalObjectReference{Name: "edge-1"},
			},
			want: "edge-1-kubeconfig",
		},
		{
			name: "external target uses its credential secret",
			release: addonsv1alpha1.ZarfPackageReleaseSpec{
				ClusterRef:          corev1.LocalObjectReference{Name: "edge-x"},
				CredentialSecretRef: &corev1.LocalObjectReference{Name: "edge-x-admin-cred"},
			},
			want: "edge-x-admin-cred",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			release := &addonsv1alpha1.ZarfPackageRelease{Spec: tt.release}
			if got := kubeconfigSecretName(release); got != tt.want {
				t.Errorf("kubeconfigSecretName() = %q, want %q", got, tt.want)
			}
		})
	}
}
