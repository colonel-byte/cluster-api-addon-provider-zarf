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
	"os"
	"path/filepath"
	"testing"

	"sigs.k8s.io/yaml"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
	"github.com/colonel-byte/cluster-api-addon-provider-zarf/internal/envtest"
)

func TestMain(m *testing.M) {
	os.Exit(envtest.Run(m))
}

// TestEnvtestHarness proves the harness itself: both this provider's CRDs and Cluster API's
// install, their CEL rules run, and a Cluster round-trips through the real API server.
func TestEnvtestHarness(t *testing.T) {
	c := envtest.Client(t)
	ns := envtest.Namespace(t, c)

	cluster := &clusterv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "workload-1", Namespace: ns},
		// spec carries omitzero and the CRD requires it, so one field has to be set.
		Spec: clusterv1.ClusterSpec{Paused: ptr.To(false)},
	}
	if err := c.Create(t.Context(), cluster); err != nil {
		t.Fatalf("unable to create a Cluster: %v", err)
	}

	proxy := &addonsv1alpha1.ZarfPackageProxy{
		ObjectMeta: metav1.ObjectMeta{Name: "podinfo", Namespace: ns},
		Spec: addonsv1alpha1.ZarfPackageProxySpec{
			ClusterSelector: metav1.LabelSelector{},
			Package: &addonsv1alpha1.ZarfPackageSource{
				Repository: "registry.internal/zarf/podinfo",
				Version:    "6.5.0",
			},
		},
	}
	if err := c.Create(t.Context(), proxy); err != nil {
		t.Fatalf("unable to create a ZarfPackageProxy: %v", err)
	}

	// The spec.set CEL rule must reject at admission, not at deploy time.
	rejected := proxy.DeepCopy()
	rejected.Name = "podinfo-set"
	rejected.Spec.Set = map[string]string{"KEY": "value"}
	if err := c.Create(t.Context(), rejected); err == nil {
		t.Fatal("expected the spec.set CEL rule to reject a proxy without spec.package.api: v1alpha1")
	}
}

// TestInitRegistryModeCEL proves the init registry rules at admission: proxy mode requires an
// injector image, and a declared mode is immutable - including against being cleared, the
// two-edit bypass the spec-level transition rule exists to close.
func TestInitRegistryModeCEL(t *testing.T) {
	c := envtest.Client(t)
	ns := envtest.Namespace(t, c)

	proxy := &addonsv1alpha1.ZarfPackageProxy{
		ObjectMeta: metav1.ObjectMeta{Name: "init-knobs", Namespace: ns},
		Spec: addonsv1alpha1.ZarfPackageProxySpec{
			ClusterSelector: metav1.LabelSelector{},
			Package: &addonsv1alpha1.ZarfPackageSource{
				Repository: "registry.internal/zarf/init-slim",
				Version:    "v1.0.1",
			},
			Init: &addonsv1alpha1.InitOptions{
				Registry: &addonsv1alpha1.InitRegistryOptions{
					Mode: addonsv1alpha1.RegistryModeProxy,
				},
				Injector: &addonsv1alpha1.InitInjectorOptions{
					Image: "registry.internal/injector:v1",
					Port:  5002,
				},
			},
		},
	}
	if err := c.Create(t.Context(), proxy); err != nil {
		t.Fatalf("a proxy-mode init block with an injector image must be admitted: %v", err)
	}

	noImage := proxy.DeepCopy()
	noImage.ObjectMeta = metav1.ObjectMeta{Name: "init-knobs-no-image", Namespace: ns}
	noImage.Spec.Init.Injector = nil
	if err := c.Create(t.Context(), noImage); err == nil {
		t.Fatal("expected proxy mode without init.injector.image to be rejected")
	}

	swapped := proxy.DeepCopy()
	swapped.Spec.Init.Registry.Mode = addonsv1alpha1.RegistryModeNodePort
	if err := c.Update(t.Context(), swapped); err == nil {
		t.Fatal("expected changing init.registry.mode to be rejected")
	}

	cleared := proxy.DeepCopy()
	cleared.Spec.Init = nil
	if err := c.Update(t.Context(), cleared); err == nil {
		t.Fatal("expected clearing spec.init while registry.mode is set to be rejected")
	}

	same := proxy.DeepCopy()
	same.Spec.Init.Injector.Image = "registry.internal/injector:v2"
	if err := c.Update(t.Context(), same); err != nil {
		t.Fatalf("an update keeping the mode must be admitted: %v", err)
	}
}

