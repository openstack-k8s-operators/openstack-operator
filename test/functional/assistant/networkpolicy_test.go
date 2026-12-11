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
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/onsi/gomega"
	assistantv1 "github.com/openstack-k8s-operators/openstack-operator/api/assistant/v1beta1"
	controller "github.com/openstack-k8s-operators/openstack-operator/internal/controller/assistant"
	"github.com/openstack-k8s-operators/openstack-operator/internal/openstackassistant"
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
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func policyAssistant() *assistantv1.OpenStackAssistant {
	return &assistantv1.OpenStackAssistant{
		ObjectMeta: metav1.ObjectMeta{Name: "assistant", Namespace: "openstack", UID: "assistant-one"},
		Spec: assistantv1.OpenStackAssistantSpec{
			NetworkPolicy:   &assistantv1.AssistantNetworkPolicySpec{Mode: assistantv1.NetworkPolicyIngressEgress},
			LightspeedStack: assistantv1.LightspeedStackSpec{BaseURL: "https://lightspeed-stack.openstack.svc:8443"},
		},
	}
}

func networkTestClient(t *testing.T, objects ...client.Object) client.WithWatch {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := discoveryv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	api := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "kubernetes", Namespace: "default"},
		Spec:       corev1.ServiceSpec{ClusterIPs: []string{"172.30.0.1"}, Ports: []corev1.ServicePort{{Port: 443}}},
	}
	apiEndpoints := &discoveryv1.EndpointSlice{
		ObjectMeta:  metav1.ObjectMeta{Name: "kubernetes", Namespace: "default", Labels: map[string]string{discoveryv1.LabelServiceName: "kubernetes"}},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{"192.0.2.10"}}},
		Ports:       []discoveryv1.EndpointPort{{Port: ptr.To(int32(6443))}},
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(append(objects, api, apiEndpoints)...).Build()
}

func testBackendService() *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "lightspeed-stack", Namespace: "openstack"},
		Spec: corev1.ServiceSpec{
			ClusterIPs: []string{"172.30.0.20"},
			Selector:   map[string]string{"app": "lightspeed"},
			Ports:      []corev1.ServicePort{{Port: 8443, TargetPort: intstr.FromInt32(8321)}},
		},
	}
}

func TestAssistantNetworkPolicyDefaults(t *testing.T) {
	instance := policyAssistant()
	reader := networkTestClient(t, testBackendService())
	policy, err := openstackassistant.AssistantNetworkPolicy(t.Context(), reader, instance, nil, "cluster.local")
	if err != nil {
		t.Fatal(err)
	}
	if policy.Spec.PodSelector.MatchLabels["assistant.openstack.org/uid"] != "assistant-one" {
		t.Fatal("policy must select this Assistant alone")
	}
	if !reflect.DeepEqual(policy.Spec.PolicyTypes, []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}) || len(policy.Spec.Ingress) != 0 {
		t.Fatal("policy must isolate ingress and egress")
	}
	foundBackend, foundAPI := false, false
	for _, rule := range policy.Spec.Egress {
		if len(rule.To) == 0 || len(rule.Ports) == 0 {
			t.Fatal("default rules must not allow every destination or every port")
		}
		for _, peer := range rule.To {
			if peer.IPBlock != nil && peer.IPBlock.CIDR == "192.0.2.10/32" && rule.Ports[0].Port.IntVal == 6443 {
				foundAPI = true
			}
			if peer.PodSelector != nil && peer.PodSelector.MatchLabels["app"] == "lightspeed" {
				foundBackend = peer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] == "openstack" && rule.Ports[0].Port.IntVal == 8321
			}
		}
	}
	if !foundBackend || !foundAPI {
		t.Fatal("missing backend target port or Kubernetes API connection")
	}
}

