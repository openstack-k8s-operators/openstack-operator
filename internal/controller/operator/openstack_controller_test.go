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
	"errors"
	"os"
	"path/filepath"
	"testing"

	certmgrv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmmeta "github.com/cert-manager/cert-manager/pkg/apis/meta/v1"
	. "github.com/onsi/gomega" //revive:disable:dot-imports

	operatorv1beta1 "github.com/openstack-k8s-operators/openstack-operator/api/operator/v1beta1"
	"github.com/openstack-k8s-operators/openstack-operator/internal/operator/bindata"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	uns "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

func newTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	g := NewWithT(t)
	g.Expect(corev1.AddToScheme(s)).To(Succeed())
	g.Expect(operatorv1beta1.AddToScheme(s)).To(Succeed())
	g.Expect(certmgrv1.AddToScheme(s)).To(Succeed())
	g.Expect(admissionv1.AddToScheme(s)).To(Succeed())
	g.Expect(rbacv1.AddToScheme(s)).To(Succeed())
	return s
}

func readyCertificate(name, namespace string) *certmgrv1.Certificate {
	return &certmgrv1.Certificate{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Generation: 1},
		Status: certmgrv1.CertificateStatus{
			Conditions: []certmgrv1.CertificateCondition{
				{Type: certmgrv1.CertificateConditionReady, Status: cmmeta.ConditionTrue, ObservedGeneration: 1},
			},
		},
	}
}

