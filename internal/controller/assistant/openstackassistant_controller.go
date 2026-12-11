/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package assistant contains the OpenStackAssistant controller implementation
package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/go-logr/logr"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/types"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	condition "github.com/openstack-k8s-operators/lib-common/modules/common/condition"
	"github.com/openstack-k8s-operators/lib-common/modules/common/configmap"
	"github.com/openstack-k8s-operators/lib-common/modules/common/env"
	helper "github.com/openstack-k8s-operators/lib-common/modules/common/helper"
	"github.com/openstack-k8s-operators/lib-common/modules/common/networkpolicy"
	common_rbac "github.com/openstack-k8s-operators/lib-common/modules/common/rbac"
	"github.com/openstack-k8s-operators/lib-common/modules/common/tls"
	"github.com/openstack-k8s-operators/lib-common/modules/common/util"

	assistantv1 "github.com/openstack-k8s-operators/openstack-operator/api/assistant/v1beta1"
	clientv1 "github.com/openstack-k8s-operators/openstack-operator/api/client/v1beta1"
	"github.com/openstack-k8s-operators/openstack-operator/internal/openstackassistant"
)

const (
	assistantFinalizer          = "assistant.openstack.org/finalizer"
	defaultOperatorsNamespace   = "openstack-operators"
	operatorLogsRBACSuffix      = "-operator-logs"
	networkGenerationAnnotation = "assistant.openstack.org/network-generation"
)

// OpenStackAssistantReconciler reconciles a OpenStackAssistant object
type OpenStackAssistantReconciler struct {
	client.Client
	Scheme            *runtime.Scheme
	Kclient           kubernetes.Interface
	OperatorNamespace string
}

// GetLogger returns a logger object with a prefix of "controller.name" and additional controller context fields
func (r *OpenStackAssistantReconciler) GetLogger(ctx context.Context) logr.Logger {
	return log.FromContext(ctx).WithName("Controllers").WithName("OpenStackAssistant")
}

// +kubebuilder:rbac:groups=assistant.openstack.org,resources=openstackassistants,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=assistant.openstack.org,resources=openstackassistants/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=assistant.openstack.org,resources=openstackassistants/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=serviceaccounts,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch
// +kubebuilder:rbac:groups="networking.k8s.io",resources=networkpolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="discovery.k8s.io",resources=endpointslices,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="rbac.authorization.k8s.io",resources=roles,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="rbac.authorization.k8s.io",resources=rolebindings,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="rbac.authorization.k8s.io",resources=clusterroles,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="rbac.authorization.k8s.io",resources=clusterrolebindings,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=client.openstack.org,resources=openstackclients,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=endpoints;events;persistentvolumeclaims;pods/log,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=nodes;persistentvolumes,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=daemonsets;replicasets;statefulsets,verbs=get;list;watch
// +kubebuilder:rbac:groups=assistant.openstack.org,resources=*,verbs=get;list;watch
// +kubebuilder:rbac:groups=backup.openstack.org,resources=*,verbs=get;list;watch
// +kubebuilder:rbac:groups=batch,resources=cronjobs,verbs=get;list;watch
// +kubebuilder:rbac:groups=cyborg.openstack.org,resources=*,verbs=get;list;watch
// +kubebuilder:rbac:groups=config.openshift.io,resources=clusteroperators;clusterversions,verbs=get;list;watch
// +kubebuilder:rbac:groups=nmstate.io,resources=nodenetworkconfigurationpolicies,verbs=get;list;watch
// +kubebuilder:rbac:groups=machine.openshift.io,resources=machines;machinesets,verbs=get;list;watch
// +kubebuilder:rbac:groups=operator.openstack.org,resources=*,verbs=get;list;watch
// +kubebuilder:rbac:groups=storage.k8s.io,resources=storageclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=test.openstack.org,resources=*,verbs=get;list;watch
// +kubebuilder:rbac:urls=/ls-access,verbs=get

