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

package e2e

import (
	"context"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
)

// The deployJob.zarf knob end to end: deploys driven by the stock zarf CLI from upstream
// images rather than this project's deploy subcommand, at both ends of the version span -
// a pre-1.0 zarf the vendored SDK could never be, because version independence from that SDK
// is the knob's reason to exist, and the newest released zarf carrying the values flag.

const (
	legacyPackageRepository = registryHost + "/packages/e2e-legacy"
	legacyPackageName       = "e2e-legacy"

	// legacyZarfImage is the last zarf release before v1 - the knob's point is proven by a CLI
	// the vendored 1.x SDK could never be. The agent image is upstream's only published image
	// carrying the zarf binary; its CMD is the agent subcommand, which the Job overrides.
	// Deliberately frozen: "last pre-1.0 release" names this tag forever.
	legacyZarfImage = "ghcr.io/zarf-dev/zarf/agent:v0.89.0"

	valuesPackageRepository = registryHost + "/packages/e2e-values"
	valuesPackageName       = "e2e-values"

	// latestZarfImage is the newest released zarf binary - the other end of the span the knob
	// must hold, and the one that moves. Renovate owns the tag.
	//
	// renovate: datasource=docker depName=ghcr.io/zarf-dev/zarf/agent extractVersion=^(?<version>v\d+\.\d+\.\d+)$
	latestZarfImage = "ghcr.io/zarf-dev/zarf/agent:v1.1.0"
)

// TestZarfBinaryLegacyCLIDeploy deploys the v1alpha1 legacy fixture through a zarf v0.89.0
// binary: the controller resolves and digest-pins as always, but the Job pulls and deploys with
// the stock CLI, configured entirely by the rendered zarf-config.yaml ZARF_CONFIG names. Runs
// after Phase 2 in source order, which is what leaves the workload cluster zarf-initialized -
// the init-first gate holds every deploy until then, and init is unsupported under this knob.
func TestZarfBinaryLegacyCLIDeploy(t *testing.T) {
	c := phase1Client(t)
	workload := workloadClient(t)

	proxy := &addonsv1alpha1.ZarfPackageProxy{
		ObjectMeta: metav1.ObjectMeta{Name: "zarf-binary-legacy", Namespace: "default"},
		Spec: addonsv1alpha1.ZarfPackageProxySpec{
			ClusterSelector: metav1.LabelSelector{},
			DeletionPolicy:  addonsv1alpha1.PolicyRetain,
			Package: &addonsv1alpha1.ZarfPackageSource{
				Repository: legacyPackageRepository,
				Version:    stagePackageVersion,
				API:        addonsv1alpha1.PackageAPIV1Alpha1,
			},
			// The marker rides package.deploy.set in the rendered zarf-config.yaml, so reading
			// it back proves the CLI consumed the config, not just the package.
			Set: map[string]string{"MARKER": "legacy-cli"},
			DeployJob: &addonsv1alpha1.DeployJobOptions{
				Image: legacyZarfImage,
				Zarf:  &addonsv1alpha1.ZarfCLIOptions{},
			},
		},
	}
	deleteProxy(t, c, proxy)
	if err := c.Create(t.Context(), proxy); err != nil {
		t.Fatalf("creating the proxy: %v", err)
	}
	t.Cleanup(func() {
		_ = c.Delete(context.Background(), proxy) //nolint:errcheck // best-effort cleanup
	})

	releaseKey := types.NamespacedName{Namespace: "default", Name: "zarf-binary-legacy-" + workloadCluster}
	waitLong(t, "the release never reached Deployed through the legacy CLI", func(ctx context.Context) (bool, error) {
		phase, reason, err := releasePhase(ctx, c, releaseKey)
		if err != nil {
			return false, client.IgnoreNotFound(err)
		}
		if reason == addonsv1alpha1.ReasonDeployFailed {
			return false, terminalFailure(ctx, c, releaseKey, "the legacy-CLI deploy Job failed")
		}
		t.Logf("waiting for the legacy-CLI deploy: phase=%s reason=%s", phase, reason)
		return phase == string(addonsv1alpha1.PhaseDeployed), nil
	})

	// The Job really ran the zarf binary, not the deploy subcommand.
	job := &batchv1.Job{}
	jobKey := types.NamespacedName{Namespace: "default", Name: "zarf-binary-legacy-" + workloadCluster + "-deploy"}
	if err := c.Get(t.Context(), jobKey, job); err != nil {
		t.Fatalf("reading the deploy Job: %v", err)
	}
	container := job.Spec.Template.Spec.Containers[0]
	if container.Image != legacyZarfImage {
		t.Errorf("deploy image = %q, want %s", container.Image, legacyZarfImage)
	}
	if strings.Join(container.Command, " ") != "/zarf" || container.Args[0] != "package" {
		t.Errorf("the Job did not drive the zarf CLI: command=%v args=%v", container.Command, container.Args)
	}

	// The point of all of it: the package's content is on the workload cluster, with the marker
	// the mounted zarf-config.yaml set.
	marker, err := stageMarker(t.Context(), workload, legacyPackageName)
	if err != nil {
		t.Fatalf("the package's ConfigMap is not on the workload cluster: %v", err)
	}
	if marker != "legacy-cli" {
		t.Fatalf("marker = %q, want legacy-cli - the CLI did not read the rendered zarf-config.yaml", marker)
	}

	// The legacy CLI keeps zarf's deployed-package contract: the record adoption and removal
	// key on exists under the same name the SDK would have written.
	if err := workload.Get(t.Context(),
		types.NamespacedName{Namespace: "zarf", Name: "zarf-package-" + legacyPackageName},
		&corev1.Secret{}); err != nil {
		t.Fatalf("zarf left no deployed-package record for %s: %v", legacyPackageName, err)
	}
}

