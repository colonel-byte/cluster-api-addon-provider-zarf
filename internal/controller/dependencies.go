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
	"fmt"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
)

// proxyDependencies is the keys of the proxies a proxy waits for: every dependsOn entry of a
// proxy kind and no other, with selector entries resolved against candidates - listed once by the
// caller (informer cache, no API round trips - §5C) and matched only in the namespace the entry
// resolves in, an empty one being the ClusterZarfPackageProxies. One helper so the cycle walk and
// the watch fan-out cannot disagree about what an entry means.
func proxyDependencies(proxy *addonsv1alpha1.ZarfPackageProxy, candidates []addonsv1alpha1.ZarfPackageProxy) ([]types.NamespacedName, error) {
	keys := make([]types.NamespacedName, 0, len(proxy.Spec.DependsOn))
	for _, entry := range proxy.Spec.DependsOn {
		if !entry.ProxyKind() {
			continue
		}
		namespace := dependencyNamespace(proxy, entry)
		if entry.Selector == nil {
			keys = append(keys, types.NamespacedName{Namespace: namespace, Name: entry.Name})
			continue
		}
		selector, err := metav1.LabelSelectorAsSelector(entry.Selector)
		if err != nil {
			return nil, err
		}
		for i := range candidates {
			if candidates[i].Namespace == namespace && selector.Matches(labels.Set(candidates[i].Labels)) {
				keys = append(keys, client.ObjectKeyFromObject(&candidates[i]))
			}
		}
	}
	return keys, nil
}

// inDependencyCycle reports whether the proxy is a member of a dependsOn cycle, by following
// dependsOn edges through the namespace's proxies (informer cache, no API round trips - §5C) and
// asking whether the proxy can reach itself. A selector entry matching the proxy's own labels is
// a self-edge and so a cycle. Missing proxies are dead ends here, not errors; the per-cluster
// verdict (§5B) is what names them. So is a ZarfPackageProxy's edge to a ClusterZarfPackageProxy:
// nothing cluster-scoped can depend back on a namespaced proxy, so no cycle runs through one.
func (r *ZarfPackageProxyReconciler) inDependencyCycle(ctx context.Context, proxy *addonsv1alpha1.ZarfPackageProxy) (bool, error) {
	peers, err := r.listProxies(ctx, proxy.Namespace)
	if err != nil {
		return false, err
	}
	byKey := make(map[types.NamespacedName]*addonsv1alpha1.ZarfPackageProxy, len(peers))
	for i := range peers {
		byKey[client.ObjectKeyFromObject(&peers[i])] = &peers[i]
	}

	self := client.ObjectKeyFromObject(proxy)
	visited := map[types.NamespacedName]bool{}
	frontier, err := proxyDependencies(proxy, peers)
	if err != nil {
		return false, err
	}
	for len(frontier) > 0 {
		key := frontier[len(frontier)-1]
		frontier = frontier[:len(frontier)-1]
		if key == self {
			return true, nil
		}
		if visited[key] {
			continue
		}
		visited[key] = true

		dep, ok := byKey[key]
		if !ok {
			continue
		}
		deps, err := proxyDependencies(dep, peers)
		if err != nil {
			return false, err
		}
		frontier = append(frontier, deps...)
	}
	return false, nil
}