// Reconcile -
func (r *OpenStackAssistantReconciler) Reconcile(ctx context.Context, req ctrl.Request) (result ctrl.Result, _err error) {
	Log := r.GetLogger(ctx)

	instance := &assistantv1.OpenStackAssistant{}
	err := r.Get(ctx, req.NamespacedName, instance)
	if err != nil {
		if k8s_errors.IsNotFound(err) {
			Log.Info("OpenStackAssistant CR not found")
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	Log.Info("OpenStackAssistant CR values", "Name", instance.Name, "Namespace", instance.Namespace, "Image", instance.Spec.ContainerImage)

	helper, err := helper.NewHelper(
		instance,
		r.Client,
		r.Kclient,
		r.Scheme,
		Log,
	)
	if err != nil {
		return ctrl.Result{}, err
	}

	// initialize status
	isNewInstance := instance.Status.Conditions == nil
	if isNewInstance {
		instance.Status.Conditions = condition.Conditions{}
	}

	savedConditions := instance.Status.Conditions.DeepCopy()

	defer func() {
		if r := recover(); r != nil {
			Log.Info(fmt.Sprintf("panic during reconcile %v\n", r))
			panic(r)
		}
		condition.RestoreLastTransitionTimes(&instance.Status.Conditions, savedConditions)
		if instance.Status.Conditions.AllSubConditionIsTrue() {
			instance.Status.Conditions.MarkTrue(
				condition.ReadyCondition, condition.ReadyMessage)
		} else {
			instance.Status.Conditions.MarkUnknown(
				condition.ReadyCondition, condition.InitReason, condition.ReadyInitMessage)
			instance.Status.Conditions.Set(
				instance.Status.Conditions.Mirror(condition.ReadyCondition))
		}
		err := helper.PatchInstance(ctx, instance)
		if err != nil {
			_err = err
			return
		}
	}()

	cl := condition.CreateList(
		condition.UnknownCondition(assistantv1.OpenStackAssistantReadyCondition, condition.InitReason, assistantv1.OpenStackAssistantReadyInitMessage),
		condition.UnknownCondition(assistantv1.OpenStackAssistantNetworkPolicyReadyCondition, condition.InitReason, "Assistant network policy not configured"),
		condition.UnknownCondition(condition.ServiceAccountReadyCondition, condition.InitReason, condition.ServiceAccountReadyInitMessage),
		condition.UnknownCondition(condition.RoleReadyCondition, condition.InitReason, condition.RoleReadyInitMessage),
		condition.UnknownCondition(condition.RoleBindingReadyCondition, condition.InitReason, condition.RoleBindingReadyInitMessage),
	)
	instance.Status.Conditions.Init(&cl)
	instance.Status.ObservedGeneration = instance.Generation

	// Handle finalizer for ClusterRole cleanup
	if instance.DeletionTimestamp != nil {
		if controllerutil.ContainsFinalizer(instance, assistantFinalizer) {
			clusterRoleName := clusterRBACName(instance)
			if err := r.deleteClusterRBAC(ctx, clusterRoleName); err != nil {
				return ctrl.Result{}, err
			}
			if err := r.deleteOperatorLogsRBAC(ctx, r.operatorNamespace(), operatorLogsRBACName(instance)); err != nil {
				return ctrl.Result{}, err
			}
			controllerutil.RemoveFinalizer(instance, assistantFinalizer)
			if err := r.Update(ctx, instance); err != nil {
				return ctrl.Result{}, err
			}
			Log.Info("Finalizer removed, ClusterRole and ClusterRoleBinding cleaned up")
		}
		return ctrl.Result{}, nil
	}

	if !controllerutil.ContainsFinalizer(instance, assistantFinalizer) {
		controllerutil.AddFinalizer(instance, assistantFinalizer)
		if err := r.Update(ctx, instance); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// Isolate existing pods as well as new deployments, even if endpoint or
	// configuration discovery below is not yet ready. Never replace a valid
	// policy with this baseline during subsequent reconciliations.
	if err := r.ensureInitialNetworkPolicy(ctx, instance); err != nil {
		instance.Status.Conditions.Set(condition.FalseCondition(
			assistantv1.OpenStackAssistantNetworkPolicyReadyCondition,
			condition.ErrorReason, condition.SeverityWarning, "Cannot establish Assistant network policy: %s", err))
		return ctrl.Result{}, err
	}

	egressEnabled := instance.Spec.NetworkPolicy.EgressEnabled()
	if !egressEnabled {
		instance.Status.Conditions.MarkTrue(assistantv1.OpenStackAssistantNetworkPolicyReadyCondition, "Assistant network policy mode: %s", instance.Spec.NetworkPolicy.EffectiveMode())
	}

	// Dependencies can change without changing the Assistant generation. If
	// reconciliation returns before we can derive the current destinations,
	// revoke the previous rules even when the existing pod is still running.
	networkInputsResolved := false
	defer func() {
		if !egressEnabled || networkInputsResolved {
			return
		}
		err := r.applyNetworkPolicy(ctx, instance, openstackassistant.IsolatedNetworkPolicySpec(instance))
		instance.Status.Conditions.Set(condition.FalseCondition(
			assistantv1.OpenStackAssistantNetworkPolicyReadyCondition,
			condition.RequestedReason, condition.SeverityWarning, "Waiting for Assistant network dependencies"))
		_err = errors.Join(_err, err)
	}()

	// Namespace RBAC
	rbacRules := namespacedRbacRules()
	rbacResult, err := common_rbac.ReconcileRbac(ctx, helper, instance, rbacRules)
	if err != nil {
		return rbacResult, err
	} else if (rbacResult != ctrl.Result{}) {
		return rbacResult, nil
	}

	// ClusterRole and ClusterRoleBinding
	clusterRoleName := clusterRBACName(instance)
	if err := r.reconcileClusterRBAC(ctx, instance, clusterRoleName); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.reconcileOperatorLogsRBAC(ctx, instance, r.operatorNamespace(), operatorLogsRBACName(instance)); err != nil {
		return ctrl.Result{}, err
	}

	assistantLabels := openstackassistant.AssistantPodLabels(instance)

	configVars := make(map[string]env.Setter)
	effectiveCABundleSecretName := ""

	// Validate and mount the CA bundle directly. The bundle (by default the
	// control plane's combined-ca-bundle) already trusts OpenShift
	// service-serving certificates, so no assistant-owned copy is needed.
	if instance.Spec.CaBundleSecretName != "" {
		caBundleHash, err := tls.ValidateCACertSecret(
			ctx,
			r.Client,
			types.NamespacedName{Name: instance.Spec.CaBundleSecretName, Namespace: instance.Namespace},
		)
		if err != nil {
			if k8s_errors.IsNotFound(err) {
				instance.Status.Conditions.Set(condition.FalseCondition(
					assistantv1.OpenStackAssistantReadyCondition,
					condition.RequestedReason,
					condition.SeverityInfo,
					assistantv1.OpenStackAssistantReadyErrorMessage,
					"CA bundle secret "+instance.Spec.CaBundleSecretName+" not found or incomplete"))
				return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
			}
			return ctrl.Result{}, err
		}

		effectiveCABundleSecretName = instance.Spec.CaBundleSecretName
		configVars[effectiveCABundleSecretName] = env.SetValue(caBundleHash)
	}

	// Validate optional ExtraConfig ConfigMaps. Their content is opaque to the
	// operator; each is mounted for the image entrypoint to consume and its
	// hash tracked so content changes trigger a pod restart.
	for _, cfg := range instance.Spec.ExtraConfig {
		_, cfgHash, err := configmap.GetConfigMapAndHashWithName(ctx, helper, cfg.Name, instance.Namespace)
		if err != nil {
			if k8s_errors.IsNotFound(err) {
				instance.Status.Conditions.Set(condition.FalseCondition(
					assistantv1.OpenStackAssistantReadyCondition,
					condition.RequestedReason,
					condition.SeverityInfo,
					assistantv1.OpenStackAssistantExtraConfigWaitingMessage,
					cfg.Name))
				return ctrl.Result{RequeueAfter: time.Duration(10) * time.Second}, nil
			}
			return ctrl.Result{}, err
		}
		configVars[cfg.Name] = env.SetValue(cfgHash)
	}

	// Resolve MCP servers (auto-discover from OpenStackClientRef or use manual URL)
	resolvedMCPServers := make(map[string]string)
	if err := openstackassistant.ValidateCustomMCPServerURLs(instance.Spec.Env); err != nil {
		instance.Status.Conditions.Set(condition.FalseCondition(
			assistantv1.OpenStackAssistantReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			assistantv1.OpenStackAssistantReadyErrorMessage,
			err.Error()))
		return ctrl.Result{}, nil
	}
	if err := openstackassistant.ValidateMCPServerRefs(instance.Spec.MCPServers); err != nil {
		instance.Status.Conditions.Set(condition.FalseCondition(
			assistantv1.OpenStackAssistantReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			assistantv1.OpenStackAssistantReadyErrorMessage,
			err.Error()))
		return ctrl.Result{}, nil
	}
	for _, mcp := range instance.Spec.MCPServers {
		if mcp.OpenStackClientRef != "" {
			osclient := &clientv1.OpenStackClient{}
			err := r.Get(ctx, types.NamespacedName{
				Name:      mcp.OpenStackClientRef,
				Namespace: instance.Namespace,
			}, osclient)
			if err != nil {
				if k8s_errors.IsNotFound(err) {
					instance.Status.Conditions.Set(condition.FalseCondition(
						assistantv1.OpenStackAssistantReadyCondition,
						condition.RequestedReason,
						condition.SeverityInfo,
						"Waiting for OpenStackClient %s", mcp.OpenStackClientRef))
					return ctrl.Result{RequeueAfter: time.Duration(10) * time.Second}, nil
				}
				return ctrl.Result{}, fmt.Errorf("error looking up OpenStackClient %s: %w", mcp.OpenStackClientRef, err)
			}

			if osclient.Spec.MCP == nil || !osclient.Spec.MCP.Enabled {
				instance.Status.Conditions.Set(condition.FalseCondition(
					assistantv1.OpenStackAssistantReadyCondition,
					condition.ErrorReason,
					condition.SeverityWarning,
					assistantv1.OpenStackAssistantReadyErrorMessage,
					"OpenStackClient "+mcp.OpenStackClientRef+" does not have MCP enabled"))
				return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
			}

			mcpURL, err := osclient.GetMCPEndpoint()
			if err != nil {
				instance.Status.Conditions.Set(condition.FalseCondition(
					assistantv1.OpenStackAssistantReadyCondition,
					condition.RequestedReason,
					condition.SeverityInfo,
					"Waiting for OpenStackClient %s MCP endpoint", mcp.OpenStackClientRef))
				return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
			}
			if err := openstackassistant.ValidateMCPServerURL(mcp.Name, mcpURL); err != nil {
				instance.Status.Conditions.Set(condition.FalseCondition(
					assistantv1.OpenStackAssistantReadyCondition,
					condition.ErrorReason,
					condition.SeverityWarning,
					assistantv1.OpenStackAssistantReadyErrorMessage,
					err.Error()))
				return ctrl.Result{}, nil
			}
			resolvedMCPServers[mcp.Name] = mcpURL
			Log.Info("Auto-resolved MCP server", "name", mcp.Name, "url", mcpURL, "openstackClientRef", mcp.OpenStackClientRef)
		} else if mcp.URL != "" {
			resolvedMCPServers[mcp.Name] = mcp.URL
		}
	}

	// Compute composite config hash
	configVarsHash, err := util.HashOfInputHashes(configVars)
	if err != nil {
		return ctrl.Result{}, err
	}

	// Build PodSpec
	spec := openstackassistant.AssistantPodSpecWithCABundle(
		instance,
		configVarsHash,
		resolvedMCPServers,
		effectiveCABundleSecretName,
	)

	// Apply the complete egress policy before starting or replacing the pod.
	networkInputsResolved = true
	if egressEnabled {
		if err := r.reconcileNetworkPolicy(ctx, instance, resolvedMCPServers); err != nil {
			instance.Status.Conditions.Set(condition.FalseCondition(
				assistantv1.OpenStackAssistantNetworkPolicyReadyCondition,
				condition.ErrorReason, condition.SeverityWarning, "Cannot configure Assistant egress: %s", err))
			return ctrl.Result{}, err
		}
		instance.Status.Conditions.MarkTrue(assistantv1.OpenStackAssistantNetworkPolicyReadyCondition, "Assistant network policy mode: %s", instance.Spec.NetworkPolicy.EffectiveMode())
	}

	podSpecHash, err := util.ObjectHash(spec)
	if err != nil {
		return ctrl.Result{}, err
	}

	podSpecHashName := "podSpec"

	// Pods have an immutable spec.  Replace an existing pod before attempting
	// reconciliation when its desired spec has changed.  In particular, adding
	// an ExtraConfig ConfigMap changes both the mounted volume and the
	// configuration hash, neither of which can be updated in place.
	assistantPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      instance.Name,
			Namespace: instance.Namespace,
		},
	}
	if err := r.Get(ctx, client.ObjectKeyFromObject(assistantPod), assistantPod); err != nil {
		if !k8s_errors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("failed to get OpenStackAssistant pod %s: %w", assistantPod.Name, err)
		}
	} else if !metav1.IsControlledBy(assistantPod, instance) {
		// A pod with the same name already exists but is not owned by this
		// OpenStackAssistant (e.g. an OpenStackClient pod of the same name).
		// Never delete or adopt it.
		instance.Status.Conditions.Set(condition.FalseCondition(
			assistantv1.OpenStackAssistantReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			assistantv1.OpenStackAssistantReadyErrorMessage,
			fmt.Sprintf("pod %s already exists and is not owned by this OpenStackAssistant", assistantPod.Name)))
		return ctrl.Result{}, nil
	} else if instance.Status.Hash[podSpecHashName] != podSpecHash {
		if err := r.Delete(ctx, assistantPod); err != nil && !k8s_errors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("error deleting OpenStackAssistant pod %s for configuration change: %w", assistantPod.Name, err)
		}
		Log.Info("OpenStackAssistant pod deleted due to desired configuration change", "pod", assistantPod.Name)
		return ctrl.Result{Requeue: true}, nil
	}

	op, err := controllerutil.CreateOrPatch(ctx, r.Client, assistantPod, func() error {
		isPodUpdate := !assistantPod.CreationTimestamp.IsZero()
		currentPodSpecHash := instance.Status.Hash[podSpecHashName]
		if !isPodUpdate || currentPodSpecHash != podSpecHash {
			assistantPod.Spec = spec
		}
		assistantPod.Labels = util.MergeStringMaps(assistantPod.Labels, assistantLabels)

		return controllerutil.SetControllerReference(instance, assistantPod, r.Scheme)
	})
	if err != nil {
		var forbiddenPodSpecChangeErr *k8s_errors.StatusError

		forbiddenPodSpec := false
		if errors.As(err, &forbiddenPodSpecChangeErr) {
			if forbiddenPodSpecChangeErr.ErrStatus.Reason == metav1.StatusReasonForbidden {
				forbiddenPodSpec = true
			}
		}

		if forbiddenPodSpec || k8s_errors.IsInvalid(err) {
			if err := r.Delete(ctx, assistantPod); err != nil && !k8s_errors.IsNotFound(err) {
				return ctrl.Result{}, fmt.Errorf("error deleting OpenStackAssistant pod %s: %w", assistantPod.Name, err)
			}
			Log.Info(fmt.Sprintf("OpenStackAssistant pod deleted due to change %s", err.Error()))

			return ctrl.Result{Requeue: true}, nil
		}

		return ctrl.Result{}, fmt.Errorf("failed to create or update pod %s: %w", assistantPod.Name, err)
	}

	instance.Status.Hash, _ = util.SetHash(instance.Status.Hash, podSpecHashName, podSpecHash)
	instance.Status.PodName = assistantPod.Name

	if op != controllerutil.OperationResultNone {
		util.LogForObject(
			helper,
			fmt.Sprintf("Pod %s successfully reconciled - operation: %s", assistantPod.Name, string(op)),
			instance,
		)
	}

	// Force-delete pods stuck in Terminating >3 minutes
	if assistantPod.DeletionTimestamp != nil {
		terminatingDuration := time.Since(assistantPod.DeletionTimestamp.Time)
		if terminatingDuration > time.Minute*3 {
			err := r.Delete(ctx, assistantPod, client.GracePeriodSeconds(0))
			if err != nil {
				return ctrl.Result{}, fmt.Errorf("failed to force delete pod: %w", err)
			}
		}
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}

	// Check pod readiness
	podReady := false
	for _, cond := range assistantPod.Status.Conditions {
		if cond.Type == corev1.PodReady && cond.Status == corev1.ConditionTrue {
			podReady = true
			break
		}
	}

	if podReady {
		instance.Status.Conditions.MarkTrue(
			assistantv1.OpenStackAssistantReadyCondition,
			assistantv1.OpenStackAssistantReadyMessage,
		)
	} else {
		instance.Status.Conditions.Set(condition.FalseCondition(
			assistantv1.OpenStackAssistantReadyCondition,
			condition.RequestedReason,
			condition.SeverityInfo,
			assistantv1.OpenStackAssistantReadyRunningMessage))
	}

	return ctrl.Result{}, nil
}