// TestZarfBinaryLatestCLIValues is the new end of the CLI span: the most recently released
// zarf binary deploys the v1beta1 values fixture, with spec.values rendered to a file in the
// deploy-spec Secret and handed to the CLI via --values. The marker landing on the cluster
// proves the whole values path - controller rendering, the Secret, the flag, and the package's
// schema validation - because the fixture's default marker is "unset".
func TestZarfBinaryLatestCLIValues(t *testing.T) {
	c := phase1Client(t)
	workload := workloadClient(t)

	proxy := &addonsv1alpha1.ZarfPackageProxy{
		ObjectMeta: metav1.ObjectMeta{Name: "zarf-binary-values", Namespace: "default"},
		Spec: addonsv1alpha1.ZarfPackageProxySpec{
			ClusterSelector: metav1.LabelSelector{},
			DeletionPolicy:  addonsv1alpha1.PolicyRetain,
			Package: &addonsv1alpha1.ZarfPackageSource{
				Repository: valuesPackageRepository,
				Version:    stagePackageVersion,
				API:        addonsv1alpha1.PackageAPIV1Beta1,
			},
			Values: &apiextensionsv1.JSON{Raw: []byte(`{"marker":"values-cli"}`)},
			DeployJob: &addonsv1alpha1.DeployJobOptions{
				Image: latestZarfImage,
				Zarf:  &addonsv1alpha1.ZarfCLIOptions{},
			},
		},
	}
	deleteProxy(t, c, proxy)
	if err := c.Create(t.Context(), proxy); err != nil {
		t.Fatalf("creating the proxy: %v", err)
	}
	t.Cleanup(func() {
		_ = c.Delete(context.Background(), proxy) //nolint:errcheck // best-effort cleanup
	})

	releaseKey := types.NamespacedName{Namespace: "default", Name: "zarf-binary-values-" + workloadCluster}
	waitLong(t, "the release never reached Deployed through the latest CLI", func(ctx context.Context) (bool, error) {
		phase, reason, err := releasePhase(ctx, c, releaseKey)
		if err != nil {
			return false, client.IgnoreNotFound(err)
		}
		if reason == addonsv1alpha1.ReasonDeployFailed {
			return false, terminalFailure(ctx, c, releaseKey, "the latest-CLI deploy Job failed")
		}
		t.Logf("waiting for the latest-CLI deploy: phase=%s reason=%s", phase, reason)
		return phase == string(addonsv1alpha1.PhaseDeployed), nil
	})

	// The deploy really went through --values, not the config or a default.
	job := &batchv1.Job{}
	jobKey := types.NamespacedName{Namespace: "default", Name: "zarf-binary-values-" + workloadCluster + "-deploy"}
	if err := c.Get(t.Context(), jobKey, job); err != nil {
		t.Fatalf("reading the deploy Job: %v", err)
	}
	args := strings.Join(job.Spec.Template.Spec.Containers[0].Args, " ")
	if !strings.Contains(args, "--values /etc/caapz/spec/values.yaml") {
		t.Errorf("Job args = %q, want the rendered values file passed via --values", args)
	}

	marker, err := stageMarker(t.Context(), workload, valuesPackageName)
	if err != nil {
		t.Fatalf("the package's ConfigMap is not on the workload cluster: %v", err)
	}
	if marker != "values-cli" {
		t.Fatalf("marker = %q, want values-cli - spec.values did not reach the CLI (the fixture default is 'unset')", marker)
	}
}
