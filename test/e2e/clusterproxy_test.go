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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
)

// ClusterZarfPackageProxy on a live cluster (architecture.md §2C). The envtest suite drives
// Reconcile directly, so what only this suite can show is the second controller's own wiring: a
// request with no namespace arriving from each watch, and the kind's finalizer letting it go.

// controllerNamespace is where e2e:run installs the manager, and so where a cluster-scoped
// proxy's signing-key and registry references resolve when they name no namespace.
const controllerNamespace = "caapz-system"

// createClusterProxy creates the fixture, first clearing one an interrupted run left behind, and
// registers cleanup. Cluster-scoped objects outlive every namespace a test creates, so unlike a
// namespaced proxy nothing else would ever collect a leftover.
func createClusterProxy(t *testing.T, c client.Client, proxy *addonsv1alpha1.ClusterZarfPackageProxy) {
	t.Helper()
	deleteClusterProxy(t, c, proxy)
	if err := c.Create(t.Context(), proxy); err != nil {
		t.Fatalf("creating cluster proxy %s: %v", proxy.Name, err)
	}
	t.Cleanup(func() {
		_ = c.Delete(context.Background(), proxy) //nolint:errcheck // best-effort cleanup
	})
}

// deleteClusterProxy deletes proxy and waits for its finalizer to release it.
func deleteClusterProxy(t *testing.T, c client.Client, proxy *addonsv1alpha1.ClusterZarfPackageProxy) {
	t.Helper()
	if err := c.Delete(t.Context(), proxy); err != nil {
		if apierrors.IsNotFound(err) {
			return
		}
		t.Fatalf("deleting cluster proxy %s: %v", proxy.Name, err)
	}
	waitFor(t, "the cluster proxy never finalized", func(ctx context.Context) (bool, error) {
		err := c.Get(ctx, client.ObjectKeyFromObject(proxy), &addonsv1alpha1.ClusterZarfPackageProxy{})
		return apierrors.IsNotFound(err), client.IgnoreNotFound(err)
	})
	// Delete leaves the object's resourceVersion and UID set, which Create rejects.
	proxy.ResourceVersion = ""
	proxy.UID = ""
}

