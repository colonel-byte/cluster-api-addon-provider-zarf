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
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
	"github.com/colonel-byte/cluster-api-addon-provider-zarf/config"
	"github.com/colonel-byte/cluster-api-addon-provider-zarf/internal/deployspec"
)

// Each deploy runs in its own Kubernetes Job rather than in the controller process, because the
// Zarf SDK resolves its target cluster from the process environment (KUBECONFIG) and because
// package actions execute arbitrary commands on the deploying machine. A Job gives every deploy
// its own environment, its own blast radius, and a lifetime independent of the controller pod.

const (
	// cacheVolumeName is the deploy pod's package cache volume. A proxy's deployJob.volumes
	// entry with this name replaces the default emptyDir.
	cacheVolumeName = "zarf-cache"

	// kubeconfigMountPath is where the target cluster's kubeconfig secret mounts; KUBECONFIG
	// points at its "value" key, the key CAPI writes.
	kubeconfigMountPath = "/etc/caapz/kubeconfig"

	// specMountPath is where the rendered deploy spec mounts. The deploy pod acts as a pure
	// operator: its entire input is files on disk - this spec, the kubeconfig, the cache -
	// and it holds no management-cluster credentials or API access. Results return in the
	// pod's termination message; the controller patches release status.
	specMountPath = "/etc/caapz/spec"

	// releaseLabel on a deploy Job names the ZarfPackageRelease it realizes.
	releaseLabel = "addons.colonel-byte.dev/release"

	// clusterLabel on a deploy Job names its target cluster - what the §6 step 6
	// one-Job-per-cluster rule lists by.
	clusterLabel = "addons.colonel-byte.dev/cluster"

	// stageLabel on a deploy Job names the stage it realizes, empty-omitted on the
	// single-package form. Job creation is the commit point: a controller restart between
	// creating a Job and writing status recovers the in-flight stage from this label rather
	// than guessing, and for an ApplyOnce seed stage guessing wrong is the destructive
	// direction (docs/dev/design-package-stages.md).
	stageLabel = "addons.colonel-byte.dev/stage"
)