// dependencyVerdict resolves every dependsOn entry for one cluster (§5B) and returns the
// DependenciesSatisfied condition to set on that cluster's release. Entries are checked in
// declared order and the first non-satisfied one decides the condition, its name in the message.
func (r *ZarfPackageProxyReconciler) dependencyVerdict(ctx context.Context, proxy *addonsv1alpha1.ZarfPackageProxy, cluster *clusterv1.Cluster) (metav1.Condition, error) {
	satisfied := metav1.Condition{
		Type:               addonsv1alpha1.ConditionDependenciesSatisfied,
		Status:             metav1.ConditionTrue,
		Reason:             addonsv1alpha1.ReasonDependenciesSatisfied,
		Message:            "every dependency is deployed on this cluster",
		ObservedGeneration: proxy.Generation,
	}
	failed := func(reason, message string) metav1.Condition {
		return metav1.Condition{
			Type:               addonsv1alpha1.ConditionDependenciesSatisfied,
			Status:             metav1.ConditionFalse,
			Reason:             reason,
			Message:            message,
			ObservedGeneration: proxy.Generation,
		}
	}

	for _, entry := range proxy.Spec.DependsOn {
		if !entry.ProxyKind() {
			// Unreachable while the proxy kinds are all the enum admits, and a refusal rather
			// than a skip when another kind lands before its resolution does.
			return failed(addonsv1alpha1.ReasonDependencyNotFound,
				fmt.Sprintf("dependency %q is of kind %s, which this controller cannot resolve", entry.Name, entry.Kind)), nil
		}
		namespace := dependencyNamespace(proxy, entry)
		if entry.Selector != nil {
			condition, err := r.selectorVerdict(ctx, proxy, entry, cluster, failed)
			if err != nil || condition != nil {
				if err != nil {
					return metav1.Condition{}, err
				}
				return *condition, nil
			}
			continue
		}

		name := entry.Name
		dep := &addonsv1alpha1.ZarfPackageProxy{}
		err := r.getProxy(ctx, types.NamespacedName{Namespace: namespace, Name: name}, dep)
		if apierrors.IsNotFound(err) {
			return failed(addonsv1alpha1.ReasonDependencyNotFound,
				fmt.Sprintf("dependency %q names no %s", name, proxiesIn(namespace))), nil
		}
		if err != nil {
			return metav1.Condition{}, err
		}

		applicable, err := clusterApplicable(dep, cluster)
		if err != nil {
			return metav1.Condition{}, err
		}
		if !applicable {
			return failed(addonsv1alpha1.ReasonDependencyNotApplicable,
				fmt.Sprintf("dependency %q exists but its selector never matches cluster %s", name, cluster.Name)), nil
		}

		deployed, err := r.dependencyDeployed(ctx, dep, cluster)
		if err != nil {
			return metav1.Condition{}, err
		}
		if !deployed {
			return failed(addonsv1alpha1.ReasonWaitingForDependency,
				fmt.Sprintf("dependency %q is not yet deployed on cluster %s", name, cluster.Name)), nil
		}
	}
	return satisfied, nil
}

// selectorVerdict resolves one selector entry for one cluster: the §5B table with the proxy
// lookup generalized to a label match. It keeps the §5B invariant that a dependency that cannot
// be satisfied here is a named error, never a silent wait - no match is DependencyNotFound, and
// matches whose clusterSelectors all miss this cluster are DependencyNotApplicable. A nil
// condition with a nil error means the entry is satisfied.
func (r *ZarfPackageProxyReconciler) selectorVerdict(ctx context.Context, proxy *addonsv1alpha1.ZarfPackageProxy, entry addonsv1alpha1.DependencyReference, cluster *clusterv1.Cluster, failed func(reason, message string) metav1.Condition) (*metav1.Condition, error) {
	selector, err := metav1.LabelSelectorAsSelector(entry.Selector)
	if err != nil {
		return nil, err
	}
	namespace := dependencyNamespace(proxy, entry)
	peers, err := r.listProxies(ctx, namespace)
	if err != nil {
		return nil, err
	}
	matches := slices.DeleteFunc(peers, func(peer addonsv1alpha1.ZarfPackageProxy) bool {
		return !selector.Matches(labels.Set(peer.Labels))
	})
	if len(matches) == 0 {
		condition := failed(addonsv1alpha1.ReasonDependencyNotFound,
			fmt.Sprintf("dependency selector %q matches no %s",
				metav1.FormatLabelSelector(entry.Selector), proxiesIn(namespace)))
		return &condition, nil
	}

	applicable := make([]*addonsv1alpha1.ZarfPackageProxy, 0, len(matches))
	for i := range matches {
		ok, err := clusterApplicable(&matches[i], cluster)
		if err != nil {
			return nil, err
		}
		if ok {
			applicable = append(applicable, &matches[i])
		}
	}
	if len(applicable) == 0 {
		condition := failed(addonsv1alpha1.ReasonDependencyNotApplicable,
			fmt.Sprintf("dependency selector %q matches %d proxies but none of their selectors match cluster %s",
				metav1.FormatLabelSelector(entry.Selector), len(matches), cluster.Name))
		return &condition, nil
	}

	waiting := make([]string, 0, len(applicable))
	for _, dep := range applicable {
		deployed, err := r.dependencyDeployed(ctx, dep, cluster)
		if err != nil {
			return nil, err
		}
		if !deployed {
			waiting = append(waiting, dep.Name)
		}
	}
	slices.Sort(waiting)
	switch {
	case entry.MatchPolicy == addonsv1alpha1.DependencyMatchAll && len(waiting) > 0:
		condition := failed(addonsv1alpha1.ReasonWaitingForDependency,
			fmt.Sprintf("dependencies %s are not yet deployed on cluster %s (matchPolicy All)",
				strings.Join(waiting, ", "), cluster.Name))
		return &condition, nil
	case entry.MatchPolicy != addonsv1alpha1.DependencyMatchAll && len(waiting) == len(applicable):
		condition := failed(addonsv1alpha1.ReasonWaitingForDependency,
			fmt.Sprintf("none of the dependencies %s is yet deployed on cluster %s",
				strings.Join(waiting, ", "), cluster.Name))
		return &condition, nil
	}
	return nil, nil
}