func TestClusterDNSDomain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resolv.conf")
	g := gomega.NewWithT(t)
	g.Expect(openstackassistant.ClusterDNSDomain(path)).To(gomega.Equal("cluster.local"))
	for _, tc := range []struct{ config, want string }{
		{"nameserver 10.0.0.10\nsearch operators.svc.corp.test svc.corp.test corp.test\n", "corp.test"},
		{"search operators.svc.CORP.test. svc.CORP.test. corp.test.\n", "corp.test"},
		{"search corp.example svc.unrelated.example\n", "cluster.local"},
		{"search operators.svc.stale.test svc.stale.test\ndomain unrelated.example\n", "cluster.local"},
	} {
		g.Expect(os.WriteFile(path, []byte(tc.config), 0600)).To(gomega.Succeed())
		g.Expect(openstackassistant.ClusterDNSDomain(path)).To(gomega.Equal(tc.want))
	}
}

func expectedPort(protocol corev1.Protocol, port int32) networkingv1.NetworkPolicyPort {
	return networkingv1.NetworkPolicyPort{Protocol: ptr.To(protocol), Port: ptr.To(intstr.FromInt32(port))}
}

func expectedTCPRule(cidr string, port int32) networkingv1.NetworkPolicyEgressRule {
	return networkingv1.NetworkPolicyEgressRule{
		To:    []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: cidr}}},
		Ports: []networkingv1.NetworkPolicyPort{expectedPort(corev1.ProtocolTCP, port)},
	}
}

func TestAssistantNetworkPolicyEndpoints(t *testing.T) {
	service := testBackendService()
	selectorless := service.DeepCopy()
	selectorless.Name = "selectorless"
	selectorless.Spec.Selector = nil
	remoteService := service.DeepCopy()
	remoteService.Namespace = "remote"
	remoteService.Spec.ClusterIPs = []string{"172.30.0.21"}
	reader := networkTestClient(t, service, selectorless, remoteService)

	instance := policyAssistant()
	instance.Spec.LightspeedStack.BaseURL = "https://192.0.2.20:8443"
	base, err := openstackassistant.AssistantNetworkPolicy(t.Context(), reader, instance, nil, "corp.test")
	if err != nil {
		t.Fatal(err)
	}
	instance.Spec.MCPServers = []assistantv1.MCPServerRef{{Name: "client", OpenStackClientRef: "openstackclient"}}

	serviceRules := func(namespace, cidr string) []networkingv1.NetworkPolicyEgressRule {
		return []networkingv1.NetworkPolicyEgressRule{
			{
				To: []networkingv1.NetworkPolicyPeer{{
					NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": namespace}},
					PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"app": "lightspeed"}},
				}},
				Ports: []networkingv1.NetworkPolicyPort{expectedPort(corev1.ProtocolTCP, 8321)},
			},
			expectedTCPRule(cidr, 8443),
		}
	}
	localRules := serviceRules("openstack", "172.30.0.20/32")
	remoteRules := serviceRules("remote", "172.30.0.21/32")

	for _, tc := range []struct {
		name, endpoint, errorContains string
		added                         []networkingv1.NetworkPolicyEgressRule
	}{
		{name: "service", endpoint: "https://lightspeed-stack.openstack.svc:8443/v1", added: localRules},
		{name: "cluster suffix", endpoint: "https://lightspeed-stack.openstack.svc.corp.test.:8443/v1", added: localRules},
		{name: "short service", endpoint: "https://lightspeed-stack:8443/v1", added: localRules},
		{name: "namespace-qualified service", endpoint: "https://lightspeed-stack.remote:8443/v1", added: remoteRules},
		{name: "two-label external", endpoint: "https://outside.example"},
		{name: "absolute two-label external", endpoint: "https://lightspeed-stack.remote.:8443"},
		{name: "external svc suffix", endpoint: "https://model.ai.svc.example.net"},
		{name: "external suffix matching a service name", endpoint: "https://lightspeed-stack.openstack.svc.cluster.local:8443"},
		{name: "external hostname", endpoint: "https://git.example.test"},
		{name: "selectorless service", endpoint: "https://selectorless:8443"},
		{name: "IPv4-mapped IPv6 address", endpoint: "https://[::ffff:192.0.2.21]:8443", added: []networkingv1.NetworkPolicyEgressRule{expectedTCPRule("192.0.2.21/32", 8443)}},
		{name: "missing service", endpoint: "http://missing.openstack.svc", errorContains: "discover Service"},
		{name: "wrong port", endpoint: "https://lightspeed-stack.openstack.svc:443", errorContains: "no matching TCP port"},
		{name: "bad port", endpoint: "https://lightspeed-stack:65536", errorContains: "between 1 and 65535"},
		{name: "userinfo", endpoint: "https://secret@example.test", errorContains: "without user information"},
		{name: "wrong scheme", endpoint: "ftp://example.test", errorContains: "HTTP(S)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			policy, err := openstackassistant.AssistantNetworkPolicy(t.Context(), reader, instance, map[string]string{"client": tc.endpoint}, "corp.test")
			if tc.errorContains != "" {
				g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring(tc.errorContains)))
				return
			}
			g.Expect(err).NotTo(gomega.HaveOccurred())
			g.Expect(policy.Spec.Egress).To(gomega.ConsistOf(slices.Concat(base.Spec.Egress, tc.added)))
		})
	}

	t.Run("two-label service lookup error", func(t *testing.T) {
		unavailable := errors.New("service discovery unavailable")
		failing := interceptor.NewClient(reader, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if key == client.ObjectKeyFromObject(remoteService) {
					return unavailable
				}
				return c.Get(ctx, key, obj, opts...)
			},
		})
		_, err := openstackassistant.AssistantNetworkPolicy(t.Context(), failing, instance, map[string]string{"client": "https://lightspeed-stack.remote:8443"}, "corp.test")
		if !errors.Is(err, unavailable) {
			t.Fatalf("expected Service lookup error, got %v", err)
		}
	})
}