// TestClusterProxyFollowsClusterIntoItsNamespace is the kind's reason to exist: one proxy with
// no namespace reaches a cluster in a namespace of its own, and the release is stamped there -
// beside the cluster, not beside the proxy or the controller.
//
// The cluster is an external one, enrolled by a credential secret the test creates (§2D). That
// keeps the standing topology untouched, and it makes the match arrive as an event on something
// other than the proxy - so the release appearing proves the watch routes a namespaced object to
// a namespace-less request, which no amount of calling Reconcile by hand can.
func TestClusterProxyFollowsClusterIntoItsNamespace(t *testing.T) {
	c := phase1Client(t)

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:   "caapz-e2e-cluster-pluto",
		Labels: map[string]string{suiteOwnedLabel: suiteOwner},
	}}
	if err := c.Create(t.Context(), ns); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatalf("creating the cluster's namespace: %v", err)
	}
	t.Cleanup(func() {
		_ = c.Delete(context.Background(), ns) //nolint:errcheck // best-effort cleanup
	})

	// Retain, and a package nothing staged: this is matching and stamping only, like Phase 1.
	// The selector is a label the standing cluster does not carry, so the proxy starts with
	// nothing to match.
	enrolled := map[string]string{"e2e.addons.colonel-byte.dev/planet": "pluto"}
	proxy := &addonsv1alpha1.ClusterZarfPackageProxy{
		ObjectMeta: metav1.ObjectMeta{Name: "e2e-cluster-float"},
		Spec: addonsv1alpha1.ZarfPackageProxySpec{
			ClusterSelector:  metav1.LabelSelector{MatchLabels: enrolled},
			ExternalClusters: true,
			DeletionPolicy:   addonsv1alpha1.PolicyRetain,
			Package: &addonsv1alpha1.ZarfPackageSource{
				Repository: registryHost + "/packages/e2e-cluster-float",
				Version:    "0.0.1",
			},
		},
	}
	createClusterProxy(t, c, proxy)
	waitFor(t, "the cluster proxy was never reconciled", func(ctx context.Context) (bool, error) {
		if err := c.Get(ctx, client.ObjectKeyFromObject(proxy), proxy); err != nil {
			return false, err
		}
		return proxy.Status.ObservedGeneration == proxy.Generation, nil
	})
	if len(proxy.Status.MatchingClusters) != 0 {
		t.Fatalf("matchingClusters = %v, want none before any cluster carries the label", proxy.Status.MatchingClusters)
	}

	// Enroll the cluster. The kubeconfig is never used: nothing resolves, so nothing deploys.
	credential := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "pluto-admin-cred", Namespace: ns.Name, Labels: enrolled},
		Type:       "creds.addons.colonel-byte.dev/zarf",
		Data:       map[string][]byte{"value": []byte("not a kubeconfig; never read")},
	}
	if err := c.Create(t.Context(), credential); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatalf("enrolling the external cluster: %v", err)
	}

	release := &addonsv1alpha1.ZarfPackageRelease{}
	releaseKey := types.NamespacedName{Namespace: ns.Name, Name: "e2e-cluster-float-pluto"}
	waitFor(t, "no release was stamped in the cluster's namespace", func(ctx context.Context) (bool, error) {
		err := c.Get(ctx, releaseKey, release)
		return err == nil, client.IgnoreNotFound(err)
	})
	if ref := release.Spec.PackageProxyRef; ref.Kind != addonsv1alpha1.ProxyKindCluster || ref.Name != proxy.Name {
		t.Fatalf("packageProxyRef = %+v, want %s/%s", ref, addonsv1alpha1.ProxyKindCluster, proxy.Name)
	}
	if release.Spec.ClusterRef.Name != "pluto" {
		t.Fatalf("clusterRef = %q, want pluto", release.Spec.ClusterRef.Name)
	}

	// The release event routes back to the proxy, whose status names the cluster by namespace.
	waitFor(t, "the cluster proxy never recorded the match", func(ctx context.Context) (bool, error) {
		if err := c.Get(ctx, client.ObjectKeyFromObject(proxy), proxy); err != nil {
			return false, err
		}
		return slices.Contains(proxy.Status.MatchingClusters, ns.Name+"/pluto"), nil
	})

	// A namespaced proxy asking for the same label from another namespace still gets nothing.
	local := testProxy("e2e-cluster-float-local", "default")
	local.Spec.ClusterSelector = metav1.LabelSelector{MatchLabels: enrolled}
	local.Spec.ExternalClusters = true
	createProxy(t, c, local)
	waitFor(t, "the namespaced proxy was never reconciled", func(ctx context.Context) (bool, error) {
		if err := c.Get(ctx, client.ObjectKeyFromObject(local), local); err != nil {
			return false, err
		}
		return local.Status.ObservedGeneration == local.Generation, nil
	})
	if len(local.Status.MatchingClusters) != 0 {
		t.Fatalf("a namespaced proxy matched %v across namespaces", local.Status.MatchingClusters)
	}

	// Deleting the proxy runs its finalizer on the stored kind and takes the release along.
	deleteClusterProxy(t, c, proxy)
	waitFor(t, "the release outlived its cluster proxy", func(ctx context.Context) (bool, error) {
		err := c.Get(ctx, releaseKey, &addonsv1alpha1.ZarfPackageRelease{})
		return apierrors.IsNotFound(err), client.IgnoreNotFound(err)
	})
}

