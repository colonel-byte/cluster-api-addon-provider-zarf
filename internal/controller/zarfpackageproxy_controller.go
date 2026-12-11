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

// Package controller holds the CAAPZ reconcilers.
package controller

import (
	"bytes"
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	addonsv1alpha1 "github.com/colonel-byte/cluster-api-addon-provider-zarf/api/v1alpha1"
	"github.com/colonel-byte/cluster-api-addon-provider-zarf/internal/resolver"
)

// ZarfPackageProxyReconciler reconciles a ZarfPackageProxy: it matches the proxy's selector
// against CAPI Clusters and stamps one ZarfPackageRelease per match.
type ZarfPackageProxyReconciler struct {
	client.Client

	// CachePath is the mount path of the zarf-cache volume inside deploy pods - where each
	// deploy Job caches its pulled package. The controller holds no cache of its own; sizing
	// is a deploy-pod volume concern - see AGENTS.md's quirks section.
	CachePath string

	// DeployImage is the image deploy Jobs run when a proxy does not override it - normally
	// this controller's own image, which carries the deploy subcommand.
	DeployImage string

	// Namespace is the namespace this controller runs in: where a ClusterZarfPackageProxy's
	// signing-key and registry references resolve when they name none (architecture.md §2C).
	// Empty refuses such a reference rather than guessing.
	Namespace string

	// Resolver pins package tags to digests and verifies signatures (§6 step 4). An interface
	// so envtest can substitute a stub - a real resolution needs a registry.
	Resolver resolver.Interface

	// RegistryPlainHTTP speaks HTTP to the package registry, from --registry-plain-http.
	// Test-topology escape hatch, never the default.
	RegistryPlainHTTP bool

	// Recorder emits the condition-transition Events patchStatus publishes. Nil is allowed and
	// emits nothing, which is what most unit and envtest cases want.
	Recorder record.EventRecorder
}

// +kubebuilder:rbac:groups=addons.colonel-byte.dev,resources=zarfpackageproxies;clusterzarfpackageproxies,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=addons.colonel-byte.dev,resources=zarfpackageproxies/status;clusterzarfpackageproxies/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=addons.colonel-byte.dev,resources=zarfpackagereleases,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=addons.colonel-byte.dev,resources=zarfpackagereleases/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusters,verbs=get;list;watch
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconcile matches the proxy against clusters and converges its releases. A request with no
// namespace names a ClusterZarfPackageProxy (proxykind.go).
func (r *ZarfPackageProxyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)

	proxy := &addonsv1alpha1.ZarfPackageProxy{}
	if err := r.getProxy(ctx, req.NamespacedName, proxy); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// A paused proxy is left exactly as it is, deletion included (pause.go).
	if paused(proxy) {
		log.Info("proxy is paused; skipping")
		return ctrl.Result{}, nil
	}

	// A deleting proxy only winds down: no resolution, no stamping - §8B's wait for its
	// releases to finalize, then letting the proxy go.
	if !proxy.DeletionTimestamp.IsZero() {
		retry, err := r.finalizeProxy(ctx, proxy)
		return ctrl.Result{RequeueAfter: retry}, err
	}
	if controllerutil.AddFinalizer(proxy, addonsv1alpha1.FinalizerReleaseCleanup) {
		if err := r.updateProxy(ctx, proxy); err != nil {
			return ctrl.Result{}, err
		}
	}

	matched, err := r.matchClusters(ctx, proxy)
	if err != nil {
		return ctrl.Result{}, err
	}
	log.Info("reconciling", "strategy", proxy.Spec.Strategy, "version", declaredVersion(proxy),
		"matchingClusters", len(matched))

	// §8B runs regardless of cycles or resolution state: deletion must never block on either.
	removalRetry, err := r.finalizeReleases(ctx, proxy)
	if err != nil {
		return ctrl.Result{}, err
	}

	before := proxy.DeepCopy()
	requeueAfter, err := r.resolvePackage(ctx, proxy)
	if err != nil {
		return ctrl.Result{}, err
	}
	if err := r.resolveInitPackage(ctx, proxy); err != nil {
		return ctrl.Result{}, err
	}
	if removalRetry > 0 && (requeueAfter == 0 || removalRetry < requeueAfter) {
		requeueAfter = removalRetry
	}

	inCycle, err := r.inDependencyCycle(ctx, proxy)
	if err != nil {
		return ctrl.Result{}, err
	}
	validCondition := metav1.Condition{
		Type:               addonsv1alpha1.ConditionDependenciesValid,
		Status:             metav1.ConditionTrue,
		Reason:             addonsv1alpha1.ReasonDependenciesValid,
		Message:            "dependsOn forms no cycle",
		ObservedGeneration: proxy.Generation,
	}
	if inCycle {
		validCondition.Status = metav1.ConditionFalse
		validCondition.Reason = addonsv1alpha1.ReasonDependencyCycle
		validCondition.Message = "this proxy is part of a dependsOn cycle; it deploys nothing until the cycle is broken"
	}

	// §5C: a cycle member deploys nothing - no stamping, no verdicts - until the cycle breaks.
	if !inCycle {
		if err := r.stampReleases(ctx, proxy, matched); err != nil {
			return ctrl.Result{}, err
		}
		// Paused clusters still count as matched - status and the roll-up below - but
		// nothing is written or run toward them (pause.go).
		active := slices.DeleteFunc(slices.Clone(matched), func(cluster clusterv1.Cluster) bool {
			return clusterPaused(&cluster)
		})
		if err := r.applyDependencyVerdicts(ctx, proxy, active); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.writeDeploySpecs(ctx, proxy, active); err != nil {
			return ctrl.Result{}, err
		}
		deployRetry, err := r.convergeDeploys(ctx, proxy, active)
		if err != nil {
			return ctrl.Result{}, err
		}
		if deployRetry > 0 && (requeueAfter == 0 || deployRetry < requeueAfter) {
			requeueAfter = deployRetry
		}
	}

	// status.matchingClusters names match the selector's reach: bare for a namespaced proxy,
	// whose clusters all share its namespace, namespace-qualified for a cluster-scoped one.
	names := make([]string, 0, len(matched))
	for _, cluster := range matched {
		name := cluster.Name
		if cluster.Namespace != proxy.Namespace {
			name = cluster.Namespace + "/" + cluster.Name
		}
		names = append(names, name)
	}
	proxy.Status.MatchingClusters = names
	proxy.Status.ObservedGeneration = proxy.Generation
	if len(proxy.Spec.DependsOn) > 0 {
		meta.SetStatusCondition(&proxy.Status.Conditions, validCondition)
	} else {
		meta.RemoveStatusCondition(&proxy.Status.Conditions, addonsv1alpha1.ConditionDependenciesValid)
	}
	// Last, so the roll-up reads the conditions this pass has already settled rather than the
	// previous pass's.
	if err := r.aggregateReady(ctx, proxy, matched); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.patchProxyStatus(ctx, proxy, before); err != nil {
		return ctrl.Result{}, err
	}
	// Non-zero for a timer: the follow-tag re-resolve, or a failed removal or deploy retry.
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}

