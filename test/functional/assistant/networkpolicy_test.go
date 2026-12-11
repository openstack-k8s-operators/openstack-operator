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

package assistant_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	assistantv1 "github.com/openstack-k8s-operators/openstack-operator/api/assistant/v1beta1"
	controller "github.com/openstack-k8s-operators/openstack-operator/internal/controller/assistant"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// TestAssistantNetworkPolicyLifecycle exercises real API validation, owner
// references, status updates and pod replacement. envtest has no CNI; packet
// enforcement must additionally be exercised on CRC/OpenShift.
func TestAssistantNetworkPolicyLifecycle(t *testing.T) {
	environment := &envtest.Environment{CRDInstallOptions: envtest.CRDInstallOptions{
		Paths:              []string{filepath.Join("..", "..", "..", "config", "crd", "bases", "assistant.openstack.org_openstackassistants.yaml")},
		ErrorIfPathMissing: true,
	}}
	config, err := environment.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := environment.Stop(); err != nil {
			t.Error(err)
		}
	})
	scheme := runtime.NewScheme()
	for _, register := range []func(*runtime.Scheme) error{corev1.AddToScheme, discoveryv1.AddToScheme, networkingv1.AddToScheme, rbacv1.AddToScheme, assistantv1.AddToScheme} {
		if err := register(scheme); err != nil {
			t.Fatal(err)
		}
	}
	k8sClient, err := client.New(config, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	kclient, err := kubernetes.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	r := &controller.OpenStackAssistantReconciler{Client: k8sClient, Scheme: scheme, Kclient: kclient}
	ctx := context.Background()
	for _, namespace := range []string{"openstack", "openstack-operators"} {
		if err := k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}); err != nil {
			t.Fatal(err)
		}
	}
	apiEndpoints := &discoveryv1.EndpointSlice{
		ObjectMeta:  metav1.ObjectMeta{Name: "kubernetes-security-test", Namespace: "default", Labels: map[string]string{discoveryv1.LabelServiceName: "kubernetes"}},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{"192.0.2.10"}}},
		Ports:       []discoveryv1.EndpointPort{{Port: ptr.To(int32(6443))}},
	}
	if err := k8sClient.Create(ctx, apiEndpoints); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "assistant-config", Namespace: "openstack"}}
	if err := k8sClient.Create(ctx, configMap); err != nil {
		t.Fatal(err)
	}
	instance := &assistantv1.OpenStackAssistant{
		ObjectMeta: metav1.ObjectMeta{Name: "security-test", Namespace: "openstack"},
		Spec: assistantv1.OpenStackAssistantSpec{
			ContainerImage:  "example.test/assistant:test",
			LightspeedStack: assistantv1.LightspeedStackSpec{BaseURL: "https://192.0.2.20:8443", Model: "test"},
			ExtraConfig:     []assistantv1.ConfigMount{{Name: configMap.Name, MountPath: "/etc/test-config"}},
		},
	}
	if err := k8sClient.Create(ctx, instance); err != nil {
		t.Fatal(err)
	}
	key := client.ObjectKeyFromObject(instance)
	reconcile := func() {
		t.Helper()
		if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
	}
	pod := &corev1.Pod{}
	for attempt := 0; attempt < 12; attempt++ {
		reconcile()
		if err := k8sClient.Get(ctx, key, pod); err == nil {
			break
		}
	}
	if pod.UID == "" {
		t.Fatal("Assistant pod was not created")
	}
	policy := &networkingv1.NetworkPolicy{}
	if err := k8sClient.Get(ctx, key, policy); !apierrors.IsNotFound(err) {
		t.Fatalf("legacy Assistant without an admission-defaulted mode should have no policy, got %v", err)
	}
	setMode := func(mode string) {
		t.Helper()
		if err := k8sClient.Get(ctx, key, instance); err != nil {
			t.Fatal(err)
		}
		instance.Spec.NetworkPolicy = &assistantv1.AssistantNetworkPolicySpec{Mode: mode}
		if err := k8sClient.Update(ctx, instance); err != nil {
			t.Fatal(err)
		}
		reconcile()
	}
	for _, tc := range []struct {
		mode       string
		directions []networkingv1.PolicyType
		egress     bool
	}{
		{"Egress", []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}, true},
		{"Ingress", []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}, false},
		{"IngressEgress", []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}, true},
	} {
		setMode(tc.mode)
		if err := k8sClient.Get(ctx, key, policy); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(policy.Spec.PolicyTypes, tc.directions) || len(policy.Spec.Ingress) != 0 || (len(policy.Spec.Egress) > 0) != tc.egress {
			t.Fatalf("unexpected policy for %s: %#v", tc.mode, policy.Spec)
		}
	}
	if err := k8sClient.Get(ctx, key, instance); err != nil {
		t.Fatal(err)
	}
	if !metav1.IsControlledBy(policy, instance) || policy.Spec.PodSelector.MatchLabels["assistant.openstack.org/uid"] != string(instance.UID) {
		t.Fatal("policy ownership or per-Assistant isolation is missing")
	}
	if pod.Labels["assistant.openstack.org/uid"] != string(instance.UID) {
		t.Fatal("pod does not match its policy")
	}

	// Reconciliation must remove a manually injected unrestricted rule.
	policy.Spec.Ingress = []networkingv1.NetworkPolicyIngressRule{{}}
	policy.Spec.Egress = []networkingv1.NetworkPolicyEgressRule{{}}
	if err := k8sClient.Update(ctx, policy); err != nil {
		t.Fatal(err)
	}
	reconcile()
	if err := k8sClient.Get(ctx, key, policy); err != nil {
		t.Fatal(err)
	}
	if len(policy.Spec.Ingress) != 0 {
		t.Fatal("reconciliation retained an unrestricted ingress rule")
	}
	for _, rule := range policy.Spec.Egress {
		if len(rule.To) == 0 || len(rule.Ports) == 0 {
			t.Fatal("policy drift was not corrected")
		}
	}

	// Extra destinations are managed independently of the operator baseline.
	previousPolicyPodUID := pod.UID
	extra := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "allow-git", Namespace: key.Namespace},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: policy.Spec.PodSelector,
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress},
			Egress: []networkingv1.NetworkPolicyEgressRule{{
				To:    []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: "192.0.2.60/32"}}},
				Ports: []networkingv1.NetworkPolicyPort{{Protocol: ptr.To(corev1.ProtocolTCP), Port: ptr.To(intstr.FromInt32(443))}},
			}},
		},
	}
	if err := k8sClient.Create(ctx, extra); err != nil {
		t.Fatal(err)
	}
	extraVersion := extra.ResourceVersion
	setMode("Disabled")
	if err := k8sClient.Get(ctx, key, policy); !apierrors.IsNotFound(err) {
		t.Fatalf("expected the managed policy to be removed, got %v", err)
	}
	setMode("Egress")
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(extra), extra); err != nil || extraVersion != extra.ResourceVersion {
		t.Fatalf("controller modified the standalone policy: %v", err)
	}
	if err := k8sClient.Delete(ctx, extra); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Get(ctx, key, pod); err != nil || pod.UID != previousPolicyPodUID {
		t.Fatal("network policy changes should not replace the Assistant pod")
	}

	// The policy must continue to select the replacement pod.
	previousUID := pod.UID
	if err := k8sClient.Delete(ctx, pod, client.GracePeriodSeconds(0)); err != nil {
		t.Fatal(err)
	}
	reconcile()
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: instance.Name, Namespace: instance.Namespace}, pod); err != nil {
		t.Fatal(err)
	}
	if pod.UID == previousUID {
		t.Fatal("expected a replacement pod")
	}
	if pod.Labels["assistant.openstack.org/uid"] != string(instance.UID) {
		t.Fatal("replacement pod is missing the network policy selector label")
	}

	// Losing an input does not increment the Assistant's generation. An early
	// return while waiting for it must still close the existing pod's egress.
	if err := k8sClient.Delete(ctx, configMap); err != nil {
		t.Fatal(err)
	}
	reconcile()
	if err := k8sClient.Get(ctx, key, policy); err != nil {
		t.Fatal(err)
	}
	if len(policy.Spec.Egress) != 0 || !metav1.IsControlledBy(policy, instance) ||
		policy.Spec.PodSelector.MatchLabels["assistant.openstack.org/uid"] != string(instance.UID) {
		t.Fatal("missing ConfigMap must leave the Assistant isolated")
	}
	restored := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: configMap.Name, Namespace: configMap.Namespace}}
	if err := k8sClient.Create(ctx, restored); err != nil {
		t.Fatal(err)
	}
	reconcile()
	if err := k8sClient.Get(ctx, key, policy); err != nil {
		t.Fatal(err)
	}
	if len(policy.Spec.Egress) == 0 {
		t.Fatal("restoring the ConfigMap must restore the configured egress")
	}
}
