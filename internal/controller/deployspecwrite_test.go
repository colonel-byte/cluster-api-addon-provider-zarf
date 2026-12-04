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

import "testing"

// TestPinnedRef pins the repository recovery from a status ref: a digest ref splits on "@", a tag
// ref on its last colon, and a registry port never reads as a version separator.
func TestPinnedRef(t *testing.T) {
	digest := "sha256:1111"
	tests := []struct {
		name string
		ref  string
		want string
	}{
		{
			name: "tag ref",
			ref:  "registry.internal/apps/podinfo:6.5.4",
			want: "registry.internal/apps/podinfo@sha256:1111",
		},
		{
			name: "digest ref",
			ref:  "registry.internal/apps/podinfo@sha256:abcd",
			want: "registry.internal/apps/podinfo@sha256:1111",
		},
		{
			name: "tag ref on a registry with a port",
			ref:  "registry.internal:5000/apps/podinfo:6.5.4",
			want: "registry.internal:5000/apps/podinfo@sha256:1111",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pinnedRef(tt.ref, digest); got != tt.want {
				t.Errorf("pinnedRef(%q, %q) = %q, want %q", tt.ref, digest, got, tt.want)
			}
		})
	}
}
