/*
Copyright 2023.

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
	"fmt"
	"slices"

	"sigs.k8s.io/controller-runtime/pkg/client"

	infranetworkv1 "github.com/openstack-k8s-operators/infra-operator/apis/network/v1beta1"
	condition "github.com/openstack-k8s-operators/lib-common/modules/common/condition"
	"github.com/openstack-k8s-operators/lib-common/modules/common/util"
	baremetalv1 "github.com/openstack-k8s-operators/openstack-baremetal-operator/api/v1beta1"
	openstackv1 "github.com/openstack-k8s-operators/openstack-operator/api/core/v1beta1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// OSImageType selects which OS image flavor is used for a NodeSet's baremetal hosts
type OSImageType string

const (
	// OSImageTypeUEFI selects the UEFI self-extracting OS image (default)
	OSImageTypeUEFI OSImageType = "uefi"
	// OSImageTypeBootc selects the bootc qcow2 self-extracting OS image
	OSImageTypeBootc OSImageType = "bootc"
)

// OpenStackDataPlaneNodeSetSpec defines the desired state of OpenStackDataPlaneNodeSet
type OpenStackDataPlaneNodeSetSpec struct {
	// +kubebuilder:validation:Optional
	// BaremetalSetTemplate Template for BaremetalSet for the NodeSet
	BaremetalSetTemplate *baremetalv1.OpenStackBaremetalSetTemplateSpec `json:"baremetalSetTemplate,omitempty"`

	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum=uefi;bootc
	// +kubebuilder:default=uefi
	// OSImageType selects the OS image flavor for this NodeSet's baremetal hosts.
	// "uefi" (default) selects the UEFI self-extracting image, "bootc" selects the
	// bootc qcow2 self-extracting image.
	OSImageType OSImageType `json:"osImageType"`

	// +kubebuilder:validation:Required
	// NodeTemplate - node attributes specific to nodes defined by this resource. These
	// attributes can be overriden at the individual node level, else take their defaults
	// from valus in this section.
	NodeTemplate NodeTemplate `json:"nodeTemplate"`

	// Nodes - Map of Node Names and node specific data. Values here override defaults in the
	// upper level section.
	// +kubebuilder:validation:Required
	Nodes map[string]NodeSection `json:"nodes"`

	// Env is a list containing the environment variables to pass to the pod
	// Variables modifying behavior of AnsibleEE can be specified here.
	// +kubebuilder:validation:Optional
	Env []corev1.EnvVar `json:"env,omitempty"`

	// AnsibleEEResources specifies CPU and memory requests and limits for the
	// main Ansible execution environment Job container. No resources are set by default.
	// +kubebuilder:validation:Optional
	AnsibleEEResources corev1.ResourceRequirements `json:"ansibleEEResources,omitempty"`

	// +kubebuilder:validation:Optional
	// NetworkAttachments is a list of NetworkAttachment resource names to pass to the ansibleee resource
	// which allows to connect the ansibleee runner to the given network
	NetworkAttachments []string `json:"networkAttachments,omitempty"`

	// +kubebuilder:validation:Optional
	// +kubebuilder:default={redhat,bootstrap,download-cache,configure-network,validate-network,install-os,configure-os,ssh-known-hosts,run-os,reboot-os,install-certs,ovn,neutron-ovn,libvirt,nova,telemetry}
	// Services list
	Services []string `json:"services"`

	// Tags - Additional tags for NodeSet
	// +kubebuilder:validation:Optional
	Tags []string `json:"tags,omitempty"`

	// SecretMaxSize - Maximum size in bytes of a Kubernetes secret. This size is currently situated around
	// 1 MiB (nearly 1 MB).
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=1048576
	SecretMaxSize int `json:"secretMaxSize" yaml:"secretMaxSize"`

	// +kubebuilder:validation:Optional
	//
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// PreProvisioned - Set to true if the nodes have been Pre Provisioned.
	PreProvisioned bool `json:"preProvisioned,omitempty"`

	// TLSEnabled - Whether the node set has TLS enabled.
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	TLSEnabled bool `json:"tlsEnabled" yaml:"tlsEnabled"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +operator-sdk:csv:customresourcedefinitions:displayName="OpenStack Data Plane NodeSet"
// +kubebuilder:resource:shortName=osdpns;osdpnodeset;osdpnodesets
// +kubebuilder:printcolumn:name="Status",type="string",JSONPath=".status.conditions[0].status",description="Status"
// +kubebuilder:printcolumn:name="Message",type="string",JSONPath=".status.conditions[0].message",description="Message"
// +kubebuilder:metadata:labels=backup.openstack.org/restore=true
// +kubebuilder:metadata:labels=backup.openstack.org/category=dataplane
// +kubebuilder:metadata:labels=backup.openstack.org/restore-order=60

// OpenStackDataPlaneNodeSet is the Schema for the openstackdataplanenodesets API
// OpenStackDataPlaneNodeSet name must be a valid RFC1123 as it is used in labels
type OpenStackDataPlaneNodeSet struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   OpenStackDataPlaneNodeSetSpec   `json:"spec,omitempty"`
	Status OpenStackDataPlaneNodeSetStatus `json:"status,omitempty"`
}

// OpenStackDataPlaneNodeSetStatus defines the observed state of OpenStackDataPlaneNodeSet
type OpenStackDataPlaneNodeSetStatus struct {
	// +operator-sdk:csv:customresourcedefinitions:type=status,xDescriptors={"urn:alm:descriptor:io.kubernetes.conditions"}
	// Conditions
	Conditions condition.Conditions `json:"conditions,omitempty" optional:"true"`

	// DeploymentStatuses
	DeploymentStatuses map[string]condition.Conditions `json:"deploymentStatuses,omitempty" optional:"true"`

	// DeploymentExecutionSummaries stores the most recent AEE execution summary
	// per deployment and Job name.
	DeploymentExecutionSummaries map[string]map[string]AnsibleExecutionSummary `json:"deploymentExecutionSummaries,omitempty" optional:"true"`

	// AllHostnames
	AllHostnames map[string]map[infranetworkv1.NetNameStr]string `json:"allHostnames,omitempty" optional:"true"`

	// AllIPs
	AllIPs map[string]map[infranetworkv1.NetNameStr]string `json:"allIPs,omitempty" optional:"true"`

	// ConfigMapHashes
	ConfigMapHashes map[string]string `json:"configMapHashes,omitempty" optional:"true"`

	// SecretHashes
	SecretHashes map[string]string `json:"secretHashes,omitempty" optional:"true"`

	// DNSClusterAddresses
	DNSClusterAddresses []string `json:"dnsClusterAddresses,omitempty" optional:"true"`

	// ContainerImages
	ContainerImages map[string]string `json:"containerImages,omitempty" optional:"true"`

	// CtlplaneSearchDomain
	CtlplaneSearchDomain string `json:"ctlplaneSearchDomain,omitempty" optional:"true"`

	// ConfigHash - holds the curret hash of the NodeTemplate and Node sections of the struct.
	// This hash is used to determine when new Ansible executions are required to roll
	// out config changes.
	ConfigHash string `json:"configHash,omitempty"`

	// DeployedConfigHash - holds the hash of the NodeTemplate and Node sections of the struct
	// that was last deployed.
	// This hash is used to determine when new Ansible executions are required to roll
	// out config changes.
	DeployedConfigHash string `json:"deployedConfigHash,omitempty"`

	// InventorySecretName Name of a secret containing the ansible inventory
	InventorySecretName string `json:"inventorySecretName,omitempty"`

	//ObservedGeneration - the most recent generation observed for this NodeSet. If the observed generation is less than the spec generation, then the controller has not processed the latest changes.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// DeployedVersion
	DeployedVersion string `json:"deployedVersion,omitempty"`

	// bmhRefHash - Current hash of the BMHs
	BmhRefHash string `json:"bmhRefHash,omitempty"`

	//DeployedBmhHash - Hash of BMHs deployed
	DeployedBmhHash string `json:"deployedBmhHash,omitempty"`
}

// +kubebuilder:object:root=true

// OpenStackDataPlaneNodeSetList contains a list of OpenStackDataPlaneNodeSets
type OpenStackDataPlaneNodeSetList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []OpenStackDataPlaneNodeSet `json:"items"`
}

func init() {
	SchemeBuilder.Register(&OpenStackDataPlaneNodeSet{}, &OpenStackDataPlaneNodeSetList{})
}

// IsReady - returns true if the DataPlane is ready
func (instance OpenStackDataPlaneNodeSet) IsReady() bool {
	return instance.Status.Conditions.IsTrue(condition.ReadyCondition)
}

// InitConditions - Initializes Status Conditons
func (instance *OpenStackDataPlaneNodeSet) InitConditions() {
	instance.Status.Conditions = condition.Conditions{}
	instance.Status.DeploymentStatuses = make(map[string]condition.Conditions)
	instance.Status.DeploymentExecutionSummaries = make(map[string]map[string]AnsibleExecutionSummary)

	cl := condition.CreateList(
		condition.UnknownCondition(condition.DeploymentReadyCondition, condition.InitReason, condition.DeploymentReadyInitMessage),
		condition.UnknownCondition(condition.InputReadyCondition, condition.InitReason, condition.InputReadyInitMessage),
		condition.UnknownCondition(SetupReadyCondition, condition.InitReason, condition.InitReason),
		condition.UnknownCondition(NodeSetIPReservationReadyCondition, condition.InitReason, condition.InitReason),
		condition.UnknownCondition(NodeSetDNSDataReadyCondition, condition.InitReason, condition.InitReason),
		condition.UnknownCondition(condition.ServiceAccountReadyCondition, condition.InitReason, condition.ServiceAccountReadyInitMessage),
	)

	// Only set Baremetal related conditions if required
	if !instance.Spec.PreProvisioned && len(instance.Spec.Nodes) > 0 {
		cl = append(cl, *condition.UnknownCondition(NodeSetBareMetalProvisionReadyCondition, condition.InitReason, condition.InitReason))
	}

	instance.Status.Conditions.Init(&cl)
}

// GetAnsibleEESpec - get the fields that will be passed to AEE Job
func (instance OpenStackDataPlaneNodeSet) GetAnsibleEESpec() AnsibleEESpec {
	return AnsibleEESpec{
		NetworkAttachments: instance.Spec.NetworkAttachments,
		ExtraMounts:        instance.Spec.NodeTemplate.ExtraMounts,
		Env:                instance.Spec.Env,
		AnsibleEEResources: instance.Spec.AnsibleEEResources,
		ServiceAccountName: instance.Name,
	}
}

// ContainerImageDefaults - the hardcoded defaults which are the last fallback
// if no values are set elsewhere.
var ContainerImageDefaults = openstackv1.ContainerImages{
	ContainerTemplate: openstackv1.ContainerTemplate{
		AgentImage:     getStrPtr("quay.io/openstack-k8s-operators/openstack-baremetal-operator-agent:current-podified"),
		AnsibleeeImage: getStrPtr("quay.io/openstack-k8s-operators/openstack-ansibleee-runner:latest"),
		ApacheImage:    getStrPtr("registry.redhat.io/ubi10/httpd-24:latest"),
		EdpmFrrImage:   getStrPtr("quay.io/openstack-s2i-containers/openstack-frr:master-latest"),
		// Deprecated: EdpmIscsidImage is no longer used. iscsid now runs on the host instead of in a container.
		EdpmIscsidImage: getStrPtr("quay.io/podified-antelope-centos9/openstack-iscsid:current-podified"),
		// Deprecated: EdpmLogrotateCrondImage is no longer used. logrotate-crond has been removed.
		EdpmLogrotateCrondImage:       getStrPtr("quay.io/podified-antelope-centos9/openstack-cron:current-podified"),
		EdpmNeutronDhcpAgentImage:     getStrPtr("quay.io/openstack-s2i-containers/openstack-neutron-dhcp-agent:master-latest"),
		EdpmNeutronMetadataAgentImage: getStrPtr("quay.io/openstack-s2i-containers/openstack-neutron-metadata-agent-ovn:master-latest"),
		EdpmNeutronOvnAgentImage:      getStrPtr("quay.io/openstack-s2i-containers/openstack-neutron-ovn-agent:master-latest"),
		EdpmNeutronSriovAgentImage:    getStrPtr("quay.io/openstack-s2i-containers/openstack-neutron-sriov-agent:master-latest"),
		// Deprecated: EdpmMultipathdImage is no longer used. multipathd now runs on the host instead of in a container.
		EdpmMultipathdImage:    getStrPtr("quay.io/podified-antelope-centos9/openstack-multipathd:current-podified"),
		CyborgAgentImage:       getStrPtr("quay.io/openstack-s2i-containers/openstack-cyborg-agent:master-latest"),
		NovaComputeImage:       getStrPtr("quay.io/openstack-s2i-containers/openstack-nova-compute:master-latest"),
		OvnControllerImage:     getStrPtr("quay.io/openstack-s2i-containers/openstack-ovn-controller:master-latest"),
		EdpmOvnBgpAgentImage:   getStrPtr("quay.io/podified-antelope-centos9/openstack-ovn-bgp-agent:current-podified"),
		CeilometerComputeImage: getStrPtr("quay.io/openstack-s2i-containers/openstack-ceilometer-compute:master-latest"),
		CeilometerIpmiImage:    getStrPtr("quay.io/openstack-s2i-containers/openstack-ceilometer-compute:master-latest"),
		EdpmNodeExporterImage:  getStrPtr("quay.io/prometheus/node-exporter:v1.5.0"),
		// Deprecated: EdpmKeplerImage is no longer used. Kepler has been removed from the telemetry stack.
		EdpmKeplerImage:               getStrPtr("quay.io/sustainable_computing_io/kepler:release-0.7.12"),
		EdpmPodmanExporterImage:       getStrPtr("quay.io/openstack-k8s-operators/prometheus-podman-exporter:latest"),
		OpenstackNetworkExporterImage: getStrPtr("quay.io/openstack-k8s-operators/openstack-network-exporter:current-podified"),
		OsContainerImage:              getStrPtr("quay.io/podified-antelope-centos9/edpm-hardened-uefi:current-podified"),
		OsBootcContainerImage:         getStrPtr("quay.io/openstack-k8s-operators/edpm-bootc:latest-qcow2"),
		SwiftAccountImage:             getStrPtr("quay.io/openstack-s2i-containers/openstack-swift-account:master-latest"),
		SwiftContainerImage:           getStrPtr("quay.io/openstack-s2i-containers/openstack-swift-container:master-latest"),
		SwiftObjectImage:              getStrPtr("quay.io/openstack-s2i-containers/openstack-swift-object:master-latest"),
		SwiftProxyImage:               getStrPtr("quay.io/openstack-s2i-containers/openstack-swift-proxy-server:master-latest"),
	}}

// ContainerImages - the values if no OpenStackVersion is used
var ContainerImages openstackv1.ContainerImages

// SetupDefaults - initializes any CRD field defaults based on environment variables
// called from main.go
func SetupDefaults() {
	// Acquire environmental defaults and initialize dataplane defaults with them
	ContainerImages = openstackv1.ContainerImages{
		ContainerTemplate: openstackv1.ContainerTemplate{
			AgentImage:     getImageDefault("RELATED_IMAGE_AGENT_IMAGE_URL_DEFAULT", ContainerImageDefaults.AgentImage),
			AnsibleeeImage: getImageDefault("RELATED_IMAGE_ANSIBLEEE_IMAGE_URL_DEFAULT", ContainerImageDefaults.AnsibleeeImage),
			ApacheImage:    getImageDefault("RELATED_IMAGE_APACHE_IMAGE_URL_DEFAULT", ContainerImageDefaults.ApacheImage),
			EdpmFrrImage:   getImageDefault("RELATED_IMAGE_EDPM_FRR_IMAGE_URL_DEFAULT", ContainerImageDefaults.EdpmFrrImage),
			// Deprecated: EdpmIscsidImage is no longer used. iscsid now runs on the host instead of in a container.
			EdpmIscsidImage: getImageDefault("RELATED_IMAGE_EDPM_ISCSID_IMAGE_URL_DEFAULT", ContainerImageDefaults.EdpmIscsidImage),
			// Deprecated: EdpmLogrotateCrondImage is no longer used. logrotate-crond has been removed.
			EdpmLogrotateCrondImage: getImageDefault("RELATED_IMAGE_EDPM_LOGROTATE_CROND_IMAGE_URL_DEFAULT", ContainerImageDefaults.EdpmLogrotateCrondImage),
			// Deprecated: EdpmMultipathdImage is no longer used. multipathd now runs on the host instead of in a container.
			EdpmMultipathdImage:           getImageDefault("RELATED_IMAGE_EDPM_MULTIPATHD_IMAGE_URL_DEFAULT", ContainerImageDefaults.EdpmMultipathdImage),
			EdpmNeutronDhcpAgentImage:     getImageDefault("RELATED_IMAGE_EDPM_NEUTRON_DHCP_AGENT_IMAGE_URL_DEFAULT", ContainerImageDefaults.EdpmNeutronDhcpAgentImage),
			EdpmNeutronMetadataAgentImage: getImageDefault("RELATED_IMAGE_EDPM_NEUTRON_METADATA_AGENT_IMAGE_URL_DEFAULT", ContainerImageDefaults.EdpmNeutronMetadataAgentImage),
			EdpmNeutronOvnAgentImage:      getImageDefault("RELATED_IMAGE_EDPM_NEUTRON_OVN_AGENT_IMAGE_URL_DEFAULT", ContainerImageDefaults.EdpmNeutronOvnAgentImage),
			EdpmNeutronSriovAgentImage:    getImageDefault("RELATED_IMAGE_EDPM_NEUTRON_SRIOV_AGENT_IMAGE_URL_DEFAULT", ContainerImageDefaults.EdpmNeutronSriovAgentImage),
			EdpmNodeExporterImage:         getImageDefault("RELATED_IMAGE_EDPM_NODE_EXPORTER_IMAGE_URL_DEFAULT", ContainerImageDefaults.EdpmNodeExporterImage),
			//nolint:staticcheck // SA1019: Intentionally using deprecated field for backward compatibility
			EdpmKeplerImage:               getImageDefault("RELATED_IMAGE_EDPM_KEPLER_IMAGE_URL_DEFAULT", ContainerImageDefaults.EdpmKeplerImage),
			EdpmPodmanExporterImage:       getImageDefault("RELATED_IMAGE_EDPM_PODMAN_EXPORTER_IMAGE_URL_DEFAULT", ContainerImageDefaults.EdpmPodmanExporterImage),
			OpenstackNetworkExporterImage: getImageDefault("RELATED_IMAGE_OPENSTACK_NETWORK_EXPORTER_IMAGE_URL_DEFAULT", ContainerImageDefaults.OpenstackNetworkExporterImage),
			EdpmOvnBgpAgentImage:          getImageDefault("RELATED_IMAGE_EDPM_OVN_BGP_AGENT_IMAGE_URL_DEFAULT", ContainerImageDefaults.EdpmOvnBgpAgentImage),
			CeilometerComputeImage:        getImageDefault("RELATED_IMAGE_CEILOMETER_COMPUTE_IMAGE_URL_DEFAULT", ContainerImageDefaults.CeilometerComputeImage),
			CeilometerIpmiImage:           getImageDefault("RELATED_IMAGE_CEILOMETER_COMPUTE_IMAGE_URL_DEFAULT", ContainerImageDefaults.CeilometerIpmiImage),
			CyborgAgentImage:              getImageDefault("RELATED_IMAGE_CYBORG_AGENT_IMAGE_URL_DEFAULT", ContainerImageDefaults.CyborgAgentImage),
			NovaComputeImage:              getImageDefault("RELATED_IMAGE_NOVA_COMPUTE_IMAGE_URL_DEFAULT", ContainerImageDefaults.NovaComputeImage),
			OvnControllerImage:            getImageDefault("RELATED_IMAGE_OVN_CONTROLLER_IMAGE_URL_DEFAULT", ContainerImageDefaults.OvnControllerImage),
			OsContainerImage:              getImageDefault("RELATED_IMAGE_OS_CONTAINER_IMAGE_URL_DEFAULT", ContainerImageDefaults.OsContainerImage),
			OsBootcContainerImage:         getImageDefault("RELATED_IMAGE_OS_BOOTC_CONTAINER_IMAGE_URL_DEFAULT", ContainerImageDefaults.OsBootcContainerImage),
			SwiftAccountImage:             getImageDefault("RELATED_IMAGE_SWIFT_ACCOUNT_IMAGE_URL_DEFAULT", ContainerImageDefaults.SwiftAccountImage),
			SwiftContainerImage:           getImageDefault("RELATED_IMAGE_SWIFT_CONTAINER_IMAGE_URL_DEFAULT", ContainerImageDefaults.SwiftContainerImage),
			SwiftObjectImage:              getImageDefault("RELATED_IMAGE_SWIFT_OBJECT_IMAGE_URL_DEFAULT", ContainerImageDefaults.SwiftObjectImage),
			SwiftProxyImage:               getImageDefault("RELATED_IMAGE_SWIFT_PROXY_IMAGE_URL_DEFAULT", ContainerImageDefaults.SwiftProxyImage),
		},
	}
}

func getImageDefault(envVar string, defaultImage *string) *string {
	d := util.GetEnvVar(envVar, *defaultImage)
	return &d
}

func getStrPtr(in string) *string {
	return &in
}

// duplicateNodeCheck checks the NodeSetList for pre-existing nodes. If the user is trying to redefine an
// existing node, we will return an error and block resource creation.
func (r *OpenStackDataPlaneNodeSetSpec) duplicateNodeCheck(nodeSetList *OpenStackDataPlaneNodeSetList, nodesetName string) (errors field.ErrorList) {
	existingNodeNames := make([]string, 0)
	for _, nodeSet := range nodeSetList.Items {
		if nodeSet.ObjectMeta.Name == nodesetName {
			continue
		}
		for _, node := range nodeSet.Spec.Nodes {
			existingNodeNames = append(existingNodeNames, node.HostName)
			if node.Ansible.AnsibleHost != "" {
				existingNodeNames = append(existingNodeNames, node.Ansible.AnsibleHost)
			}
		}

	}

	for _, newNode := range r.Nodes {
		if slices.Contains(existingNodeNames, newNode.HostName) || slices.Contains(existingNodeNames, newNode.Ansible.AnsibleHost) {
			errors = append(errors, field.Invalid(
				field.NewPath("spec").Child("nodes"),
				newNode,
				fmt.Sprintf("node %s already exists in another cluster", newNode.HostName)))
		} else {
			existingNodeNames = append(existingNodeNames, newNode.HostName)
			if newNode.Ansible.AnsibleHost != "" {
				existingNodeNames = append(existingNodeNames, newNode.Ansible.AnsibleHost)
			}
		}
	}
	return
}

// ValidateTLS compares TLS settings of control plane and data plane.
// If control plane name is specified attempt to retrieve it,
// otherwise get any control plane in the namespace
func (r *OpenStackDataPlaneNodeSetSpec) ValidateTLS(ctx context.Context, namespace string, reconcilerClient client.Client) error {
	var err error
	controlPlanes := openstackv1.OpenStackControlPlaneList{}
	opts := client.ListOptions{
		Namespace: namespace,
	}

	// Attempt to get list of all ControlPlanes fail if that isn't possible
	if err = reconcilerClient.List(ctx, &controlPlanes, &opts); err != nil {
		return err
	}
	// Verify TLS status of control plane only if there is a single one
	// otherwise proceed without verification
	if len(controlPlanes.Items) == 1 {
		controlPlane := controlPlanes.Items[0]
		fieldErr := r.TLSMatch(controlPlane)
		if fieldErr != nil {
			err = fmt.Errorf("%s", fieldErr.Error())
		}
	}

	return err
}

// TLSMatch checks if TLS flags match in control plane ingress, pods and data plane
func (r *OpenStackDataPlaneNodeSetSpec) TLSMatch(controlPlane openstackv1.OpenStackControlPlane) *field.Error {

	if controlPlane.Spec.TLS.PodLevel.Enabled != r.TLSEnabled {

		return field.Forbidden(
			field.NewPath("spec.tlsEnabled"),
			fmt.Sprintf(
				"TLS settings on Data Plane node set and Control Plane %s do not match, Node set: %t Control Plane PodLevel: %t",
				controlPlane.Name,
				r.TLSEnabled,
				controlPlane.Spec.TLS.PodLevel.Enabled))
	}
	return nil
}