// TestCheckWebhookCertificates covers the cert-manager Certificate readiness gate that
// prevents the operator from waiting on deployments that can't start because their webhook
// certificate Secret hasn't been issued yet.
func TestCheckWebhookCertificates(t *testing.T) {
	ctx := context.Background()
	instance := &operatorv1beta1.OpenStack{
		ObjectMeta: metav1.ObjectMeta{Name: "openstack", Namespace: "openstack-operators"},
	}

	t.Run("requeues when a certificate is missing", func(t *testing.T) {
		g := NewWithT(t)
		s := newTestScheme(t)
		fakeClient := fakeclient.NewClientBuilder().WithScheme(s).WithObjects(instance).Build()
		r := &OpenStackReconciler{Client: fakeClient, Scheme: s}

		result, err := r.checkWebhookCertificates(ctx, instance)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(result.RequeueAfter).NotTo(BeZero())
	})

	t.Run("requeues when a certificate exists but isn't ready", func(t *testing.T) {
		g := NewWithT(t)
		s := newTestScheme(t)
		notReady := &certmgrv1.Certificate{
			ObjectMeta: metav1.ObjectMeta{Name: "openstack-operator-serving-cert", Namespace: "openstack-operators"},
		}
		objs := []client.Object{
			instance, notReady,
			readyCertificate("infra-operator-serving-cert", "openstack-operators"),
			readyCertificate("openstack-baremetal-operator-serving-cert", "openstack-operators"),
		}
		fakeClient := fakeclient.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
		r := &OpenStackReconciler{Client: fakeClient, Scheme: s}

		result, err := r.checkWebhookCertificates(ctx, instance)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(result.RequeueAfter).NotTo(BeZero())
	})

	t.Run("requeues when Ready is stale from a previous generation", func(t *testing.T) {
		g := NewWithT(t)
		s := newTestScheme(t)
		// Certificate spec changed (Generation bumped to 2) but status still reflects the old
		// generation's Ready condition - cert-manager hasn't reconciled the new spec yet.
		stale := &certmgrv1.Certificate{
			ObjectMeta: metav1.ObjectMeta{Name: "openstack-operator-serving-cert", Namespace: "openstack-operators", Generation: 2},
			Status: certmgrv1.CertificateStatus{
				Conditions: []certmgrv1.CertificateCondition{
					{Type: certmgrv1.CertificateConditionReady, Status: cmmeta.ConditionTrue, ObservedGeneration: 1},
				},
			},
		}
		objs := []client.Object{
			instance, stale,
			readyCertificate("infra-operator-serving-cert", "openstack-operators"),
			readyCertificate("openstack-baremetal-operator-serving-cert", "openstack-operators"),
		}
		fakeClient := fakeclient.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
		r := &OpenStackReconciler{Client: fakeClient, Scheme: s}

		result, err := r.checkWebhookCertificates(ctx, instance)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(result.RequeueAfter).NotTo(BeZero(), "a Ready condition from a stale generation must not be treated as current")
	})

	t.Run("proceeds when all certificates are ready", func(t *testing.T) {
		g := NewWithT(t)
		s := newTestScheme(t)
		objs := []client.Object{
			instance,
			readyCertificate("openstack-operator-serving-cert", "openstack-operators"),
			readyCertificate("infra-operator-serving-cert", "openstack-operators"),
			readyCertificate("openstack-baremetal-operator-serving-cert", "openstack-operators"),
		}
		fakeClient := fakeclient.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
		r := &OpenStackReconciler{Client: fakeClient, Scheme: s}

		result, err := r.checkWebhookCertificates(ctx, instance)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(result.RequeueAfter).To(BeZero())
	})

	t.Run("propagates a non-NotFound error from the API server", func(t *testing.T) {
		g := NewWithT(t)
		s := newTestScheme(t)
		fakeClient := fakeclient.NewClientBuilder().
			WithScheme(s).
			WithObjects(instance).
			WithInterceptorFuncs(interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if _, ok := obj.(*certmgrv1.Certificate); ok {
						return apierrors.NewServiceUnavailable("etcd unavailable")
					}
					return c.Get(ctx, key, obj, opts...)
				},
			}).
			Build()
		r := &OpenStackReconciler{Client: fakeClient, Scheme: s}

		result, err := r.checkWebhookCertificates(ctx, instance)
		g.Expect(err).To(HaveOccurred())
		g.Expect(result).To(Equal(ctrl.Result{}))
	})

	t.Run("skips disabled operators even if their certificate is missing", func(t *testing.T) {
		g := NewWithT(t)
		s := newTestScheme(t)
		disabledInstance := &operatorv1beta1.OpenStack{
			ObjectMeta: metav1.ObjectMeta{Name: "openstack", Namespace: "openstack-operators"},
			Spec: operatorv1beta1.OpenStackSpec{
				OperatorOverrides: []operatorv1beta1.OperatorSpec{
					{Name: "infra", Replicas: ptr.To(int32(0))},
					{Name: "openstack-baremetal", Replicas: ptr.To(int32(0))},
				},
			},
		}
		objs := []client.Object{
			disabledInstance,
			readyCertificate("openstack-operator-serving-cert", "openstack-operators"),
		}
		fakeClient := fakeclient.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
		r := &OpenStackReconciler{Client: fakeClient, Scheme: s}

		result, err := r.checkWebhookCertificates(ctx, disabledInstance)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(result.RequeueAfter).To(BeZero(), "disabled operators' missing certificates should not block")
	})
}

