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

package deployspec

import (
	"reflect"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// TestRender pins the substitution contract: cluster fields resolve, template-free input passes
// through untouched, and a missing field is an error rather than "<no value>" in a deploy.
func TestRender(t *testing.T) {
	cluster := map[string]any{
		"metadata": map[string]any{
			"name": "edge-1",
			"labels": map[string]any{
				"tier": "edge",
			},
		},
	}
	tests := []struct {
		name    string
		src     string
		want    string
		wantErr bool
	}{
		{
			name: "metadata name resolves",
			src:  "cluster: {{ .Cluster.metadata.name }}",
			want: "cluster: edge-1",
		},
		{
			name: "label lookup resolves",
			src:  `tier: {{ index .Cluster.metadata.labels "tier" }}`,
			want: "tier: edge",
		},
		{
			name: "template-free input passes through",
			src:  "plain: value",
			want: "plain: value",
		},
		{
			name:    "missing field errors",
			src:     "{{ .Cluster.metadata.nope }}",
			wantErr: true,
		},
		{
			name:    "parse error surfaces",
			src:     "{{ .Cluster.metadata.name",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Render(tt.src, cluster)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Render(%q) succeeded with %q, want an error", tt.src, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Render(%q): %v", tt.src, err)
			}
			if got != tt.want {
				t.Errorf("Render(%q) = %q, want %q", tt.src, got, tt.want)
			}
		})
	}
}

// TestMarshalRefusesTags pins the one hard invariant: a deploy spec never carries a tag.
func TestMarshalRefusesTags(t *testing.T) {
	if _, err := (Spec{Package: "registry.internal/zarf/app:1.0.0"}).Marshal(); err == nil {
		t.Fatal("a tag reference marshaled; the deploy spec must be digest-pinned")
	}
	out, err := (Spec{Package: "registry.internal/zarf/app@sha256:abc"}).Marshal()
	if err != nil {
		t.Fatalf("a digest reference refused: %v", err)
	}
	if !strings.Contains(string(out), Version) {
		t.Fatalf("marshaled spec carries no schema version:\n%s", out)
	}
}

func TestZarfConfig(t *testing.T) {
	spec := Spec{
		Package:    "registry.internal/zarf/app@sha256:abc",
		PlainHTTP:  true,
		Components: []Component{{Name: "core"}, {Name: "metrics"}},
		Set: map[string]string{
			"DOMAIN": "example.com",
		},
	}
	raw, err := spec.ZarfConfig("/var/lib/caapz/cache")
	if err != nil {
		t.Fatalf("ZarfConfig: %v", err)
	}
	var cfg map[string]any
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("rendered config is not YAML: %v", err)
	}
	if cfg["zarf_cache"] != "/var/lib/caapz/cache" || cfg["tmp_dir"] != "/var/lib/caapz/cache/tmp" {
		t.Errorf("cache keys wrong: %v", cfg)
	}
	if cfg["plain_http"] != true {
		t.Errorf("plain_http not carried: %v", cfg)
	}
	pkg, ok := cfg["package"].(map[string]any)
	if !ok {
		t.Fatalf("no package key rendered: %v", cfg)
	}
	deploy, ok := pkg["deploy"].(map[string]any)
	if !ok {
		t.Fatalf("no package.deploy key rendered: %v", pkg)
	}
	if deploy["components"] != "core,metrics" {
		t.Errorf("components = %v, want core,metrics", deploy["components"])
	}
	set, ok := deploy["set"].(map[string]any)
	if !ok || set["DOMAIN"] != "example.com" {
		t.Errorf("set not carried: %v", deploy["set"])
	}
	if _, present := cfg["architecture"]; present {
		t.Errorf("architecture rendered without the field set: %v", cfg)
	}

	spec.Architecture = "arm64"
	raw, err = spec.ZarfConfig("/var/lib/caapz/cache")
	if err != nil {
		t.Fatalf("ZarfConfig with architecture: %v", err)
	}
	cfg = map[string]any{}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("rendered config is not YAML: %v", err)
	}
	if cfg["architecture"] != "arm64" {
		t.Errorf("architecture = %v, want arm64", cfg["architecture"])
	}
}

func TestZarfConfigRefusesUnmappables(t *testing.T) {
	tests := []struct {
		name string
		spec Spec
	}{
		{
			name: "component flavor",
			spec: Spec{Components: []Component{{Name: "core", Flavor: "upstream"}}},
		},
		{
			name: "init registry mode",
			spec: Spec{RegistryMode: "internal"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := tt.spec.ZarfConfig("/cache"); err == nil {
				t.Fatal("rendered a config the CLI cannot honor; want an error")
			}
		})
	}
}

func TestMergeValues(t *testing.T) {
	tests := []struct {
		name    string
		docs    [][]byte
		want    map[string]any
		wantErr bool
	}{
		{
			name: "empty slice",
			docs: nil,
			want: nil,
		},
		{
			name: "deep merge with later precedence",
			docs: [][]byte{
				[]byte("a:\n  k1: 1\n  k2: 2\nb: base\n"),
				[]byte("a:\n  k2: 20\n  k3: 30\nc: override\n"),
			},
			want: map[string]any{
				"a": map[string]any{
					"k1": float64(1),
					"k2": float64(20),
					"k3": float64(30),
				},
				"b": "base",
				"c": "override",
			},
		},
		{
			name: "invalid yaml errors",
			docs: [][]byte{
				[]byte("not: [valid"),
			},
			wantErr: true,
		},
		{
			name: "non-map yaml errors",
			docs: [][]byte{
				[]byte("- item1\n- item2\n"),
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := MergeValues(tt.docs)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("MergeValues succeeded with %q, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("MergeValues: %v", err)
			}
			if tt.want == nil {
				if got != "" {
					t.Fatalf("MergeValues = %q, want empty", got)
				}
				return
			}
			var parsed map[string]any
			if err := yaml.Unmarshal([]byte(got), &parsed); err != nil {
				t.Fatalf("unmarshaling output: %v", err)
			}
			if !reflect.DeepEqual(parsed, tt.want) {
				t.Fatalf("MergeValues = %#v, want %#v", parsed, tt.want)
			}
		})
	}
}
