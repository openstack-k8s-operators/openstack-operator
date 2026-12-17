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

package operator

import (
	"context"
	"time"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

// The OpenStack initialization CR (openstacks.operator.openstack.org) is the
// only CR owned by the openstack-operator CSV, so OLMv0 aggregates create on
// it into the namespace edit/admin roles. A namespace editor creating one in
// their own namespace cannot get privileged workloads from it, but it can
// interfere with the cluster scoped webhook configurations the init operator
// manages. This ValidatingAdmissionPolicy (the same one documented in the KCS
// for CVE-2026-133354, so a manually applied copy is adopted) restricts
// CREATE of OpenStack CRs to users that may use the privileged SCC in the
// target namespace, i.e. cluster admins.
const (
	// InitCRPolicyName is the name of the ValidatingAdmissionPolicy and its binding
	InitCRPolicyName = "openstack-init-cr-create"

	initCRPolicyExpression = "authorizer.group('security.openshift.io').resource('securitycontextconstraints')" +
		".namespace(object.metadata.namespace).name('privileged').check('use').allowed()"

	initCRPolicyMessage = "creating the OpenStack initialization resource is only allowed for users that " +
		"may use the privileged SecurityContextConstraint in the namespace"

	initCRPolicyRetryInterval = 30 * time.Second
)

// +kubebuilder:rbac:groups=admissionregistration.k8s.io,resources=validatingadmissionpolicies;validatingadmissionpolicybindings,verbs=get;list;watch;create;update;patch

// EnsureInitCRPolicy creates or updates the ValidatingAdmissionPolicy and
// binding that guard CREATE of OpenStack initialization CRs. It returns
// applied=false without an error when the cluster does not serve the
// admissionregistration.k8s.io/v1 ValidatingAdmissionPolicy API.
func EnsureInitCRPolicy(ctx context.Context, c client.Client) (applied bool, err error) {
	policy := &admissionv1.ValidatingAdmissionPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: InitCRPolicyName},
	}
	_, err = controllerutil.CreateOrUpdate(ctx, c, policy, func() error {
		// Only set the fields we care about so API server defaults
		// (matchPolicy, selectors, ...) do not cause an update every time.
		policy.Spec.FailurePolicy = ptr.To(admissionv1.Fail)
		if policy.Spec.MatchConstraints == nil {
			policy.Spec.MatchConstraints = &admissionv1.MatchResources{}
		}
		policy.Spec.MatchConstraints.ResourceRules = []admissionv1.NamedRuleWithOperations{{
			RuleWithOperations: admissionv1.RuleWithOperations{
				Operations: []admissionv1.OperationType{admissionv1.Create},
				Rule: admissionv1.Rule{
					APIGroups:   []string{"operator.openstack.org"},
					APIVersions: []string{"*"},
					Resources:   []string{"openstacks"},
					Scope:       ptr.To(admissionv1.AllScopes),
				},
			},
		}}
		policy.Spec.Validations = []admissionv1.Validation{{
			Expression: initCRPolicyExpression,
			Message:    initCRPolicyMessage,
		}}
		return nil
	})
	if meta.IsNoMatchError(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	binding := &admissionv1.ValidatingAdmissionPolicyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: InitCRPolicyName},
	}
	_, err = controllerutil.CreateOrUpdate(ctx, c, binding, func() error {
		binding.Spec.PolicyName = InitCRPolicyName
		binding.Spec.ValidationActions = []admissionv1.ValidationAction{admissionv1.Deny}
		return nil
	})
	if err != nil {
		return false, err
	}
	return true, nil
}

// NewInitCRPolicyRunnable returns a leader elected manager Runnable that
// applies the init CR policy at operator start up, independent of any
// OpenStack CR existing, retrying until it succeeds.
func NewInitCRPolicyRunnable(c client.Client) manager.Runnable {
	return manager.RunnableFunc(func(ctx context.Context) error {
		l := log.FromContext(ctx).WithName("init-cr-policy")
		err := wait.PollUntilContextCancel(ctx, initCRPolicyRetryInterval, true, func(ctx context.Context) (bool, error) {
			applied, err := EnsureInitCRPolicy(ctx, c)
			if err != nil {
				l.Error(err, "failed to apply the OpenStack initialization resource admission policy, retrying")
				return false, nil
			}
			if applied {
				l.Info("applied the OpenStack initialization resource admission policy", "name", InitCRPolicyName)
			} else {
				l.Info("ValidatingAdmissionPolicy API not served, OpenStack initialization resource admission policy not applied")
			}
			return true, nil
		})
		// A cancelled context only means the manager is shutting down
		if ctx.Err() != nil {
			return nil
		}
		return err
	})
}
