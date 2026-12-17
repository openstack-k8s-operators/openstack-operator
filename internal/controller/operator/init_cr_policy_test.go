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
	"testing"
	"time"

	. "github.com/onsi/gomega" //revive:disable:dot-imports

	"github.com/openstack-k8s-operators/lib-common/modules/common/condition"
	operatorv1beta1 "github.com/openstack-k8s-operators/openstack-operator/api/operator/v1beta1"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	kfake "k8s.io/client-go/kubernetes/fake"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const (
	testOperatorNamespace = "openstack-operators"
	testFinalizer         = "openstack.org/openstack"
)

func TestEnsureInitCRPolicy(t *testing.T) {
	ctx := context.Background()
	newScheme := func(t *testing.T) *fakeclient.ClientBuilder {
		s := newTestScheme(t)
		NewWithT(t).Expect(admissionv1.AddToScheme(s)).To(Succeed())
		return fakeclient.NewClientBuilder().WithScheme(s)
	}

	assertPolicy := func(g Gomega, c client.Client) {
		policy := &admissionv1.ValidatingAdmissionPolicy{}
		g.Expect(c.Get(ctx, types.NamespacedName{Name: InitCRPolicyName}, policy)).To(Succeed())
		g.Expect(*policy.Spec.FailurePolicy).To(Equal(admissionv1.Fail))
		g.Expect(policy.Spec.MatchConstraints.ResourceRules).To(HaveLen(1))
		rule := policy.Spec.MatchConstraints.ResourceRules[0]
		g.Expect(rule.Operations).To(Equal([]admissionv1.OperationType{admissionv1.Create}))
		g.Expect(rule.APIGroups).To(Equal([]string{"operator.openstack.org"}))
		g.Expect(rule.Resources).To(Equal([]string{"openstacks"}))
		g.Expect(policy.Spec.Validations).To(HaveLen(1))
		g.Expect(policy.Spec.Validations[0].Expression).To(ContainSubstring("name('privileged').check('use').allowed()"))

		binding := &admissionv1.ValidatingAdmissionPolicyBinding{}
		g.Expect(c.Get(ctx, types.NamespacedName{Name: InitCRPolicyName}, binding)).To(Succeed())
		g.Expect(binding.Spec.PolicyName).To(Equal(InitCRPolicyName))
		g.Expect(binding.Spec.ValidationActions).To(Equal([]admissionv1.ValidationAction{admissionv1.Deny}))
	}

	t.Run("creates the policy and binding", func(t *testing.T) {
		g := NewWithT(t)
		c := newScheme(t).Build()

		applied, err := EnsureInitCRPolicy(ctx, c)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(applied).To(BeTrue())
		assertPolicy(g, c)

		// idempotent
		applied, err = EnsureInitCRPolicy(ctx, c)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(applied).To(BeTrue())
		assertPolicy(g, c)
	})

	t.Run("restores a modified policy and binding", func(t *testing.T) {
		g := NewWithT(t)
		c := newScheme(t).WithObjects(
			&admissionv1.ValidatingAdmissionPolicy{
				ObjectMeta: metav1.ObjectMeta{Name: InitCRPolicyName},
				Spec: admissionv1.ValidatingAdmissionPolicySpec{
					Validations: []admissionv1.Validation{{Expression: "true"}},
				},
			},
			&admissionv1.ValidatingAdmissionPolicyBinding{
				ObjectMeta: metav1.ObjectMeta{Name: InitCRPolicyName},
				Spec: admissionv1.ValidatingAdmissionPolicyBindingSpec{
					PolicyName:        InitCRPolicyName,
					ValidationActions: []admissionv1.ValidationAction{admissionv1.Audit},
				},
			},
		).Build()

		applied, err := EnsureInitCRPolicy(ctx, c)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(applied).To(BeTrue())
		assertPolicy(g, c)
	})

	t.Run("skips when the VAP API is not served", func(t *testing.T) {
		g := NewWithT(t)
		noMatch := &meta.NoKindMatchError{
			GroupKind: schema.GroupKind{Group: "admissionregistration.k8s.io", Kind: "ValidatingAdmissionPolicy"},
		}
		c := newScheme(t).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(_ context.Context, _ client.WithWatch, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
				return noMatch
			},
		}).Build()

		applied, err := EnsureInitCRPolicy(ctx, c)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(applied).To(BeFalse())
	})
}