// jobName fits base+suffix into the 63-character object-name budget: kept verbatim when it
// fits, else base is cut and a short hash of the full name keeps truncated siblings distinct.
// The suffix survives whole so `kubectl get jobs` still reads.
func jobName(base, suffix string) string {
	name := base + suffix
	if len(name) <= 63 {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	digest := hex.EncodeToString(sum[:])[:8]
	return base[:63-len(suffix)-9] + "-" + digest + suffix
}

// BuildDeployJob renders the Job that deploys one stage of proxy's declaration for release -
// the single-package form being the one-stage case, whose suffix and spec file keep their
// pre-stages names. defaultImage and cachePath come from the manager's --deploy-image and
// --cache-path flags; the proxy's deployJob knobs override pod-level details.
func BuildDeployJob(proxy *addonsv1alpha1.ZarfPackageProxy, release *addonsv1alpha1.ZarfPackageRelease, defaultImage, cachePath string, st stage) *batchv1.Job {
	// The subcommand reads everything from the mounted spec file - never the management
	// cluster - and reports through the pod termination message.
	args := []string{
		"deploy",
		"--spec", specMountPath + "/" + st.specFileName,
		"--cache-path", cachePath,
	}
	if useZarfBinary(proxy) {
		// The stock CLI takes its source as an argument, so the digest-pinned reference rides
		// the Job spec rather than the mounted file; everything else - set values, components,
		// transport - comes from the mounted zarf-config.yaml ZARF_CONFIG names. The deploy
		// gates only stamp Jobs from a resolved proxy, so the reference is present here.
		ref := ""
		if resolution := packageResolution(proxy, st); resolution != nil {
			ref = pinnedRef(resolution.ResolvedRef, resolution.ResolvedDigest)
		}
		args = []string{"package", "deploy", "oci://" + ref, "--confirm"}
		if st.options != nil {
			if st.options.TakeOwnership {
				args = append(args, "--take-ownership")
			}
			if st.options.ForceConflicts {
				args = append(args, "--force-conflicts")
			}
			if st.options.Timeout != nil {
				args = append(args, "--timeout", st.options.Timeout.Duration.String())
			}
			if st.options.Retries != nil {
				args = append(args, "--retries", strconv.FormatInt(int64(*st.options.Retries), 10))
			}
			if st.options.NamespaceOverride != "" {
				args = append(args, "--namespace", st.options.NamespaceOverride)
			}
			if st.options.OCIConcurrency != nil {
				args = append(args, "--oci-concurrency", strconv.FormatInt(int64(*st.options.OCIConcurrency), 10))
			}
			if st.options.OCIChunkSizeBytes != 0 {
				args = append(args, "--oci-chunk-size", strconv.FormatInt(st.options.OCIChunkSizeBytes, 10))
			}
			if st.options.Skip != nil {
				if st.options.Skip.ValuesSchemaValidation {
					args = append(args, "--skip-values-schema-validation")
				}
				if st.options.Skip.ArchitectureCheck {
					args = append(args, "--skip-architecture-check")
				}
			}
		}
		if st.values != nil || len(st.valuesFrom) > 0 {
			// The rendered values document, beside the config in the spec Secret; zarf's
			// config file has no key for values, so the flag is the only way in.
			args = append(args, "--values", specMountPath+"/"+deployspec.ValuesFileName(st.name))
		}
	}
	job := buildJob(proxy, release, defaultImage, cachePath, st.jobSuffix, args, true)
	if useZarfBinary(proxy) {
		container := &job.Spec.Template.Spec.Containers[0]
		container.Env = append(container.Env,
			corev1.EnvVar{Name: "ZARF_CONFIG", Value: specMountPath + "/" + deployspec.ZarfConfigFileName(st.name)},
			// The directory, not the file: oras reads $DOCKER_CONFIG/config.json.
			corev1.EnvVar{Name: "DOCKER_CONFIG", Value: specMountPath},
		)
		// The subcommand path builds the registry CA into its own TLS client; the stock CLI
		// has no config key for one, so the bundle the controller mounts is trusted the way
		// any Go binary allows - SSL_CERT_FILE. Set only when the source declares a CA: the
		// variable replaces the image's root store, and pointing it at a file the Secret
		// does not carry would strip the pod's roots instead.
		if source := st.source; source != nil &&
			(source.FromZarfState || source.CABundleSecretRef != nil || source.CABundleConfigMapRef != nil) {
			container.Env = append(container.Env,
				corev1.EnvVar{Name: "SSL_CERT_FILE", Value: specMountPath + "/" + deployspec.CAFileName})
		}
	}
	if st.name != "" {
		job.Labels[stageLabel] = st.name
	}
	return job
}

// BuildInitJob renders the Job that deploys spec.init.package for release - §6 step 5's
// auto-init deploy path. The deploy Job's exact contract, reading the init spec file rendered
// beside the main one in the release's deploy-spec Secret.
func BuildInitJob(proxy *addonsv1alpha1.ZarfPackageProxy, release *addonsv1alpha1.ZarfPackageRelease, defaultImage, cachePath string) *batchv1.Job {
	args := []string{
		"deploy",
		"--spec", specMountPath + "/" + deployspec.InitFileName,
		"--cache-path", cachePath,
	}
	return buildJob(proxy, release, defaultImage, cachePath, "-init", args, true)
}

// BuildRemovalJob renders the Job that uninstalls proxy's package for a deleting release
// (docs/dev/architecture.md §8B) - the deploy Job's exact plumbing with a remove subcommand.
// packageName keys zarf's deployed-package record on the workload cluster; the pod reads the
// package definition from that record, so no deploy spec and no registry are involved.
func BuildRemovalJob(proxy *addonsv1alpha1.ZarfPackageProxy, release *addonsv1alpha1.ZarfPackageRelease, defaultImage, cachePath, packageName string) *batchv1.Job {
	args := []string{
		"remove",
		"--name", packageName,
		"--cache-path", cachePath,
	}
	if useZarfBinary(proxy) {
		// --tmpdir keeps the CLI's scratch writes on the cache volume; the root filesystem is
		// read-only by default, and a removal mounts no spec Secret to carry a config file.
		args = []string{"package", "remove", packageName, "--confirm", "--tmpdir", cachePath + "/tmp"}
	}
	return buildJob(proxy, release, defaultImage, cachePath, "-remove", args, false)
}

// imageVersionVariable is the `{{ .Meta.version }}` placeholder a deploy image reference may
// carry, expanded to the controller's own released version. Whitespace inside the braces is
// tolerated; any other spelling passes through and fails image-reference parsing loudly.
var imageVersionVariable = regexp.MustCompile(`\{\{\s*\.Meta\.version\s*\}\}`)

// useZarfBinary reports whether the proxy's deployJob.zarf knob routes its Jobs through the
// stock zarf CLI rather than this project's deploy subcommand.
func useZarfBinary(proxy *addonsv1alpha1.ZarfPackageProxy) bool {
	return proxy.Spec.DeployJob != nil && proxy.Spec.DeployJob.Zarf != nil
}

// buildJob is the §6 Job contract shared by deploys and removals: the controller's image, the
// kubeconfig mount KUBECONFIG points at, the cache volume, the deployJob knobs, backoffLimit 0,
// and release ownership. withSpec mounts the rendered deploy-spec Secret, which a removal does
// not need.
func buildJob(proxy *addonsv1alpha1.ZarfPackageProxy, release *addonsv1alpha1.ZarfPackageRelease, defaultImage, cachePath, suffix string, args []string, withSpec bool) *batchv1.Job {
	opts := proxy.Spec.DeployJob
	if opts == nil {
		opts = &addonsv1alpha1.DeployJobOptions{}
	}

	image := defaultImage
	if opts.Image != "" {
		image = opts.Image
	}
	image = imageVersionVariable.ReplaceAllString(image, config.CLIVersion)

	podSecurity := opts.PodSecurityContext
	if podSecurity == nil {
		podSecurity = &corev1.PodSecurityContext{
			RunAsNonRoot:   ptr.To(true),
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		}
	}
	containerSecurity := opts.SecurityContext
	if containerSecurity == nil {
		containerSecurity = &corev1.SecurityContext{
			AllowPrivilegeEscalation: ptr.To(false),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			ReadOnlyRootFilesystem:   ptr.To(true),
		}
	}

	volumes := []corev1.Volume{
		{
			Name: "kubeconfig",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					// The admin kubeconfig secret CAPI maintains per cluster, or the
					// external target's own credential secret.
					SecretName: kubeconfigSecretName(release),
				},
			},
		},
	}
	if withSpec {
		volumes = append(volumes, corev1.Volume{
			Name: "spec",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					// The rendered deploy spec (package repository pinned by digest,
					// rendered values and variables, component selection), stamped
					// before the Job and owned by the release.
					SecretName: release.Name + "-deploy-spec",
				},
			},
		})
	}
	cacheProvided := false
	for _, v := range opts.Volumes {
		if v.Name == cacheVolumeName {
			cacheProvided = true
		}
		volumes = append(volumes, v)
	}
	if !cacheProvided {
		volumes = append(volumes, corev1.Volume{
			Name:         cacheVolumeName,
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		})
	}

	mounts := []corev1.VolumeMount{
		{Name: "kubeconfig", MountPath: kubeconfigMountPath, ReadOnly: true},
		{Name: cacheVolumeName, MountPath: cachePath},
	}
	if withSpec {
		mounts = append(mounts, corev1.VolumeMount{Name: "spec", MountPath: specMountPath, ReadOnly: true})
	}
	mounts = append(mounts, opts.VolumeMounts...)

	var command []string
	terminationPolicy := corev1.TerminationMessageReadFile
	if useZarfBinary(proxy) {
		// The upstream zarf images declare no ENTRYPOINT - CMD only - so args alone would
		// exec args[0]; the binary sits at /zarf in every published zarf image, and
		// deployJob.zarf.path names it in an image that keeps it elsewhere.
		binary := opts.Zarf.Path
		if binary == "" {
			binary = "/zarf"
		}
		command = []string{binary}

		// The stock CLI writes no termination message, which would reduce every failure to
		// "the pod left no message" on the release; the fallback puts the CLI's last output
		// where the controller already reads results from.
		terminationPolicy = corev1.TerminationMessageFallbackToLogsOnError
	}

	// Both the stock CLI and ./zarf / cmd actions in SDK mode can write scratch under /tmp
	// while the pod's root filesystem is read-only by default - so /tmp gets an emptyDir
	// unless the proxy mounts its own.
	tmpProvided := false
	for _, m := range opts.VolumeMounts {
		if m.MountPath == "/tmp" {
			tmpProvided = true
		}
	}
	if !tmpProvided {
		volumes = append(volumes, corev1.Volume{
			Name:         "zarf-tmp",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		})
		mounts = append(mounts, corev1.VolumeMount{Name: "zarf-tmp", MountPath: "/tmp"})
	}

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName(release.Name, suffix),
			Namespace: release.Namespace,
			Labels: map[string]string{
				releaseLabel: release.Name,
				clusterLabel: release.Spec.ClusterRef.Name,
			},
			// Owned by the release so the Job is garbage-collected with it and release
			// events requeue on Job completion once the watch is wired.
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion:         addonsv1alpha1.GroupVersion.String(),
				Kind:               "ZarfPackageRelease",
				Name:               release.Name,
				UID:                release.UID,
				Controller:         ptr.To(true),
				BlockOwnerDeletion: ptr.To(true),
			}},
		},
		Spec: batchv1.JobSpec{
			// The reconciler owns retries, so the release stays the single record of
			// attempts; a failed pod fails the Job immediately.
			BackoffLimit: ptr.To(int32(0)),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{releaseLabel: release.Name},
				},
				Spec: corev1.PodSpec{
					RestartPolicy:      corev1.RestartPolicyNever,
					ServiceAccountName: opts.ServiceAccountName,
					SecurityContext:    podSecurity,
					NodeSelector:       opts.NodeSelector,
					Tolerations:        opts.Tolerations,
					Volumes:            volumes,
					Containers: []corev1.Container{{
						Name:                     strings.TrimPrefix(suffix, "-"),
						Image:                    image,
						Command:                  command,
						Args:                     args,
						TerminationMessagePolicy: terminationPolicy,
						SecurityContext:          containerSecurity,
						VolumeMounts:             mounts,
						Env: []corev1.EnvVar{{
							Name:  "KUBECONFIG",
							Value: kubeconfigMountPath + "/value",
						}},
					}},
				},
			},
		},
	}
}

