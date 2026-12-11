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

package v1beta1

import (
	"context"
	"testing"

	assistantv1 "github.com/openstack-k8s-operators/openstack-operator/api/assistant/v1beta1"
	admissionv1 "k8s.io/api/admission/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func TestNetworkPolicyAdmissionDefaults(t *testing.T) {
	for _, tc := range []struct {
		name      string
		operation admissionv1.Operation
		old       string
		policy    *assistantv1.AssistantNetworkPolicySpec
		want      string
	}{
		{"new Assistant", admissionv1.Create, "", nil, "IngressEgress"},
		{"empty policy", admissionv1.Create, "", &assistantv1.AssistantNetworkPolicySpec{}, "IngressEgress"},
		{"debug opt-out", admissionv1.Create, "", &assistantv1.AssistantNetworkPolicySpec{Mode: "Disabled"}, "Disabled"},
		{"replace without mode", admissionv1.Update, `{"spec":{"networkPolicy":{"mode":"Ingress"}}}`, nil, "Ingress"},
		{"upgrade legacy Assistant", admissionv1.Update, `{"spec":{}}`, nil, "Disabled"},
		{"change mode explicitly", admissionv1.Update, `{"spec":{"networkPolicy":{"mode":"Egress"}}}`, &assistantv1.AssistantNetworkPolicySpec{Mode: "IngressEgress"}, "IngressEgress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Operation: tc.operation, OldObject: runtime.RawExtension{Raw: []byte(tc.old)}}}
			ctx := admission.NewContextWithRequest(context.Background(), req)
			instance := &assistantv1.OpenStackAssistant{}
			instance.Spec.NetworkPolicy = tc.policy
			if err := (&OpenStackAssistantCustomDefaulter{}).Default(ctx, instance); err != nil {
				t.Fatal(err)
			}
			if instance.Spec.NetworkPolicy == nil || instance.Spec.NetworkPolicy.Mode != tc.want {
				t.Fatalf("got policy %+v, want %s", instance.Spec.NetworkPolicy, tc.want)
			}
		})
	}
}