func TestReconcileIgnoresForeignNamespace(t *testing.T) {
	ctx := context.Background()
	managedWebhook := &admissionv1.ValidatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "vopenstackcontrolplane.kb.io",
			Labels: map[string]string{"openstack.openstack.org/managed": "true"},
		},
	}

	t.Run("does not deploy anything and drops the finalizer", func(t *testing.T) {
		g := NewWithT(t)
		s := newTestScheme(t)
		foreign := &operatorv1beta1.OpenStack{
			ObjectMeta: metav1.ObjectMeta{
				Name:       "openstack",
				Namespace:  "tenant",
				Finalizers: []string{testFinalizer},
			},
		}
		c := fakeclient.NewClientBuilder().WithScheme(s).
			WithObjects(foreign).WithStatusSubresource(foreign).Build()
		kclient := kfake.NewSimpleClientset(managedWebhook.DeepCopy())
		r := &OpenStackReconciler{Client: c, Scheme: s, Kclient: kclient, OperatorNamespace: testOperatorNamespace}

		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(foreign)})
		g.Expect(err).NotTo(HaveOccurred())

		got := &operatorv1beta1.OpenStack{}
		g.Expect(c.Get(ctx, client.ObjectKeyFromObject(foreign), got)).To(Succeed())
		g.Expect(got.Finalizers).NotTo(ContainElement(testFinalizer))
		ready := got.Status.Conditions.Get(condition.ReadyCondition)
		g.Expect(ready).NotTo(BeNil())
		g.Expect(ready.Status).To(Equal(corev1.ConditionFalse))
		g.Expect(ready.Message).To(ContainSubstring(testOperatorNamespace))
	})

	t.Run("deleting it leaves the managed webhooks alone", func(t *testing.T) {
		g := NewWithT(t)
		s := newTestScheme(t)
		now := metav1.Now()
		foreign := &operatorv1beta1.OpenStack{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "openstack",
				Namespace:         "tenant",
				Finalizers:        []string{testFinalizer},
				DeletionTimestamp: &now,
			},
		}
		c := fakeclient.NewClientBuilder().WithScheme(s).
			WithObjects(foreign).WithStatusSubresource(foreign).Build()
		kclient := kfake.NewSimpleClientset(managedWebhook.DeepCopy())
		r := &OpenStackReconciler{Client: c, Scheme: s, Kclient: kclient, OperatorNamespace: testOperatorNamespace}

		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(foreign)})
		g.Expect(err).NotTo(HaveOccurred())

		err = c.Get(ctx, client.ObjectKeyFromObject(foreign), &operatorv1beta1.OpenStack{})
		g.Expect(apierrors.IsNotFound(err)).To(BeTrue())

		_, err = kclient.AdmissionregistrationV1().ValidatingWebhookConfigurations().
			Get(ctx, managedWebhook.Name, metav1.GetOptions{})
		g.Expect(err).NotTo(HaveOccurred())
	})

	t.Run("a foreign CR does not take part in the singleton check", func(t *testing.T) {
		g := NewWithT(t)
		s := newTestScheme(t)
		older := metav1.NewTime(time.Now().Add(-time.Hour))
		foreign := &operatorv1beta1.OpenStack{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "other",
				Namespace:         "tenant",
				CreationTimestamp: older,
			},
		}
		legit := &operatorv1beta1.OpenStack{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "openstack",
				Namespace:         testOperatorNamespace,
				Finalizers:        []string{testFinalizer},
				CreationTimestamp: metav1.Now(),
			},
			// a non empty condition list marks it as an existing instance
			Status: operatorv1beta1.OpenStackStatus{Conditions: condition.Conditions{
				*condition.UnknownCondition(condition.ReadyCondition, condition.InitReason, condition.ReadyInitMessage),
			}},
		}
		// Stop the reconcile right after the singleton check: the first
		// call past it lists CSVs in cleanupObsoleteResources.
		stop := apierrors.NewServiceUnavailable("stop")
		c := fakeclient.NewClientBuilder().WithScheme(s).
			WithObjects(foreign, legit).WithStatusSubresource(legit).
			WithInterceptorFuncs(interceptor.Funcs{
				List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
					if _, ok := list.(*operatorv1beta1.OpenStackList); ok {
						return cl.List(ctx, list, opts...)
					}
					return stop
				},
			}).Build()
		r := &OpenStackReconciler{Client: c, Scheme: s, Kclient: kfake.NewSimpleClientset(), OperatorNamespace: testOperatorNamespace}

		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(legit)})
		g.Expect(err).To(HaveOccurred())

		// the legitimate CR was not deleted in favour of the older foreign one
		got := &operatorv1beta1.OpenStack{}
		g.Expect(c.Get(ctx, client.ObjectKeyFromObject(legit), got)).To(Succeed())
		g.Expect(got.DeletionTimestamp).To(BeNil())
	})
}