// clusterRBACName returns a bounded, deterministic name for the ClusterRole
// and ClusterRoleBinding owned by an OpenStackAssistant instance. ClusterRole
// and ClusterRoleBinding are cluster scoped, so the namespace is hashed in
// alongside the name to avoid collisions between assistants of the same name
// in different namespaces, while keeping the result well within Kubernetes'
// resource name length limit regardless of how long the namespace or CR name are.
func clusterRBACName(instance *assistantv1.OpenStackAssistant) string {
	hash := sha256.Sum224([]byte(instance.Namespace + "/" + instance.Name))
	return fmt.Sprintf("openstackassistant-%s", hex.EncodeToString(hash[:]))
}

// operatorLogsRBACName returns the name of the Role and RoleBinding that grant
// an assistant access to operator pods and their logs. Include the assistant's
// namespace and name in the hash to avoid collisions.
func operatorLogsRBACName(instance *assistantv1.OpenStackAssistant) string {
	return clusterRBACName(instance) + operatorLogsRBACSuffix
}

func (r *OpenStackAssistantReconciler) reconcileClusterRBAC(ctx context.Context, instance *assistantv1.OpenStackAssistant, clusterRoleName string) error {
	clusterRole := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{
			Name: clusterRoleName,
		},
	}
	_, err := controllerutil.CreateOrPatch(ctx, r.Client, clusterRole, func() error {
		clusterRole.Rules = clusterRoleRules()
		return nil
	})
	if err != nil {
		return fmt.Errorf("error reconciling ClusterRole %s: %w", clusterRoleName, err)
	}

	clusterRoleBinding := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name: clusterRoleName,
		},
	}
	_, err = controllerutil.CreateOrPatch(ctx, r.Client, clusterRoleBinding, func() error {
		clusterRoleBinding.RoleRef = rbacv1.RoleRef{
			APIGroup: "rbac.authorization.k8s.io",
			Kind:     "ClusterRole",
			Name:     clusterRoleName,
		}
		clusterRoleBinding.Subjects = []rbacv1.Subject{{
			Kind:      "ServiceAccount",
			Name:      instance.RbacResourceName(),
			Namespace: instance.Namespace,
		}}
		return nil
	})
	if err != nil {
		return fmt.Errorf("error reconciling ClusterRoleBinding %s: %w", clusterRoleName, err)
	}

	return nil
}

