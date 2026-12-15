/*
Copyright 2025.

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

package scope

import (
	"strings"
	"testing"

	common_operator "github.com/openstack-k8s-operators/lib-common/modules/common/operator"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var ctlplaneGR = schema.GroupResource{
	Group:    "core.openstack.org",
	Resource: "openstackcontrolplanes",
}

func TestValidateCreate(t *testing.T) {
	tests := []struct {
		name            string
		watchNamespaces string
		namespace       string
		wantForbidden   bool
		wantInternal    bool
	}{
		{
			name:            "no restriction allows any namespace",
			watchNamespaces: "",
			namespace:       "somewhere-else",
		},
		{
			name:            "namespace in the target list is allowed",
			watchNamespaces: "openstack,openstack-b",
			namespace:       "openstack-b",
		},
		{
			name:            "namespace outside the target list is rejected",
			watchNamespaces: "openstack,openstack-b",
			namespace:       "openstack-c",
			wantForbidden:   true,
		},
		{
			name:            "the operator namespace is not implicitly allowed",
			watchNamespaces: "openstack",
			namespace:       "openstack-operators",
			wantForbidden:   true,
		},
		{
			name:            "a malformed target list surfaces as an internal error",
			watchNamespaces: "openstack,NOT VALID",
			namespace:       "openstack",
			wantInternal:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(common_operator.AllowedNamespacesEnvVar, tt.watchNamespaces)

			err := ValidateCreate(ctlplaneGR, "openstack-galera", tt.namespace)

			switch {
			case tt.wantForbidden:
				if !apierrors.IsForbidden(err) {
					t.Fatalf("ValidateCreate() expected a Forbidden error, got %v", err)
				}
				// The message has to name the namespace and point at the knob
				// that controls it, it is the only feedback the user gets.
				if !strings.Contains(err.Error(), tt.namespace) {
					t.Errorf("ValidateCreate() error does not name the namespace: %v", err)
				}
				if !strings.Contains(err.Error(), "spec.allowedNamespaces") {
					t.Errorf("ValidateCreate() error does not mention spec.allowedNamespaces: %v", err)
				}
			case tt.wantInternal:
				if !apierrors.IsInternalError(err) {
					t.Fatalf("ValidateCreate() expected an InternalError, got %v", err)
				}
			default:
				if err != nil {
					t.Fatalf("ValidateCreate() unexpected error: %v", err)
				}
			}
		})
	}
}

func TestWarnUpdate(t *testing.T) {
	tests := []struct {
		name            string
		watchNamespaces string
		namespace       string
		wantWarning     bool
	}{
		{
			name:            "no restriction warns about nothing",
			watchNamespaces: "",
			namespace:       "somewhere-else",
		},
		{
			name:            "namespace in the target list warns about nothing",
			watchNamespaces: "openstack",
			namespace:       "openstack",
		},
		{
			name:            "namespace outside the target list warns but does not fail",
			watchNamespaces: "openstack",
			namespace:       "openstack-c",
			wantWarning:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(common_operator.AllowedNamespacesEnvVar, tt.watchNamespaces)

			warnings, err := WarnUpdate("OpenStackControlPlane", "openstack-galera", tt.namespace)
			if err != nil {
				t.Fatalf("WarnUpdate() unexpected error: %v", err)
			}

			if tt.wantWarning {
				if len(warnings) != 1 {
					t.Fatalf("WarnUpdate() expected exactly one warning, got %v", warnings)
				}
				if !strings.Contains(warnings[0], tt.namespace) {
					t.Errorf("WarnUpdate() warning does not name the namespace: %v", warnings[0])
				}
			} else if len(warnings) != 0 {
				t.Errorf("WarnUpdate() expected no warnings, got %v", warnings)
			}
		})
	}
}

// TestWarnUpdateDoesNotBlockFinalizerRemoval pins the behaviour that keeps a
// resource left outside the watched namespaces deletable: an update must never
// be rejected, otherwise its finalizers could not be removed.
func TestWarnUpdateDoesNotBlockFinalizerRemoval(t *testing.T) {
	t.Setenv(common_operator.AllowedNamespacesEnvVar, "openstack")

	_, err := WarnUpdate("OpenStackControlPlane", "openstack-galera", "orphaned-namespace")
	if err != nil {
		t.Fatalf("WarnUpdate() must not reject updates outside the target namespaces, got %v", err)
	}
}

// TestOperatorNamespaceIsInScope pins that the namespace the operators run in
// is accepted even though it is not in spec.allowedNamespaces. lib-common
// always adds it to the manager cache, so a resource there is watched and
// reconciled, and rejecting it would be rejecting something that works.
func TestOperatorNamespaceIsInScope(t *testing.T) {
	t.Setenv(common_operator.AllowedNamespacesEnvVar, "openstack")
	t.Setenv(common_operator.OperatorNamespaceEnvVar, "openstack-operators")
	t.Setenv(common_operator.PodNamespaceEnvVar, "")

	if err := ValidateCreate(ctlplaneGR, "openstack-galera", "openstack-operators"); err != nil {
		t.Errorf("ValidateCreate() should accept the operator namespace, got %v", err)
	}

	warnings, err := WarnUpdate("OpenStackControlPlane", "openstack-galera", "openstack-operators")
	if err != nil {
		t.Fatalf("WarnUpdate() unexpected error: %v", err)
	}
	if len(warnings) != 0 {
		t.Errorf("WarnUpdate() should not warn about the operator namespace, got %v", warnings)
	}

	// A namespace that is neither allowed nor the operator's is still rejected.
	if err := ValidateCreate(ctlplaneGR, "openstack-galera", "somewhere-else"); err == nil {
		t.Error("ValidateCreate() should still reject a namespace outside the list")
	}
}
