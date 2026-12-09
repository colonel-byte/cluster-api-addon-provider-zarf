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

package v1alpha1

import (
	"testing"
)

func TestNamespacedReferenceKey(t *testing.T) {
	tests := []struct {
		name             string
		ref              NamespacedReference
		defaultNamespace string
		crossNamespace   bool
		wantNS           string
		wantErr          bool
	}{
		{
			name:             "empty namespace resolves to the default",
			ref:              NamespacedReference{Name: "key"},
			defaultNamespace: "fleet-default",
			crossNamespace:   false,
			wantNS:           "fleet-default",
			wantErr:          false,
		},
		{
			name:             "default namespace spelled out",
			ref:              NamespacedReference{Name: "key", Namespace: "fleet-default"},
			defaultNamespace: "fleet-default",
			crossNamespace:   false,
			wantNS:           "fleet-default",
			wantErr:          false,
		},
		{
			name:             "another namespace refused for a namespaced proxy",
			ref:              NamespacedReference{Name: "key", Namespace: "other"},
			defaultNamespace: "fleet-default",
			crossNamespace:   false,
			wantNS:           "",
			wantErr:          true,
		},
		{
			name:             "another namespace honoured for a cluster-scoped proxy",
			ref:              NamespacedReference{Name: "key", Namespace: "other"},
			defaultNamespace: "caapz-system",
			crossNamespace:   true,
			wantNS:           "other",
			wantErr:          false,
		},
		{
			name:             "explicit namespace needs no default",
			ref:              NamespacedReference{Name: "key", Namespace: "other"},
			defaultNamespace: "",
			crossNamespace:   true,
			wantNS:           "other",
			wantErr:          false,
		},
		{
			name:             "no namespace and no default is refused, not guessed",
			ref:              NamespacedReference{Name: "key"},
			defaultNamespace: "",
			crossNamespace:   true,
			wantNS:           "",
			wantErr:          true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.ref.Key(tt.defaultNamespace, tt.crossNamespace)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Key() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got.Namespace != tt.wantNS {
				t.Errorf("Key() namespace = %q, want %q", got.Namespace, tt.wantNS)
			}
			if !tt.wantErr && got.Name != "key" {
				t.Errorf("Key() name = %q, want %q", got.Name, "key")
			}
		})
	}
}