// proxiesIn names, for a condition message, the set a dependsOn entry resolves in.
func proxiesIn(namespace string) string {
	if namespace == "" {
		return "ClusterZarfPackageProxy"
	}
	return "ZarfPackageProxy in namespace " + namespace
}

// clusterApplicable reports whether the dependency proxy's clusterSelector matches the cluster's
// labels - whether the dependency can ever be satisfied there.
func clusterApplicable(dep *addonsv1alpha1.ZarfPackageProxy, cluster *clusterv1.Cluster) (bool, error) {
	selector, err := metav1.LabelSelectorAsSelector(&dep.Spec.ClusterSelector)
	if err != nil {
		return false, err
	}
	return selector.Matches(labels.Set(cluster.Labels)), nil
}

// dependencyDeployed reports whether the dependency proxy's release on the cluster is Deployed
// or Completed - the phases a dependent may build on.
func (r *ZarfPackageProxyReconciler) dependencyDeployed(ctx context.Context, dep *addonsv1alpha1.ZarfPackageProxy, cluster *clusterv1.Cluster) (bool, error) {
	release, err := r.findRelease(ctx, client.ObjectKeyFromObject(dep), cluster)
	if err != nil {
		return false, err
	}
	return release != nil &&
		(release.Status.Phase == addonsv1alpha1.PhaseDeployed || release.Status.Phase == addonsv1alpha1.PhaseCompleted), nil
}

// findRelease returns the release realizing the given proxy on the given cluster, or nil. Found
// by its spec refs, not a name convention, matching how stampReleases adopts. A deleting
// release reads as absent.
func (r *ZarfPackageProxyReconciler) findRelease(ctx context.Context, proxyKey types.NamespacedName, cluster *clusterv1.Cluster) (*addonsv1alpha1.ZarfPackageRelease, error) {
	releases := &addonsv1alpha1.ZarfPackageReleaseList{}
	if err := r.List(ctx, releases, client.InNamespace(cluster.Namespace)); err != nil {
		return nil, err
	}
	for i := range releases.Items {
		release := &releases.Items[i]
		if release.Spec.ClusterRef.Name != cluster.Name {
			continue
		}
		if !release.DeletionTimestamp.IsZero() {
			// A deleting release is finalizeReleases' concern alone: no deploy, no spec
			// write, and - as a dependency - no longer something to build on.
			continue
		}
		if realizes(release, proxyKey) {
			return release, nil
		}
	}
	return nil, nil
}

// applyDependencyVerdicts sets the DependenciesSatisfied condition on each matched cluster's
// release. Clusters without a release (not initialized yet, name collision) are skipped; the
// verdict re-runs when the release appears.
func (r *ZarfPackageProxyReconciler) applyDependencyVerdicts(ctx context.Context, proxy *addonsv1alpha1.ZarfPackageProxy, matched []clusterv1.Cluster) error {
	for i := range matched {
		cluster := &matched[i]
		release, err := r.findRelease(ctx, client.ObjectKeyFromObject(proxy), cluster)
		if err != nil {
			return err
		}
		if release == nil {
			continue
		}
		condition, err := r.dependencyVerdict(ctx, proxy, cluster)
		if err != nil {
			return err
		}
		before := release.DeepCopy()
		if !meta.SetStatusCondition(&release.Status.Conditions, condition) {
			continue
		}
		if err := r.patchStatus(ctx, release, before); err != nil {
			return err
		}
	}
	return nil
}