// TestAdoptAwayServiceAccounts covers the ownership-migration logic: sub-operator
// ServiceAccounts left over from before openstack-operator#2109 are still
// controlled by the OpenStack instance, but this controller no longer manages them
// (they're OLM/CSV-owned now). The controller reference must be dropped, without
// deleting the object, and only for ServiceAccounts this instance actually
// controls.
func TestAdoptAwayServiceAccounts(t *testing.T) {
	g := NewWithT(t)
	s := newTestScheme(t)

	instance := &operatorv1beta1.OpenStack{
		ObjectMeta: metav1.ObjectMeta{Name: "openstack", Namespace: "openstack-operators"},
	}

	controlledSA := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: "barbican-operator-controller-manager", Namespace: "openstack-operators"},
	}
	g.Expect(controllerutil.SetControllerReference(instance, controlledSA, s)).To(Succeed())

	// A ServiceAccount OLM created fresh (CSV-owned only, not controlled by instance)
	// must be left untouched.
	uncontrolledSA := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: "watcher-operator-controller-manager", Namespace: "openstack-operators"},
	}

	fakeClient := fakeclient.NewClientBuilder().
		WithScheme(s).
		WithObjects(instance, controlledSA, uncontrolledSA).
		Build()

	r := &OpenStackReconciler{Client: fakeClient, Scheme: s}

	g.Expect(r.adoptAwayServiceAccounts(context.Background(), instance)).To(Succeed())

	gotControlled := &corev1.ServiceAccount{}
	g.Expect(fakeClient.Get(context.Background(), client.ObjectKeyFromObject(controlledSA), gotControlled)).To(Succeed())
	g.Expect(gotControlled.GetOwnerReferences()).To(BeEmpty(), "controller reference should have been removed, not the object deleted")

	gotUncontrolled := &corev1.ServiceAccount{}
	g.Expect(fakeClient.Get(context.Background(), client.ObjectKeyFromObject(uncontrolledSA), gotUncontrolled)).To(Succeed())
	g.Expect(gotUncontrolled.GetOwnerReferences()).To(BeEmpty(), "ServiceAccount never controlled by instance should be untouched")

	// Idempotent: calling it again with the reference already gone must not error.
	g.Expect(r.adoptAwayServiceAccounts(context.Background(), instance)).To(Succeed())
}

// TestCRCreationPolicyModes renders the real generated policy file through
// renderAndApply for each mode and checks what ends up in the (fake) cluster.
func TestCRCreationPolicyModes(t *testing.T) {
	dir := t.TempDir()
	g := NewWithT(t)
	raw, err := os.ReadFile("../../../bindata/operator/cr-creation-policy.yaml")
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(os.MkdirAll(filepath.Join(dir, "operator"), 0o755)).To(Succeed())
	g.Expect(os.WriteFile(filepath.Join(dir, "operator", "cr-creation-policy.yaml"), raw, 0o600)).To(Succeed())
	t.Setenv("BASE_BINDATA", dir)

	actions := func(c client.Client) []string {
		b := &admissionv1.ValidatingAdmissionPolicyBinding{}
		g.Expect(c.Get(context.Background(), client.ObjectKey{Name: crCreationPolicyName}, b)).To(Succeed())
		out := []string{}
		for _, a := range b.Spec.ValidationActions {
			out = append(out, string(a))
		}
		return out
	}
	exists := func(c client.Client) (bool, bool) {
		p := c.Get(context.Background(), client.ObjectKey{Name: crCreationPolicyName}, &admissionv1.ValidatingAdmissionPolicy{})
		b := c.Get(context.Background(), client.ObjectKey{Name: crCreationPolicyName}, &admissionv1.ValidatingAdmissionPolicyBinding{})
		return p == nil, b == nil
	}

	apply := func(c client.Client, mode operatorv1beta1.CRCreationPolicyMode) error {
		instance := &operatorv1beta1.OpenStack{ObjectMeta: metav1.ObjectMeta{Name: "openstack", Namespace: "openstack-operators"}}
		instance.Spec.CRCreationPolicy = mode
		data := bindata.MakeRenderData()
		data.Data["OperatorNamespace"] = instance.Namespace
		data.Data["CRCreationPolicy"] = mode
		data.Data["CRCreationPolicyActions"] = crCreationPolicyActions(mode)
		r := &OpenStackReconciler{Client: c, Scheme: newTestScheme(t)}
		_, err := r.renderAndApply(context.Background(), instance, data, "operator", true)
		return err
	}

	for mode, want := range map[operatorv1beta1.CRCreationPolicyMode][]string{
		"":                                      {"Deny"}, // field not defaulted: enforce
		operatorv1beta1.CRCreationPolicyEnforce: {"Deny"},
		operatorv1beta1.CRCreationPolicyWarn:    {"Warn", "Audit"},
	} {
		c := fakeclient.NewClientBuilder().WithScheme(newTestScheme(t)).Build()
		g.Expect(apply(c, mode)).To(Succeed(), mode)
		g.Expect(actions(c)).To(Equal(want), mode)
		// applying again (what every reconcile does) and switching mode updates in place
		g.Expect(apply(c, mode)).To(Succeed(), mode)
	}

	// switching enforce -> warn -> off deletes both; off on a cluster without them is fine
	c := fakeclient.NewClientBuilder().WithScheme(newTestScheme(t)).Build()
	g.Expect(apply(c, operatorv1beta1.CRCreationPolicyEnforce)).To(Succeed())
	g.Expect(apply(c, operatorv1beta1.CRCreationPolicyWarn)).To(Succeed())
	g.Expect(actions(c)).To(Equal([]string{"Warn", "Audit"}))
	p, b := exists(c)
	g.Expect(p && b).To(BeTrue())
	g.Expect(apply(c, operatorv1beta1.CRCreationPolicyOff)).To(Succeed())
	p, b = exists(c)
	g.Expect(p || b).To(BeFalse())
	g.Expect(apply(c, operatorv1beta1.CRCreationPolicyOff)).To(Succeed())
	// back to enforce restores them (also what the watch triggers after a manual delete)
	g.Expect(apply(c, operatorv1beta1.CRCreationPolicyEnforce)).To(Succeed())
	p, b = exists(c)
	g.Expect(p && b).To(BeTrue())
}

