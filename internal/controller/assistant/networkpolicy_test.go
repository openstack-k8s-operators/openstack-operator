/*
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

package assistant

import (
	"context"
	"slices"
	"testing"

	assistantv1 "github.com/openstack-k8s-operators/openstack-operator/api/assistant/v1beta1"
	"github.com/openstack-k8s-operators/openstack-operator/internal/openstackassistant"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

func networkReconciler(t *testing.T, objects ...client.Object) (*OpenStackAssistantReconciler, *assistantv1.OpenStackAssistant) {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, register := range []func(*runtime.Scheme) error{corev1.AddToScheme, discoveryv1.AddToScheme, networkingv1.AddToScheme, assistantv1.AddToScheme} {
		if err := register(scheme); err != nil {
			t.Fatal(err)
		}
	}
	instance := &assistantv1.OpenStackAssistant{ObjectMeta: metav1.ObjectMeta{Name: "assistant", Namespace: "openstack", UID: types.UID("one")}}
	instance.Spec.NetworkPolicy = &assistantv1.AssistantNetworkPolicySpec{Mode: assistantv1.NetworkPolicyIngressEgress}
	instance.Spec.LightspeedStack.BaseURL = "https://192.0.2.20:8443"
	return &OpenStackAssistantReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build(), Scheme: scheme}, instance
}

func TestInitialNetworkPolicyIsFailClosed(t *testing.T) {
	r, instance := networkReconciler(t)
	ctx := context.Background()
	if err := r.ensureInitialNetworkPolicy(ctx, instance); err != nil {
		t.Fatal(err)
	}
	policy := &networkingv1.NetworkPolicy{}
	if err := r.Get(ctx, client.ObjectKeyFromObject(instance), policy); err != nil {
		t.Fatal(err)
	}
	if !metav1.IsControlledBy(policy, instance) || len(policy.Spec.Egress) != 0 || len(policy.Spec.Ingress) != 0 || !slices.Equal(policy.Spec.PolicyTypes, []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}) {
		t.Fatal("initial policy must be owned and deny egress before discovery")
	}
	// A subsequent reconcile must retain a configured policy while discovery
	// is pending, rather than repeatedly interrupting working connections.
	policy.Spec.Egress = []networkingv1.NetworkPolicyEgressRule{{}}
	if err := r.Update(ctx, policy); err != nil {
		t.Fatal(err)
	}
	if err := r.ensureInitialNetworkPolicy(ctx, instance); err != nil {
		t.Fatal(err)
	}
	if err := r.Get(ctx, client.ObjectKeyFromObject(instance), policy); err != nil || len(policy.Spec.Egress) != 1 {
		t.Fatal("existing policy was replaced with the baseline")
	}
}

func TestNetworkPolicyDoesNotAdoptForeignResource(t *testing.T) {
	foreign := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "assistant", Namespace: "openstack"},
	}
	r, instance := networkReconciler(t, foreign)
	if err := r.ensureInitialNetworkPolicy(context.Background(), instance); err == nil {
		t.Fatal("must not adopt or overwrite a user-owned policy")
	}
}

func TestInitialPolicyLabelsExistingOwnedPod(t *testing.T) {
	r, instance := networkReconciler(t)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: instance.Name, Namespace: instance.Namespace, Labels: map[string]string{"keep": "me"}}}
	if err := controllerutil.SetControllerReference(instance, pod, r.Scheme); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := r.Create(ctx, pod); err != nil {
		t.Fatal(err)
	}
	if err := r.ensureInitialNetworkPolicy(ctx, instance); err != nil {
		t.Fatal(err)
	}
	if err := r.Get(ctx, client.ObjectKeyFromObject(instance), pod); err != nil {
		t.Fatal(err)
	}
	if pod.Labels["assistant.openstack.org/uid"] != string(instance.UID) || pod.Labels["keep"] != "me" {
		t.Fatal("upgrade must label an existing owned pod without removing unrelated labels")
	}
	if len(openstackassistant.AssistantPodLabels(instance)) == 0 {
		t.Fatal("policy must not select every pod")
	}
}

func TestNetworkPolicyReconcilesDrift(t *testing.T) {
	r, instance := networkReconciler(t,
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "kubernetes", Namespace: "default"}, Spec: corev1.ServiceSpec{ClusterIPs: []string{"172.30.0.1"}, Ports: []corev1.ServicePort{{Port: 443}}}},
		&discoveryv1.EndpointSlice{
			ObjectMeta:  metav1.ObjectMeta{Name: "kubernetes", Namespace: "default", Labels: map[string]string{discoveryv1.LabelServiceName: "kubernetes"}},
			AddressType: discoveryv1.AddressTypeIPv4,
			Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{"192.0.2.10"}}},
			Ports:       []discoveryv1.EndpointPort{{Port: ptr.To(int32(6443))}},
		},
	)
	ctx := context.Background()
	if err := r.ensureInitialNetworkPolicy(ctx, instance); err != nil {
		t.Fatal(err)
	}
	policy := &networkingv1.NetworkPolicy{}
	if err := r.Get(ctx, client.ObjectKeyFromObject(instance), policy); err != nil {
		t.Fatal(err)
	}
	policy.Spec.Egress = []networkingv1.NetworkPolicyEgressRule{{}}
	if err := r.Update(ctx, policy); err != nil {
		t.Fatal(err)
	}
	if err := r.reconcileNetworkPolicy(ctx, instance, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.Get(ctx, client.ObjectKeyFromObject(instance), policy); err != nil {
		t.Fatal(err)
	}
	for _, rule := range policy.Spec.Egress {
		if len(rule.To) == 0 || len(rule.Ports) == 0 {
			t.Fatal("reconciliation must remove an injected allow-all rule")
		}
	}
}

func TestNetworkPolicyRevokesAccessWhenDiscoveryFails(t *testing.T) {
	r, instance := networkReconciler(t)
	ctx := context.Background()
	if err := r.ensureInitialNetworkPolicy(ctx, instance); err != nil {
		t.Fatal(err)
	}
	policy := &networkingv1.NetworkPolicy{}
	if err := r.Get(ctx, client.ObjectKeyFromObject(instance), policy); err != nil {
		t.Fatal(err)
	}
	policy.Spec.Egress = []networkingv1.NetworkPolicyEgressRule{{}}
	if err := r.Update(ctx, policy); err != nil {
		t.Fatal(err)
	}
	// Missing API discovery data must close access rather than retaining the
	// previous rule.
	if err := r.reconcileNetworkPolicy(ctx, instance, nil); err == nil {
		t.Fatal("expected a discovery error")
	}
	if err := r.Get(ctx, client.ObjectKeyFromObject(instance), policy); err != nil || len(policy.Spec.Egress) != 0 {
		t.Fatal("discovery failure retained old access")
	}
	policy.Spec.Egress = []networkingv1.NetworkPolicyEgressRule{{}}
	if err := r.Update(ctx, policy); err != nil {
		t.Fatal(err)
	}
	instance.Generation++
	if err := r.ensureInitialNetworkPolicy(ctx, instance); err != nil {
		t.Fatal(err)
	}
	if err := r.Get(ctx, client.ObjectKeyFromObject(instance), policy); err != nil || len(policy.Spec.Egress) != 0 {
		t.Fatal("changed CR retained old allowances before input discovery")
	}
}

func TestDisabledModePreservesUnownedPolicy(t *testing.T) {
	foreign := &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: "assistant", Namespace: "openstack"}}
	r, instance := networkReconciler(t, foreign)
	instance.Spec.NetworkPolicy = nil
	if err := r.ensureInitialNetworkPolicy(context.Background(), instance); err != nil {
		t.Fatal(err)
	}
	if err := r.Get(context.Background(), client.ObjectKeyFromObject(instance), foreign); err != nil {
		t.Fatalf("administrator policy was removed: %v", err)
	}
}

func TestPolicyPatchRejectsOwnershipChange(t *testing.T) {
	r, instance := networkReconciler(t)
	ctx := context.Background()
	if err := r.ensureInitialNetworkPolicy(ctx, instance); err != nil {
		t.Fatal(err)
	}
	writer := &ownedPolicyClient{Client: r.Client, owner: instance}
	policy := &networkingv1.NetworkPolicy{}
	if err := writer.Get(ctx, client.ObjectKeyFromObject(instance), policy); err != nil {
		t.Fatal(err)
	}
	changed := policy.DeepCopy()
	changed.OwnerReferences = nil
	if err := r.Update(ctx, changed); err != nil {
		t.Fatal(err)
	}
	policy.Spec.Egress = []networkingv1.NetworkPolicyEgressRule{{}}
	if err := writer.Patch(ctx, policy, client.MergeFrom(writer.observed)); !apierrors.IsConflict(err) {
		t.Fatalf("expected a conflict after ownership changed, got %v", err)
	}
	if err := r.reconcileNetworkPolicy(ctx, instance, nil); err == nil {
		t.Fatal("a fresh reconcile must preserve the independently owned resource")
	}
	if err := r.Get(ctx, client.ObjectKeyFromObject(instance), policy); err != nil || len(policy.OwnerReferences) != 0 || len(policy.Spec.Egress) != 0 {
		t.Fatalf("foreign policy was modified: %v", err)
	}
}