// EnsureDeployJob returns the release's deploy Job, creating job when none exists. An existing
// Job is returned as found - never mutated, so an in-flight deploy is not disturbed.
func (r *ZarfPackageProxyReconciler) EnsureDeployJob(ctx context.Context, job *batchv1.Job) (*batchv1.Job, error) {
	existing := &batchv1.Job{}
	err := r.Get(ctx, client.ObjectKeyFromObject(job), existing)
	if err == nil {
		return existing, nil
	}
	if !apierrors.IsNotFound(err) {
		return nil, err
	}
	return job, r.Create(ctx, job)
}

// DeployJobPhase maps a deploy Job's state to the release phase it implies: Deploying while the
// Job runs, Failed on the Failed condition, and Deployed - or Completed, for ApplyOnce - on the
// Complete condition.
func DeployJobPhase(job *batchv1.Job, strategy addonsv1alpha1.DeploymentStrategy) addonsv1alpha1.ReleasePhase {
	for _, c := range job.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobComplete:
			if strategy == addonsv1alpha1.StrategyApplyOnce {
				return addonsv1alpha1.PhaseCompleted
			}
			return addonsv1alpha1.PhaseDeployed
		case batchv1.JobFailed:
			return addonsv1alpha1.PhaseFailed
		}
	}
	return addonsv1alpha1.PhaseDeploying
}
