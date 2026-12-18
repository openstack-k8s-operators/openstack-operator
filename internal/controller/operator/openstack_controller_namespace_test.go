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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
				Generation: 3,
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
		g.Expect(got.Status.ObservedGeneration).To(Equal(int64(3)))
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
		g.Expect(apierrors.IsServiceUnavailable(err)).To(BeTrue())

		// the legitimate CR was not deleted in favour of the older foreign one
		got := &operatorv1beta1.OpenStack{}
		g.Expect(c.Get(ctx, client.ObjectKeyFromObject(legit), got)).To(Succeed())
		g.Expect(got.DeletionTimestamp).To(BeNil())
	})

	t.Run("deleting a foreign CR with another finalizer updates ObservedGeneration", func(t *testing.T) {
		g := NewWithT(t)
		s := newTestScheme(t)
		now := metav1.Now()
		foreign := &operatorv1beta1.OpenStack{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "openstack",
				Namespace:         "tenant",
				Generation:        4,
				Finalizers:        []string{testFinalizer, "other.example.com/keep"},
				DeletionTimestamp: &now,
			},
		}
		c := fakeclient.NewClientBuilder().WithScheme(s).
			WithObjects(foreign).WithStatusSubresource(foreign).Build()
		r := &OpenStackReconciler{Client: c, Scheme: s, Kclient: kfake.NewSimpleClientset(), OperatorNamespace: testOperatorNamespace}

		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(foreign)})
		g.Expect(err).NotTo(HaveOccurred())

		got := &operatorv1beta1.OpenStack{}
		g.Expect(c.Get(ctx, client.ObjectKeyFromObject(foreign), got)).To(Succeed())
		g.Expect(got.Finalizers).To(Equal([]string{"other.example.com/keep"}))
		g.Expect(got.Status.ObservedGeneration).To(Equal(int64(4)))
	})

	t.Run("deleting a rejected duplicate CR drops its finalizer without touching webhooks", func(t *testing.T) {
		g := NewWithT(t)
		s := newTestScheme(t)
		older := metav1.NewTime(time.Now().Add(-time.Hour))
		now := metav1.Now()
		legit := &operatorv1beta1.OpenStack{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "openstack",
				Namespace:         testOperatorNamespace,
				Finalizers:        []string{testFinalizer},
				CreationTimestamp: older,
			},
		}
		duplicate := &operatorv1beta1.OpenStack{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "openstack",
				Namespace:         "tenant",
				Finalizers:        []string{testFinalizer},
				CreationTimestamp: now,
				DeletionTimestamp: &now,
			},
			Status: operatorv1beta1.OpenStackStatus{Conditions: condition.Conditions{
				*condition.UnknownCondition(condition.ReadyCondition, condition.InitReason, condition.ReadyInitMessage),
			}},
		}
		c := fakeclient.NewClientBuilder().WithScheme(s).
			WithObjects(legit, duplicate).WithStatusSubresource(legit, duplicate).Build()
		kclient := kfake.NewSimpleClientset(managedWebhook.DeepCopy())
		// All-namespaces mode: singleton check rejects the newer same-named CR in another namespace.
		r := &OpenStackReconciler{Client: c, Scheme: s, Kclient: kclient}

		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(duplicate)})
		g.Expect(err).NotTo(HaveOccurred())

		err = c.Get(ctx, client.ObjectKeyFromObject(duplicate), &operatorv1beta1.OpenStack{})
		g.Expect(apierrors.IsNotFound(err)).To(BeTrue())

		_, err = kclient.AdmissionregistrationV1().ValidatingWebhookConfigurations().
			Get(ctx, managedWebhook.Name, metav1.GetOptions{})
		g.Expect(err).NotTo(HaveOccurred())
	})
}