func TestAllOpenStacksMapsPolicyEvents(t *testing.T) {
	g := NewWithT(t)
	c := fakeclient.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(
		&operatorv1beta1.OpenStack{ObjectMeta: metav1.ObjectMeta{Name: "openstack", Namespace: "ns1"}},
		&operatorv1beta1.OpenStack{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "ns2"}},
	).Build()
	r := &OpenStackReconciler{Client: c}
	reqs := r.allOpenStacks(context.Background(), &admissionv1.ValidatingAdmissionPolicy{})
	keys := []string{}
	for _, req := range reqs {
		keys = append(keys, req.String())
	}
	g.Expect(keys).To(ConsistOf("ns1/openstack", "ns2/other"))
}

// TestApplyOperatorAppliesPolicy goes through the real applyOperator with the real
// bindata/operator directory, so data missing for any template of that directory
// (missingkey=error) fails the test.
// a foreign OpenStack CR is deleted without reconcileDelete: the managed webhook configurations
// pointing at its namespace must go, the ones of the authoritative CR must stay.
func TestDeleteWebhookConfigurationsFor(t *testing.T) {
	ctx := context.Background()
	g := NewWithT(t)
	managed := map[string]string{"openstack.openstack.org/managed": "true"}
	val := func(name, ns string, labels map[string]string) *admissionv1.ValidatingWebhookConfiguration {
		return &admissionv1.ValidatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
			Webhooks: []admissionv1.ValidatingWebhook{{
				ClientConfig: admissionv1.WebhookClientConfig{Service: &admissionv1.ServiceReference{Name: "w", Namespace: ns}},
			}},
		}
	}
	mut := func(name, ns string) *admissionv1.MutatingWebhookConfiguration {
		return &admissionv1.MutatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: managed},
			Webhooks: []admissionv1.MutatingWebhook{{
				ClientConfig: admissionv1.WebhookClientConfig{Service: &admissionv1.ServiceReference{Name: "w", Namespace: ns}},
			}},
		}
	}
	kc := k8sfake.NewSimpleClientset(
		val("val-foreign", "foreign", managed),
		val("val-operator", "operator", managed),
		val("val-unmanaged", "foreign", nil),
		mut("mut-foreign", "foreign"),
		mut("mut-operator", "operator"),
	)
	r := &OpenStackReconciler{Kclient: kc}
	g.Expect(r.deleteWebhookConfigurationsFor(ctx, "foreign")).To(Succeed())

	_, err := kc.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx, "val-foreign", metav1.GetOptions{})
	g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
	_, err = kc.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx, "mut-foreign", metav1.GetOptions{})
	g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
	_, err = kc.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx, "val-operator", metav1.GetOptions{})
	g.Expect(err).ToNot(HaveOccurred())
	_, err = kc.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx, "val-unmanaged", metav1.GetOptions{})
	g.Expect(err).ToNot(HaveOccurred())
	_, err = kc.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx, "mut-operator", metav1.GetOptions{})
	g.Expect(err).ToNot(HaveOccurred())

	// an empty resourceVersion (fake clients) adds no precondition; a listed one does
	g.Expect(deletePreconditions("")).To(Equal(metav1.DeleteOptions{}))
	g.Expect(deletePreconditions("7").Preconditions.ResourceVersion).To(Equal(ptr.To("7")))
}