// TestClusterProxyReferenceScopes pins which namespace each kind of reference resolves in, on
// the standing cluster and against the real registry: the signing key in the controller's
// namespace, values in the cluster's.
//
// The key is planted twice under one name - the pair the package was signed with in the
// controller's namespace, an unrelated pair in the cluster's - so verification succeeding says
// where the key was read from, and not merely that some key was found.
//
// Nothing deploys. A dependsOn naming a proxy that does not exist holds the release, which keeps
// this off the shared cluster's Zarf state and shows the dependency resolving among
// ClusterZarfPackageProxies; the deploy spec is rendered regardless, and it is the evidence.
func TestClusterProxyReferenceScopes(t *testing.T) {
	c := phase1Client(t)
	dir := os.Getenv("E2E_KEY_DIR")
	if dir == "" {
		t.Skip("E2E_KEY_DIR is not set; run this suite with `go run ./magefiles/core e2e:run`")
	}

	const keyName, valuesName = "e2e-cluster-cosign-key", "e2e-cluster-values"
	objects := []client.Object{
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: valuesName, Namespace: "default"},
			Data:       map[string]string{"values.yaml": "e2eMarker: from-the-clusters-namespace\n"},
		},
	}
	for namespace, pair := range map[string]string{controllerNamespace: "cosign", "default": "wrong"} {
		key, err := os.ReadFile(filepath.Join(dir, pair+".pub"))
		if err != nil {
			t.Fatalf("unable to read the %s fixture public key: %v", pair, err)
		}
		objects = append(objects, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: keyName, Namespace: namespace},
			Data:       map[string][]byte{"cosign.pub": key},
		})
	}
	for _, obj := range objects {
		if err := c.Create(t.Context(), obj); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatalf("creating %s/%s: %v", obj.GetNamespace(), obj.GetName(), err)
		}
		t.Cleanup(func() {
			_ = c.Delete(context.Background(), obj) //nolint:errcheck // best-effort cleanup
		})
	}

	proxy := &addonsv1alpha1.ClusterZarfPackageProxy{
		ObjectMeta: metav1.ObjectMeta{Name: "e2e-cluster-scopes"},
		Spec: addonsv1alpha1.ZarfPackageProxySpec{
			ClusterSelector: metav1.LabelSelector{},
			DeletionPolicy:  addonsv1alpha1.PolicyRetain,
			Package: &addonsv1alpha1.ZarfPackageSource{
				Repository:            appPackageRepository,
				Version:               appPackageVersion,
				API:                   addonsv1alpha1.PackageAPIV1Beta1,
				SignatureKeySecretRef: &addonsv1alpha1.NamespacedReference{Name: keyName},
			},
			ValuesFrom: []addonsv1alpha1.ValuesSource{
				{
					Kind: addonsv1alpha1.ValuesReferenceKindConfigMap,
					Name: valuesName,
				},
			},
			DependsOn: []addonsv1alpha1.DependencyReference{
				{
					Name: "e2e-cluster-ghost",
				},
			},
		},
	}
	createClusterProxy(t, c, proxy)

	waitFor(t, "the package never verified against the key in the controller's namespace", func(ctx context.Context) (bool, error) {
		if err := c.Get(ctx, client.ObjectKeyFromObject(proxy), proxy); err != nil {
			return false, err
		}
		if resolved := meta.FindStatusCondition(proxy.Status.Conditions, addonsv1alpha1.ConditionPackageResolved); resolved != nil {
			t.Logf("PackageResolved: %s/%s: %s", resolved.Status, resolved.Reason, resolved.Message)
		}
		return meta.IsStatusConditionTrue(proxy.Status.Conditions, addonsv1alpha1.ConditionPackageSignatureVerified), nil
	})

	releaseKey := types.NamespacedName{Namespace: "default", Name: proxy.Name + "-" + workloadCluster}
	spec := &corev1.Secret{}
	waitFor(t, "the deploy spec never carried the values from the cluster's namespace", func(ctx context.Context) (bool, error) {
		err := c.Get(ctx, types.NamespacedName{Namespace: releaseKey.Namespace, Name: releaseKey.Name + "-deploy-spec"}, spec)
		if err != nil {
			return false, client.IgnoreNotFound(err)
		}
		return strings.Contains(string(spec.Data["deploy-spec.yaml"]), "from-the-clusters-namespace"), nil
	})

	release := &addonsv1alpha1.ZarfPackageRelease{}
	waitFor(t, "the release never carried the missing-dependency hold", func(ctx context.Context) (bool, error) {
		if err := c.Get(ctx, releaseKey, release); err != nil {
			return false, client.IgnoreNotFound(err)
		}
		cond := meta.FindStatusCondition(release.Status.Conditions, addonsv1alpha1.ConditionDependenciesSatisfied)
		return cond != nil && cond.Reason == addonsv1alpha1.ReasonDependencyNotFound, nil
	})
	if release.Status.Phase == addonsv1alpha1.PhaseDeploying || release.Status.Phase == addonsv1alpha1.PhaseDeployed {
		t.Fatalf("release phase = %s; the dependency hold was meant to keep this off the shared cluster", release.Status.Phase)
	}
}
