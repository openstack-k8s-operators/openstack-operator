/*
Copyright 2024.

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

// Package operator contains the OpenStack operator controller implementation
package operator

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"k8s.io/apimachinery/pkg/runtime/schema"

	certmgrv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmmeta "github.com/cert-manager/cert-manager/pkg/apis/meta/v1"
	"github.com/go-logr/logr"
	condition "github.com/openstack-k8s-operators/lib-common/modules/common/condition"
	"github.com/openstack-k8s-operators/lib-common/modules/common/helper"
	"github.com/openstack-k8s-operators/lib-common/modules/common/util"
	operatorv1beta1 "github.com/openstack-k8s-operators/openstack-operator/api/operator/v1beta1"
	"github.com/openstack-k8s-operators/openstack-operator/internal/operator"
	"github.com/openstack-k8s-operators/openstack-operator/internal/operator/bindata"
	"github.com/pkg/errors"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	uns "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	utilerrors "k8s.io/apimachinery/pkg/util/errors"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// OpenStackReconciler reconciles a OpenStack object
type OpenStackReconciler struct {
	client.Client
	Scheme  *runtime.Scheme
	Kclient kubernetes.Interface
	// OperatorNamespace is the namespace the init controller runs in. Only the
	// OpenStack CR in this namespace is reconciled. If empty (unknown), the
	// singleton check compares namespace and name of the oldest instance.
	OperatorNamespace string
}

// GetLogger returns a logger object with a prefix of "controller.name" and additional controller context fields
func (r *OpenStackReconciler) GetLogger(ctx context.Context) logr.Logger {
	return log.FromContext(ctx).WithName("Controllers").WithName("OpenStackOperator")
}

var (
	envRelatedOperatorImages         (map[string]*string) // operatorName -> image
	envRelatedOpenStackServiceImages (map[string]*string) // full_related_image_name -> image
	operatorImage                    string
	openstackReleaseVersion          string
	leaseDuration                    string
	renewDeadline                    string
	retryPeriod                      string
)

// SetupEnv -
func SetupEnv() {
	envRelatedOperatorImages = make(map[string]*string)
	envRelatedOpenStackServiceImages = make(map[string]*string)
	for _, name := range os.Environ() {
		envArr := strings.Split(name, "=")

		if strings.HasSuffix(envArr[0], "_OPERATOR_MANAGER_IMAGE_URL") {
			operatorName := strings.TrimPrefix(envArr[0], "RELATED_IMAGE_")
			operatorName = strings.TrimSuffix(operatorName, "_OPERATOR_MANAGER_IMAGE_URL")
			operatorName = strings.ToLower(operatorName)
			operatorName = strings.ReplaceAll(operatorName, "_", "-")
			envRelatedOperatorImages[operatorName] = &envArr[1]
			log.Log.Info("Found operator related image", "operator", operatorName, "image", envArr[1])
		} else if strings.HasPrefix(envArr[0], "RELATED_IMAGE_") {
			envRelatedOpenStackServiceImages[envArr[0]] = &envArr[1]
		} else if envArr[0] == "OPERATOR_IMAGE_URL" {
			operatorImage = envArr[1]
			envRelatedOperatorImages[operatorv1beta1.OpenStackOperatorName] = &operatorImage
		} else if envArr[0] == "OPENSTACK_RELEASE_VERSION" {
			openstackReleaseVersion = envArr[1]
		} else if envArr[0] == "LEASE_DURATION" {
			leaseDuration = envArr[1]
		} else if envArr[0] == "RENEW_DEADLINE" {
			renewDeadline = envArr[1]
		} else if envArr[0] == "RETRY_PERIOD" {
			retryPeriod = envArr[1]
		}
	}
}

//+kubebuilder:rbac:groups=operator.openstack.org,resources=openstacks,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=operator.openstack.org,resources=openstacks/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=operator.openstack.org,resources=openstacks/finalizers,verbs=update
// +kubebuilder:rbac:groups=admissionregistration.k8s.io,resources=mutatingwebhookconfigurations;validatingwebhookconfigurations,verbs=get;list;watch;create;update;delete;deletecollection
// +kubebuilder:rbac:groups=admissionregistration.k8s.io,resources=validatingadmissionpolicies;validatingadmissionpolicybindings,verbs=get;list;watch;create;update;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles,verbs=create
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles,resourceNames=openstack-operator-trusted-requester,verbs=get;update;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;rolebindings,verbs=get;list;delete
// +kubebuilder:rbac:groups=apiextensions.k8s.io,resources=customresourcedefinitions,verbs=get;list;watch;create;update;delete
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete;
// +kubebuilder:rbac:groups="",resources=serviceaccounts,verbs=get;list;watch;update;delete
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch;create;update
// +kubebuilder:rbac:groups=core,resources=services,verbs=get;list;watch;create;update;delete
// +kubebuilder:rbac:groups=discovery.k8s.io,resources=endpointslices,verbs=get;list;watch;
// +kubebuilder:rbac:groups=cert-manager.io,resources=issuers,verbs=get;list;watch;create;update;patch;delete;
// +kubebuilder:rbac:groups=cert-manager.io,resources=certificates,verbs=get;list;watch;create;update;patch;delete;
// +kubebuilder:rbac:groups="monitoring.coreos.com",resources=servicemonitors,verbs=list;get;watch;update;create;delete
// +kubebuilder:rbac:groups=operators.coreos.com,resources=clusterserviceversions;subscriptions;installplans;operators,verbs=get;list;delete;
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;create;delete;update
// +kubebuilder:rbac:groups=rabbitmq.com,resources=rabbitmqclusters,verbs=get;list;watch

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.14.1/pkg/reconcile
func (r *OpenStackReconciler) Reconcile(ctx context.Context, req ctrl.Request) (result ctrl.Result, _err error) {
	Log := r.GetLogger(ctx)

	// Fetch the OpenStack instance
	instanceList := &operatorv1beta1.OpenStackList{}
	err := r.List(ctx, instanceList, &client.ListOptions{})
	if err != nil {
		return ctrl.Result{}, errors.Wrap(err, "failed listing all OpenStack instances")
	}
	instance := &operatorv1beta1.OpenStack{}
	err = r.Get(ctx, req.NamespacedName, instance)
	if err != nil {
		if apierrors.IsNotFound(err) {
			// Request object not found, could have been deleted after reconcile req.
			// Owned objects are automatically garbage collected. For additional cleanup logic use finalizers.
			// Return and don't requeue
			return ctrl.Result{}, nil
		}
		// Error reading the object - requeue the req.
		return ctrl.Result{}, err
	}

	openstackHelper, err := helper.NewHelper(
		instance,
		r.Client,
		r.Kclient,
		r.Scheme,
		Log,
	)
	if err != nil {
		Log.Error(err, "unable to create helper")
		return ctrl.Result{}, err
	}

	// An OpenStack CR outside the operator namespace is never reconciled: it must not
	// persist state or select the crCreationPolicy mode. Delete it, dropping our finalizer
	// first so an instance created before this check does not stay Terminating.
	// This runs before the status patch is deferred, so nothing is patched on it.
	if r.OperatorNamespace != "" && instance.Namespace != r.OperatorNamespace {
		Log.Info("Deleting OpenStack.operator.openstack.org outside the operator namespace",
			"namespace", instance.Namespace, "operatorNamespace", r.OperatorNamespace)
		// this skips reconcileDelete: remove the webhooks that point at this namespace first
		if err := r.deleteWebhookConfigurationsFor(ctx, instance.Namespace); err != nil {
			return ctrl.Result{}, err
		}
		base := instance.DeepCopy()
		if controllerutil.RemoveFinalizer(instance, openstackHelper.GetFinalizer()) {
			if err := r.Patch(ctx, instance, client.MergeFrom(base)); err != nil && !apierrors.IsNotFound(err) {
				return ctrl.Result{}, err
			}
		}
		if err := r.Delete(ctx, instance); err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	isNewInstance := instance.Status.Conditions == nil
	if isNewInstance {
		instance.Status.Conditions = condition.Conditions{}
	}

	// Save a copy of the condtions so that we can restore the LastTransitionTime
	// when a condition's state doesn't change.
	savedConditions := instance.Status.Conditions.DeepCopy()

	// Always patch the instance status when exiting this function so we can persist any changes.
	defer func() {
		// Don't update the status, if reconciler Panics
		if r := recover(); r != nil {
			Log.Info(fmt.Sprintf("panic during reconcile %v\n", r))
			panic(r)
		}
		// update the Ready condition based on the sub conditions
		if allSubConditionsTrue(instance.Status.Conditions) {
			instance.Status.Conditions.MarkTrue(
				condition.ReadyCondition, condition.ReadyMessage)
		} else {
			// something is not ready so reset the Ready condition
			instance.Status.Conditions.MarkUnknown(
				condition.ReadyCondition, condition.InitReason, condition.ReadyInitMessage)
			// and recalculate it based on the state of the rest of the conditions
			instance.Status.Conditions.Set(
				instance.Status.Conditions.Mirror(condition.ReadyCondition))
		}

		condition.RestoreLastTransitionTimes(
			&instance.Status.Conditions, savedConditions)

		err := openstackHelper.PatchInstance(ctx, instance)
		if err != nil {
			_err = err
			return
		}
	}()

	cl := condition.CreateList(
		condition.UnknownCondition(operatorv1beta1.OpenStackOperatorReadyCondition, condition.InitReason, string(operatorv1beta1.OpenStackOperatorReadyInitMessage)),
		condition.UnknownCondition(operatorv1beta1.OpenStackOperatorDeploymentsReadyCondition, condition.InitReason, string(operatorv1beta1.OpenStackOperatorDeploymentsReadyInitMessage)),
		condition.UnknownCondition(operatorv1beta1.CRCreationPolicyReadyCondition, condition.InitReason, operatorv1beta1.CRCreationPolicyReadyInitMessage),
	)
	instance.Status.Conditions.Init(&cl)
	instance.Status.ObservedGeneration = instance.Generation
	instance.Status.TotalOperatorCount = ptr.To(len(operatorv1beta1.OperatorList))

	instance.Status.Conditions.Set(condition.FalseCondition(
		operatorv1beta1.OpenStackOperatorReadyCondition,
		condition.RequestedReason,
		condition.SeverityInfo,
		operatorv1beta1.OpenStackOperatorReadyRunningMessage))

	// If we're not deleting this and the object doesn't have our finalizer, add it.
	if instance.DeletionTimestamp.IsZero() && controllerutil.AddFinalizer(instance, openstackHelper.GetFinalizer()) || isNewInstance {
		return ctrl.Result{}, err
	}

	// We only want one instance of OpenStack. Ignore anything after that. With a known operator
	// namespace only its instances take part: an older foreign instance must not make the
	// authoritative one delete itself (the foreign instance is deleted by its own reconcile).
	candidates := instanceList.Items
	if r.OperatorNamespace != "" {
		candidates = slices.DeleteFunc(candidates, func(o operatorv1beta1.OpenStack) bool {
			return o.Namespace != r.OperatorNamespace
		})
	}
	if len(candidates) > 0 {
		if len(candidates) > 1 {
			sort.Slice(candidates, func(i, j int) bool {
				return candidates[j].CreationTimestamp.After(candidates[i].CreationTimestamp.Time)
			})
		}
		if candidates[0].Name != req.Name || candidates[0].Namespace != req.Namespace {
			Log.Info("Ignoring OpenStack.operator.openstack.org because one already exists and does not match existing name")
			// This branch returns before reconcileDelete on every reconcile, so drop our finalizer
			// (the deferred status patch applies it) or a rejected instance that has it stays
			// Terminating. The active instance and its webhooks are not touched.
			controllerutil.RemoveFinalizer(instance, openstackHelper.GetFinalizer())
			err = r.Delete(ctx, instance, &client.DeleteOptions{})
			if err != nil {
				instance.Status.Conditions.Set(condition.FalseCondition(
					operatorv1beta1.OpenStackOperatorReadyCondition,
					condition.ErrorReason,
					condition.SeverityWarning,
					operatorv1beta1.OpenStackOperatorErrorMessage,
					err))
				Log.Error(err, "failed to remove OpenStack.operator.openstack.org instance")
			}
			return ctrl.Result{}, nil
		}
	}

	if !instance.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, instance, openstackHelper)
	}

	// mode off is the break-glass: remove the policy before any step below can fail and return
	if instance.Spec.CRCreationPolicy == operatorv1beta1.CRCreationPolicyOff {
		r.setCRCreationPolicyOff(ctx, instance)
	}

	// cleanup obsolete resources here (remove old CSVs, etc)
	if err := r.cleanupObsoleteResources(ctx, instance); err != nil {
		return ctrl.Result{}, err
	}

	// cleanup rabbitmq-cluster-operator (now managed inline by infra-operator)
	if err := r.cleanupRabbitMQClusterOperator(ctx, instance); err != nil {
		Log.Error(err, "Failed to cleanup rabbitmq-cluster-operator resources")
	}

	// cleanup placement-operator (now managed by nova-operator)
	if err := r.cleanupPlacementOperator(ctx, instance); err != nil {
		Log.Error(err, "Failed to cleanup placement-operator resources")
	}

	// Check if OPENSTACK_RELEASE_VERSION has changed - if so, delete all owned resources
	// This is a one-time fix to handle incompatible upgrades
	shouldReinstall := false
	if instance.Status.ReleaseVersion != nil && *instance.Status.ReleaseVersion != openstackReleaseVersion {
		// Explicit version change detected
		shouldReinstall = true
	} else if !isNewInstance && instance.Status.ReleaseVersion == nil {
		// Existing installation upgrading from version without ReleaseVersion field
		shouldReinstall = true
	}

	if shouldReinstall {
		Log.Info("OpenStack release version changed, deleting all owned resources",
			"old", instance.Status.ReleaseVersion,
			"new", openstackReleaseVersion)

		if err := r.deleteAllOwnedResources(ctx, instance); err != nil {
			instance.Status.Conditions.Set(condition.FalseCondition(
				operatorv1beta1.OpenStackOperatorReadyCondition,
				condition.ErrorReason,
				condition.SeverityWarning,
				operatorv1beta1.OpenStackOperatorErrorMessage,
				err))
			return ctrl.Result{}, err
		}

		// Reset the container image status to force re-application of CRDs and RBAC
		instance.Status.ContainerImage = nil

		// Update the release version in status
		instance.Status.ReleaseVersion = &openstackReleaseVersion

		// Requeue to allow resources to be deleted before recreating
		Log.Info("Resources deleted, requeuing to recreate with new version")
		return ctrl.Result{RequeueAfter: time.Duration(5) * time.Second}, nil
	}

	// Set the release version if not set (for new installations only)
	if instance.Status.ReleaseVersion == nil {
		instance.Status.ReleaseVersion = &openstackReleaseVersion
	}

	if err := r.applyManifests(ctx, instance); err != nil {
		instance.Status.Conditions.Set(condition.FalseCondition(
			operatorv1beta1.OpenStackOperatorReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			operatorv1beta1.OpenStackOperatorErrorMessage,
			err))
		return ctrl.Result{}, err
	}

	// now that CRDs have been updated (with old olm.managed references removed)
	// we can finally cleanup the old operators
	if err := r.postCleanupObsoleteResources(ctx, instance); err != nil {
		return ctrl.Result{RequeueAfter: time.Duration(5) * time.Second}, err
	}

	// Check if webhook certificates are ready before checking deployment status.
	// Operators with webhooks enabled mount these certificates and fail to start if
	// cert-manager hasn't finished issuing them yet, so check here first to requeue
	// with the appropriate delay instead of waiting on deployments that can't come up.
	ctrlResult, err := r.checkWebhookCertificates(ctx, instance)
	if err != nil {
		instance.Status.Conditions.Set(condition.FalseCondition(
			operatorv1beta1.OpenStackOperatorReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			operatorv1beta1.OpenStackOperatorErrorMessage,
			err))
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	// Check if all deployments are running
	deploymentsRunning, deploymentsPending, err := r.countDeployments(ctx, instance)
	instance.Status.DeployedOperatorCount = &deploymentsRunning
	if err != nil {
		instance.Status.Conditions.Set(condition.FalseCondition(
			operatorv1beta1.OpenStackOperatorReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			operatorv1beta1.OpenStackOperatorErrorMessage,
			err))
		return ctrl.Result{}, err
	}
	if deploymentsRunning < *instance.Status.EnabledOperatorCount {
		Log.Info("Waiting for all deployments to be running", "current", deploymentsRunning, "expected", *instance.Status.EnabledOperatorCount, "pending", deploymentsPending)
		instance.Status.Conditions.Set(condition.FalseCondition(
			operatorv1beta1.OpenStackOperatorDeploymentsReadyCondition,
			condition.RequestedReason,
			condition.SeverityInfo,
			operatorv1beta1.OpenStackOperatorDeploymentsReadyRunningMessage,
			deploymentsPending))
		return ctrl.Result{}, nil
	}

	instance.Status.Conditions.MarkTrue(
		operatorv1beta1.OpenStackOperatorDeploymentsReadyCondition,
		operatorv1beta1.OpenStackOperatorDeploymentsReadyMessage)

	// Check if Services are running and have an endpoint
	ctrlResult, err = r.checkServiceEndpoints(ctx, instance)
	if err != nil {
		instance.Status.Conditions.Set(condition.FalseCondition(
			operatorv1beta1.OpenStackOperatorReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			operatorv1beta1.OpenStackOperatorErrorMessage,
			err))
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	instance.Status.Conditions.MarkTrue(
		operatorv1beta1.OpenStackOperatorReadyCondition,
		operatorv1beta1.OpenStackOperatorReadyMessage)

	Log.Info("Reconcile complete.")
	return ctrl.Result{}, nil
}

func deleteOwnedResources[L client.ObjectList, T any](
	ctx context.Context,
	r *OpenStackReconciler,
	instance client.Object,
	list L,
	itemsGetter func(L) []T,
) error {
	log := r.GetLogger(ctx)

	err := r.List(ctx, list, &client.ListOptions{Namespace: instance.GetNamespace()})
	if err != nil {
		return errors.Wrap(err, "failed to list resources")
	}

	for _, item := range itemsGetter(list) {
		obj := any(&item).(client.Object)
		if metav1.IsControlledBy(obj, instance) {
			log.Info("Deleting owned resource", "kind", obj.GetObjectKind().GroupVersionKind().Kind, "name", obj.GetName())
			err := r.Delete(ctx, obj)
			if err != nil && !apierrors.IsNotFound(err) {
				return errors.Wrapf(err, "failed to delete %s", obj.GetName())
			}
		}
	}
	return nil
}

func (r *OpenStackReconciler) deleteAllOwnedResources(ctx context.Context, instance *operatorv1beta1.OpenStack) error {
	Log := r.GetLogger(ctx)
	Log.Info("Deleting all owned resources for release version upgrade")

	err := deleteOwnedResources(ctx, r, instance, &appsv1.DeploymentList{}, func(l *appsv1.DeploymentList) []appsv1.Deployment { return l.Items })
	if err != nil {
		return err
	}

	// ServiceAccounts are intentionally NOT deleted here. They used to be recreated
	// every reconcile from bindata, but sub-operator ServiceAccounts are now owned
	// and reconciled by OLM via the CSV install strategy (see openstack-operator#2109).
	// This controller no longer has create RBAC on serviceaccounts, so deleting one
	// controlled by this instance (e.g. one that pre-dates that change, carried over
	// from an OLM upgrade) would leave it permanently missing: OLM only lays down
	// install-strategy RBAC during InstallPlan execution, it does not keep
	// recreating a ServiceAccount that disappears afterward.
	//
	// This instance is also no longer the correct controller for those
	// ServiceAccounts, so drop the stale controller reference instead (a one-time,
	// in-place adoption, not a delete): leaves the object and any running Pods using
	// it untouched, and is a no-op on every reconcile after the first, since the
	// condition it looks for no longer matches once the reference is removed.
	if err := r.adoptAwayServiceAccounts(ctx, instance); err != nil {
		return err
	}

	err = deleteOwnedResources(ctx, r, instance, &corev1.ServiceList{}, func(l *corev1.ServiceList) []corev1.Service { return l.Items })
	if err != nil {
		return err
	}

	labelSelector, _ := metav1.LabelSelectorAsSelector(&metav1.LabelSelector{
		MatchLabels: map[string]string{"openstack.openstack.org/managed": "true"},
	})

	deleteOpts := client.DeleteAllOfOptions{
		ListOptions: client.ListOptions{LabelSelector: labelSelector},
	}

	err = r.DeleteAllOf(ctx, &admissionv1.ValidatingWebhookConfiguration{}, &deleteOpts)
	if err != nil && !apierrors.IsNotFound(err) {
		return errors.Wrap(err, "failed to delete validating webhooks")
	}

	Log.Info("All owned resources deleted successfully")
	return nil
}

// adoptAwayServiceAccounts drops this instance's controller reference from any
// ServiceAccount it still controls. Sub-operator ServiceAccounts are now owned and
// reconciled by OLM via the CSV install strategy (see openstack-operator#2109), so
// this instance being their controller is stale leftover ownership from before that
// change (e.g. carried over from an OLM upgrade). It is a no-op once the reference
// has been removed, so safe to call on every release-version-upgrade reconcile.
func (r *OpenStackReconciler) adoptAwayServiceAccounts(ctx context.Context, instance *operatorv1beta1.OpenStack) error {
	log := r.GetLogger(ctx)

	saList := &corev1.ServiceAccountList{}
	if err := r.List(ctx, saList, &client.ListOptions{Namespace: instance.GetNamespace()}); err != nil {
		return errors.Wrap(err, "failed to list serviceaccounts")
	}

	for i := range saList.Items {
		sa := &saList.Items[i]
		if !metav1.IsControlledBy(sa, instance) {
			continue
		}
		log.Info("Removing stale controller reference from ServiceAccount now owned by OLM", "name", sa.Name)
		if err := controllerutil.RemoveControllerReference(instance, sa, r.Scheme); err != nil {
			return errors.Wrapf(err, "failed to remove controller reference from serviceaccount %s", sa.Name)
		}
		if err := r.Update(ctx, sa); err != nil && !apierrors.IsNotFound(err) {
			return errors.Wrapf(err, "failed to update serviceaccount %s", sa.Name)
		}
	}
	return nil
}

func (r *OpenStackReconciler) reconcileDelete(ctx context.Context, instance *operatorv1beta1.OpenStack, helper *helper.Helper) (ctrl.Result, error) {
	Log := r.GetLogger(ctx)
	Log.Info("Reconciling OpenStack initialization resource delete")

	// the policy, its binding, and the trusted-requester role are cluster scoped and would outlive the CR
	if err := r.deleteCRCreationPolicyObjects(ctx); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.deleteTrustedRequesterRole(ctx); err != nil {
		return ctrl.Result{}, err
	}

	// validating webhook cleanup
	valWebhooks, err := r.Kclient.AdmissionregistrationV1().ValidatingWebhookConfigurations().List(ctx, metav1.ListOptions{
		LabelSelector: "openstack.openstack.org/managed=true",
	})
	if err != nil {
		return ctrl.Result{}, errors.Wrap(err, "failed listing validating webhook configurations")
	}
	for _, webhook := range valWebhooks.Items {
		err := r.Kclient.AdmissionregistrationV1().ValidatingWebhookConfigurations().Delete(ctx, webhook.Name, metav1.DeleteOptions{})
		if err != nil {
			return ctrl.Result{}, errors.Wrap(err, "failed to cleanup webhook")
		}
		fmt.Println("Found ValidatingWebhookConfiguration:", webhook.Name)

	}

	// mutating webhook cleanup
	mutWebhooks, err := r.Kclient.AdmissionregistrationV1().MutatingWebhookConfigurations().List(ctx, metav1.ListOptions{
		LabelSelector: "openstack.openstack.org/managed=true",
	})
	if err != nil {
		return ctrl.Result{}, errors.Wrap(err, "failed listing validating webhook configurations")
	}
	for _, webhook := range mutWebhooks.Items {
		err := r.Kclient.AdmissionregistrationV1().MutatingWebhookConfigurations().Delete(ctx, webhook.Name, metav1.DeleteOptions{})
		if err != nil {
			return ctrl.Result{}, errors.Wrap(err, "failed to cleanup webhook")
		}
		fmt.Println("Found MutatingWebhookConfiguration:", webhook.Name)

	}

	controllerutil.RemoveFinalizer(instance, helper.GetFinalizer())

	return ctrl.Result{}, nil
}

// deleteWebhookConfigurationsFor deletes the managed cluster scoped webhook configurations that
// point at services of namespace. Deleting an OpenStack CR outside the operator namespace skips
// reconcileDelete, so without this the configurations outlive their Services and, with
// failurePolicy Fail, break admission for the matching resources cluster wide.
func (r *OpenStackReconciler) deleteWebhookConfigurationsFor(ctx context.Context, namespace string) error {
	sel := metav1.ListOptions{LabelSelector: "openstack.openstack.org/managed=true"}

	valWebhooks, err := r.Kclient.AdmissionregistrationV1().ValidatingWebhookConfigurations().List(ctx, sel)
	if err != nil {
		return errors.Wrap(err, "failed listing validating webhook configurations")
	}
	for _, w := range valWebhooks.Items {
		points := slices.ContainsFunc(w.Webhooks, func(wh admissionv1.ValidatingWebhook) bool {
			return wh.ClientConfig.Service != nil && wh.ClientConfig.Service.Namespace == namespace
		})
		if !points {
			continue
		}
		// the resourceVersion precondition keeps a concurrent retarget to the authoritative
		// namespace from being deleted here; a conflict is returned and retried
		if err := r.Kclient.AdmissionregistrationV1().ValidatingWebhookConfigurations().Delete(ctx, w.Name, deletePreconditions(w.ResourceVersion)); err != nil && !apierrors.IsNotFound(err) {
			return errors.Wrapf(err, "failed to delete validating webhook configuration %s", w.Name)
		}
	}

	mutWebhooks, err := r.Kclient.AdmissionregistrationV1().MutatingWebhookConfigurations().List(ctx, sel)
	if err != nil {
		return errors.Wrap(err, "failed listing mutating webhook configurations")
	}
	for _, w := range mutWebhooks.Items {
		points := slices.ContainsFunc(w.Webhooks, func(wh admissionv1.MutatingWebhook) bool {
			return wh.ClientConfig.Service != nil && wh.ClientConfig.Service.Namespace == namespace
		})
		if !points {
			continue
		}
		if err := r.Kclient.AdmissionregistrationV1().MutatingWebhookConfigurations().Delete(ctx, w.Name, deletePreconditions(w.ResourceVersion)); err != nil && !apierrors.IsNotFound(err) {
			return errors.Wrapf(err, "failed to delete mutating webhook configuration %s", w.Name)
		}
	}
	return nil
}

// deletePreconditions returns a delete that only succeeds if the object did not change since it
// was listed; an empty resourceVersion (fake clients) adds no precondition.
func deletePreconditions(resourceVersion string) metav1.DeleteOptions {
	if resourceVersion == "" {
		return metav1.DeleteOptions{}
	}
	return metav1.DeleteOptions{Preconditions: &metav1.Preconditions{ResourceVersion: ptr.To(resourceVersion)}}
}

// countDeployments -
func (r *OpenStackReconciler) countDeployments(ctx context.Context, instance *operatorv1beta1.OpenStack) (int, []string, error) {
	deployments := &appsv1.DeploymentList{}
	pending := []string{}
	err := r.List(ctx, deployments, &client.ListOptions{Namespace: instance.Namespace})
	if err != nil {
		return 0, pending, err
	}

	count := 0
	for _, deployment := range deployments.Items {
		if metav1.IsControlledBy(&deployment, instance) {
			if deployment.Status.ReadyReplicas > 0 {
				count++
			} else {
				name := strings.Replace(deployment.Name, "-operator-controller-manager", "", 1)
				name = strings.Replace(name, "-cluster-operator-manager", "", 1)
				pending = append(pending, name)
			}
		}
	}
	sort.Strings(pending)
	return count, pending, nil
}

// containerImageMatch - returns true if the deployedContainerImage matches the operatorImage
func containerImageMatch(instance *operatorv1beta1.OpenStack) bool {
	if instance.Status.ContainerImage != nil && *instance.Status.ContainerImage == operatorImage {
		return true
	}
	return false
}

// webhookOperatorNames is the static list of operators with webhooks enabled. Each backs a
// "<name>-webhook-service" Service and a "<name>-serving-cert" cert-manager Certificate.
var webhookOperatorNames = []string{"openstack-operator", "infra-operator", "openstack-baremetal-operator"}

func isWebhookEndpoint(name string) bool {
	for _, prefix := range webhookOperatorNames {
		if strings.HasPrefix(name, prefix+"-webhook-service") {
			return true
		}
	}
	return false
}

// isWebhookOperatorDisabled reports whether the operator backing a given webhookOperatorNames
// entry (e.g. "infra-operator") has been scaled to 0 replicas via OperatorOverrides.
func isWebhookOperatorDisabled(overrides []operatorv1beta1.OperatorSpec, webhookName string) bool {
	operatorName := strings.TrimSuffix(webhookName, "-operator")
	if ovr := operator.HasOverrides(overrides, operatorName); ovr != nil {
		return ovr.Replicas != nil && *ovr.Replicas == 0
	}
	return false
}

// checkWebhookCertificates checks whether the cert-manager Certificate backing each enabled
// operator's webhook server is Ready. Operator pods with ENABLE_WEBHOOKS=true mount the
// Certificate's Secret as a volume and crash-loop if it doesn't exist yet, since cert-manager
// creates it asynchronously. Checking the Certificate's Ready condition rather than the Secret
// directly needs no Secrets RBAC (Certificates are already readable) and also covers
// certificate regeneration/rotation, since cert-manager only flips Ready once the Secret holds
// valid data.
func (r *OpenStackReconciler) checkWebhookCertificates(ctx context.Context, instance *operatorv1beta1.OpenStack) (ctrl.Result, error) {
	Log := r.GetLogger(ctx)

	for _, name := range webhookOperatorNames {
		if isWebhookOperatorDisabled(instance.Spec.OperatorOverrides, name) {
			continue
		}

		certName := name + "-serving-cert"
		cert := &certmgrv1.Certificate{}
		err := r.Get(ctx, types.NamespacedName{Name: certName, Namespace: instance.Namespace}, cert)
		if err != nil {
			if apierrors.IsNotFound(err) {
				Log.Info("Waiting for webhook certificate to be created. Requeuing...", "name", certName)
				return ctrl.Result{RequeueAfter: time.Duration(5) * time.Second}, nil
			}
			return ctrl.Result{}, err
		}

		ready := false
		for _, cond := range cert.Status.Conditions {
			if cond.Type == certmgrv1.CertificateConditionReady && cond.Status == cmmeta.ConditionTrue &&
				cond.ObservedGeneration == cert.Generation {
				ready = true
				break
			}
		}
		if !ready {
			Log.Info("Waiting for webhook certificate to become ready. Requeuing...", "name", certName)
			return ctrl.Result{RequeueAfter: time.Duration(5) * time.Second}, nil
		}
	}

	return ctrl.Result{}, nil
}

// checkServiceEndpoints -
func (r *OpenStackReconciler) checkServiceEndpoints(ctx context.Context, instance *operatorv1beta1.OpenStack) (ctrl.Result, error) {
	Log := r.GetLogger(ctx)

	endpointSliceList := &discoveryv1.EndpointSliceList{}
	err := r.List(ctx, endpointSliceList, &client.ListOptions{Namespace: instance.Namespace})
	if err != nil {
		if apierrors.IsNotFound(err) {
			Log.Info("Webhook endpoint not found. Requeuing...")
			return ctrl.Result{RequeueAfter: time.Duration(5) * time.Second}, nil
		}
		return ctrl.Result{}, err
	}

	for _, endpointSlice := range endpointSliceList.Items {
		endpointSliceName := endpointSlice.GetName()

		if isWebhookEndpoint(endpointSliceName) {
			// is deployment disabled ?
			disabled := false
			for _, name := range webhookOperatorNames {
				if strings.HasPrefix(endpointSliceName, name) && isWebhookOperatorDisabled(instance.Spec.OperatorOverrides, name) {
					disabled = true
					Log.Info(fmt.Sprintf("Webhook %s disabled, skipping endpoint slice check", endpointSliceName), "name", endpointSlice.GetName())
					break
				}
			}
			if disabled {
				continue
			}

			if len(endpointSlice.Endpoints) == 0 {
				Log.Info("Webhook endpoint not configured. Requeuing...", "name", endpointSlice.GetName())
				return ctrl.Result{RequeueAfter: time.Duration(5) * time.Second}, nil
			}
			for _, endpoint := range endpointSlice.Endpoints {
				if len(endpoint.Addresses) == 0 {
					Log.Info("Webhook endpoint addresses aren't healthy. Requeuing...", "name", endpointSlice.GetName())
					return ctrl.Result{RequeueAfter: time.Duration(5) * time.Second}, nil
				}
				bFalse := false
				if endpoint.Conditions.Ready == &bFalse || endpoint.Conditions.Serving == &bFalse {
					Log.Info("Webhook endpoint addresses aren't serving. Requeuing...", "name", endpointSlice.GetName())
					return ctrl.Result{RequeueAfter: time.Duration(5) * time.Second}, nil
				}
			}
		}
	}

	return ctrl.Result{}, nil
}

func (r *OpenStackReconciler) applyManifests(ctx context.Context, instance *operatorv1beta1.OpenStack) error {
	Log := r.GetLogger(ctx)
	// no stale value if applyCRDs/applyServices fail before applyOperator evaluates the policy
	setCRCreationPolicyNotEvaluated(instance)
	// mode off is the break-glass: remove the policy and binding before the CRD and service
	// applies, which may fail and return first. applyOperator removes them again when reached.
	if instance.Spec.CRCreationPolicy == operatorv1beta1.CRCreationPolicyOff {
		r.setCRCreationPolicyOff(ctx, instance)
	}
	// only apply CRDs and services once per each containerImage change
	if !containerImageMatch(instance) {
		if err := r.applyCRDs(ctx, instance); err != nil {
			Log.Error(err, "failed applying CRD manifests")
			return err
		}

		if err := r.applyServices(ctx, instance); err != nil {
			Log.Error(err, "failed applying Services manifests")
			return err
		}
	}
	instance.Status.ContainerImage = &operatorImage

	if err := r.applyOperator(ctx, instance); err != nil {
		Log.Error(err, "failed applying Operator manifests")
		return err
	}

	return nil
}

func (r *OpenStackReconciler) applyCRDs(ctx context.Context, instance *operatorv1beta1.OpenStack) error {
	data := bindata.MakeRenderData()
	_, err := r.renderAndApply(ctx, instance, data, "crds", false)
	return err
}

func (r *OpenStackReconciler) applyServices(ctx context.Context, instance *operatorv1beta1.OpenStack) error {
	data := bindata.MakeRenderData()
	data.Data["OperatorNamespace"] = instance.Namespace
	_, err := r.renderAndApply(ctx, instance, data, "services", true)
	return err
}

func (r *OpenStackReconciler) applyOperator(ctx context.Context, instance *operatorv1beta1.OpenStack) error {
	defaultEnv := []corev1.EnvVar{
		{
			Name:  "LEASE_DURATION",
			Value: leaseDuration,
		},
		{
			Name:  "RENEW_DEADLINE",
			Value: renewDeadline,
		},
		{
			Name:  "RETRY_PERIOD",
			Value: retryPeriod,
		},
	}

	relatedImagesEnv := []corev1.EnvVar{}
	// maps are not sorted in go, make sure to add the images in a sorted way,
	// otherwise the env vars content will change regularly
	keys := make([]string, 0, len(envRelatedOpenStackServiceImages))
	for k := range envRelatedOpenStackServiceImages {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, name := range keys {
		if img, ok := envRelatedOpenStackServiceImages[name]; ok && img != nil {
			relatedImagesEnv = append(relatedImagesEnv,
				corev1.EnvVar{
					Name:  name,
					Value: *img,
				})
		}
	}

	// all othere serviceOperators
	operators := []operator.Operator{} // operator details
	disabledOperators := 0
	enabledOperators := 0
	for _, op := range operatorv1beta1.OperatorList {
		if img, ok := envRelatedOperatorImages[op.Name]; ok && img != nil {
			// set global defaults
			serviceOp := operator.Operator{
				Name:      op.Name,
				Namespace: instance.Namespace,
				Deployment: operator.Deployment{
					Replicas: ptr.To(operatorv1beta1.ReplicasEnabled),
					Manager: operator.Container{
						Image: *img,
						Env:   defaultEnv,
						Resources: operator.Resource{
							Limits: &operator.ResourceList{
								CPU:    operatorv1beta1.DefaultManagerCPULimit.String(),
								Memory: operatorv1beta1.DefaultManagerMemoryLimit.String(),
							},
							Requests: &operator.ResourceList{
								CPU:    operatorv1beta1.DefaultManagerCPURequests.String(),
								Memory: operatorv1beta1.DefaultManagerMemoryRequests.String(),
							},
						},
					},
					Tolerations: operatorv1beta1.DefaultTolerations,
				},
			}

			switch op.Name {
			case operatorv1beta1.OpenStackOperatorName:
				// set the release version on the openstack-operator
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "OPENSTACK_RELEASE_VERSION",
						Value: openstackReleaseVersion,
					})
				// set related images on the openstack-operator
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					relatedImagesEnv...)
			case operatorv1beta1.OpenStackBaremetalOperatorName:
				// enable webhooks on the openstack-operator
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "ENABLE_WEBHOOKS",
						Value: "true",
					})
				// set related images on the openstack-baremetal-operator
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					relatedImagesEnv...)
			case operatorv1beta1.InfraOperatorName:
				// enable webhooks on the infra-operator
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "ENABLE_WEBHOOKS",
						Value: "true",
					})
			default:
				// disable webhooks per default
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "ENABLE_WEBHOOKS",
						Value: "false",
					})
			}

			// Set METRICS_CERTS for each operator
			// Default is false, flip to true as operators are converted
			// This code will be removed once all operators have METRICS_CERTS set to 'true'
			switch op.Name {
			case operatorv1beta1.BarbicanOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.CinderOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.DesignateOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.GlanceOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.HeatOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.HorizonOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.InfraOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.IronicOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.KeystoneOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.ManilaOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.MariaDBOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.NeutronOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.NovaOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.OctaviaOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.OpenStackBaremetalOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.OvnOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.SwiftOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.TelemetryOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.TestOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			case operatorv1beta1.WatcherOperatorName:
				serviceOp.Deployment.Manager.Env = append(serviceOp.Deployment.Manager.Env,
					corev1.EnvVar{
						Name:  "METRICS_CERTS",
						Value: "false",
					})
			}

			// set operator defaults if defined
			operator.SetOverrides(op, &serviceOp)

			// set user overrides
			opOvr := operator.HasOverrides(instance.Spec.OperatorOverrides, op.Name)
			if opOvr != nil {
				operator.SetOverrides(*opOvr, &serviceOp)
			}

			operators = append(operators, serviceOp)

			if *serviceOp.Deployment.Replicas == 0 {
				disabledOperators++
			} else {
				enabledOperators++
			}
		}
	}
	instance.Status.DisabledOperatorCount = &disabledOperators
	instance.Status.EnabledOperatorCount = &enabledOperators

	// serviceOperators a copy of operators details, without openstack-operator
	// which gets removed below when creating openstackOperator, since it uses a dedicated
	// template
	serviceOperators := operators

	// openstack-operator-controller-manager
	openstackOperator := operator.Operator{}
	idx, op := operator.GetOperator(serviceOperators, operatorv1beta1.OpenStackOperatorName)
	if idx >= 0 {
		openstackOperator = op
		// remove openstackOperator from serviceOperators
		serviceOperators = append(serviceOperators[:idx], serviceOperators[idx+1:]...)
	}

	data := bindata.MakeRenderData()

	// global stuff
	data.Data["OperatorNamespace"] = instance.Namespace

	// openstack-operator-controller-manager image operator.yaml
	data.Data["OpenStackOperator"] = openstackOperator

	// service operators
	data.Data["ServiceOperators"] = serviceOperators // -> service operator images managers.yaml

	// CR creation policy (bindata/operator/cr-creation-policy.yaml)
	data.Data["CRCreationPolicy"] = instance.Spec.CRCreationPolicy
	data.Data["CRCreationPolicyActions"] = crCreationPolicyActions(instance.Spec.CRCreationPolicy)

	skipped, err := r.renderAndApply(ctx, instance, data, "operator", true)
	setCRCreationPolicyCondition(instance, skipped, err)
	return err
}

// allSubConditionsTrue ignores CRCreationPolicyReady unless the policy failed to apply: a skipped
// policy (no VAP API) must not make a healthy operator not Ready, but a real apply error must.
func allSubConditionsTrue(c condition.Conditions) bool {
	c = c.DeepCopy()
	if cond := c.Get(operatorv1beta1.CRCreationPolicyReadyCondition); cond == nil || cond.Reason != condition.ErrorReason {
		c.Remove(operatorv1beta1.CRCreationPolicyReadyCondition)
	}
	return c.AllSubConditionIsTrue()
}

// setCRCreationPolicyCondition reports the effective mode and whether the policy was applied.
func setCRCreationPolicyCondition(instance *operatorv1beta1.OpenStack, skipped bool, err error) {
	mode := instance.Spec.CRCreationPolicy
	if mode == "" {
		mode = operatorv1beta1.CRCreationPolicyEnforce
	}
	var policyErr *policyApplyError
	switch {
	case err != nil && !errors.As(err, &policyErr):
		if mode == operatorv1beta1.CRCreationPolicyOff {
			// the policy objects are removed first in the render, so an ordinary failure means
			// the break-glass is done; keep it visible instead of resetting to Unknown
			instance.Status.Conditions.MarkTrue(operatorv1beta1.CRCreationPolicyReadyCondition,
				operatorv1beta1.CRCreationPolicyOffMessage)
		} else {
			// another manifest failed: the policy was not evaluated (or applied before), keep Unknown
			setCRCreationPolicyNotEvaluated(instance)
		}
	case err != nil:
		// the error of ApplyObject dumps the whole object, keep the condition short
		instance.Status.Conditions.Set(condition.FalseCondition(
			operatorv1beta1.CRCreationPolicyReadyCondition, condition.ErrorReason, condition.SeverityError,
			operatorv1beta1.CRCreationPolicyErrorMessage, mode, truncate(err.Error(), crCreationPolicyMaxErrLen)))
	case mode == operatorv1beta1.CRCreationPolicyOff:
		instance.Status.Conditions.MarkTrue(operatorv1beta1.CRCreationPolicyReadyCondition,
			operatorv1beta1.CRCreationPolicyOffMessage)
	case skipped:
		instance.Status.Conditions.Set(condition.FalseCondition(
			operatorv1beta1.CRCreationPolicyReadyCondition, operatorv1beta1.CRCreationPolicySkippedReason, condition.SeverityInfo,
			operatorv1beta1.CRCreationPolicySkippedMessage, mode))
	default:
		instance.Status.Conditions.MarkTrue(operatorv1beta1.CRCreationPolicyReadyCondition,
			operatorv1beta1.CRCreationPolicyAppliedMessage, mode)
	}
}

func setCRCreationPolicyNotEvaluated(instance *operatorv1beta1.OpenStack) {
	instance.Status.Conditions.Set(condition.UnknownCondition(
		operatorv1beta1.CRCreationPolicyReadyCondition, condition.InitReason, operatorv1beta1.CRCreationPolicyNotEvaluatedMessage))
}

// setCRCreationPolicyOff removes the policy and its binding and reports the result. Mode off is
// the break-glass and must not depend on unrelated reconcile steps.
func (r *OpenStackReconciler) setCRCreationPolicyOff(ctx context.Context, instance *operatorv1beta1.OpenStack) {
	var err error
	if derr := r.deleteCRCreationPolicyObjects(ctx); derr != nil {
		err = &policyApplyError{errors.Wrap(derr, "failed to remove CR creation policy objects")}
		r.GetLogger(ctx).Error(err, "failed to remove CR creation policy objects")
	}
	setCRCreationPolicyCondition(instance, false, err)
}

// deleteCRCreationPolicyObjects removes the policy and its binding. Both deletes are attempted
// even if the first fails, or a leftover binding keeps enforcing.
func (r *OpenStackReconciler) deleteCRCreationPolicyObjects(ctx context.Context) error {
	var errs []error
	for _, o := range []struct {
		obj  client.Object
		kind string
	}{
		{&admissionv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: crCreationPolicyName}}, "ValidatingAdmissionPolicy"},
		{&admissionv1.ValidatingAdmissionPolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: crCreationPolicyName}}, "ValidatingAdmissionPolicyBinding"},
	} {
		// the API is not served before Kubernetes 1.30; there is nothing to remove then
		if err := r.Delete(ctx, o.obj); err != nil && !apierrors.IsNotFound(err) && !meta.IsNoMatchError(err) {
			errs = append(errs, errors.Wrapf(err, "failed to delete %s %s", o.kind, o.obj.GetName()))
		}
	}
	return utilerrors.NewAggregate(errs)
}

// deleteTrustedRequesterRole removes the cluster-scoped openstack-operator-trusted-requester
// ClusterRole when the OpenStack CR is deleted.
func (r *OpenStackReconciler) deleteTrustedRequesterRole(ctx context.Context) error {
	role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: trustedRequesterRoleName}}
	if err := r.Delete(ctx, role); err != nil && !apierrors.IsNotFound(err) {
		return errors.Wrapf(err, "failed to delete ClusterRole %s", trustedRequesterRoleName)
	}
	return nil
}

const crCreationPolicyMaxErrLen = 256

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

// crCreationPolicyName is the name of the generated ValidatingAdmissionPolicy and its binding
// (bindata/operator/cr-creation-policy.yaml), which the controller applies, deletes and watches.
const crCreationPolicyName = "openstack-cr-creation"

// trustedRequesterRoleName is the name of the generated ClusterRole
// (bindata/operator/trusted-requester-role.yaml), reconciled by the init controller.
const trustedRequesterRoleName = "openstack-operator-trusted-requester"

// crCreationPolicyActions returns the validationActions of the binding for a mode;
// an empty (not defaulted) mode is enforce.
func crCreationPolicyActions(mode operatorv1beta1.CRCreationPolicyMode) string {
	if mode == operatorv1beta1.CRCreationPolicyWarn {
		return "Warn, Audit"
	}
	return "Deny"
}

func isCRCreationPolicy(o client.Object) bool {
	gvk := o.GetObjectKind().GroupVersionKind()
	return o.GetName() == crCreationPolicyName && gvk.Group == admissionv1.GroupName &&
		(gvk.Kind == "ValidatingAdmissionPolicy" || gvk.Kind == "ValidatingAdmissionPolicyBinding")
}

// isCRCreationPolicyName is the watch predicate: only the two generated policy objects pass.
func isCRCreationPolicyName(o client.Object) bool {
	return o.GetName() == crCreationPolicyName
}

// crCreationPolicyPredicate is the watch predicate: only the two generated policy objects pass,
// and an update only when the spec changed (the API server writes status without a reconcile).
func crCreationPolicyPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(e event.CreateEvent) bool { return isCRCreationPolicyName(e.Object) },
		DeleteFunc:  func(e event.DeleteEvent) bool { return isCRCreationPolicyName(e.Object) },
		GenericFunc: func(e event.GenericEvent) bool { return isCRCreationPolicyName(e.Object) },
		UpdateFunc: func(e event.UpdateEvent) bool {
			return isCRCreationPolicyName(e.ObjectNew) && e.ObjectNew.GetGeneration() != e.ObjectOld.GetGeneration()
		},
	}
}

// allOpenStacks maps an event of the (cluster scoped) policy objects to every OpenStack CR
func (r *OpenStackReconciler) allOpenStacks(ctx context.Context, _ client.Object) []reconcile.Request {
	list := &operatorv1beta1.OpenStackList{}
	if err := r.List(ctx, list); err != nil {
		r.GetLogger(ctx).Error(err, "failed to list OpenStack CRs")
		return nil
	}
	reqs := []reconcile.Request{}
	for i := range list.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
	}
	return reqs
}

func (r *OpenStackReconciler) renderAndApply(
	ctx context.Context,
	instance *operatorv1beta1.OpenStack,
	data bindata.RenderData,
	sourceDirectory string,
	setControllerReference bool,
) (policySkipped bool, _ error) {
	var err, policyErr error

	Log := r.GetLogger(ctx)
	bindir := util.GetEnvVar("BASE_BINDATA", "/bindata")

	sourceFullDirectory := filepath.Join(bindir, sourceDirectory)
	objs, err := bindata.RenderDir(sourceFullDirectory, &data)
	if err != nil {
		return false, errors.Wrapf(err, "failed to render openstack-operator - %s", sourceDirectory)
	}

	// If no file found in directory - return error
	if len(objs) == 0 {
		return false, fmt.Errorf("no manifests rendered from %s", sourceFullDirectory)
	}

	for _, obj := range objs {
		// RenderDir seems to add an extra null entry to the list. It appears to be because of the
		// nested templates. This just makes sure we don't try to apply an empty obj.
		if obj.GetName() == "" {
			continue
		}
		if setControllerReference {
			// Set the controller reference.
			if obj.GetNamespace() != "" {
				Log.Info("Setting controller reference", "object", obj.GetName(), "controller", instance.Name)
				err = controllerutil.SetControllerReference(instance, obj, r.Scheme)
				if err != nil {
					return false, errors.Wrap(err, "failed to set owner reference")
				}
			} else {
				Log.Info("skipping controller reference (cluster scoped)", "object", obj.GetName(), "controller", instance.Name)
			}
		}

		policy := isCRCreationPolicy(obj)
		var applyErr error
		if policy && data.Data["CRCreationPolicy"] == operatorv1beta1.CRCreationPolicyOff {
			// mode off: the policy objects are removed instead of applied
			err = client.IgnoreNotFound(r.Delete(ctx, obj))
			if err != nil {
				applyErr = errors.Wrapf(err, "failed to delete %s %s", obj.GetKind(), obj.GetName())
			}
		} else {
			err = bindata.ApplyObject(ctx, r.Client, obj)
			if err != nil {
				if policy {
					// no object dump: the cause stays within the short condition message
					applyErr = errors.Wrapf(err, "failed to apply %s %s", obj.GetKind(), obj.GetName())
				} else {
					applyErr = errors.Wrapf(err, "failed to apply object %v", obj)
				}
			}
		}
		if applyErr == nil {
			continue
		}
		if !policy {
			if policyErr != nil {
				// keep the earlier policy failure first for the condition message; the ordinary
				// error stays in the chain and the reconcile still fails and retries
				return policySkipped, fmt.Errorf("%w (also: %w)", policyErr, applyErr)
			}
			return policySkipped, applyErr
		}
		if meta.IsNoMatchError(err) {
			// Kubernetes < 1.30: the VAP API is not served; skip the policy, apply the rest
			policySkipped = true
		} else if policyErr == nil {
			// a failing policy must not block the other manifests: remember the first one
			policyErr = &policyApplyError{applyErr}
		}
	}
	if policySkipped {
		Log.Info("ValidatingAdmissionPolicy API not served, skipping CR creation policy objects")
	}
	if policyErr != nil {
		return policySkipped, policyErr
	}
	return policySkipped, nil
}

// policyApplyError marks an error applying or deleting the CR creation policy or its binding
type policyApplyError struct{ error }

func (e *policyApplyError) Unwrap() error { return e.error }

func isServiceOperatorResource(name string) bool {
	for _, item := range operatorv1beta1.OperatorList {
		if item.Name == operatorv1beta1.OpenStackOperatorName {
			continue
		}
		if strings.Index(name, item.Name) == 0 {
			return true
		}
	}
	return false
}

// cleanupObsoleteResources - deletes CSVs and subscriptions
func (r *OpenStackReconciler) cleanupObsoleteResources(ctx context.Context, instance *operatorv1beta1.OpenStack) error {
	Log := r.GetLogger(ctx)

	csvGVR := schema.GroupVersionResource{
		Group:    "operators.coreos.com",
		Version:  "v1alpha1",
		Resource: "clusterserviceversions",
	}

	subscriptionGVR := schema.GroupVersionResource{
		Group:    "operators.coreos.com",
		Version:  "v1alpha1",
		Resource: "subscriptions",
	}

	installPlanGVR := schema.GroupVersionResource{
		Group:    "operators.coreos.com",
		Version:  "v1alpha1",
		Resource: "installplans",
	}

	csvList := &uns.UnstructuredList{}
	csvList.SetGroupVersionKind(csvGVR.GroupVersion().WithKind("ClusterServiceVersion"))
	err := r.List(ctx, csvList, &client.ListOptions{Namespace: instance.Namespace})
	if err != nil {
		return err
	}
	for _, csv := range csvList.Items {
		Log.Info("Found CSV", "name", csv.GetName())
		if isServiceOperatorResource(csv.GetName()) {
			err = r.Delete(ctx, &csv)
			if err != nil {
				if apierrors.IsNotFound(err) {
					Log.Info("CSV not found on delete. Continuing...", "name", csv.GetName())
					continue
				}
				return err
			}
			Log.Info("CSV deleted successfully", "name", csv.GetName())
		}
	}

	subscriptionList := &uns.UnstructuredList{}
	subscriptionList.SetGroupVersionKind(subscriptionGVR.GroupVersion().WithKind("Subscription"))
	err = r.List(ctx, subscriptionList, &client.ListOptions{Namespace: instance.Namespace})
	if err != nil {
		return err
	}
	for _, subscription := range subscriptionList.Items {
		Log.Info("Found Subscription", "name", subscription.GetName())
		if isServiceOperatorResource(subscription.GetName()) {
			err = r.Delete(ctx, &subscription)
			if err != nil {
				if apierrors.IsNotFound(err) {
					Log.Info("Subscription not found on delete. Continuing...", "name", subscription.GetName())
					continue
				}
				return err
			}
			Log.Info("Subscription deleted successfully", "name", subscription.GetName())
		}
	}

	// lookup the installplan which has the clusterServiceVersionNames we removed above
	// there will be just a single installPlan that has all of them referenced
	installPlanList := &uns.UnstructuredList{}
	installPlanList.SetGroupVersionKind(installPlanGVR.GroupVersion().WithKind("InstallPlan"))

	err = r.List(ctx, installPlanList, &client.ListOptions{Namespace: instance.Namespace})
	if err != nil {
		return err
	}
	for _, installPlan := range installPlanList.Items {
		Log.Info("Found installPlan", "name", installPlan.GetName())
		// this should have a list containing the CSV names of all the old/legacy service operator CSVs
		csvNames, found, err := uns.NestedSlice(installPlan.Object, "spec", "clusterServiceVersionNames")
		if err != nil {
			return err
		}
		if found {
			// just checking for the first one should be sufficient
			if isServiceOperatorResource(csvNames[0].(string)) {
				err = r.Delete(ctx, &installPlan)
				if err != nil {
					if apierrors.IsNotFound(err) {
						Log.Info("Installplane not found on delete. Continuing...", "name", installPlan.GetName())
						continue
					}
					return err
				}
				Log.Info("Installplan deleted successfully", "name", installPlan.GetName())
			}
		}
	}

	return nil
}

// postCleanupObsoleteResources - deletes CSVs for old service operator bundles
func (r *OpenStackReconciler) postCleanupObsoleteResources(ctx context.Context, instance *operatorv1beta1.OpenStack) error {
	Log := r.GetLogger(ctx)

	operatorGVR := schema.GroupVersionResource{
		Group:    "operators.coreos.com",
		Version:  "v1",
		Resource: "operators",
	}

	// CRDs are only applied once per operator image, so strip the OLM references
	// from CRDs of legacy service operators on every reconcile. Otherwise OLM keeps
	// the Operator objects (and re-adds them) because the CRDs still reference them.
	crdList := &uns.UnstructuredList{}
	crdList.SetGroupVersionKind(schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"})
	if err := r.List(ctx, crdList, client.HasLabels{"openstack.openstack.org/crd"}); err != nil {
		return err
	}
	for i := range crdList.Items {
		crd := &crdList.Items[i]
		if bindata.StripOLMReferences(crd) {
			Log.Info("Removing OLM references from CRD", "name", crd.GetName())
			if err := r.Update(ctx, crd); err != nil {
				return err
			}
		}
	}

	// finally we can remove operator objects as all the refs have been cleaned up:
	// 1) CSVs
	// 2) Subscriptions
	// 3) CRD olm.managed references removed
	// 4) installPlan from old service operators removed
	operatorList := &uns.UnstructuredList{}
	operatorList.SetGroupVersionKind(operatorGVR.GroupVersion().WithKind("Operator"))
	err := r.List(ctx, operatorList, &client.ListOptions{Namespace: instance.Namespace})
	if err != nil {
		return err
	}
	for _, operator := range operatorList.Items {
		Log.Info("Found Operator", "name", operator.GetName())
		if isServiceOperatorResource(operator.GetName()) {

			refs, found, err := uns.NestedSlice(operator.Object, "status", "components", "refs")
			if err != nil {
				return err
			}
			if found {

				// The horizon-operator.openstack-operators has references to old roles/bindings
				// the code below will delete those references before continuing
				for _, ref := range refs {
					refData := ref.(map[string]any)
					Log.Info("Deleting operator reference", "Reference", ref)
					obj := uns.Unstructured{}
					obj.SetName(refData["name"].(string))

					// Some of the references are not namespaced, so we need to check if the namespace is present
					if namespace, ok := refData["namespace"]; ok {
						obj.SetNamespace(namespace.(string))
					}

					apiVersion := refData["apiVersion"].(string)
					apiParts := strings.Split(apiVersion, "/")
					objGvk := schema.GroupVersionResource{
						Resource: refData["kind"].(string),
					}
					// Some of the references have an apiVersion that lacks a group prefix
					if len(apiParts) > 1 {
						objGvk.Group = apiParts[0]
						objGvk.Version = apiParts[1]
						Log.Info("postCleanupObsoleteResources: Found apiVersion with group prefix", "apiVersion", apiVersion)
					} else {
						objGvk.Version = apiParts[0]
						Log.Info("postCleanupObsoleteResources: Found apiVersion without group prefix", "apiVersion", apiVersion)
					}
					obj.SetGroupVersionKind(objGvk.GroupVersion().WithKind(refData["kind"].(string)))

					// references from CRD's should be removed before this function is called
					// but this is a safeguard as we do not want to delete them
					if refData["kind"].(string) != "CustomResourceDefinition" {
						err = r.Delete(ctx, &obj)
						if err != nil {
							if apierrors.IsNotFound(err) {
								Log.Info("Object not found on delete. Continuing...", "name", obj.GetName())
								continue
							}
							return err
						}
					}
				}

				return fmt.Errorf("Requeuing/Found references for operator name: %s, refs: %v", operator.GetName(), refs)
			}
			// no refs found so we should be able to successfully delete the operator
			err = r.Delete(ctx, &operator)
			if err != nil {
				return err
			}
			Log.Info("Operator deleted successfully", "name", operator.GetName())
		}
	}

	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *OpenStackReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// only the two generated policy objects, by name; create, spec change and delete reconcile
	byName := builder.WithPredicates(crCreationPolicyPredicate())
	b := ctrl.NewControllerManagedBy(mgr).
		Owns(&appsv1.Deployment{}).
		For(&operatorv1beta1.OpenStack{})
	// the VAP API is GA in Kubernetes 1.30; without it the watch would fail the manager start
	if policyAPIServed(mgr.GetRESTMapper()) {
		b = b.
			Watches(&admissionv1.ValidatingAdmissionPolicy{}, handler.EnqueueRequestsFromMapFunc(r.allOpenStacks), byName).
			Watches(&admissionv1.ValidatingAdmissionPolicyBinding{}, handler.EnqueueRequestsFromMapFunc(r.allOpenStacks), byName)
	} else {
		ctrl.Log.Info("admissionregistration.k8s.io/v1 ValidatingAdmissionPolicy is not served, not watching the CR creation policy")
	}
	return b.Complete(r)
}

// policyAPIServed tells if the cluster serves the v1 ValidatingAdmissionPolicy(Binding) kinds
func policyAPIServed(m meta.RESTMapper) bool {
	for _, kind := range []string{"ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding"} {
		_, err := m.RESTMapping(schema.GroupKind{Group: admissionv1.GroupName, Kind: kind}, "v1")
		if err != nil {
			return !meta.IsNoMatchError(err) // other errors: keep the watch, fail loud at start
		}
	}
	return true
}

// cleanupRabbitMQClusterOperator removes the old rabbitmq-cluster-operator
// resources that are no longer needed since RabbitMQ is now managed inline
// by the infra-operator.
func (r *OpenStackReconciler) cleanupRabbitMQClusterOperator(ctx context.Context, instance *operatorv1beta1.OpenStack) error {
	Log := r.GetLogger(ctx)

	// Check if any RabbitmqCluster instances still exist in our namespace
	// before removing anything. The operator must remain running while
	// instances are being migrated by the infra-operator.
	rabbitmqClusterList := &uns.UnstructuredList{}
	rabbitmqClusterList.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "rabbitmq.com",
		Version: "v1beta1",
		Kind:    "RabbitmqClusterList",
	})
	if err := r.List(ctx, rabbitmqClusterList, client.InNamespace(instance.Namespace)); err != nil {
		if apierrors.IsNotFound(err) || strings.Contains(err.Error(), "no matches for kind") {
			// CRD already gone — nothing left to clean up
			return nil
		}
		Log.Info("Could not list RabbitmqCluster resources, skipping cleanup", "error", err.Error())
		return nil
	}
	if len(rabbitmqClusterList.Items) > 0 {
		Log.Info("RabbitmqCluster instances still exist, skipping rabbitmq-cluster-operator cleanup", "count", len(rabbitmqClusterList.Items))
		return nil
	}

	// No RabbitmqCluster instances remain in our namespace — safe to remove
	// the operator deployment and namespaced resources.

	// Namespaced resources (scoped to the OpenStack CR namespace only)
	namespacedResources := []struct {
		gvk  schema.GroupVersionKind
		name string
	}{
		{schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}, "rabbitmq-cluster-operator-manager"},
		{schema.GroupVersionKind{Group: "", Version: "v1", Kind: "ServiceAccount"}, "rabbitmq-cluster-operator-controller-manager"},
		{schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Service"}, "rabbitmq-cluster-operator-controller-manager-metrics-service"},
		{schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "Role"}, "rabbitmq-cluster-operator-leader-election-role"},
		{schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "RoleBinding"}, "rabbitmq-cluster-operator-leader-election-rolebinding"},
		{schema.GroupVersionKind{Group: "cert-manager.io", Version: "v1", Kind: "Issuer"}, "rabbitmq-cluster-operator-selfsigned-issuer"},
	}

	for _, res := range namespacedResources {
		obj := &uns.Unstructured{}
		obj.SetGroupVersionKind(res.gvk)
		obj.SetName(res.name)
		obj.SetNamespace(instance.Namespace)
		if err := r.Delete(ctx, obj); err != nil {
			if !apierrors.IsNotFound(err) {
				return fmt.Errorf("failed to delete %s %s: %w", res.gvk.Kind, res.name, err)
			}
		} else {
			Log.Info("Deleted rabbitmq-cluster-operator resource", "kind", res.gvk.Kind, "name", res.name)
		}
	}

	// Cluster-scoped RBAC (ClusterRoles, ClusterRoleBindings) is left in
	// place intentionally. Without a running operator and ServiceAccount
	// they are inert, and deleting them could break a user-installed
	// rabbitmq-cluster-operator in another namespace that shares the same
	// resource names.

	// Delete the CRD only if no RabbitmqCluster instances remain cluster-wide.
	// This protects user-managed instances in other namespaces.
	allInstances := &uns.UnstructuredList{}
	allInstances.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "rabbitmq.com",
		Version: "v1beta1",
		Kind:    "RabbitmqClusterList",
	})
	if err := r.List(ctx, allInstances); err != nil {
		if apierrors.IsNotFound(err) || strings.Contains(err.Error(), "no matches for kind") {
			// CRD already gone
			return nil
		}
		Log.Info("Could not list RabbitmqCluster instances cluster-wide, skipping CRD deletion", "error", err.Error())
		return nil
	}
	if len(allInstances.Items) > 0 {
		Log.Info("RabbitmqCluster instances exist in other namespaces, skipping CRD deletion", "count", len(allInstances.Items))
		return nil
	}

	crd := &uns.Unstructured{}
	crd.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "apiextensions.k8s.io",
		Version: "v1",
		Kind:    "CustomResourceDefinition",
	})
	crd.SetName("rabbitmqclusters.rabbitmq.com")
	if err := r.Delete(ctx, crd); err != nil {
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("failed to delete rabbitmqclusters.rabbitmq.com CRD: %w", err)
		}
	} else {
		Log.Info("Deleted rabbitmqclusters.rabbitmq.com CRD")
	}

	return nil
}

// cleanupPlacementOperator removes the old placement-operator
// resources that are no longer needed since Placement is now managed
// by the nova-operator.
func (r *OpenStackReconciler) cleanupPlacementOperator(ctx context.Context, instance *operatorv1beta1.OpenStack) error {
	Log := r.GetLogger(ctx)

	// Namespaced resources (scoped to the OpenStack CR namespace only)
	namespacedResources := []struct {
		gvk  schema.GroupVersionKind
		name string
	}{
		{schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}, "placement-operator-controller-manager"},
		{schema.GroupVersionKind{Group: "", Version: "v1", Kind: "ServiceAccount"}, "placement-operator-controller-manager"},
		{schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Service"}, "placement-operator-controller-manager-metrics-service"},
		{schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "Role"}, "placement-operator-leader-election-role"},
		{schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "RoleBinding"}, "placement-operator-leader-election-rolebinding"},
		{schema.GroupVersionKind{Group: "cert-manager.io", Version: "v1", Kind: "Issuer"}, "placement-operator-selfsigned-issuer"},
		{schema.GroupVersionKind{Group: "cert-manager.io", Version: "v1", Kind: "Certificate"}, "placement-operator-metrics-certs"},
	}

	for _, res := range namespacedResources {
		obj := &uns.Unstructured{}
		obj.SetGroupVersionKind(res.gvk)
		obj.SetName(res.name)
		obj.SetNamespace(instance.Namespace)
		if err := r.Delete(ctx, obj); err != nil {
			if !apierrors.IsNotFound(err) {
				return fmt.Errorf("failed to delete %s %s: %w", res.gvk.Kind, res.name, err)
			}
		} else {
			Log.Info("Deleted placement-operator resource", "kind", res.gvk.Kind, "name", res.name)
		}
	}

	// Cluster-scoped RBAC (ClusterRoles, ClusterRoleBindings) is left in
	// place intentionally. Without a running operator and ServiceAccount
	// they are inert, and deleting them could break a user-installed
	// placement-operator in another namespace that shares the same
	// resource names.

	// PlacementAPI CRD is NOT deleted because it is now owned and managed
	// by the nova-operator. PlacementAPI instances are expected to continue
	// existing under nova-operator management.

	return nil
}