// SetupWithManager registers one controller per proxy kind with mgr, both running Reconcile.
// Every watch maps to proxies of either kind; each controller keeps the requests for its own,
// told apart by whether the request carries a namespace.
func (r *ZarfPackageProxyReconciler) SetupWithManager(mgr ctrl.Manager) error {
	for _, kind := range []client.Object{&addonsv1alpha1.ZarfPackageProxy{}, &addonsv1alpha1.ClusterZarfPackageProxy{}} {
		_, cluster := kind.(*addonsv1alpha1.ClusterZarfPackageProxy)
		own := func(mapFn handler.MapFunc) handler.EventHandler {
			return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
				return slices.DeleteFunc(mapFn(ctx, obj), func(req reconcile.Request) bool {
					return (req.Namespace == "") != cluster
				})
			})
		}
		err := ctrl.NewControllerManagedBy(mgr).
			For(kind).
			// Not Owns: releases carry a Cluster controller-ownerRef, never a proxy one
			// (architecture.md §8B), so an Owns watch would never fire. Release events route
			// to the release's own proxy via spec.packageProxyRef, plus §5B's dependent
			// fan-out: every proxy whose dependsOn names that proxy, so verdicts re-evaluate
			// on phase changes rather than on resync.
			Watches(&addonsv1alpha1.ZarfPackageRelease{}, own(r.releaseToProxies)).
			// Label changes on a proxy move it in and out of its peers' dependsOn selectors,
			// with no release event to carry the news; this fan-out is what re-evaluates
			// them. Creates and deletes pass too, label-less updates do not - the For watch
			// already covers a proxy's own spec edits.
			// Both kinds, on both controllers: a ClusterZarfPackageProxy's labels also move
			// it through the selectors of ZarfPackageProxies that depend on that kind.
			Watches(&addonsv1alpha1.ZarfPackageProxy{}, own(r.proxyToDependents), builder.WithPredicates(predicate.LabelChangedPredicate{})).
			Watches(&addonsv1alpha1.ClusterZarfPackageProxy{}, own(r.proxyToDependents), builder.WithPredicates(predicate.LabelChangedPredicate{})).
			Watches(&clusterv1.Cluster{}, own(r.clusterToProxies)).
			// Deploy Jobs route to the proxy whose release owns them, so completion is
			// absorbed on the event rather than on resync.
			Watches(&batchv1.Job{}, own(r.jobToProxy)).
			// Data-change only: metadata churn on the cluster's Secrets (kubeconfig
			// rotations, the controller's own deploy-spec writes) would otherwise list
			// proxies per event.
			Watches(&corev1.Secret{}, own(r.secretToProxies), builder.WithPredicates(sourceDataChanged)).
			Watches(&corev1.ConfigMap{}, own(r.configMapToProxies), builder.WithPredicates(sourceDataChanged)).
			Complete(r)
		if err != nil {
			return err
		}
	}
	return nil
}