func TestNetworkPolicyLimitsEndpointSources(t *testing.T) {
	instance := policyAssistant()
	instance.Spec.NetworkPolicy = &assistantv1.AssistantNetworkPolicySpec{Mode: assistantv1.NetworkPolicyEgress}
	instance.Spec.LightspeedStack.BaseURL = "https://192.0.2.20:8443"
	instance.Spec.LightspeedStack.AdditionalModels = []assistantv1.ModelRef{{Name: "extra", BaseURL: "https://192.0.2.40:443"}}
	instance.Spec.MCPServers = []assistantv1.MCPServerRef{
		{Name: "client", OpenStackClientRef: "openstackclient"},
		{Name: "extra", URL: "http://192.0.2.41:9100"},
	}
	instance.Spec.Env = []corev1.EnvVar{
		{Name: "MCP_SERVER_client", Value: "http://192.0.2.42:8080"},
		{Name: "LIGHTSPEED_URL", Value: "https://192.0.2.43:443"},
	}
	resolved := map[string]string{"client": "http://192.0.2.30:8080/openstack/", "extra": instance.Spec.MCPServers[1].URL}
	policy, err := openstackassistant.AssistantNetworkPolicy(t.Context(), networkTestClient(t), instance, resolved, "cluster.local")
	if err != nil {
		t.Fatal(err)
	}
	wantDNS := networkingv1.NetworkPolicyEgressRule{
		To: []networkingv1.NetworkPolicyPeer{
			{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "openshift-dns"}},
				PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"dns.operator.openshift.io/daemonset-dns": "default"}},
			},
			{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "kube-system"}},
				PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"k8s-app": "kube-dns"}},
			},
		},
		Ports: []networkingv1.NetworkPolicyPort{
			expectedPort(corev1.ProtocolUDP, 53), expectedPort(corev1.ProtocolTCP, 53),
			expectedPort(corev1.ProtocolUDP, 5353), expectedPort(corev1.ProtocolTCP, 5353),
		},
	}
	gomega.NewWithT(t).Expect(policy.Spec.Egress).To(gomega.ConsistOf(
		wantDNS, expectedTCPRule("172.30.0.1/32", 443), expectedTCPRule("192.0.2.10/32", 6443),
		expectedTCPRule("192.0.2.20/32", 8443), expectedTCPRule("192.0.2.30/32", 8080),
	))
}

