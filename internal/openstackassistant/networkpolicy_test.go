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

package openstackassistant

import (
	"context"
	"reflect"
	"strings"
	"testing"

	assistantv1 "github.com/openstack-k8s-operators/openstack-operator/api/assistant/v1beta1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func networkTestClient(t *testing.T, objects ...client.Object) client.Client {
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
	instance := newTestInstance()
	instance.Spec.NetworkPolicy = &assistantv1.AssistantNetworkPolicySpec{Mode: assistantv1.NetworkPolicyIngressEgress}
	instance.UID = types.UID("assistant-one")
	reader := networkTestClient(t, testBackendService())
	policy, err := AssistantNetworkPolicy(context.Background(), reader, instance, nil)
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

func TestEndpointEgress(t *testing.T) {
	for _, tc := range []struct {
		name, endpoint, errorContains string
		external                      bool
	}{
		{name: "service", endpoint: "https://lightspeed-stack.openstack.svc:8443/v1"},
		{name: "cluster suffix", endpoint: "https://lightspeed-stack.openstack.svc.cluster.local.:8443/v1"},
		{name: "short service", endpoint: "https://lightspeed-stack:8443/v1"},
		{name: "external hostname", endpoint: "https://git.example.test", external: true},
		{name: "missing service", endpoint: "http://missing.openstack.svc", errorContains: "discover Service"},
		{name: "wrong port", endpoint: "https://lightspeed-stack.openstack.svc:443", errorContains: "no matching TCP port"},
		{name: "bad port", endpoint: "https://lightspeed-stack:65536", errorContains: "between 1 and 65535"},
		{name: "userinfo", endpoint: "https://secret@example.test", errorContains: "without user information"},
		{name: "wrong scheme", endpoint: "ftp://example.test", errorContains: "HTTP(S)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rules, err := endpointEgress(context.Background(), networkTestClient(t, testBackendService()), "openstack", tc.endpoint)
			if tc.external && len(rules) != 0 {
				t.Fatal("external hostname must not add an automatic allowance")
			}
			if tc.errorContains == "" && err != nil {
				t.Fatal(err)
			}
			if tc.errorContains != "" && (err == nil || !strings.Contains(err.Error(), tc.errorContains)) {
				t.Fatalf("expected %q, got %v", tc.errorContains, err)
			}
		})
	}
}

func TestEndpointEgressDoesNotBroadenSelectorlessService(t *testing.T) {
	service := testBackendService()
	service.Spec.Selector = nil
	reader := networkTestClient(t, service)
	rules, err := endpointEgress(context.Background(), reader, "openstack", "https://lightspeed-stack:8443")
	if err != nil || len(rules) != 0 {
		t.Fatalf("selectorless Service should add no allowance, got %v, %v", rules, err)
	}
}

func TestNetworkPolicyLimitsEndpointSources(t *testing.T) {
	instance := newTestInstance()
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
	policy, err := AssistantNetworkPolicy(context.Background(), networkTestClient(t), instance, resolved)
	if err != nil {
		t.Fatal(err)
	}
	peers := map[string]int32{}
	for _, rule := range policy.Spec.Egress {
		for _, peer := range rule.To {
			if peer.IPBlock != nil {
				peers[peer.IPBlock.CIDR] = rule.Ports[0].Port.IntVal
			}
		}
	}
	want := map[string]int32{"172.30.0.1/32": 443, "192.0.2.10/32": 6443, "192.0.2.20/32": 8443, "192.0.2.30/32": 8080}
	if !reflect.DeepEqual(peers, want) {
		t.Fatalf("egress destinations %v, want %v", peers, want)
	}
}

func TestNetworkPolicyFollowsServiceChanges(t *testing.T) {
	instance := newTestInstance()
	instance.Spec.NetworkPolicy = &assistantv1.AssistantNetworkPolicySpec{Mode: assistantv1.NetworkPolicyIngressEgress}
	service := testBackendService()
	reader := networkTestClient(t, service)
	service.Spec.Selector = map[string]string{"app": "replacement"}
	if err := reader.Update(context.Background(), service); err != nil {
		t.Fatal(err)
	}
	policy, err := AssistantNetworkPolicy(context.Background(), reader, instance, nil)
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

func TestMappedIPv4EndpointDoesNotAllowIPv6Range(t *testing.T) {
	rules, err := endpointEgress(context.Background(), networkTestClient(t), "openstack", "https://[::ffff:192.0.2.20]:8443")
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 1 || rules[0].To[0].IPBlock.CIDR != "192.0.2.20/32" {
		t.Fatal("IPv4-mapped address must allow one IPv4 address, not an IPv6 /32")
	}
}

func TestNetworkPolicyFollowsAPIEndpointSliceChanges(t *testing.T) {
	reader := networkTestClient(t)
	slice := &discoveryv1.EndpointSlice{}
	key := client.ObjectKey{Namespace: "default", Name: "kubernetes"}
	if err := reader.Get(context.Background(), key, slice); err != nil {
		t.Fatal(err)
	}
	slice.Endpoints[0].Addresses = []string{"192.0.2.11"}
	if err := reader.Update(context.Background(), slice); err != nil {
		t.Fatal(err)
	}
	instance := newTestInstance()
	instance.Spec.NetworkPolicy = &assistantv1.AssistantNetworkPolicySpec{Mode: assistantv1.NetworkPolicyIngressEgress}
	instance.Spec.LightspeedStack.BaseURL = "https://192.0.2.20"
	policy, err := AssistantNetworkPolicy(context.Background(), reader, instance, nil)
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
	if err := reader.Update(context.Background(), slice); err != nil {
		t.Fatal(err)
	}
	if _, err := AssistantNetworkPolicy(context.Background(), reader, instance, nil); err == nil {
		t.Fatal("missing ready API backend must be reported")
	}
}