// sourceDataChanged passes Secret and ConfigMap update events only when the data actually
// changed; creates and deletes always pass.
var sourceDataChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		switch oldObj := e.ObjectOld.(type) {
		case *corev1.Secret:
			newObj, ok := e.ObjectNew.(*corev1.Secret)
			// External credential secrets also match by label, so a label change there
			// must pass - only for that type, so kubeconfig rotations stay filtered.
			if ok && newObj.Type == externalCredentialType && !maps.Equal(oldObj.Labels, newObj.Labels) {
				return true
			}
			return !ok || !maps.EqualFunc(oldObj.Data, newObj.Data, bytes.Equal)
		case *corev1.ConfigMap:
			newObj, ok := e.ObjectNew.(*corev1.ConfigMap)
			return !ok || !maps.Equal(oldObj.Data, newObj.Data) ||
				!maps.EqualFunc(oldObj.BinaryData, newObj.BinaryData, bytes.Equal)
		}
		return true
	},
}

func (r *ZarfPackageProxyReconciler) secretToProxies(ctx context.Context, obj client.Object) []reconcile.Request {
	requests := r.sourceObjectToProxies(ctx, obj, addonsv1alpha1.ValuesReferenceKindSecret)
	// An external credential secret is also a match source: route it like a Cluster event,
	// to every proxy that opted into external clusters and can select into its namespace.
	if secret, ok := obj.(*corev1.Secret); ok && secret.Type == externalCredentialType {
		seen := map[types.NamespacedName]bool{}
		for _, req := range requests {
			seen[req.NamespacedName] = true
		}
		for _, req := range r.clusterToProxies(ctx, obj) {
			proxy := &addonsv1alpha1.ZarfPackageProxy{}
			if seen[req.NamespacedName] || r.getProxy(ctx, req.NamespacedName, proxy) != nil || !proxy.Spec.ExternalClusters {
				continue
			}
			requests = append(requests, req)
		}
	}
	return requests
}

func (r *ZarfPackageProxyReconciler) configMapToProxies(ctx context.Context, obj client.Object) []reconcile.Request {
	return r.sourceObjectToProxies(ctx, obj, addonsv1alpha1.ValuesReferenceKindConfigMap)
}

// sourceObjectToProxies enqueues proxies whose valuesFrom or setFrom references the changed
// Secret or ConfigMap (or uses a cluster-templated name in the object's namespace).
func (r *ZarfPackageProxyReconciler) sourceObjectToProxies(ctx context.Context, obj client.Object, kind addonsv1alpha1.ValuesReferenceKind) []reconcile.Request {
	proxies, err := r.proxiesReaching(ctx, obj.GetNamespace())
	if err != nil {
		return nil
	}
	var requests []reconcile.Request
	for i := range proxies {
		if proxyReferencesObject(&proxies[i], kind, obj.GetNamespace(), obj.GetName()) {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&proxies[i])})
		}
	}
	return requests
}

// proxyReferencesObject reports whether a valuesFrom or setFrom entry of proxy could name the
// given object. Routing only, so it errs toward yes: a cluster-scoped proxy's entry with no
// namespace resolves per target cluster, and matches the name in any namespace.
func proxyReferencesObject(proxy *addonsv1alpha1.ZarfPackageProxy, kind addonsv1alpha1.ValuesReferenceKind, objNamespace, objName string) bool {
	matchesRef := func(refKind addonsv1alpha1.ValuesReferenceKind, refNamespace, refName string) bool {
		if refKind != kind {
			return false
		}
		// A namespaced proxy's references default to its own namespace, never the object's.
		scope := clusterScope(proxy, cmp.Or(proxy.Namespace, objNamespace))
		key, err := scope.key(addonsv1alpha1.NamespacedReference{Name: refName, Namespace: refNamespace})
		if err != nil || key.Namespace != objNamespace {
			return false
		}
		return key.Name == objName || strings.Contains(refName, "{{")
	}

	for _, st := range effectiveStages(proxy) {
		for _, src := range st.valuesFrom {
			if matchesRef(src.Kind, src.Namespace, src.Name) {
				return true
			}
		}
		for _, src := range st.setFrom {
			if matchesRef(src.Kind, src.Namespace, src.Name) {
				return true
			}
		}
	}
	return false
}

