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
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
	"github.com/colonel-byte/cluster-api-addon-provider-zarf/config"
	"github.com/colonel-byte/cluster-api-addon-provider-zarf/internal/deployspec"
)

func testRelease() *addonsv1alpha1.ZarfPackageRelease {
	return &addonsv1alpha1.ZarfPackageRelease{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "example-security-baseline",
			Namespace: "fleet-default",
		},
		Spec: addonsv1alpha1.ZarfPackageReleaseSpec{
			ClusterRef:      corev1.LocalObjectReference{Name: "example-cluster"},
			PackageProxyRef: addonsv1alpha1.ProxyReference{Name: "security-baseline"},
		},
	}
}

func testProxy(opts *addonsv1alpha1.DeployJobOptions) *addonsv1alpha1.ZarfPackageProxy {
	return &addonsv1alpha1.ZarfPackageProxy{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "security-baseline",
			Namespace: "fleet-default",
		},
		Spec: addonsv1alpha1.ZarfPackageProxySpec{
			Package: &addonsv1alpha1.ZarfPackageSource{
				Repository: "registry.local/packages/security-baseline",
				Version:    "1.4.2",
			},
			DeployJob: opts,
		},
	}
}

func TestBuildDeployJobDefaults(t *testing.T) {
	job := BuildDeployJob(testProxy(nil), testRelease(), "controller:dev", "/var/lib/caapz/cache", legacyStage())

	if job.Name != "example-security-baseline-deploy" || job.Namespace != "fleet-default" {
		t.Errorf("unexpected name/namespace: %s/%s", job.Namespace, job.Name)
	}
	owner := job.OwnerReferences[0]
	if owner.Kind != "ZarfPackageRelease" || owner.Controller == nil || !*owner.Controller {
		t.Errorf("job is not controller-owned by the release: %+v", owner)
	}
	if *job.Spec.BackoffLimit != 0 {
		t.Errorf("backoffLimit = %d, want 0 (the reconciler owns retries)", *job.Spec.BackoffLimit)
	}

	pod := job.Spec.Template.Spec
	container := pod.Containers[0]
	if container.Image != "controller:dev" {
		t.Errorf("image = %q, want the --deploy-image default", container.Image)
	}
	if container.Env[0].Name != "KUBECONFIG" || container.Env[0].Value != "/etc/caapz/kubeconfig/value" {
		t.Errorf("KUBECONFIG env wrong: %+v", container.Env)
	}
	if pod.SecurityContext.RunAsNonRoot == nil || !*pod.SecurityContext.RunAsNonRoot {
		t.Error("default pod security context is not runAsNonRoot")
	}

	byName := map[string]corev1.Volume{}
	for _, v := range pod.Volumes {
		byName[v.Name] = v
	}
	if byName["kubeconfig"].Secret == nil || byName["kubeconfig"].Secret.SecretName != "example-cluster-kubeconfig" {
		t.Errorf("kubeconfig volume wrong: %+v", byName["kubeconfig"])
	}
	if byName[cacheVolumeName].EmptyDir == nil {
		t.Errorf("default cache volume is not an emptyDir: %+v", byName[cacheVolumeName])
	}
	if byName["spec"].Secret == nil || byName["spec"].Secret.SecretName != "example-security-baseline-deploy-spec" {
		t.Errorf("rendered-spec volume wrong: %+v", byName["spec"])
	}
	for _, arg := range container.Args {
		if strings.Contains(arg, ":") && strings.Contains(arg, "/") {
			t.Errorf("args carry a registry reference (%q); the pod's only inputs are mounted files", arg)
		}
	}
}