func TestNetworkPolicyFollowsServiceChanges(t *testing.T) {
	instance := policyAssistant()
	service := testBackendService()
	reader := networkTestClient(t, service)
	service.Spec.Selector = map[string]string{"app": "replacement"}
	if err := reader.Update(t.Context(), service); err != nil {
		t.Fatal(err)
	}
	policy, err := openstackassistant.AssistantNetworkPolicy(t.Context(), reader, instance, nil, "cluster.local")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, rule := range policy.Spec.Egress {
		for _, peer := range rule.To {
			if peer.PodSelector != nil && peer.PodSelector.MatchLabels["app"] == "replacement" {
				found = true
			}
			if peer.PodSelector != nil && peer.PodSelector.MatchLabels["app"] == "lightspeed" {
				t.Fatal("old Service selector is still allowed")
			}
		}
	}
	if !found {
		t.Fatal("updated Service selector missing")
	}
}

func TestNetworkPolicyFollowsAPIEndpointSliceChanges(t *testing.T) {
	reader := networkTestClient(t)
	slice := &discoveryv1.EndpointSlice{}
	key := client.ObjectKey{Namespace: "default", Name: "kubernetes"}
	if err := reader.Get(t.Context(), key, slice); err != nil {
		t.Fatal(err)
	}
	slice.Endpoints[0].Addresses = []string{"192.0.2.11"}
	if err := reader.Update(t.Context(), slice); err != nil {
		t.Fatal(err)
	}
	instance := policyAssistant()
	instance.Spec.LightspeedStack.BaseURL = "https://192.0.2.20"
	policy, err := openstackassistant.AssistantNetworkPolicy(t.Context(), reader, instance, nil, "cluster.local")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, rule := range policy.Spec.Egress {
		for _, peer := range rule.To {
			if peer.IPBlock != nil && peer.IPBlock.CIDR == "192.0.2.10/32" {
				t.Fatal("old API backend remains allowed")
			}
			if peer.IPBlock != nil && peer.IPBlock.CIDR == "192.0.2.11/32" {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("new API backend missing")
	}
	slice.Endpoints[0].Conditions.Ready = ptr.To(false)
	if err := reader.Update(t.Context(), slice); err != nil {
		t.Fatal(err)
	}
	if _, err := openstackassistant.AssistantNetworkPolicy(t.Context(), reader, instance, nil, "cluster.local"); err == nil {
		t.Fatal("missing ready API backend must be reported")
	}
}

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
	k8sClient, err := client.NewWithWatch(config, client.Options{Scheme: scheme})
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
	// An existing pod must acquire the selector even while discovery is blocked.
	g := gomega.NewWithT(t)
	delete(pod.Labels, "assistant.openstack.org/uid")
	pod.Labels["keep"] = "me"
	g.Expect(k8sClient.Update(ctx, pod)).To(gomega.Succeed())
	g.Expect(k8sClient.Delete(ctx, configMap)).To(gomega.Succeed())
	setMode(assistantv1.NetworkPolicyIngressEgress)
	g.Expect(k8sClient.Get(ctx, key, policy)).To(gomega.Succeed())
	g.Expect(metav1.IsControlledBy(policy, instance)).To(gomega.BeTrue())
	g.Expect(policy.Spec.PolicyTypes).To(gomega.ConsistOf(networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress))
	g.Expect(policy.Spec.Ingress).To(gomega.BeEmpty())
	g.Expect(policy.Spec.Egress).To(gomega.BeEmpty())
	g.Expect(k8sClient.Get(ctx, key, pod)).To(gomega.Succeed())
	g.Expect(pod.Labels).To(gomega.HaveKeyWithValue("assistant.openstack.org/uid", string(instance.UID)))
	g.Expect(pod.Labels).To(gomega.HaveKeyWithValue("keep", "me"))
	configMap = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: configMap.Name, Namespace: configMap.Namespace}}
	g.Expect(k8sClient.Create(ctx, configMap)).To(gomega.Succeed())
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

	t.Run("discovery failure closes access", func(t *testing.T) {
		g := gomega.NewWithT(t)
		unavailable := errors.New("endpoint discovery unavailable")
		for _, changed := range []bool{false, true} {
			if changed {
				g.Expect(k8sClient.Get(ctx, key, instance)).To(gomega.Succeed())
				instance.Spec.NetworkPolicy.Mode = assistantv1.NetworkPolicyIngressEgress
				g.Expect(k8sClient.Update(ctx, instance)).To(gomega.Succeed())
			}
			// Observe the policy at discovery time, before the error is handled.
			failing := *r
			failing.Client = interceptor.NewClient(k8sClient, interceptor.Funcs{
				List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
					if _, ok := list.(*discoveryv1.EndpointSliceList); !ok {
						return c.List(ctx, list, opts...)
					}
					g.Expect(c.Get(ctx, key, policy)).To(gomega.Succeed())
					if changed {
						g.Expect(policy.Spec.Egress).To(gomega.BeEmpty(), "a new generation must start isolated")
					} else {
						g.Expect(policy.Spec.Egress).NotTo(gomega.BeEmpty(), "retain the current generation's rules during discovery")
					}
					return unavailable
				},
			})
			_, err := failing.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			g.Expect(errors.Is(err, unavailable)).To(gomega.BeTrue(), "reconcile returned %v", err)
			g.Expect(k8sClient.Get(ctx, key, policy)).To(gomega.Succeed())
			g.Expect(policy.Spec.Egress).To(gomega.BeEmpty())
			_, err = r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			g.Expect(err).NotTo(gomega.HaveOccurred())
			g.Expect(k8sClient.Get(ctx, key, policy)).To(gomega.Succeed())
			g.Expect(policy.Spec.Egress).NotTo(gomega.BeEmpty())
		}
	})

	t.Run("a change in ownership preserves the administrator's policy", func(t *testing.T) {
		g := gomega.NewWithT(t)
		g.Expect(k8sClient.Get(ctx, key, policy)).To(gomega.Succeed())
		policy.Spec.Egress = nil // Force reconciliation to patch this policy.
		g.Expect(k8sClient.Update(ctx, policy)).To(gomega.Succeed())

		var foreignVersion string
		contended := *r
		contended.Client = interceptor.NewClient(k8sClient, interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if _, ok := obj.(*networkingv1.NetworkPolicy); ok && foreignVersion == "" {
					current := &networkingv1.NetworkPolicy{}
					g.Expect(c.Get(ctx, key, current)).To(gomega.Succeed())
					current.OwnerReferences = nil
					g.Expect(c.Update(ctx, current)).To(gomega.Succeed())
					foreignVersion = current.ResourceVersion
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		})
		_, err := contended.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		g.Expect(apierrors.IsConflict(err)).To(gomega.BeTrue(), "reconcile returned %v", err)
		_, err = r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("not owned")))
		g.Expect(k8sClient.Get(ctx, key, instance)).To(gomega.Succeed())
		instance.Spec.NetworkPolicy.Mode = assistantv1.NetworkPolicyDisabled
		g.Expect(k8sClient.Update(ctx, instance)).To(gomega.Succeed())
		_, err = r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(k8sClient.Get(ctx, key, policy)).To(gomega.Succeed())
		g.Expect(policy.ResourceVersion).To(gomega.Equal(foreignVersion))
	})
}