// jobToProxy maps a deploy Job event to the proxy whose release the Job realizes, through the
// release label the Job carries and the release's own packageProxyRef - plus every other proxy
// holding a release on the same cluster.
//
// That fan-out is what keeps the §6 step 6 deploy slot live. The slot is *cluster*-scoped:
// clusterSlotHolder lists every Job labelled with the cluster, whichever proxy stamped it. So a
// release held with WaitingForActiveDeploy is waiting on a Job that belongs to a different
// proxy, and mapping the Job to its own proxy alone leaves nothing to wake the waiter when the
// slot frees - the gate holds without requeueing, by design, because an event is meant to bring
// it back. Without this it never comes, and the blocked release sits Pending against a Job that
// has already finished and been reaped.
func (r *ZarfPackageProxyReconciler) jobToProxy(ctx context.Context, obj client.Object) []reconcile.Request {
	name, ok := obj.GetLabels()[releaseLabel]
	if !ok {
		return nil
	}
	release := &addonsv1alpha1.ZarfPackageRelease{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: obj.GetNamespace(), Name: name}, release); err != nil {
		return nil
	}
	requests := releaseToProxy(ctx, release)

	cluster, ok := obj.GetLabels()[clusterLabel]
	if !ok {
		return requests
	}
	releases := &addonsv1alpha1.ZarfPackageReleaseList{}
	if err := r.List(ctx, releases, client.InNamespace(obj.GetNamespace())); err != nil {
		// The owning proxy still gets its event; a missed wake-up is better than none.
		return requests
	}
	for i := range releases.Items {
		other := &releases.Items[i]
		if other.Name == release.Name || other.Spec.ClusterRef.Name != cluster {
			continue
		}
		for _, request := range releaseToProxy(ctx, other) {
			if !slices.Contains(requests, request) {
				requests = append(requests, request)
			}
		}
	}
	return requests
}

// releaseToProxy maps a release event to the proxy its packageProxyRef names. Routing only.
func releaseToProxy(_ context.Context, obj client.Object) []reconcile.Request {
	release, ok := obj.(*addonsv1alpha1.ZarfPackageRelease)
	if !ok {
		return nil
	}
	return []reconcile.Request{{NamespacedName: proxyKeyOf(release)}}
}

// proxyToDependents enqueues, for a proxy event, every proxy carrying a selector-based dependsOn
// entry that resolves where the event's proxy lives: its peers, and for a ClusterZarfPackageProxy
// also the ZarfPackageProxies of every namespace selecting that kind. The map func cannot see the labels an update removed, so it over-enqueues
// rather than matching the selector against the event object; reconciles are idempotent and
// selector-based dependents are few. Name-based dependents are not enqueued - their verdicts
// change only with the named proxy's releases, which releaseToProxies carries.
func (r *ZarfPackageProxyReconciler) proxyToDependents(ctx context.Context, obj client.Object) []reconcile.Request {
	proxies, err := r.listProxies(ctx, obj.GetNamespace())
	if err != nil {
		return nil
	}
	if obj.GetNamespace() == "" {
		namespaced := &addonsv1alpha1.ZarfPackageProxyList{}
		if err := r.List(ctx, namespaced); err != nil {
			return nil
		}
		proxies = append(proxies, namespaced.Items...)
	}
	var requests []reconcile.Request
	for i := range proxies {
		proxy := &proxies[i]
		if client.ObjectKeyFromObject(proxy) == client.ObjectKeyFromObject(obj) {
			continue
		}
		for _, entry := range proxy.Spec.DependsOn {
			if entry.ProxyKind() && entry.Selector != nil && dependencyNamespace(proxy, entry) == obj.GetNamespace() {
				requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(proxy)})
				break
			}
		}
	}
	return requests
}

// releaseToProxies is releaseToProxy plus §5B's dependent fan-out: proxies whose dependsOn names
// the release's proxy re-evaluate their verdicts on its phase changes. Dependents are found among
// the proxies reaching the release's namespace: a namespaced proxy's peers, and for a
// ClusterZarfPackageProxy's release also the ZarfPackageProxies beside it that wait on that kind.
func (r *ZarfPackageProxyReconciler) releaseToProxies(ctx context.Context, obj client.Object) []reconcile.Request {
	requests := releaseToProxy(ctx, obj)
	if len(requests) == 0 {
		return nil
	}
	own := requests[0].NamespacedName

	proxies, err := r.proxiesReaching(ctx, obj.GetNamespace())
	if err != nil {
		return requests
	}
	for i := range proxies {
		proxy := &proxies[i]
		dependencies, err := proxyDependencies(proxy, proxies)
		if err != nil {
			continue
		}
		if client.ObjectKeyFromObject(proxy) != own && slices.Contains(dependencies, own) {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(proxy)})
		}
	}
	return requests
}