func TestApplyOperatorAppliesPolicy(t *testing.T) {
	g := NewWithT(t)
	t.Setenv("BASE_BINDATA", "../../../bindata")
	oldImages := envRelatedOperatorImages
	envRelatedOperatorImages = map[string]*string{operatorv1beta1.OpenStackOperatorName: ptr.To("quay.io/test/openstack-operator:latest")}
	t.Cleanup(func() { envRelatedOperatorImages = oldImages })

	for mode, want := range map[operatorv1beta1.CRCreationPolicyMode][]string{
		"":                                      {"Deny"},
		operatorv1beta1.CRCreationPolicyEnforce: {"Deny"},
		operatorv1beta1.CRCreationPolicyWarn:    {"Warn", "Audit"},
	} {
		c := fakeclient.NewClientBuilder().WithScheme(newTestScheme(t)).Build()
		instance := &operatorv1beta1.OpenStack{ObjectMeta: metav1.ObjectMeta{Name: "openstack", Namespace: "openstack-operators"}}
		instance.Spec.CRCreationPolicy = mode
		r := &OpenStackReconciler{Client: c, Scheme: newTestScheme(t)}
		g.Expect(r.applyOperator(context.Background(), instance)).To(Succeed(), mode)

		b := &admissionv1.ValidatingAdmissionPolicyBinding{}
		g.Expect(c.Get(context.Background(), client.ObjectKey{Name: crCreationPolicyName}, b)).To(Succeed(), mode)
		got := []string{}
		for _, a := range b.Spec.ValidationActions {
			got = append(got, string(a))
		}
		g.Expect(got).To(Equal(want), mode)
	}

	c := fakeclient.NewClientBuilder().WithScheme(newTestScheme(t)).Build()
	instance := &operatorv1beta1.OpenStack{ObjectMeta: metav1.ObjectMeta{Name: "openstack", Namespace: "openstack-operators"}}
	instance.Spec.CRCreationPolicy = operatorv1beta1.CRCreationPolicyOff
	r := &OpenStackReconciler{Client: c, Scheme: newTestScheme(t)}
	g.Expect(r.applyOperator(context.Background(), instance)).To(Succeed())
	err := c.Get(context.Background(), client.ObjectKey{Name: crCreationPolicyName}, &admissionv1.ValidatingAdmissionPolicy{})
	g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
}

// mode off is the break-glass: the policy is removed before a failing CRD apply can return
func TestApplyManifestsOffModeRemovesPolicy(t *testing.T) {
	ctx := context.Background()
	g := NewWithT(t)
	t.Setenv("BASE_BINDATA", "../../../bindata")
	policy := &admissionv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: crCreationPolicyName}}
	binding := &admissionv1.ValidatingAdmissionPolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: crCreationPolicyName}}
	base := fakeclient.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(policy, binding).Build()
	// fail the CRD applies so applyManifests returns before applyOperator
	c := interceptor.NewClient(base, failKinds(func(o client.Object) bool {
		return o.GetObjectKind().GroupVersionKind().Group == "apiextensions.k8s.io"
	}, errors.New("boom")))
	instance := &operatorv1beta1.OpenStack{ObjectMeta: metav1.ObjectMeta{Name: "openstack", Namespace: "openstack-operators"}}
	instance.Spec.CRCreationPolicy = operatorv1beta1.CRCreationPolicyOff
	r := &OpenStackReconciler{Client: c, Scheme: newTestScheme(t)}
	g.Expect(r.applyManifests(ctx, instance)).To(MatchError(ContainSubstring("boom")))
	key := client.ObjectKey{Name: crCreationPolicyName}
	g.Expect(apierrors.IsNotFound(base.Get(ctx, key, &admissionv1.ValidatingAdmissionPolicy{}))).To(BeTrue())
	g.Expect(apierrors.IsNotFound(base.Get(ctx, key, &admissionv1.ValidatingAdmissionPolicyBinding{}))).To(BeTrue())
	g.Expect(instance.Status.Conditions.Get(operatorv1beta1.CRCreationPolicyReadyCondition).Status).To(Equal(corev1.ConditionTrue))
}