func TestBuildDeployJobImageVersionVariable(t *testing.T) {
	tests := []struct {
		name  string
		image string
		want  string
	}{
		{
			name:  "spaced placeholder",
			image: "registry.internal/caapz:{{ .Meta.version }}",
			want:  "registry.internal/caapz:" + config.CLIVersion,
		},
		{
			name:  "unspaced placeholder",
			image: "registry.internal/caapz:{{.Meta.version}}",
			want:  "registry.internal/caapz:" + config.CLIVersion,
		},
		{
			name:  "no placeholder",
			image: "registry.internal/caapz:v1.2.3",
			want:  "registry.internal/caapz:v1.2.3",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := BuildDeployJob(testProxy(&addonsv1alpha1.DeployJobOptions{Image: tt.image}),
				testRelease(), "controller:dev", "/var/lib/caapz/cache", legacyStage())
			if got := job.Spec.Template.Spec.Containers[0].Image; got != tt.want {
				t.Errorf("image = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildDeployJobKnobs(t *testing.T) {
	job := BuildDeployJob(testProxy(&addonsv1alpha1.DeployJobOptions{
		Image:              "custom:1",
		ServiceAccountName: "deployer",
		PodSecurityContext: &corev1.PodSecurityContext{FSGroup: ptr.To(int64(2000))},
		Volumes: []corev1.Volume{
			{
				Name: cacheVolumeName,
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "big-cache"},
				},
			},
		},
		NodeSelector: map[string]string{"disk": "large"},
	}), testRelease(), "controller:dev", "/var/lib/caapz/cache", legacyStage())

	pod := job.Spec.Template.Spec
	if pod.Containers[0].Image != "custom:1" {
		t.Errorf("image = %q, want the proxy override", pod.Containers[0].Image)
	}
	if pod.ServiceAccountName != "deployer" || pod.NodeSelector["disk"] != "large" {
		t.Errorf("serviceAccount/nodeSelector knobs not applied: %+v", pod)
	}
	if pod.SecurityContext.FSGroup == nil || *pod.SecurityContext.FSGroup != 2000 {
		t.Errorf("podSecurityContext knob not applied: %+v", pod.SecurityContext)
	}
	cacheCount := 0
	for _, v := range pod.Volumes {
		if v.Name == cacheVolumeName {
			cacheCount++
			if v.PersistentVolumeClaim == nil {
				t.Errorf("user cache volume not used: %+v", v)
			}
		}
	}
	if cacheCount != 1 {
		t.Errorf("cache volume count = %d, want exactly 1", cacheCount)
	}
}

func TestDeployJobPhase(t *testing.T) {
	complete := batchv1.JobStatus{
		Conditions: []batchv1.JobCondition{
			{
				Type:   batchv1.JobComplete,
				Status: corev1.ConditionTrue,
			},
		},
	}
	failed := batchv1.JobStatus{
		Conditions: []batchv1.JobCondition{
			{
				Type:   batchv1.JobFailed,
				Status: corev1.ConditionTrue,
			},
		},
	}

	tests := []struct {
		name     string
		status   batchv1.JobStatus
		strategy addonsv1alpha1.DeploymentStrategy
		want     addonsv1alpha1.ReleasePhase
	}{
		{
			name:     "running job",
			status:   batchv1.JobStatus{},
			strategy: addonsv1alpha1.StrategyReconcile,
			want:     addonsv1alpha1.PhaseDeploying,
		},
		{
			name:     "complete reconcile job",
			status:   complete,
			strategy: addonsv1alpha1.StrategyReconcile,
			want:     addonsv1alpha1.PhaseDeployed,
		},
		{
			name:     "complete apply-once job",
			status:   complete,
			strategy: addonsv1alpha1.StrategyApplyOnce,
			want:     addonsv1alpha1.PhaseCompleted,
		},
		{
			name:     "failed job",
			status:   failed,
			strategy: addonsv1alpha1.StrategyReconcile,
			want:     addonsv1alpha1.PhaseFailed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DeployJobPhase(&batchv1.Job{Status: tt.status}, tt.strategy)
			if got != tt.want {
				t.Errorf("DeployJobPhase() = %q, want %q", got, tt.want)
			}
		})
	}
}

// legacyStage is the single-package form's normalized stage, with the pre-stages names.
func legacyStage() stage {
	return stage{jobSuffix: "-deploy", specFileName: deployspec.FileName}
}

// TestBuildDeployJobStage is the stage-shaped Job contract: the suffix, the stage label, and
// the spec file the pod reads all come from the normalized stage, and the single-package form
// keeps its pre-stages name with no stage label - an upgrade renames nothing.
func TestBuildDeployJobStage(t *testing.T) {
	st := stage{
		name:         "storage-seed",
		jobSuffix:    "-storage-seed-deploy",
		specFileName: "stage-storage-seed.yaml",
	}
	job := BuildDeployJob(testProxy(nil), testRelease(), "controller:dev", "/cache", st)
	if want := testRelease().Name + "-storage-seed-deploy"; job.Name != want {
		t.Errorf("job name = %q, want %q", job.Name, want)
	}
	if job.Labels[stageLabel] != "storage-seed" {
		t.Errorf("stage label = %q, want storage-seed", job.Labels[stageLabel])
	}
	args := job.Spec.Template.Spec.Containers[0].Args
	found := false
	for _, arg := range args {
		if strings.HasSuffix(arg, "/stage-storage-seed.yaml") {
			found = true
		}
	}
	if !found {
		t.Errorf("the pod does not read the stage's document: %v", args)
	}

	legacy := BuildDeployJob(testProxy(nil), testRelease(), "controller:dev", "/cache", legacyStage())
	if _, ok := legacy.Labels[stageLabel]; ok {
		t.Error("the single-package form must carry no stage label")
	}
	if want := testRelease().Name + "-deploy"; legacy.Name != want {
		t.Errorf("legacy job name = %q, want %q", legacy.Name, want)
	}
}

// TestJobNameTruncation pins the 63-character budget: names that fit pass through verbatim,
// long ones keep their whole suffix and stay distinct from truncated siblings.
func TestJobNameTruncation(t *testing.T) {
	if got := jobName("short", "-deploy"); got != "short-deploy" {
		t.Errorf("short name mangled: %q", got)
	}
	long := strings.Repeat("c", 70)
	a := jobName(long+"-a", "-storage-seed-deploy")
	b := jobName(long+"-b", "-storage-seed-deploy")
	for _, name := range []string{a, b} {
		if len(name) > 63 {
			t.Errorf("name over budget: %q (%d)", name, len(name))
		}
		if !strings.HasSuffix(name, "-storage-seed-deploy") {
			t.Errorf("suffix did not survive: %q", name)
		}
	}
	if a == b {
		t.Errorf("truncated siblings collide: %q", a)
	}
}

func TestBuildDeployJobZarfBinary(t *testing.T) {
	proxy := testProxy(&addonsv1alpha1.DeployJobOptions{
		Image: "ghcr.io/zarf-dev/zarf/agent:v1.2.0",
		Zarf:  &addonsv1alpha1.ZarfCLIOptions{},
	})
	proxy.Status.ResolvedRef = "registry.local/packages/security-baseline:1.4.2"
	proxy.Status.ResolvedDigest = "sha256:abc"

	job := BuildDeployJob(proxy, testRelease(), "controller:dev", "/var/lib/caapz/cache", legacyStage())
	container := job.Spec.Template.Spec.Containers[0]
	wantArgs := []string{
		"package",
		"deploy",
		"oci://registry.local/packages/security-baseline@sha256:abc",
		"--confirm",
	}
	if strings.Join(container.Args, " ") != strings.Join(wantArgs, " ") {
		t.Errorf("args = %v, want %v", container.Args, wantArgs)
	}
	if strings.Join(container.Command, " ") != "/zarf" {
		t.Errorf("command = %v, want /zarf - the upstream zarf images declare no ENTRYPOINT", container.Command)
	}

	env := map[string]string{}
	for _, e := range container.Env {
		env[e.Name] = e.Value
	}
	if env["ZARF_CONFIG"] != "/etc/caapz/spec/zarf-config.yaml" {
		t.Errorf("ZARF_CONFIG = %q, want the mounted zarf-config.yaml", env["ZARF_CONFIG"])
	}
	if env["DOCKER_CONFIG"] != "/etc/caapz/spec" {
		t.Errorf("DOCKER_CONFIG = %q, want the spec mount directory", env["DOCKER_CONFIG"])
	}
	if env["KUBECONFIG"] == "" {
		t.Error("KUBECONFIG missing; the CLI resolves its target cluster from it")
	}
}

func TestBuildRemovalJobZarfBinary(t *testing.T) {
	proxy := testProxy(&addonsv1alpha1.DeployJobOptions{Zarf: &addonsv1alpha1.ZarfCLIOptions{}})
	job := BuildRemovalJob(proxy, testRelease(), "controller:dev", "/cache", "security-baseline")
	container := job.Spec.Template.Spec.Containers[0]
	wantArgs := []string{
		"package",
		"remove",
		"security-baseline",
		"--confirm",
		"--tmpdir", "/cache/tmp",
	}
	if strings.Join(container.Args, " ") != strings.Join(wantArgs, " ") {
		t.Errorf("args = %v, want %v", container.Args, wantArgs)
	}
}

func TestBuildDeployJobZarfBinaryPath(t *testing.T) {
	proxy := testProxy(&addonsv1alpha1.DeployJobOptions{
		Zarf: &addonsv1alpha1.ZarfCLIOptions{Path: "/usr/local/bin/zarf"},
	})
	job := BuildDeployJob(proxy, testRelease(), "controller:dev", "/cache", legacyStage())
	command := job.Spec.Template.Spec.Containers[0].Command
	if strings.Join(command, " ") != "/usr/local/bin/zarf" {
		t.Errorf("command = %v, want the declared zarfBinaryPath", command)
	}
}

func TestBuildDeployJobZarfBinaryValues(t *testing.T) {
	proxy := testProxy(&addonsv1alpha1.DeployJobOptions{Zarf: &addonsv1alpha1.ZarfCLIOptions{}})
	proxy.Status.ResolvedRef = "registry.local/packages/security-baseline:1.4.2"
	proxy.Status.ResolvedDigest = "sha256:abc"
	st := legacyStage()
	st.values = &apiextensionsv1.JSON{Raw: []byte(`{"replicas":3}`)}

	job := BuildDeployJob(proxy, testRelease(), "controller:dev", "/cache", st)
	args := strings.Join(job.Spec.Template.Spec.Containers[0].Args, " ")
	if !strings.Contains(args, "--values /etc/caapz/spec/values.yaml") {
		t.Errorf("args = %q, want the rendered values file passed via --values", args)
	}
}

func TestBuildDeployJobZarfBinaryDeployOptions(t *testing.T) {
	proxy := testProxy(&addonsv1alpha1.DeployJobOptions{Zarf: &addonsv1alpha1.ZarfCLIOptions{}})
	proxy.Status.ResolvedRef = "registry.local/packages/security-baseline:1.4.2"
	proxy.Status.ResolvedDigest = "sha256:abc"
	st := legacyStage()
	st.options = &addonsv1alpha1.DeployOptions{
		TakeOwnership:     true,
		ForceConflicts:    true,
		Timeout:           &metav1.Duration{Duration: 20 * time.Minute},
		Retries:           ptr.To(int32(5)),
		NamespaceOverride: "custom-ns",
		OCIConcurrency:    ptr.To(int32(4)),
		OCIChunkSize:      ptr.To(resource.MustParse("16Mi")),
		Skip: &addonsv1alpha1.SkipOptions{
			ValuesSchemaValidation: true,
			ArchitectureCheck:      true,
		},
	}

	job := BuildDeployJob(proxy, testRelease(), "controller:dev", "/cache", st)
	args := strings.Join(job.Spec.Template.Spec.Containers[0].Args, " ")
	for _, want := range []string{
		"--take-ownership",
		"--force-conflicts",
		"--timeout 20m0s",
		"--retries 5",
		"--namespace custom-ns",
		"--oci-concurrency 4",
		"--oci-chunk-size 16777216",
		"--skip-values-schema-validation",
		"--skip-architecture-check",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("args = %q, want %q", args, want)
		}
	}
}

