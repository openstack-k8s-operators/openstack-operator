/*
Copyright 2022.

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

// Package core contains the OpenStackControlPlane controller implementation
package core

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	certmgrv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	configv1 "github.com/openshift/api/config/v1"
	routev1 "github.com/openshift/api/route/v1"
	barbicanv1 "github.com/openstack-k8s-operators/barbican-operator/api/v1beta1"
	cinderv1 "github.com/openstack-k8s-operators/cinder-operator/api/v1beta1"
	glancev1 "github.com/openstack-k8s-operators/glance-operator/api/v1beta1"
	heatv1 "github.com/openstack-k8s-operators/heat-operator/api/v1beta1"
	horizonv1 "github.com/openstack-k8s-operators/horizon-operator/api/v1beta1"
	memcachedv1 "github.com/openstack-k8s-operators/infra-operator/apis/memcached/v1beta1"
	networkv1 "github.com/openstack-k8s-operators/infra-operator/apis/network/v1beta1"
	redisv1 "github.com/openstack-k8s-operators/infra-operator/apis/redis/v1beta1"
	ironicv1 "github.com/openstack-k8s-operators/ironic-operator/api/v1beta1"
	keystonev1 "github.com/openstack-k8s-operators/keystone-operator/api/v1beta1"
	"github.com/openstack-k8s-operators/lib-common/modules/common/annotations"
	"github.com/openstack-k8s-operators/lib-common/modules/common/backup"
	condition "github.com/openstack-k8s-operators/lib-common/modules/common/condition"
	common_helper "github.com/openstack-k8s-operators/lib-common/modules/common/helper"
	"github.com/openstack-k8s-operators/lib-common/modules/common/tls"
	"github.com/openstack-k8s-operators/lib-common/modules/common/util"
	"github.com/openstack-k8s-operators/lib-common/modules/common/webhook"
	cyborgv1 "github.com/openstack-k8s-operators/nova-operator/api/cyborg/v1beta1"
	corev1 "k8s.io/api/core/v1"

	designatev1 "github.com/openstack-k8s-operators/designate-operator/api/v1beta1"
	topologyv1 "github.com/openstack-k8s-operators/infra-operator/apis/topology/v1beta1"
	manilav1 "github.com/openstack-k8s-operators/manila-operator/api/v1beta1"
	mariadbv1 "github.com/openstack-k8s-operators/mariadb-operator/api/v1beta1"
	neutronv1 "github.com/openstack-k8s-operators/neutron-operator/api/v1beta1"
	novav1 "github.com/openstack-k8s-operators/nova-operator/api/nova/v1beta1"
	octaviav1 "github.com/openstack-k8s-operators/octavia-operator/api/v1beta1"
	clientv1 "github.com/openstack-k8s-operators/openstack-operator/api/client/v1beta1"
	corev1beta1 "github.com/openstack-k8s-operators/openstack-operator/api/core/v1beta1"

	"github.com/openstack-k8s-operators/openstack-operator/internal/openstack"

	rabbitmqv1 "github.com/openstack-k8s-operators/infra-operator/apis/rabbitmq/v1beta1"
	placementv1 "github.com/openstack-k8s-operators/nova-operator/api/placement/v1beta1"
	ovnv1 "github.com/openstack-k8s-operators/ovn-operator/api/v1beta1"
	swiftv1 "github.com/openstack-k8s-operators/swift-operator/api/v1beta1"
	telemetryv1 "github.com/openstack-k8s-operators/telemetry-operator/api/v1beta1"
	watcherv1 "github.com/openstack-k8s-operators/watcher-operator/api/v1beta1"

	"github.com/go-logr/logr"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// OpenStackControlPlaneReconciler reconciles a OpenStackControlPlane object
type OpenStackControlPlaneReconciler struct {
	client.Client
	Scheme  *runtime.Scheme
	Kclient kubernetes.Interface
}

// GetLogger returns a logger object with a prefix of "controller.name" and additional controller context fields
func (r *OpenStackControlPlaneReconciler) GetLogger(ctx context.Context) logr.Logger {
	return log.FromContext(ctx).WithName("Controllers").WithName("OpenStackControlPlane")
}

// +kubebuilder:rbac:groups=core.openstack.org,resources=openstackcontrolplanes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=core.openstack.org,resources=openstackcontrolplanes/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=core.openstack.org,resources=openstackcontrolplanes/finalizers,verbs=update;patch
// +kubebuilder:rbac:groups=core.openstack.org,resources=openstackversions,verbs=get;list;create
// +kubebuilder:rbac:groups=backup.openstack.org,resources=openstackbackupconfigs,verbs=get;list;create;update;patch
// +kubebuilder:rbac:groups=ironic.openstack.org,resources=ironics,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=client.openstack.org,resources=openstackclients,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=horizon.openstack.org,resources=horizons,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=keystone.openstack.org,resources=keystoneapis,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=keystone.openstack.org,resources=keystoneapplicationcredentials,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=keystone.openstack.org,resources=keystoneapplicationcredentials/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=placement.openstack.org,resources=placementapis,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=glance.openstack.org,resources=glances,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=heat.openstack.org,resources=heats,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=cinder.openstack.org,resources=cinders,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=manila.openstack.org,resources=manilas,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=nova.openstack.org,resources=nova,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=mariadb.openstack.org,resources=galeras,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=memcached.openstack.org,resources=memcacheds,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=neutron.openstack.org,resources=neutronapis,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=ovn.openstack.org,resources=ovndbclusters,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=ovn.openstack.org,resources=ovnnorthds,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=ovn.openstack.org,resources=ovncontrollers,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=rabbitmq.com,resources=rabbitmqclusters,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=rabbitmq.openstack.org,resources=rabbitmqs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=network.openstack.org,resources=dnsmasqs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=telemetry.openstack.org,resources=telemetries,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=swift.openstack.org,resources=swifts,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=octavia.openstack.org,resources=octavias,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=barbican.openstack.org,resources=barbicans,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=designate.openstack.org,resources=designates,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=redis.openstack.org,resources=redises,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=route.openshift.io,resources=routes,verbs=get;list;watch;create;update;patch;delete;
// +kubebuilder:rbac:groups=route.openshift.io,resources=routes/custom-host,verbs=create;update;patch
// +kubebuilder:rbac:groups=core,resources=services,verbs=get;list;watch
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;list;watch;create;update;patch;delete;
// +kubebuilder:rbac:groups=core,resources=configmaps,verbs=get;list;watch;create;update;patch;delete;
// +kubebuilder:rbac:groups=cert-manager.io,resources=issuers,verbs=get;list;watch;create;update;patch;delete;
// +kubebuilder:rbac:groups=cert-manager.io,resources=certificates,verbs=get;list;watch;create;update;patch;delete;
// +kubebuilder:rbac:groups=config.openshift.io,resources=networks,verbs=get;list;watch;
// +kubebuilder:rbac:groups=config.openshift.io,resources=apiservers,verbs=get;list;watch;
// +kubebuilder:rbac:groups=topology.openstack.org,resources=topologies,verbs=get;list;watch;update
// +kubebuilder:rbac:groups=watcher.openstack.org,resources=watchers,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=cyborg.openstack.org,resources=cyborgs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=operator.openstack.org,resources=trusted-requesters,verbs=create

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.12.1/pkg/reconcile
func (r *OpenStackControlPlaneReconciler) Reconcile(ctx context.Context, req ctrl.Request) (result ctrl.Result, _err error) {
	Log := r.GetLogger(ctx)
	// Fetch the OpenStackControlPlane instance
	instance := &corev1beta1.OpenStackControlPlane{}
	err := r.Get(ctx, req.NamespacedName, instance)
	if err != nil {
		if k8s_errors.IsNotFound(err) {
			// Request object not found, could have been deleted after reconcile request.
			// Owned objects are automatically garbage collected.
			// For additional cleanup logic use finalizers. Return and don't requeue.
			Log.Info("OpenStackControlPlane instance is not found, probably deleted. Nothing to do.")
			return ctrl.Result{}, nil
		}
		// Error reading the object - requeue the request.
		return ctrl.Result{}, err
	}

	helper, err := common_helper.NewHelper(
		instance,
		r.Client,
		r.Kclient,
		r.Scheme,
		Log,
	)
	if err != nil {
		// helper might be nil, so can't use util.LogErrorForObject since it requires helper as first arg
		Log.Error(err, "unable to acquire helper for OpenStackControlPlane")
		return ctrl.Result{}, err
	}
	//
	// initialize Conditions
	//
	isNewInstance := instance.Status.Conditions == nil
	if isNewInstance {
		instance.Status.Conditions = condition.Conditions{}
	}

	// Save a copy of the conditions so that we can restore the LastTransitionTime
	// when a condition's state doesn't change.
	savedConditions := instance.Status.Conditions.DeepCopy()

	// Always patch the instance status when exiting this function so we can persist any changes.
	defer func() {
		// Don't update the status, if reconciler Panics
		if r := recover(); r != nil {
			Log.Info(fmt.Sprintf("panic during reconcile %v\n", r))
			panic(r)
		}
		//Log all the conditions

		// update the Ready condition based on the sub conditions
		if instance.Status.Conditions.AllSubConditionIsTrue() {
			instance.Status.Conditions.MarkTrue(
				condition.ReadyCondition, condition.ReadyMessage)
		} else {
			// something is not ready so reset the Ready condition
			instance.Status.Conditions.MarkUnknown(
				condition.ReadyCondition, condition.InitReason, condition.ReadyInitMessage)

			// In infrastructure-only mode with infrastructure ready, set Ready to False with pause message
			// This prevents service conditions (which are still Unknown/Init) from being mirrored to Ready
			if stage, ok := instance.Annotations[corev1beta1.DeploymentStageAnnotation]; ok &&
				stage == corev1beta1.DeploymentStageInfrastructureOnly &&
				instance.Status.Conditions.IsTrue(corev1beta1.OpenStackControlPlaneInfrastructureReadyCondition) {
				// Set Ready to False with the infrastructure pause message
				instance.Status.Conditions.Set(condition.FalseCondition(
					condition.ReadyCondition,
					condition.RequestedReason,
					condition.SeverityInfo,
					corev1beta1.OpenStackControlPlaneInfrastructureReadyPausedMessage))
			} else {
				// Normal mode or infrastructure not ready yet: use default mirror behavior
				instance.Status.Conditions.Set(
					instance.Status.Conditions.Mirror(condition.ReadyCondition))
			}
		}

		condition.RestoreLastTransitionTimes(&instance.Status.Conditions, savedConditions)

		err := helper.PatchInstance(ctx, instance)
		if err != nil {
			_err = err
			return
		}
	}()

	instance.InitConditions()
	instance.Status.ObservedGeneration = instance.Generation

	// If we're not deleting this and the service object doesn't have our finalizer, add it.
	//
	// This must stay the only metadata write that is followed by more spec mutation, and
	// it returns before any is made. The reconcilers mutate instance.Spec in memory (issued
	// cert secret names, overrides, CA bundle names), and the deferred PatchInstance builds
	// its MergeFrom patch on the main resource whenever the metadata changed - that patch
	// would then persist those spec changes. The persisted spec is the user input the
	// reconcilers snapshot as the bring-your-own cert signal and the secret field indexes read;
	// persisted operator-issued names would be mistaken for BYO secrets (see resolveServiceCert).
	// The finalizer removal in reconcileDelete is safe for the same reason: no spec mutation
	// has happened on that path. Do not add annotation/label/finalizer writes after the spec
	// mutations without going through a separate patch.
	if instance.DeletionTimestamp.IsZero() && controllerutil.AddFinalizer(instance, helper.GetFinalizer()) || isNewInstance {
		return ctrl.Result{}, nil
	}

	Log.Info("Looking up the current OpenStackVersion")
	ctrlResult, version, err := openstack.ReconcileVersion(ctx, instance, helper)
	if err != nil {
		instance.Status.Conditions.Set(condition.FalseCondition(
			corev1beta1.OpenStackControlPlaneOpenStackVersionInitializationReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			corev1beta1.OpenStackControlPlaneOpenStackVersionInitializationReadyErrorMessage,
			err.Error()))
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		// It appears that openstack.ReconcileVersion never returns a non-empty ctrlResult,
		// but we'll put this condition update here just in case it ever changes
		instance.Status.Conditions.Set(condition.FalseCondition(
			corev1beta1.OpenStackControlPlaneOpenStackVersionInitializationReadyCondition,
			condition.RequestedReason,
			condition.SeverityInfo,
			corev1beta1.OpenStackControlPlaneOpenStackVersionInitializationReadyRunningMessage))
		return ctrlResult, nil
	}

	versionHelper, err := common_helper.NewHelper(
		version,
		r.Client,
		r.Kclient,
		r.Scheme,
		Log,
	)
	if err != nil {
		Log.Error(err, "unable to create version helper")
		instance.Status.Conditions.Set(condition.FalseCondition(
			corev1beta1.OpenStackControlPlaneOpenStackVersionInitializationReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			corev1beta1.OpenStackControlPlaneOpenStackVersionInitializationReadyErrorMessage,
			err.Error()))
		return ctrl.Result{}, err
	}

	// Handle version delete
	if !instance.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, instance, version, helper, versionHelper)
	}

	// wait until the version is initialized so we have images on the version.Status
	if !version.Status.Conditions.IsTrue(corev1beta1.OpenStackVersionInitialized) {
		instance.Status.Conditions.Set(condition.FalseCondition(
			corev1beta1.OpenStackControlPlaneOpenStackVersionInitializationReadyCondition,
			condition.RequestedReason,
			condition.SeverityInfo,
			corev1beta1.OpenStackControlPlaneOpenStackVersionInitializationReadyRunningMessage))
		return ctrlResult, nil
	}

	instance.Status.Conditions.MarkTrue(corev1beta1.OpenStackControlPlaneOpenStackVersionInitializationReadyCondition, corev1beta1.OpenStackControlPlaneOpenStackVersionInitializationReadyMessage)

	// Automatically create OpenStackBackupConfig CR for this controlplane
	_, _, err = openstack.ReconcileBackupConfig(ctx, instance, helper)
	if err != nil {
		instance.Status.Conditions.Set(condition.FalseCondition(
			corev1beta1.OpenStackControlPlaneBackupConfigReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			corev1beta1.OpenStackControlPlaneBackupConfigReadyErrorMessage,
			err.Error()))
		return ctrl.Result{}, err
	}
	instance.Status.Conditions.MarkTrue(corev1beta1.OpenStackControlPlaneBackupConfigReadyCondition, corev1beta1.OpenStackControlPlaneBackupConfigReadyMessage)

	if instance.Status.DeployedVersion == nil || version.Spec.TargetVersion == *instance.Status.DeployedVersion { //revive:disable:indent-error-flow
		// green field deployment or no minor update in progress
		ctrlResult, err := r.reconcileNormal(ctx, instance, version, helper)
		if err != nil {
			Log.Info("Error reconciling normal", "error", err)
			return ctrl.Result{}, err
		} else if (ctrlResult != ctrl.Result{}) {
			Log.Info("Reconciling normal")
			return ctrlResult, nil
		}
		// this will allow reconcileNormal to proceed in subsequent reconciles
		instance.Status.DeployedVersion = &version.Spec.TargetVersion
		return ctrl.Result{}, nil
	}

	// OVN control-plane stage (respect update-target-stage on OpenStackVersion)
	// Once the OVN controlplane phase is complete, skip reconcileOVNControllers to prevent
	// transient OVN readiness changes from flapping OVNReadyCondition during
	// later phases. We still need to mark OVNReadyCondition True because
	// InitConditions() resets all conditions to Unknown on each reconcile.
	if corev1beta1.MinorUpdateStageAllowedForReconcile(version.Annotations, corev1beta1.MinorUpdateStageOVNControlplane) &&
		!version.Status.Conditions.IsTrue(corev1beta1.OpenStackVersionMinorUpdateOVNControlplane) {
		Log.Info("Minor update OVN on the ControlPlane")
		ctrlResult, err = r.reconcileOVNControllers(ctx, instance, version, helper)
		if err != nil {
			return ctrl.Result{}, err
		} else if (ctrlResult != ctrl.Result{}) {
			return ctrlResult, nil
		}
		instance.Status.DeployedOVNVersion = &version.Spec.TargetVersion
		// Wait for the OpenStackVersion controller to acknowledge OVN controlplane update
		return ctrlResult, nil
	}
	if !version.Status.Conditions.IsTrue(corev1beta1.OpenStackVersionMinorUpdateOVNControlplane) {
		return ctrl.Result{}, nil
	}
	instance.Status.Conditions.MarkTrue(corev1beta1.OpenStackControlPlaneOVNReadyCondition, corev1beta1.OpenStackControlPlaneOVNReadyMessage)

	if !version.Status.Conditions.IsTrue(corev1beta1.OpenStackVersionMinorUpdateOVNDataplane) {
		return ctrl.Result{}, nil
	}
	// only if OVN dataplane is updated
	Log.Info("Minor update OVN dataplane completed.")
	// RabbitMQ
	if corev1beta1.MinorUpdateStageAllowedForReconcile(version.Annotations, corev1beta1.MinorUpdateStageRabbitMQ) {
		ctrlResult, err = openstack.ReconcileRabbitMQs(ctx, instance, version, helper)
		if err != nil {
			return ctrl.Result{}, err
		} else if (ctrlResult != ctrl.Result{}) {
			return ctrlResult, nil
		}
		if !version.Status.Conditions.IsTrue(corev1beta1.OpenStackVersionMinorUpdateRabbitMQ) {
			Log.Info("Returning for RabbitMQ minor update reconcile")
			return ctrl.Result{}, nil
		}
	}
	// Galara
	if corev1beta1.MinorUpdateStageAllowedForReconcile(version.Annotations, corev1beta1.MinorUpdateStageMariaDB) {
		ctrlResult, err = openstack.ReconcileGaleras(ctx, instance, version, helper)
		if err != nil {
			return ctrl.Result{}, err
		} else if (ctrlResult != ctrl.Result{}) {
			return ctrlResult, nil
		}
		if !version.Status.Conditions.IsTrue(corev1beta1.OpenStackVersionMinorUpdateMariaDB) {
			Log.Info("Returning for Galara minor update reconcile")
			return ctrl.Result{}, nil
		}
	}
	// Memcached
	if corev1beta1.MinorUpdateStageAllowedForReconcile(version.Annotations, corev1beta1.MinorUpdateStageMemcached) {
		ctrlResult, err = openstack.ReconcileMemcacheds(ctx, instance, version, helper)
		if err != nil {
			return ctrl.Result{}, err
		} else if (ctrlResult != ctrl.Result{}) {
			return ctrlResult, nil
		}
		if !version.Status.Conditions.IsTrue(corev1beta1.OpenStackVersionMinorUpdateMemcached) {
			Log.Info("Returning for Memcached minor update reconcile")
			return ctrl.Result{}, nil
		}
	}
	// Keystone API
	if corev1beta1.MinorUpdateStageAllowedForReconcile(version.Annotations, corev1beta1.MinorUpdateStageKeystone) {
		ctrlResult, err = openstack.ReconcileKeystoneAPI(ctx, instance, version, helper)
		if err != nil {
			return ctrl.Result{}, err
		} else if (ctrlResult != ctrl.Result{}) {
			return ctrlResult, nil
		}
		if !version.Status.Conditions.IsTrue(corev1beta1.OpenStackVersionMinorUpdateKeystone) {
			Log.Info("Returning for KeystoneAPI minor update reconcile")
			return ctrl.Result{}, nil
		}
	}
	// the rest of the controlplane
	if corev1beta1.MinorUpdateStageAllowedForReconcile(version.Annotations, corev1beta1.MinorUpdateStageControlplane) {
		ctrlResult, err = r.reconcileNormal(ctx, instance, version, helper)
		if err != nil {
			return ctrl.Result{}, err
		} else if (ctrlResult != ctrl.Result{}) {
			return ctrlResult, nil
		} else {
			// this will allow reconcileNormal to proceed in subsequent reconciles
			instance.Status.DeployedVersion = &version.Spec.TargetVersion
			if !version.Status.Conditions.IsTrue(corev1beta1.OpenStackVersionMinorUpdateControlplane) {
				Log.Info("Returning for ControlPlane minor update reconcile")
				return ctrl.Result{}, nil
			}
		}
	}
	return ctrl.Result{}, nil
}

func (r *OpenStackControlPlaneReconciler) reconcileOVNControllers(ctx context.Context, instance *corev1beta1.OpenStackControlPlane, version *corev1beta1.OpenStackVersion, helper *common_helper.Helper) (ctrl.Result, error) {
	var ovnMetricsCertName string
	if instance.Spec.Ovn.Enabled && instance.Spec.TLS.PodLevel.Enabled {
		var err error
		ovnMetricsCertName, err = openstack.EnsureOVNMetricsCert(ctx, instance, helper)
		if err != nil {
			return ctrl.Result{}, err
		}
	}
	OVNControllerReady, OVNControllerConditions, err := openstack.ReconcileOVNController(ctx, instance, version, helper, ovnMetricsCertName)
	if err != nil {
		return ctrl.Result{}, err
	} else if !OVNControllerReady {
		if len(OVNControllerConditions) > 0 {
			openstack.MirrorSubResourceCondition(OVNControllerConditions, corev1beta1.OpenStackControlPlaneOVNReadyCondition, instance, "OVN")
		} else {
			instance.Status.Conditions.Set(condition.FalseCondition(
				corev1beta1.OpenStackControlPlaneOVNReadyCondition,
				condition.RequestedReason,
				condition.SeverityInfo,
				corev1beta1.OpenStackControlPlaneOVNReadyRunningMessage))
		}
	} else {
		instance.Status.Conditions.MarkTrue(corev1beta1.OpenStackControlPlaneOVNReadyCondition, corev1beta1.OpenStackControlPlaneOVNReadyMessage)
	}
	return ctrl.Result{}, nil
}

// isInfrastructureReady checks if all enabled infrastructure components are ready
// Returns true if ready, and a list of components that are not ready (empty if all ready)
func isInfrastructureReady(instance *corev1beta1.OpenStackControlPlane) (bool, []string) {
	notReady := []string{}

	// CAs are always deployed (no enabled flag)
	if !instance.Status.Conditions.IsTrue(corev1beta1.OpenStackControlPlaneCAReadyCondition) {
		notReady = append(notReady, "CAs")
	}

	// Only check each infrastructure component if it's enabled
	if instance.Spec.DNS.Enabled && !instance.Status.Conditions.IsTrue(corev1beta1.OpenStackControlPlaneDNSReadyCondition) {
		notReady = append(notReady, "DNS")
	}
	if instance.Spec.Rabbitmq.Enabled && !instance.Status.Conditions.IsTrue(corev1beta1.OpenStackControlPlaneRabbitMQReadyCondition) {
		notReady = append(notReady, "RabbitMQs")
	}
	if instance.Spec.Galera.Enabled && !instance.Status.Conditions.IsTrue(corev1beta1.OpenStackControlPlaneMariaDBReadyCondition) {
		notReady = append(notReady, "Galeras")
	}
	if instance.Spec.Memcached.Enabled && !instance.Status.Conditions.IsTrue(corev1beta1.OpenStackControlPlaneMemcachedReadyCondition) {
		notReady = append(notReady, "Memcached")
	}
	if instance.Spec.Ovn.Enabled && !instance.Status.Conditions.IsTrue(corev1beta1.OpenStackControlPlaneOVNReadyCondition) {
		notReady = append(notReady, "OVN")
	}

	return len(notReady) == 0, notReady
}

func (r *OpenStackControlPlaneReconciler) reconcileNormal(ctx context.Context, instance *corev1beta1.OpenStackControlPlane, version *corev1beta1.OpenStackVersion, helper *common_helper.Helper) (ctrl.Result, error) {
	if instance.Spec.TopologyRef != nil {
		if err := r.checkTopologyRef(ctx, helper,
			instance.Spec.TopologyRef, instance.Namespace); err != nil {
			instance.Status.Conditions.Set(condition.FalseCondition(
				condition.TopologyReadyCondition,
				condition.ErrorReason,
				condition.SeverityWarning,
				condition.TopologyReadyErrorMessage,
				err.Error()))
			return ctrl.Result{}, fmt.Errorf("waiting for Topology requirements: %w", err)
		}
		// TopologyRef != nil and exists and we're able to get it
		instance.Status.Conditions.MarkTrue(condition.TopologyReadyCondition, condition.TopologyReadyMessage)
	}

	// Check for deployment-stage annotation
	deploymentStage := instance.Annotations[corev1beta1.DeploymentStageAnnotation]
	infrastructureOnly := deploymentStage == corev1beta1.DeploymentStageInfrastructureOnly

	// Trigger webhook migration for deprecated messaging bus fields
	needsMigration := false
	if instance.Spec.NotificationsBusInstance != nil && *instance.Spec.NotificationsBusInstance != "" {
		if instance.Spec.NotificationsBus == nil || instance.Spec.NotificationsBus.Cluster == "" {
			needsMigration = true
		}
	}

	// Check service-level rabbitMqClusterName migrations
	if !needsMigration {
		needsMigration = r.needsServiceLevelMigration(instance)
	}

	if needsMigration {
		ctrlResult, err := webhook.EnsureWebhookTrigger(
			ctx,
			instance,
			annotations.ReconcileTriggerAnnotation,
			"messaging bus migration",
			helper.GetLogger(),
			5*time.Minute,
		)
		if err != nil {
			return ctrl.Result{}, err
		}
		if (ctrlResult != ctrl.Result{}) {
			return ctrlResult, nil
		}
	}

	// Reconcile infrastructure components (always run)
	ctrlResult, err := openstack.ReconcileCAs(ctx, instance, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileTLSProfile(ctx, instance, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileDNSMasqs(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileRabbitMQs(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileGaleras(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileMemcacheds(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	// OVN databases are part of infrastructure
	ctrlResult, err = openstack.ReconcileOVN(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	// Update InfrastructureReady condition based on infrastructure component readiness
	// This is useful for observability regardless of staged deployment mode
	infrastructureReady, notReadyComponents := isInfrastructureReady(instance)

	if infrastructureReady {
		// Set different messages based on whether deployment is paused
		if infrastructureOnly {
			// Infrastructure-only mode: indicate deployment is paused
			instance.Status.Conditions.MarkTrue(
				corev1beta1.OpenStackControlPlaneInfrastructureReadyCondition,
				corev1beta1.OpenStackControlPlaneInfrastructureReadyPausedMessage)
			r.GetLogger(ctx).Info("Infrastructure components ready - deployment paused at infrastructure-only stage")
		} else {
			// Normal mode: infrastructure is ready
			instance.Status.Conditions.MarkTrue(
				corev1beta1.OpenStackControlPlaneInfrastructureReadyCondition,
				corev1beta1.OpenStackControlPlaneInfrastructureReadyMessage)
		}
	} else {
		// Build a descriptive message showing which components are not ready
		if len(notReadyComponents) > 0 {
			instance.Status.Conditions.Set(condition.FalseCondition(
				corev1beta1.OpenStackControlPlaneInfrastructureReadyCondition,
				condition.RequestedReason,
				condition.SeverityInfo,
				corev1beta1.OpenStackControlPlaneInfrastructureReadyWaitingMessage,
				strings.Join(notReadyComponents, ", ")))
		} else {
			instance.Status.Conditions.Set(condition.FalseCondition(
				corev1beta1.OpenStackControlPlaneInfrastructureReadyCondition,
				condition.RequestedReason,
				condition.SeverityInfo,
				corev1beta1.OpenStackControlPlaneInfrastructureReadyRunningMessage))
		}
	}

	// Check if we're in infrastructure-only mode and should pause deployment
	if infrastructureOnly {
		// Stop here - do not reconcile OpenStack services
		return ctrl.Result{}, nil
	}

	// Continue with OpenStack service reconciliation
	ctrlResult, err = openstack.ReconcileKeystoneAPI(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcilePlacementAPI(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileGlance(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileCinder(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	// OVN already reconciled in infrastructure section above

	ctrlResult, err = openstack.ReconcileNeutron(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileNova(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileHeat(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileIronic(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileOpenStackClient(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileManila(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileHorizon(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileTelemetry(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileBarbican(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileRedis(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileOctavia(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileDesignate(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileSwift(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileTest(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileInstanceHa(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileWatcher(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, err = openstack.ReconcileCyborg(ctx, instance, version, helper)
	if err != nil {
		return ctrl.Result{}, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	ctrlResult, errs := openstack.DeleteCertsAndRoutes(ctx, instance, helper)
	if errs != nil {
		instance.Status.Conditions.Set(condition.FalseCondition(
			corev1beta1.OpenStackControlPlaneCertCleanupReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			corev1beta1.OpenStackControlPlaneCertCleanupReadyErrorMessage,
			errs))
		return ctrlResult, errs
	}

	instance.Status.Conditions.Remove(corev1beta1.OpenStackControlPlaneCertCleanupReadyCondition)

	return ctrl.Result{}, nil
}

func (r *OpenStackControlPlaneReconciler) reconcileDelete(ctx context.Context, instance *corev1beta1.OpenStackControlPlane, version *corev1beta1.OpenStackVersion, helper *common_helper.Helper, versionHelper *common_helper.Helper) (ctrl.Result, error) {
	helper.GetLogger().Info("reconcile delete")
	if controllerutil.RemoveFinalizer(version, versionHelper.GetFinalizer()) {
		err := versionHelper.PatchInstance(ctx, version)
		if err != nil {
			return ctrl.Result{}, err
		}
	}
	helper.GetLogger().Info(fmt.Sprintf("finalizer removed '%s' successfully", versionHelper.GetFinalizer()))

	// remove instance finalizer
	controllerutil.RemoveFinalizer(instance, helper.GetFinalizer())
	helper.GetLogger().Info(fmt.Sprintf("finalizer removed '%s' successfully", helper.GetFinalizer()))

	return ctrl.Result{}, nil
}

// fields to index to reconcile when change
const (
	passwordSecretField               = ".spec.secret"
	tlsCABundleSecretNameField        = ".spec.tls.caBundleSecretName"
	tlsIngressCACustomIssuer          = ".spec.tls.ingress.ca.customIssuer"
	tlsPodLevelInternalCACustomIssuer = ".spec.tls.podLevel.internal.ca.customIssuer"
	tlsPodLevelOvnCACustomIssuer      = ".spec.tls.podLevel.ovn.ca.customIssuer"
	apiOverrideTLSSecretField         = ".spec.apiOverride.tls.secretName"
	tlsServiceSecretField             = ".spec.template.tls.serviceSecretName"
)

// fieldIndexers maps each indexed field to the func extracting its value(s)
// from the OpenStackControlPlane. The fields are used to reconcile when a
// referenced secret/issuer changes, see findObjectsForSrc.
var fieldIndexers = map[string]client.IndexerFunc{
	passwordSecretField: func(rawObj client.Object) []string {
		cr := rawObj.(*corev1beta1.OpenStackControlPlane)
		if cr.Spec.Secret == "" {
			return nil
		}
		return []string{cr.Spec.Secret}
	},
	tlsCABundleSecretNameField: func(rawObj client.Object) []string {
		cr := rawObj.(*corev1beta1.OpenStackControlPlane)
		if cr.Spec.TLS.CaBundleSecretName == "" {
			return nil
		}
		return []string{cr.Spec.TLS.CaBundleSecretName}
	},
	tlsIngressCACustomIssuer: func(rawObj client.Object) []string {
		cr := rawObj.(*corev1beta1.OpenStackControlPlane)
		if cr.Spec.TLS.Ingress.Ca.CustomIssuer == nil {
			return nil
		}
		return []string{*cr.Spec.TLS.Ingress.Ca.CustomIssuer}
	},
	tlsPodLevelInternalCACustomIssuer: func(rawObj client.Object) []string {
		cr := rawObj.(*corev1beta1.OpenStackControlPlane)
		if cr.Spec.TLS.PodLevel.Internal.Ca.CustomIssuer == nil {
			return nil
		}
		return []string{*cr.Spec.TLS.PodLevel.Internal.Ca.CustomIssuer}
	},
	tlsPodLevelOvnCACustomIssuer: func(rawObj client.Object) []string {
		cr := rawObj.(*corev1beta1.OpenStackControlPlane)
		if cr.Spec.TLS.PodLevel.Ovn.Ca.CustomIssuer == nil {
			return nil
		}
		return []string{*cr.Spec.TLS.PodLevel.Ovn.Ca.CustomIssuer}
	},
	// the custom public endpoint cert secrets of all services
	apiOverrideTLSSecretField: indexAPIOverrideTLSSecret,
	// the bring-your-own pod level service cert secrets of all services
	tlsServiceSecretField: indexTLSServiceSecret,
}

// SetupWithManager sets up the controller with the Manager.
func (r *OpenStackControlPlaneReconciler) SetupWithManager(
	ctx context.Context, mgr ctrl.Manager) error {
	for field, indexer := range fieldIndexers {
		if err := mgr.GetFieldIndexer().IndexField(ctx, &corev1beta1.OpenStackControlPlane{}, field, indexer); err != nil {
			return err
		}
	}

	return ctrl.NewControllerManagedBy(mgr).
		For(&corev1beta1.OpenStackControlPlane{}).
		Owns(&clientv1.OpenStackClient{}).
		Owns(&networkv1.DNSMasq{}).
		Owns(&corev1.Secret{}).
		Owns(&mariadbv1.Galera{}).
		Owns(&memcachedv1.Memcached{}).
		Owns(&keystonev1.KeystoneAPI{}).
		Owns(&keystonev1.KeystoneApplicationCredential{}).
		Owns(&placementv1.PlacementAPI{}).
		Owns(&glancev1.Glance{}).
		Owns(&cinderv1.Cinder{}).
		Owns(&manilav1.Manila{}).
		Owns(&swiftv1.Swift{}).
		Owns(&rabbitmqv1.RabbitMq{}).
		Owns(&ovnv1.OVNDBCluster{}).
		Owns(&ovnv1.OVNNorthd{}).
		Owns(&ovnv1.OVNController{}).
		Owns(&neutronv1.NeutronAPI{}).
		Owns(&novav1.Nova{}).
		Owns(&heatv1.Heat{}).
		Owns(&ironicv1.Ironic{}).
		Owns(&horizonv1.Horizon{}).
		Owns(&telemetryv1.Telemetry{}).
		Owns(&redisv1.Redis{}).
		Owns(&octaviav1.Octavia{}).
		Owns(&designatev1.Designate{}).
		Owns(&routev1.Route{}).
		Owns(&certmgrv1.Issuer{}).
		Owns(&certmgrv1.Certificate{}).
		Owns(&barbicanv1.Barbican{}).
		Owns(&watcherv1.Watcher{}).
		Owns(&cyborgv1.Cyborg{}).
		Owns(&corev1beta1.OpenStackVersion{}).
		Watches(
			&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.findObjectsForSrc),
			builder.WithPredicates(predicate.ResourceVersionChangedPredicate{}),
		).
		Watches(
			&certmgrv1.Issuer{},
			handler.EnqueueRequestsFromMapFunc(r.findObjectsForSrc),
			builder.WithPredicates(predicate.ResourceVersionChangedPredicate{}),
		).
		// Watch cert secrets for backup annotation changes. When a user adds
		// annotation overrides (e.g., backup.openstack.org/restore=true) to a
		// cert secret, the controller reconciles so EnsureCert can read the
		// annotation and update the Certificate CR's SecretTemplate labels,
		// preventing cert-manager from overwriting the user's override.
		Watches(
			&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.findControlPlaneForSrc),
			builder.WithPredicates(backup.AnnotationChangedPredicate(openstack.ServiceCertSelector)),
		).
		// the service operators rename the Service ports and set its type; the
		// endpointURL front port is injected only after that, see EnsureEndpointConfig
		Watches(
			&corev1.Service{},
			handler.EnqueueRequestsFromMapFunc(r.findControlPlaneForSrc),
			builder.WithPredicates(openstack.ServicePortOrTypeChangedPredicate()),
		).
		Watches(
			&configv1.APIServer{},
			handler.EnqueueRequestsFromMapFunc(r.findControlPlaneForSrc),
			builder.WithPredicates(predicate.ResourceVersionChangedPredicate{}),
		).
		// The operator owns the full lifecycle of the TLS profile ConfigMap:
		// if it is deleted or edited out from under it, a reconcile has to
		// put it back. Without this watch, a removed ConfigMap would stay
		// gone until some unrelated event happened to reconcile the
		// control plane again.
		Watches(
			&corev1.ConfigMap{},
			handler.EnqueueRequestsFromMapFunc(r.findControlPlaneForSrc),
			builder.WithPredicates(predicate.NewPredicateFuncs(func(obj client.Object) bool {
				return obj.GetName() == util.TLSProfileConfigMap
			})),
		).
		Complete(r)
}

// indexAPIOverrideTLSSecret is the field index func for apiOverrideTLSSecretField
func indexAPIOverrideTLSSecret(rawObj client.Object) []string {
	return apiOverrideTLSSecretNames(&rawObj.(*corev1beta1.OpenStackControlPlane).Spec)
}

// apiOverrideTLSSecretNames returns the custom cert secret names set via
// apiOverride.tls.secretName (or the service specific override variants) of
// all services.
func apiOverrideTLSSecretNames(spec *corev1beta1.OpenStackControlPlaneSpec) []string {
	overrides := []corev1beta1.Override{
		spec.Keystone.APIOverride,
		spec.Placement.APIOverride,
		spec.Cinder.APIOverride,
		spec.Neutron.APIOverride,
		spec.Nova.APIOverride,
		spec.Heat.APIOverride,
		spec.Heat.CnfAPIOverride,
		spec.Ironic.APIOverride,
		spec.Ironic.InspectorOverride,
		spec.Manila.APIOverride,
		spec.Horizon.APIOverride,
		spec.Telemetry.AetosOverride,
		spec.Telemetry.AodhAPIOverride,
		spec.Telemetry.CloudKittyAPIOverride,
		spec.Telemetry.PrometheusOverride,
		spec.Telemetry.AlertmanagerOverride,
		spec.Swift.ProxyOverride,
		spec.Octavia.APIOverride,
		spec.Designate.APIOverride,
		spec.Barbican.APIOverride,
		spec.Watcher.APIOverride,
		spec.Cyborg.APIOverride,
	}
	overrides = slices.AppendSeq(overrides, maps.Values(spec.Glance.APIOverride))
	for _, c := range spec.Nova.CellOverride {
		overrides = append(overrides, c.NoVNCProxy)
	}

	names := []string{}
	for _, o := range overrides {
		if o.TLS != nil && o.TLS.SecretName != "" {
			names = append(names, o.TLS.SecretName)
		}
	}
	return names
}

// indexTLSServiceSecret is the field index func for tlsServiceSecretField
func indexTLSServiceSecret(rawObj client.Object) []string {
	return tlsServiceSecretNames(&rawObj.(*corev1beta1.OpenStackControlPlane).Spec)
}

// tlsServiceSecretNames returns the bring-your-own pod level service cert secret
// names, i.e. the user input the operator reads in EnsureEndpointConfig:
// tls.api.{public,internal} of all services (found by walking the spec, so new
// services are covered) and the simple TLS sections of horizon, novncproxy,
// prometheus and alertmanager. Operator owned secrets (ovn, vencrypt, metadata, ...)
// are deliberately not indexed. The indexed spec comes from the informer cache,
// i.e. the persisted user input - never the operator-issued names written back in
// memory.
func tlsServiceSecretNames(spec *corev1beta1.OpenStackControlPlaneSpec) []string {
	names := tlsAPISecretNames(reflect.ValueOf(spec))

	secrets := []*string{}
	if t := spec.Horizon.Template; t != nil {
		secrets = append(secrets, t.TLS.SecretName)
	}
	if t := spec.Nova.Template; t != nil {
		for _, cell := range t.CellTemplates {
			secrets = append(secrets, cell.NoVNCProxyServiceTemplate.TLS.Service.SecretName)
		}
	}
	if t := spec.Telemetry.Template; t != nil {
		secrets = append(secrets, t.MetricStorage.PrometheusTLS.SecretName, t.MetricStorage.AlertmanagerTLS.SecretName)
	}
	for _, sn := range secrets {
		if sn != nil && *sn != "" {
			names = append(names, *sn)
		}
	}
	return names
}

var tlsAPIServiceType = reflect.TypeFor[tls.APIService]()

// tlsAPISecretNames walks v for tls.APIService and returns the secret names of
// its public and internal endpoint.
func tlsAPISecretNames(v reflect.Value) []string {
	var names []string
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			names = tlsAPISecretNames(v.Elem())
		}
	case reflect.Struct:
		if v.Type() == tlsAPIServiceType {
			api := v.Interface().(tls.APIService)
			for _, sn := range []*string{api.Public.SecretName, api.Internal.SecretName} {
				if sn != nil && *sn != "" {
					names = append(names, *sn)
				}
			}
			break
		}
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				names = append(names, tlsAPISecretNames(v.Field(i))...)
			}
		}
	case reflect.Slice, reflect.Array:
		// skip slices of scalars (e.g. []byte)
		if k := v.Type().Elem().Kind(); k == reflect.Struct || k == reflect.Pointer || k == reflect.Map {
			for i := range v.Len() {
				names = append(names, tlsAPISecretNames(v.Index(i))...)
			}
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			names = append(names, tlsAPISecretNames(v.MapIndex(k))...)
		}
	}
	return names
}

func (r *OpenStackControlPlaneReconciler) findObjectsForSrc(ctx context.Context, src client.Object) []reconcile.Request {
	requests := []reconcile.Request{}

	Log := r.GetLogger(ctx)

	for field := range fieldIndexers {
		crList := &corev1beta1.OpenStackControlPlaneList{}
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

// findControlPlaneForSrc maps a source object to the OpenStackControlPlane
// instances in the same namespace for reconciliation.
func (r *OpenStackControlPlaneReconciler) findControlPlaneForSrc(ctx context.Context, src client.Object) []reconcile.Request {
	crList := &corev1beta1.OpenStackControlPlaneList{}
	if err := r.List(ctx, crList, client.InNamespace(src.GetNamespace())); err != nil {
		return nil
	}

	requests := make([]reconcile.Request, 0, len(crList.Items))
	for _, item := range crList.Items {
		requests = append(requests, reconcile.Request{
			NamespacedName: types.NamespacedName{
				Name:      item.GetName(),
				Namespace: item.GetNamespace(),
			},
		})
	}
	return requests
}

// needsServiceLevelMigration checks if any service-level rabbitMqClusterName fields need migration
func (r *OpenStackControlPlaneReconciler) needsServiceLevelMigration(instance *corev1beta1.OpenStackControlPlane) bool {
	// Helper function to check if a service needs migration
	needsMigration := func(messagingBus *rabbitmqv1.RabbitMqConfig, deprecatedField *string) bool {
		if deprecatedField != nil && *deprecatedField != "" {
			return messagingBus.Cluster == ""
		}
		return false
	}

	// Helper function to check if a service needs notificationsBusInstance migration
	needsNotificationsMigration := func(notificationsBus **rabbitmqv1.RabbitMqConfig, deprecatedField **string) bool {
		if deprecatedField != nil && *deprecatedField != nil && **deprecatedField != "" {
			return *notificationsBus == nil || (*notificationsBus).Cluster == ""
		}
		return false
	}

	// Check each service that has messaging bus fields
	if instance.Spec.Cinder.Template != nil {
		if needsMigration(&instance.Spec.Cinder.Template.MessagingBus, &instance.Spec.Cinder.Template.RabbitMqClusterName) {
			return true
		}
		if needsNotificationsMigration(&instance.Spec.Cinder.Template.NotificationsBus, &instance.Spec.Cinder.Template.NotificationsBusInstance) {
			return true
		}
	}

	if instance.Spec.Manila.Template != nil {
		if needsMigration(&instance.Spec.Manila.Template.MessagingBus, &instance.Spec.Manila.Template.RabbitMqClusterName) {
			return true
		}
		if needsNotificationsMigration(&instance.Spec.Manila.Template.NotificationsBus, &instance.Spec.Manila.Template.NotificationsBusInstance) {
			return true
		}
	}

	if instance.Spec.Neutron.Template != nil {
		if needsMigration(&instance.Spec.Neutron.Template.MessagingBus, &instance.Spec.Neutron.Template.RabbitMqClusterName) {
			return true
		}
		if needsNotificationsMigration(&instance.Spec.Neutron.Template.NotificationsBus, &instance.Spec.Neutron.Template.NotificationsBusInstance) {
			return true
		}
	}

	if instance.Spec.Heat.Template != nil {
		if needsMigration(&instance.Spec.Heat.Template.MessagingBus, &instance.Spec.Heat.Template.RabbitMqClusterName) {
			return true
		}
	}

	if instance.Spec.Ironic.Template != nil {
		if needsMigration(&instance.Spec.Ironic.Template.MessagingBus, &instance.Spec.Ironic.Template.RabbitMqClusterName) {
			return true
		}
		// IronicNeutronAgent has its own messaging bus
		if needsMigration(&instance.Spec.Ironic.Template.IronicNeutronAgent.MessagingBus,
			&instance.Spec.Ironic.Template.IronicNeutronAgent.RabbitMqClusterName) {
			return true
		}
	}

	if instance.Spec.Barbican.Template != nil {
		if needsMigration(&instance.Spec.Barbican.Template.MessagingBus, &instance.Spec.Barbican.Template.RabbitMqClusterName) {
			return true
		}
	}

	if instance.Spec.Designate.Template != nil {
		if needsMigration(&instance.Spec.Designate.Template.MessagingBus, &instance.Spec.Designate.Template.RabbitMqClusterName) {
			return true
		}
	}

	if instance.Spec.Octavia.Template != nil {
		if needsMigration(&instance.Spec.Octavia.Template.MessagingBus, &instance.Spec.Octavia.Template.RabbitMqClusterName) {
			return true
		}
	}

	if instance.Spec.Watcher.Template != nil && instance.Spec.Watcher.Template.RabbitMqClusterName != nil {
		if needsMigration(&instance.Spec.Watcher.Template.MessagingBus, instance.Spec.Watcher.Template.RabbitMqClusterName) {
			return true
		}
	}

	if instance.Spec.Watcher.Template != nil {
		if needsNotificationsMigration(&instance.Spec.Watcher.Template.NotificationsBus, &instance.Spec.Watcher.Template.NotificationsBusInstance) {
			return true
		}
	}

	// Keystone - uses NotificationsBus instead of MessagingBus
	if instance.Spec.Keystone.Template != nil && instance.Spec.Keystone.Template.RabbitMqClusterName != "" {
		if instance.Spec.Keystone.Template.NotificationsBus == nil ||
			instance.Spec.Keystone.Template.NotificationsBus.Cluster == "" {
			return true
		}
	}

	// Swift - SwiftProxy uses NotificationsBus for Ceilometer middleware
	if instance.Spec.Swift.Template != nil && instance.Spec.Swift.Template.SwiftProxy.RabbitMqClusterName != "" {
		if instance.Spec.Swift.Template.SwiftProxy.NotificationsBus == nil ||
			instance.Spec.Swift.Template.SwiftProxy.NotificationsBus.Cluster == "" {
			return true
		}
	}

	// Nova - has API-level and per-cell messaging bus fields
	if instance.Spec.Nova.Template != nil {
		// Check API-level migration
		if instance.Spec.Nova.Template.APIMessageBusInstance != "" &&
			instance.Spec.Nova.Template.MessagingBus.Cluster == "" {
			return true
		}

		// Check per-cell migration
		if instance.Spec.Nova.Template.CellTemplates != nil {
			for _, cellTemplate := range instance.Spec.Nova.Template.CellTemplates {
				if cellTemplate.CellMessageBusInstance != "" &&
					cellTemplate.MessagingBus.Cluster == "" {
					return true
				}
			}
		}

		// Check notificationsBusInstance migration
		if needsNotificationsMigration(&instance.Spec.Nova.Template.NotificationsBus, &instance.Spec.Nova.Template.NotificationsBusInstance) {
			return true
		}
	}

	// Telemetry - has multiple sub-services
	if instance.Spec.Telemetry.Template != nil {
		// CloudKitty uses MessagingBus
		if instance.Spec.Telemetry.Template.CloudKitty.RabbitMqClusterName != "" &&
			instance.Spec.Telemetry.Template.CloudKitty.MessagingBus.Cluster == "" {
			return true
		}

		// Autoscaling.Aodh uses NotificationsBus
		if instance.Spec.Telemetry.Template.Autoscaling.Aodh.RabbitMqClusterName != "" {
			if instance.Spec.Telemetry.Template.Autoscaling.Aodh.NotificationsBus == nil ||
				instance.Spec.Telemetry.Template.Autoscaling.Aodh.NotificationsBus.Cluster == "" {
				return true
			}
		}

		// Ceilometer uses NotificationsBus
		if instance.Spec.Telemetry.Template.Ceilometer.RabbitMqClusterName != "" {
			if instance.Spec.Telemetry.Template.Ceilometer.NotificationsBus == nil ||
				instance.Spec.Telemetry.Template.Ceilometer.NotificationsBus.Cluster == "" {
				return true
			}
		}
	}

	return false
}

// Verify the referenced topology exists
func (r *OpenStackControlPlaneReconciler) checkTopologyRef(
	ctx context.Context,
	h *common_helper.Helper,
	topologyRef *topologyv1.TopoRef,
	namespace string,
) error {
	if topologyRef.Namespace == "" {
		topologyRef.Namespace = namespace
	}
	_, _, err := topologyv1.GetTopologyByName(
		ctx,
		h,
		topologyRef.Name,
		topologyRef.Namespace,
	)
	if err != nil {
		return err
	}
	return nil
}