func (r *OpenStackAssistantReconciler) deleteClusterRBAC(ctx context.Context, name string) error {
	clusterRoleBinding := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
	}
	if err := r.Delete(ctx, clusterRoleBinding); err != nil && !k8s_errors.IsNotFound(err) {
		return fmt.Errorf("error deleting ClusterRoleBinding %s: %w", name, err)
	}

	clusterRole := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
	}
	if err := r.Delete(ctx, clusterRole); err != nil && !k8s_errors.IsNotFound(err) {
		return fmt.Errorf("error deleting ClusterRole %s: %w", name, err)
	}

	return nil
}

// reconcileOperatorLogsRBAC grants the assistant ServiceAccount read-only
// access to pods and their logs in the OpenStack operator namespace. A Role
// (rather than a ClusterRole) keeps this permission confined to that namespace.
func (r *OpenStackAssistantReconciler) reconcileOperatorLogsRBAC(ctx context.Context, instance *assistantv1.OpenStackAssistant, namespace, name string) error {
	role := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
	_, err := controllerutil.CreateOrPatch(ctx, r.Client, role, func() error {
		role.Rules = operatorLogsRBACRules()
		return nil
	})
	if err != nil {
		return fmt.Errorf("error reconciling operator logs Role %s: %w", name, err)
	}

	roleBinding := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
	_, err = controllerutil.CreateOrPatch(ctx, r.Client, roleBinding, func() error {
		roleBinding.RoleRef = rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "Role",
			Name:     name,
		}
		roleBinding.Subjects = []rbacv1.Subject{{
			Kind:      "ServiceAccount",
			Name:      instance.RbacResourceName(),
			Namespace: instance.Namespace,
		}}
		return nil
	})
	if err != nil {
		return fmt.Errorf("error reconciling operator logs RoleBinding %s: %w", name, err)
	}

	return nil
}