// TestInitAgentAndChunkSizeAdmission proves the two schema-level rules beside the registry ones:
// init.agent.mutationPolicy is an enum, and options.ociChunkSize cannot be negative.
func TestInitAgentAndChunkSizeAdmission(t *testing.T) {
	c := envtest.Client(t)
	ns := envtest.Namespace(t, c)

	cases := []struct {
		name      string
		policy    addonsv1alpha1.InitAgentMutationPolicy
		chunkSize string
		admitted  bool
	}{
		{
			name:     "labeled-policy",
			policy:   addonsv1alpha1.AgentMutationPolicyLabeled,
			admitted: true,
		},
		{
			name:     "all-policy",
			policy:   addonsv1alpha1.AgentMutationPolicyAll,
			admitted: true,
		},
		{
			name:     "unknown-policy",
			policy:   "everything",
			admitted: false,
		},
		{
			name:      "suffixed-chunk-size",
			chunkSize: "16Mi",
			admitted:  true,
		},
		{
			name:      "zero-chunk-size",
			chunkSize: "0",
			admitted:  true,
		},
		{
			name:      "negative-chunk-size",
			chunkSize: "-1",
			admitted:  false,
		},
		{
			name:      "negative-suffixed-chunk-size",
			chunkSize: "-16Mi",
			admitted:  false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			proxy := &addonsv1alpha1.ZarfPackageProxy{
				ObjectMeta: metav1.ObjectMeta{Name: tc.name, Namespace: ns},
				Spec: addonsv1alpha1.ZarfPackageProxySpec{
					ClusterSelector: metav1.LabelSelector{},
					Package: &addonsv1alpha1.ZarfPackageSource{
						Repository: "registry.internal/zarf/init-slim",
						Version:    "v1.0.1",
					},
				},
			}
			if tc.policy != "" {
				proxy.Spec.Init = &addonsv1alpha1.InitOptions{
					Agent: &addonsv1alpha1.InitAgentOptions{MutationPolicy: tc.policy},
				}
			}
			if tc.chunkSize != "" {
				proxy.Spec.Options = &addonsv1alpha1.DeployOptions{
					OCIChunkSize: ptr.To(resource.MustParse(tc.chunkSize)),
				}
			}
			err := c.Create(t.Context(), proxy)
			if tc.admitted && err != nil {
				t.Fatalf("expected admission, got: %v", err)
			}
			if !tc.admitted && err == nil {
				t.Fatal("expected rejection, but the proxy was admitted")
			}
		})
	}
}

// TestStagedProxyCEL proves the staged form's admission rules: the shape is accepted, both
// forms at once are refused, a dangling packageRef is refused, and a declared stage's strategy
// is immutable.
func TestStagedProxyCEL(t *testing.T) {
	c := envtest.Client(t)
	ns := envtest.Namespace(t, c)

	staged := &addonsv1alpha1.ZarfPackageProxy{
		ObjectMeta: metav1.ObjectMeta{Name: "staged", Namespace: ns},
		Spec: addonsv1alpha1.ZarfPackageProxySpec{
			ClusterSelector: metav1.LabelSelector{},
			DeletionPolicy:  addonsv1alpha1.PolicyRetain,
			Packages: map[string]addonsv1alpha1.ZarfPackageSource{
				"zarf-init": {Repository: "registry.internal/zarf/init-slim", Version: "v1.0.1"},
				"csi":       {Repository: "registry.internal/zarf/csi", Version: "v1.21.2"},
			},
			Stages: []addonsv1alpha1.PackageStage{
				{
					Name:       "storage-seed",
					PackageRef: "csi",
					Strategy:   addonsv1alpha1.StrategyApplyOnce,
				},
				{
					Name:       "registry",
					PackageRef: "zarf-init",
				},
			},
			Init: &addonsv1alpha1.InitOptions{
				AutoInit:   true,
				PackageRef: "zarf-init",
			},
		},
	}
	if err := c.Create(t.Context(), staged); err != nil {
		t.Fatalf("a well-formed staged proxy must be admitted: %v", err)
	}

	both := staged.DeepCopy()
	both.ObjectMeta = metav1.ObjectMeta{Name: "staged-both", Namespace: ns}
	both.Spec.Package = &addonsv1alpha1.ZarfPackageSource{Repository: "r", Version: "v"}
	if err := c.Create(t.Context(), both); err == nil {
		t.Fatal("expected declaring both package and stages to be rejected")
	}

	dangling := staged.DeepCopy()
	dangling.ObjectMeta = metav1.ObjectMeta{Name: "staged-dangling", Namespace: ns}
	dangling.Spec.Stages[1].PackageRef = "missing"
	if err := c.Create(t.Context(), dangling); err == nil {
		t.Fatal("expected a dangling packageRef to be rejected")
	}

	danglingInit := staged.DeepCopy()
	danglingInit.ObjectMeta = metav1.ObjectMeta{Name: "staged-dangling-init", Namespace: ns}
	danglingInit.Spec.Init.PackageRef = "missing"
	if err := c.Create(t.Context(), danglingInit); err == nil {
		t.Fatal("expected a dangling init.packageRef to be rejected")
	}

	flipped := staged.DeepCopy()
	flipped.Spec.Stages[0].Strategy = addonsv1alpha1.StrategyReconcile
	if err := c.Update(t.Context(), flipped); err == nil {
		t.Fatal("expected flipping a declared stage's strategy to be rejected")
	}

	appended := staged.DeepCopy()
	appended.Spec.Stages = append(appended.Spec.Stages, addonsv1alpha1.PackageStage{
		Name:       "storage-final",
		PackageRef: "csi",
	})
	if err := c.Update(t.Context(), appended); err != nil {
		t.Fatalf("appending a stage must be admitted: %v", err)
	}
}

// TestSamplesApply proves every manifest under config/samples/ admits against the real CRDs and
// their CEL rules - a sample a reader copies must not be the first place it is ever validated.
func TestSamplesApply(t *testing.T) {
	c := envtest.Client(t)
	ns := envtest.Namespace(t, c)

	// Relative to this package; recompute the ../.. depth if either end moves.
	paths, err := filepath.Glob(filepath.Join("..", "..", "config", "samples", "*.yaml"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no samples found: %v", err)
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading %s: %v", path, err)
		}
		proxy := &addonsv1alpha1.ZarfPackageProxy{}
		if err := yaml.UnmarshalStrict(raw, proxy); err != nil {
			t.Fatalf("decoding %s: %v", path, err)
		}
		proxy.Namespace = ns
		if err := c.Create(t.Context(), proxy); err != nil {
			t.Fatalf("sample %s was refused at admission: %v", path, err)
		}
	}
}