// both policy objects are attempted even when the first delete fails
func TestDeleteCRCreationPolicyObjectsAttemptsBoth(t *testing.T) {
	ctx := context.Background()
	g := NewWithT(t)
	policy := &admissionv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: crCreationPolicyName}}
	binding := &admissionv1.ValidatingAdmissionPolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: crCreationPolicyName}}
	base := fakeclient.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(policy, binding).Build()
	c := interceptor.NewClient(base, failWith(func(o client.Object) error {
		if _, ok := o.(*admissionv1.ValidatingAdmissionPolicy); ok {
			return errors.New("policy delete boom")
		}
		return nil
	}))
	r := &OpenStackReconciler{Client: c}
	g.Expect(r.deleteCRCreationPolicyObjects(ctx)).To(MatchError(ContainSubstring("policy delete boom")))
	key := client.ObjectKey{Name: crCreationPolicyName}
	g.Expect(base.Get(ctx, key, &admissionv1.ValidatingAdmissionPolicy{})).To(Succeed())
	g.Expect(apierrors.IsNotFound(base.Get(ctx, key, &admissionv1.ValidatingAdmissionPolicyBinding{}))).To(BeTrue())
}

func TestDeleteTrustedRequesterRole(t *testing.T) {
	ctx := context.Background()
	g := NewWithT(t)
	role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: trustedRequesterRoleName}}
	c := fakeclient.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(role).Build()
	r := &OpenStackReconciler{Client: c}
	g.Expect(r.deleteTrustedRequesterRole(ctx)).To(Succeed())
	g.Expect(apierrors.IsNotFound(c.Get(ctx, client.ObjectKey{Name: trustedRequesterRoleName}, &rbacv1.ClusterRole{}))).To(BeTrue())
	// deleting again when already absent is a no-op
	g.Expect(r.deleteTrustedRequesterRole(ctx)).To(Succeed())
}

func TestPolicyWatchPredicate(t *testing.T) {
	g := NewWithT(t)
	mk := func(name string, generation int64) client.Object {
		return &admissionv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: name, Generation: generation}}
	}
	p := crCreationPolicyPredicate()
	for name, want := range map[string]bool{crCreationPolicyName: true, "other": false, "": false} {
		o := mk(name, 1)
		g.Expect(p.Create(event.CreateEvent{Object: o})).To(Equal(want), name)
		g.Expect(p.Delete(event.DeleteEvent{Object: o})).To(Equal(want), name)
		g.Expect(p.Generic(event.GenericEvent{Object: o})).To(Equal(want), name)
	}
	// a status-only update (the API server writes type checking) must not reconcile
	g.Expect(p.Update(event.UpdateEvent{ObjectOld: mk(crCreationPolicyName, 1), ObjectNew: mk(crCreationPolicyName, 1)})).To(BeFalse())
	// a spec change (generation bump) does
	g.Expect(p.Update(event.UpdateEvent{ObjectOld: mk(crCreationPolicyName, 1), ObjectNew: mk(crCreationPolicyName, 2)})).To(BeTrue())
	// the binding name is the same constant
	b := &admissionv1.ValidatingAdmissionPolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: crCreationPolicyName}}
	g.Expect(p.Create(event.CreateEvent{Object: b})).To(BeTrue())
}

