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
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
)

// spec.options end to end, behaviorally: a ConfigMap created by hand on the workload cluster
// carries no Helm ownership metadata, so a deploy whose package contains it fails with
// `invalid ownership metadata` - unless takeOwnership made the trip from the proxy to Zarf
// (and forceConflicts with it, for the planted field's foreign field manager).
// Reaching Deployed over the planted conflict is therefore the proof, on both paths the
// options travel: the deploy-spec Secret into the SDK pod, and the rendered flags onto the
// stock CLI (which also proves the flag spellings against a released zarf binary - nothing
// else checks those). Runs after Phase 2 in source order, like the zarfbinary tests, because
// the init-first gate holds every deploy until the workload cluster is zarf-initialized.

const (
	optionsPackageRepository = registryHost + "/packages/e2e-options"
	optionsPackageName       = "e2e-options"
)

// optionsProxy declares a single-package proxy over the options fixture with every benign
// deploy option set. The planted conflict makes two of them load-bearing: takeOwnership gets
// Helm past the missing ownership metadata, and forceConflicts past the Server-Side Apply
// conflict with the test client's field manager, which owns the planted marker field.
func optionsProxy(name, marker string) *addonsv1alpha1.ZarfPackageProxy {
	retries := int32(2)
	concurrency := int32(4)
	return &addonsv1alpha1.ZarfPackageProxy{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: addonsv1alpha1.ZarfPackageProxySpec{
			ClusterSelector: metav1.LabelSelector{},
			DeletionPolicy:  addonsv1alpha1.PolicyRetain,
			Package: &addonsv1alpha1.ZarfPackageSource{
				Repository: optionsPackageRepository,
				Version:    stagePackageVersion,
				API:        addonsv1alpha1.PackageAPIV1Alpha1,
			},
			Set: map[string]string{"MARKER": marker},
			Options: &addonsv1alpha1.DeployOptions{
				TakeOwnership:  true,
				ForceConflicts: true,
				Timeout:        &metav1.Duration{Duration: 10 * time.Minute},
				Retries:        &retries,
				OCIConcurrency: &concurrency,
			},
		},
	}
}

// plantUnownedConfigMap puts the fixture's ConfigMap on the workload cluster with no Helm
// metadata - the object Helm refuses to adopt without takeOwnership.
func plantUnownedConfigMap(t *testing.T, workload client.Client, marker string) {
	t.Helper()
	configMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: optionsPackageName, Namespace: "default"},
		Data:       map[string]string{"marker": marker},
	}
	_ = workload.Delete(t.Context(), configMap) //nolint:errcheck // a leftover from a prior run
	if err := workload.Create(t.Context(), configMap); err != nil {
		t.Fatalf("planting the un-owned ConfigMap: %v", err)
	}
}

// waitOptionsDeployed drives a proxy to Deployed, failing fast on a terminal deploy failure.
func waitOptionsDeployed(t *testing.T, c client.Client, proxy *addonsv1alpha1.ZarfPackageProxy, what string) types.NamespacedName {
	t.Helper()
	deleteProxy(t, c, proxy)
	if err := c.Create(t.Context(), proxy); err != nil {
		t.Fatalf("creating the proxy: %v", err)
	}
	t.Cleanup(func() {
		_ = c.Delete(context.Background(), proxy) //nolint:errcheck // best-effort cleanup
	})

	releaseKey := types.NamespacedName{Namespace: "default", Name: proxy.Name + "-" + workloadCluster}
	waitLong(t, "the release never reached Deployed "+what, func(ctx context.Context) (bool, error) {
		phase, reason, err := releasePhase(ctx, c, releaseKey)
		if err != nil {
			return false, client.IgnoreNotFound(err)
		}
		if reason == addonsv1alpha1.ReasonDeployFailed {
			return false, terminalFailure(ctx, c, releaseKey, "the deploy Job failed "+what)
		}
		t.Logf("waiting for the deploy %s: phase=%s reason=%s", what, phase, reason)
		return phase == string(addonsv1alpha1.PhaseDeployed), nil
	})
	return releaseKey
}

// TestDeployOptionsTakeOwnershipSDK is the SDK-pod path: options travel the deploy-spec
// Secret into packager.DeployOptions. The planted un-owned ConfigMap means reaching Deployed
// at all is takeOwnership working; the marker and the managed-by label pin down that the
// deploy both adopted and rewrote the object.
func TestDeployOptionsTakeOwnershipSDK(t *testing.T) {
	c := phase1Client(t)
	workload := workloadClient(t)

	plantUnownedConfigMap(t, workload, "hand-made")
	waitOptionsDeployed(t, c, optionsProxy("deploy-options", "sdk-options"), "with spec.options over the SDK")

	marker, err := stageMarker(t.Context(), workload, optionsPackageName)
	if err != nil {
		t.Fatalf("the package's ConfigMap is not on the workload cluster: %v", err)
	}
	if marker != "sdk-options" {
		t.Fatalf("marker = %q, want sdk-options - the deploy did not supersede the planted object", marker)
	}

	configMap := &corev1.ConfigMap{}
	if err := workload.Get(t.Context(),
		types.NamespacedName{Namespace: "default", Name: optionsPackageName}, configMap); err != nil {
		t.Fatalf("re-reading the adopted ConfigMap: %v", err)
	}
	if configMap.Labels["app.kubernetes.io/managed-by"] != "Helm" {
		t.Errorf("managed-by label = %q, want Helm - the object was replaced rather than adopted", configMap.Labels["app.kubernetes.io/managed-by"])
	}
}

// TestDeployOptionsCLIFlags is the stock-CLI path: the same options render as flags on the
// deploy Job, and a released zarf binary has to accept every spelling - the assertion no unit
// test can make, because the CLI's flag set is not vendored. The deploy upgrades the release
// the SDK test installed, so the marker moving proves this deploy ran rather than coasting on
// the previous one.
func TestDeployOptionsCLIFlags(t *testing.T) {
	c := phase1Client(t)
	workload := workloadClient(t)

	proxy := optionsProxy("deploy-options-cli", "cli-options")
	proxy.Spec.Options.Skip = &addonsv1alpha1.SkipOptions{
		ValuesSchemaValidation: true,
		ArchitectureCheck:      true,
	}
	proxy.Spec.DeployJob = &addonsv1alpha1.DeployJobOptions{
		Image: latestZarfImage,
		Zarf:  &addonsv1alpha1.ZarfCLIOptions{},
	}
	waitOptionsDeployed(t, c, proxy, "with spec.options over the CLI")

	job := &batchv1.Job{}
	jobKey := types.NamespacedName{Namespace: "default", Name: "deploy-options-cli-" + workloadCluster + "-deploy"}
	if err := c.Get(t.Context(), jobKey, job); err != nil {
		t.Fatalf("reading the deploy Job: %v", err)
	}
	args := strings.Join(job.Spec.Template.Spec.Containers[0].Args, " ")
	for _, want := range []string{
		"--take-ownership",
		"--force-conflicts",
		"--timeout 10m0s",
		"--retries 2",
		"--oci-concurrency 4",
		"--skip-values-schema-validation",
		"--skip-architecture-check",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("Job args = %q, want them to carry %q", args, want)
		}
	}

	marker, err := stageMarker(t.Context(), workload, optionsPackageName)
	if err != nil {
		t.Fatalf("the package's ConfigMap is not on the workload cluster: %v", err)
	}
	if marker != "cli-options" {
		t.Fatalf("marker = %q, want cli-options - the CLI deploy did not run with its options", marker)
	}
}