func (r *OpenStackAssistantReconciler) deleteOperatorLogsRBAC(ctx context.Context, namespace, name string) error {
	roleBinding := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
	if err := r.Delete(ctx, roleBinding); err != nil && !k8s_errors.IsNotFound(err) {
		return fmt.Errorf("error deleting operator logs RoleBinding %s: %w", name, err)
	}

	role := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
	if err := r.Delete(ctx, role); err != nil && !k8s_errors.IsNotFound(err) {
		return fmt.Errorf("error deleting operator logs Role %s: %w", name, err)
	}

	return nil
}

// operatorNamespace returns the namespace of the operator manager Pod. The
// value is injected through the Kubernetes downward API. The fallback keeps
// local and envtest runs compatible with the default installation namespace.
func (r *OpenStackAssistantReconciler) operatorNamespace() string {
	if r.OperatorNamespace != "" {
		return r.OperatorNamespace
	}
	return defaultOperatorsNamespace
}

func operatorLogsRBACRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		{
			APIGroups: []string{""},
			Resources: []string{"pods"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{""},
			Resources: []string{"pods/log"},
			Verbs:     []string{"get"},
		},
	}
}

func namespacedRbacRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		{
			APIGroups: []string{""},
			Resources: []string{
				"pods", "pods/log", "services", "endpoints",
				"configmaps", "events",
				"persistentvolumeclaims", "serviceaccounts",
			},
			Verbs: []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{"apps"},
			Resources: []string{"deployments", "statefulsets", "daemonsets", "replicasets"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{"batch"},
			Resources: []string{"jobs", "cronjobs"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{"route.openshift.io"},
			Resources: []string{"routes"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{"k8s.cni.cncf.io"},
			Resources: []string{"network-attachment-definitions"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{"cert-manager.io"},
			Resources: []string{"certificates", "issuers"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{
				"assistant.openstack.org",
				"backup.openstack.org",
				"baremetal.openstack.org",
				"client.openstack.org",
				"core.openstack.org",
				"cyborg.openstack.org",
				"dataplane.openstack.org",
				"operator.openstack.org",
				"keystone.openstack.org",
				"mariadb.openstack.org",
				"memcached.openstack.org",
				"rabbitmq.openstack.org",
				"nova.openstack.org",
				"neutron.openstack.org",
				"glance.openstack.org",
				"cinder.openstack.org",
				"heat.openstack.org",
				"octavia.openstack.org",
				"designate.openstack.org",
				"barbican.openstack.org",
				"manila.openstack.org",
				"horizon.openstack.org",
				"swift.openstack.org",
				"placement.openstack.org",
				"ovn.openstack.org",
				"ironic.openstack.org",
				"telemetry.openstack.org",
				"network.openstack.org",
				"instanceha.openstack.org",
				"redis.openstack.org",
				"test.openstack.org",
				"topology.openstack.org",
				"watcher.openstack.org",
			},
			Resources: []string{"*"},
			Verbs:     []string{"get", "list", "watch"},
		},
	}
}

func clusterRoleRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		{
			APIGroups: []string{""},
			Resources: []string{"nodes", "persistentvolumes", "namespaces"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{""},
			Resources: []string{"events"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{"config.openshift.io"},
			Resources: []string{"clusteroperators", "clusterversions"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{"nmstate.io"},
			Resources: []string{"nodenetworkconfigurationpolicies"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{"machine.openshift.io"},
			Resources: []string{"machines", "machinesets"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{"storage.k8s.io"},
			Resources: []string{"storageclasses"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			NonResourceURLs: []string{"/ls-access"},
			Verbs:           []string{"get"},
		},
	}
}

// fields to index to reconcile when change
const (
	caBundleSecretField = ".spec.caBundleSecretName"
	extraConfigField    = ".spec.extraConfig"
)

var allWatchFields = []string{
	caBundleSecretField,
	extraConfigField,
}

// SetupWithManager sets up the controller with the Manager.
func (r *OpenStackAssistantReconciler) SetupWithManager(
	ctx context.Context, mgr ctrl.Manager) error {

	if err := mgr.GetFieldIndexer().IndexField(ctx, &assistantv1.OpenStackAssistant{}, caBundleSecretField, func(rawObj client.Object) []string {
		cr := rawObj.(*assistantv1.OpenStackAssistant)
		if cr.Spec.CaBundleSecretName == "" {
			return nil
		}
		return []string{cr.Spec.CaBundleSecretName}
	}); err != nil {
		return err
	}

	if err := mgr.GetFieldIndexer().IndexField(ctx, &assistantv1.OpenStackAssistant{}, extraConfigField, func(rawObj client.Object) []string {
		cr := rawObj.(*assistantv1.OpenStackAssistant)
		names := make([]string, 0, len(cr.Spec.ExtraConfig))
		for _, cfg := range cr.Spec.ExtraConfig {
			if cfg.Name != "" {
				names = append(names, cfg.Name)
			}
		}
		if len(names) == 0 {
			return nil
		}
		return names
	}); err != nil {
		return err
	}

	return ctrl.NewControllerManagedBy(mgr).
		For(&assistantv1.OpenStackAssistant{}).
		Owns(&corev1.Pod{}).
		Owns(&networkingv1.NetworkPolicy{}).
		Owns(&corev1.Secret{}).
		Owns(&corev1.ServiceAccount{}).
		Owns(&rbacv1.Role{}).
		Owns(&rbacv1.RoleBinding{}).
		Watches(
			&corev1.Service{},
			handler.EnqueueRequestsFromMapFunc(r.findAssistantsForNetworkChange),
			builder.WithPredicates(predicate.ResourceVersionChangedPredicate{}),
		).
		Watches(
			&discoveryv1.EndpointSlice{},
			handler.EnqueueRequestsFromMapFunc(r.findAssistantsForNetworkChange),
			builder.WithPredicates(predicate.ResourceVersionChangedPredicate{}, predicate.NewPredicateFuncs(func(obj client.Object) bool {
				return obj.GetNamespace() == "default"
			})),
		).
		Watches(
			&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.findObjectsForSrc),
			builder.WithPredicates(predicate.ResourceVersionChangedPredicate{}),
		).
		Watches(
			&corev1.ConfigMap{},
			handler.EnqueueRequestsFromMapFunc(r.findObjectsForSrc),
			builder.WithPredicates(predicate.ResourceVersionChangedPredicate{}),
		).
		Watches(
			&clientv1.OpenStackClient{},
			handler.EnqueueRequestsFromMapFunc(r.findAssistantsForOpenStackClient),
			builder.WithPredicates(predicate.ResourceVersionChangedPredicate{}),
		).
		Complete(r)
}

func (r *OpenStackAssistantReconciler) ensureInitialNetworkPolicy(ctx context.Context, instance *assistantv1.OpenStackAssistant) error {
	if instance.Spec.NetworkPolicy.EffectiveMode() == assistantv1.NetworkPolicyDisabled {
		policy := &networkingv1.NetworkPolicy{}
		if err := r.Get(ctx, client.ObjectKeyFromObject(instance), policy); err != nil {
			return client.IgnoreNotFound(err)
		}
		if !metav1.IsControlledBy(policy, instance) {
			return nil
		}
		return client.IgnoreNotFound(r.Delete(ctx, policy, client.Preconditions{UID: &policy.UID, ResourceVersion: &policy.ResourceVersion}))
	}
	// Add the policy selector to an existing owned pod during an upgrade, even
	// when configuration discovery is not ready to reach pod reconciliation.
	assistantPod := &corev1.Pod{}
	if err := r.Get(ctx, client.ObjectKeyFromObject(instance), assistantPod); err == nil {
		if metav1.IsControlledBy(assistantPod, instance) {
			labels := openstackassistant.AssistantPodLabels(instance)
			needsLabels := false
			for key, value := range labels {
				if current, found := assistantPod.Labels[key]; !found || current != value {
					needsLabels = true
				}
			}
			if needsLabels {
				before := assistantPod.DeepCopy()
				assistantPod.Labels = util.MergeStringMaps(labels, assistantPod.Labels)
				if err := r.Patch(ctx, assistantPod, client.MergeFrom(before)); err != nil {
					return err
				}
			}
		}
	} else if !k8s_errors.IsNotFound(err) {
		return err
	}

	policy := &networkingv1.NetworkPolicy{}
	err := r.Get(ctx, client.ObjectKeyFromObject(instance), policy)
	if err == nil {
		if !metav1.IsControlledBy(policy, instance) {
			return fmt.Errorf("NetworkPolicy %s is not owned by this Assistant", instance.Name)
		}
		if instance.Spec.NetworkPolicy.EgressEnabled() && policy.Annotations[networkGenerationAnnotation] == strconv.FormatInt(instance.Generation, 10) {
			return nil
		}
	} else if !k8s_errors.IsNotFound(err) {
		return err
	}
	// Start isolated before resolving new or changed configuration.
	return r.applyNetworkPolicy(ctx, instance, openstackassistant.IsolatedNetworkPolicySpec(instance))
}

func (r *OpenStackAssistantReconciler) reconcileNetworkPolicy(ctx context.Context, instance *assistantv1.OpenStackAssistant, resolvedMCPServers map[string]string) error {
	clusterDomain := openstackassistant.ClusterDNSDomain("/etc/resolv.conf")
	desired, configurationErr := openstackassistant.AssistantNetworkPolicy(ctx, r.Client, instance, resolvedMCPServers, clusterDomain)
	if configurationErr != nil {
		// A failed rebuild must not retain destinations removed from the CR.
		return errors.Join(configurationErr, r.applyNetworkPolicy(ctx, instance, openstackassistant.IsolatedNetworkPolicySpec(instance)))
	}
	return r.applyNetworkPolicy(ctx, instance, desired.Spec)
}

func (r *OpenStackAssistantReconciler) applyNetworkPolicy(ctx context.Context, instance *assistantv1.OpenStackAssistant, spec networkingv1.NetworkPolicySpec) error {
	policy := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: instance.Name, Namespace: instance.Namespace,
			Annotations: map[string]string{networkGenerationAnnotation: strconv.FormatInt(instance.Generation, 10)}},
		Spec: spec,
	}
	h, err := helper.NewHelper(instance, &ownedPolicyClient{Client: r.Client, owner: instance}, r.Kclient, r.Scheme, r.GetLogger(ctx))
	if err != nil {
		return err
	}
	result, err := networkpolicy.NewNetworkPolicy(policy, time.Second).CreateOrPatch(ctx, h)
	if err == nil && result != (ctrl.Result{}) {
		return fmt.Errorf("assistant NetworkPolicy %s is not available yet", instance.Name)
	}
	return err
}

// The shared helper sets a controller reference on existing objects. Only
// expose policies already owned by this Assistant and condition writes on
// the observed version so a same-name replacement cannot be adopted.
type ownedPolicyClient struct {
	client.Client
	owner    *assistantv1.OpenStackAssistant
	observed *networkingv1.NetworkPolicy
}

func (c *ownedPolicyClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := c.Client.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	policy := obj.(*networkingv1.NetworkPolicy)
	if !metav1.IsControlledBy(policy, c.owner) {
		return fmt.Errorf("NetworkPolicy %s is not owned by this Assistant", key)
	}
	c.observed = policy.DeepCopy()
	return nil
}

func (c *ownedPolicyClient) Patch(ctx context.Context, obj client.Object, _ client.Patch, opts ...client.PatchOption) error {
	return c.Client.Patch(ctx, obj, client.MergeFromWithOptions(c.observed, client.MergeFromWithOptimisticLock{}), opts...)
}

func (r *OpenStackAssistantReconciler) findAssistantsForNetworkChange(ctx context.Context, obj client.Object) []reconcile.Request {
	if _, isSlice := obj.(*discoveryv1.EndpointSlice); isSlice && obj.GetLabels()[discoveryv1.LabelServiceName] != "kubernetes" {
		return nil
	}
	assistants := &assistantv1.OpenStackAssistantList{}
	if err := r.List(ctx, assistants); err != nil {
		r.GetLogger(ctx).Error(err, "Cannot enqueue Assistants for network discovery")
		return nil
	}
	requests := make([]reconcile.Request, 0, len(assistants.Items))
	for _, assistant := range assistants.Items {
		if !assistant.Spec.NetworkPolicy.EgressEnabled() {
			continue
		}
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&assistant)})
	}
	return requests
}

func (r *OpenStackAssistantReconciler) findAssistantsForOpenStackClient(ctx context.Context, src client.Object) []reconcile.Request {
	Log := r.GetLogger(ctx)
	requests := []reconcile.Request{}

	crList := &assistantv1.OpenStackAssistantList{}
	if err := r.List(ctx, crList, client.InNamespace(src.GetNamespace())); err != nil {
		Log.Error(err, "listing OpenStackAssistants for OpenStackClient change")
		return requests
	}

	for _, item := range crList.Items {
		for _, mcp := range item.Spec.MCPServers {
			if mcp.OpenStackClientRef == src.GetName() {
				Log.Info("OpenStackClient changed, reconciling assistant",
					"openstackClient", src.GetName(),
					"assistant", item.GetName())
				requests = append(requests, reconcile.Request{
					NamespacedName: types.NamespacedName{
						Name:      item.GetName(),
						Namespace: item.GetNamespace(),
					},
				})
				break
			}
		}
	}

	return requests
}

func (r *OpenStackAssistantReconciler) findObjectsForSrc(ctx context.Context, src client.Object) []reconcile.Request {
	requests := []reconcile.Request{}

	Log := r.GetLogger(ctx)
	for _, field := range allWatchFields {
		crList := &assistantv1.OpenStackAssistantList{}
		listOps := &client.ListOptions{
			FieldSelector: fields.OneTermEqualSelector(field, src.GetName()),
			Namespace:     src.GetNamespace(),
		}
		err := r.List(ctx, crList, listOps)
		if err != nil {
			Log.Error(err, fmt.Sprintf("listing %s for field: %s - %s", crList.GroupVersionKind().Kind, field, src.GetNamespace()))
			return requests
		}

		for _, item := range crList.Items {
			Log.Info(fmt.Sprintf("input source %s changed, reconcile: %s - %s", src.GetName(), item.GetName(), item.GetNamespace()))

			requests = append(requests,
				reconcile.Request{
					NamespacedName: types.NamespacedName{
						Name:      item.GetName(),
						Namespace: item.GetNamespace(),
					},
				},
			)
		}
	}

	return requests
}