// TestBuildDeployJobZarfBinaryOperatorDefaults pins the CLI-mode defaults an air-gapped
// operator relies on without declaring anything: the automatic /tmp emptyDir under the
// read-only root filesystem, the logs-fallback termination policy that puts the CLI's last
// output into the release condition, and SSL_CERT_FILE only when the source declares a CA.
func TestBuildDeployJobZarfBinaryOperatorDefaults(t *testing.T) {
	proxy := testProxy(&addonsv1alpha1.DeployJobOptions{Zarf: &addonsv1alpha1.ZarfCLIOptions{}})
	st := legacyStage()
	st.source = proxy.Spec.Package

	job := BuildDeployJob(proxy, testRelease(), "controller:dev", "/cache", st)
	pod := job.Spec.Template.Spec
	container := pod.Containers[0]

	if container.TerminationMessagePolicy != corev1.TerminationMessageFallbackToLogsOnError {
		t.Errorf("terminationMessagePolicy = %q, want FallbackToLogsOnError", container.TerminationMessagePolicy)
	}
	tmpMounted := false
	for _, m := range container.VolumeMounts {
		if m.MountPath == "/tmp" && m.Name == "zarf-tmp" {
			tmpMounted = true
		}
	}
	if !tmpMounted {
		t.Errorf("no automatic /tmp emptyDir mount: %+v", container.VolumeMounts)
	}
	for _, e := range container.Env {
		if e.Name == "SSL_CERT_FILE" {
			t.Errorf("SSL_CERT_FILE set without a declared CA: %+v", container.Env)
		}
	}

	proxy.Spec.Package.FromZarfState = true
	st.source = proxy.Spec.Package
	job = BuildDeployJob(proxy, testRelease(), "controller:dev", "/cache", st)
	found := false
	for _, e := range job.Spec.Template.Spec.Containers[0].Env {
		if e.Name == "SSL_CERT_FILE" && e.Value == "/etc/caapz/spec/ca.crt" {
			found = true
		}
	}
	if !found {
		t.Error("SSL_CERT_FILE missing for a fromZarfState source - the mounted CA goes untrusted")
	}

	userTmp := testProxy(&addonsv1alpha1.DeployJobOptions{
		Zarf:         &addonsv1alpha1.ZarfCLIOptions{},
		VolumeMounts: []corev1.VolumeMount{{Name: "scratch", MountPath: "/tmp"}},
	})
	job = BuildDeployJob(userTmp, testRelease(), "controller:dev", "/cache", legacyStage())
	for _, v := range job.Spec.Template.Spec.Volumes {
		if v.Name == "zarf-tmp" {
			t.Error("automatic /tmp volume added despite a user-declared /tmp mount")
		}
	}
}