func TestIsCRCreationPolicyMatchesGroup(t *testing.T) {
	g := NewWithT(t)
	mk := func(group, kind, name string) client.Object {
		o := &uns.Unstructured{}
		o.SetGroupVersionKind(schema.GroupVersionKind{Group: group, Version: "v1", Kind: kind})
		o.SetName(name)
		return o
	}
	g.Expect(isCRCreationPolicy(mk("admissionregistration.k8s.io", "ValidatingAdmissionPolicy", crCreationPolicyName))).To(BeTrue())
	g.Expect(isCRCreationPolicy(mk("admissionregistration.k8s.io", "ValidatingAdmissionPolicyBinding", crCreationPolicyName))).To(BeTrue())
	g.Expect(isCRCreationPolicy(mk("example.com", "ValidatingAdmissionPolicy", crCreationPolicyName))).To(BeFalse())
	g.Expect(isCRCreationPolicy(mk("admissionregistration.k8s.io", "ValidatingAdmissionPolicy", "other"))).To(BeFalse())
}

func TestPolicyAPIServed(t *testing.T) {
	g := NewWithT(t)
	gv := admissionv1.SchemeGroupVersion
	served := meta.NewDefaultRESTMapper([]schema.GroupVersion{gv})
	served.Add(gv.WithKind("ValidatingAdmissionPolicy"), meta.RESTScopeRoot)
	served.Add(gv.WithKind("ValidatingAdmissionPolicyBinding"), meta.RESTScopeRoot)
	g.Expect(policyAPIServed(served)).To(BeTrue())
	g.Expect(policyAPIServed(meta.NewDefaultRESTMapper(nil))).To(BeFalse())
	// only one of the two kinds served
	partial := meta.NewDefaultRESTMapper([]schema.GroupVersion{gv})
	partial.Add(gv.WithKind("ValidatingAdmissionPolicy"), meta.RESTScopeRoot)
	g.Expect(policyAPIServed(partial)).To(BeFalse())
}

// TestCRCreationPolicyFieldDefault checks, against a real API server serving the generated
// OpenStack CRD (config/crd/bases), that the mode defaults to enforce and rejects other values.
// Needs KUBEBUILDER_ASSETS.
func TestCRCreationPolicyFieldDefault(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS not set")
	}
	g := NewWithT(t)
	env := &envtest.Environment{CRDDirectoryPaths: []string{"../../../config/crd/bases/operator.openstack.org_openstacks.yaml"}, ErrorIfCRDPathMissing: true}
	cfg, err := env.Start()
	g.Expect(err).ToNot(HaveOccurred())
	defer func() { _ = env.Stop() }()
	c, err := client.New(cfg, client.Options{Scheme: newTestScheme(t)})
	g.Expect(err).ToNot(HaveOccurred())
	ctx := context.Background()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "openstack-operators"}}
	g.Expect(c.Create(ctx, ns)).To(Succeed())

	os1 := &operatorv1beta1.OpenStack{ObjectMeta: metav1.ObjectMeta{Name: "openstack", Namespace: ns.Name}}
	g.Expect(c.Create(ctx, os1)).To(Succeed())
	got := &operatorv1beta1.OpenStack{}
	g.Expect(c.Get(ctx, client.ObjectKeyFromObject(os1), got)).To(Succeed())
	g.Expect(got.Spec.CRCreationPolicy).To(Equal(operatorv1beta1.CRCreationPolicyEnforce))

	bad := &operatorv1beta1.OpenStack{ObjectMeta: metav1.ObjectMeta{Name: "bad", Namespace: ns.Name}}
	bad.Spec.CRCreationPolicy = "bogus"
	g.Expect(apierrors.IsInvalid(c.Create(ctx, bad))).To(BeTrue())
	for _, m := range []operatorv1beta1.CRCreationPolicyMode{"off", "warn", "enforce"} {
		ok := &operatorv1beta1.OpenStack{ObjectMeta: metav1.ObjectMeta{Name: "m-" + string(m), Namespace: ns.Name}}
		ok.Spec.CRCreationPolicy = m
		g.Expect(c.Create(ctx, ok)).To(Succeed(), m)
	}
}
