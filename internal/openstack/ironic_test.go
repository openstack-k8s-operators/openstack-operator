package openstack

import (
	"testing"
)

func TestInspectorIsDeployed(t *testing.T) {
	agent := "agent"
	inspector := "inspector"

	var zeroReplicas int32 = 0
	var oneReplica int32 = 1

	tests := []struct {
		name        string
		annotation  string
		liveReplica *int32
		expected    bool
	}{
		// RHOSO 19 default: this operator writes the OpenStackVersion default
		// "agent" into the Ironic CR annotation in CreateOrPatch, and the
		// ironic-operator forces IronicInspector replicas to 0, so the
		// inspector is never deployed and never registers a keystone user.
		// This is the case that caused the endless 401 loop on
		// ac-ironic-inspector.
		{
			name:        "agent annotation skips inspector",
			annotation:  agent,
			liveReplica: &zeroReplicas,
			expected:    false,
		},
		{
			// The agent annotation alone is authoritative: the replicas field
			// has two writers when the interface is agent (this operator
			// re-applies the template value, the ironic-operator re-forces 0),
			// so the gate must not depend on it here.
			name:        "agent annotation wins over replicas",
			annotation:  agent,
			liveReplica: &oneReplica,
			expected:    false,
		},
		{
			// RHOSO 18 / pre-annotation deployments: no annotation ->
			// backward compatible "inspector" default, nil replicas falls back
			// to the kubebuilder default of 1.
			name:        "no annotation and nil replicas means inspector deployed",
			expected:    true,
			liveReplica: nil,
		},
		{
			// Explicit "inspector" annotation with the kubebuilder default
			// replicas: deployed.
			name:        "inspector annotation with default replicas",
			annotation:  inspector,
			liveReplica: nil,
			expected:    true,
		},
		{
			// Mid-flip convergence (agent -> inspector): the live Ironic CR
			// annotation was updated but the replicas were not applied yet
			// (still forced to 0, or the template change is pending). The
			// gate stays false so AC creation is deferred and the reconcile
			// falls through to CreateOrPatch; the AC is created only after
			// the desired state is applied and the inspector - with its
			// Keystone user - can exist.
			name:        "inspector annotation with zero replicas defers",
			annotation:  inspector,
			liveReplica: &zeroReplicas,
			expected:    false,
		},
		{
			// Desired state fully applied: inspector annotation and live
			// replicas > 0 -> deployed, AC can be ensured.
			name:        "inspector annotation with one replica is deployed",
			annotation:  inspector,
			liveReplica: &oneReplica,
			expected:    true,
		},
		{
			// Any other non-agent interface value still deploys the inspector,
			// mirroring the ironic-operator which only forces replicas to 0
			// for "agent".
			name:        "non-agent custom interface keeps inspector",
			annotation:  "custom",
			liveReplica: &oneReplica,
			expected:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := inspectorIsDeployed(tt.annotation, tt.liveReplica)
			if got != tt.expected {
				t.Errorf("inspectorIsDeployed(annotation=%q, replicas=%v) = %v, want %v",
					tt.annotation, int32PtrVal(tt.liveReplica), got, tt.expected)
			}
		})
	}
}

func int32PtrVal(i *int32) string {
	if i == nil {
		return "<nil>"
	}
	return "non-nil"
}
