/*
Copyright 2022.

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
	"fmt"

	configv1 "github.com/openshift/api/config/v1"

	barbicanv1 "github.com/openstack-k8s-operators/barbican-operator/api/v1beta1"
	cinderv1 "github.com/openstack-k8s-operators/cinder-operator/api/v1beta1"
	designatev1 "github.com/openstack-k8s-operators/designate-operator/api/v1beta1"
	glancev1 "github.com/openstack-k8s-operators/glance-operator/api/v1beta1"
	heatv1 "github.com/openstack-k8s-operators/heat-operator/api/v1beta1"
	horizonv1 "github.com/openstack-k8s-operators/horizon-operator/api/v1beta1"
	memcachedv1 "github.com/openstack-k8s-operators/infra-operator/apis/memcached/v1beta1"
	networkv1 "github.com/openstack-k8s-operators/infra-operator/apis/network/v1beta1"
	rabbitmqv1 "github.com/openstack-k8s-operators/infra-operator/apis/rabbitmq/v1beta1"
	redisv1 "github.com/openstack-k8s-operators/infra-operator/apis/redis/v1beta1"
	topologyv1 "github.com/openstack-k8s-operators/infra-operator/apis/topology/v1beta1"
	ironicv1 "github.com/openstack-k8s-operators/ironic-operator/api/v1beta1"
	keystonev1 "github.com/openstack-k8s-operators/keystone-operator/api/v1beta1"
	condition "github.com/openstack-k8s-operators/lib-common/modules/common/condition"
	"github.com/openstack-k8s-operators/lib-common/modules/common/route"
	"github.com/openstack-k8s-operators/lib-common/modules/common/service"
	"github.com/openstack-k8s-operators/lib-common/modules/common/tls"
	"github.com/openstack-k8s-operators/lib-common/modules/storage"
	manilav1 "github.com/openstack-k8s-operators/manila-operator/api/v1beta1"
	mariadbv1 "github.com/openstack-k8s-operators/mariadb-operator/api/v1beta1"
	neutronv1 "github.com/openstack-k8s-operators/neutron-operator/api/v1beta1"
	cyborgv1 "github.com/openstack-k8s-operators/nova-operator/api/cyborg/v1beta1"
	novav1 "github.com/openstack-k8s-operators/nova-operator/api/nova/v1beta1"
	placementv1 "github.com/openstack-k8s-operators/nova-operator/api/placement/v1beta1"
	octaviav1 "github.com/openstack-k8s-operators/octavia-operator/api/v1beta1"
	"github.com/openstack-k8s-operators/openstack-operator/api/client/v1beta1"
	ovnv1 "github.com/openstack-k8s-operators/ovn-operator/api/v1beta1"
	swiftv1 "github.com/openstack-k8s-operators/swift-operator/api/v1beta1"
	telemetryv1 "github.com/openstack-k8s-operators/telemetry-operator/api/v1beta1"
	watcherv1 "github.com/openstack-k8s-operators/watcher-operator/api/v1beta1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// IngressCaName -
	IngressCaName = tls.DefaultCAPrefix + string(service.EndpointPublic)
	// InternalCaName -
	InternalCaName = tls.DefaultCAPrefix + string(service.EndpointInternal)
	// OvnDbCaName -
	OvnDbCaName = tls.DefaultCAPrefix + "ovn"
	// LibvirtCaName -
	LibvirtCaName = tls.DefaultCAPrefix + "libvirt"

	// GlanceName - Default Glance name
	GlanceName = "glance"
	// CinderName - Default Cinder name
	CinderName = "cinder"

	// DeploymentStageAnnotation - Annotation key for controlling deployment stages
	DeploymentStageAnnotation = "core.openstack.org/deployment-stage"
	// DeploymentStageInfrastructureOnly - Annotation value to pause after infrastructure deployment
	DeploymentStageInfrastructureOnly = "infrastructure-only"
)

// OpenStackControlPlaneSpec defines the desired state of OpenStackControlPlane
type OpenStackControlPlaneSpec struct {

	// +kubebuilder:validation:Required
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:io.kubernetes:Secret"}
	// Secret - FIXME: make this optional
	Secret string `json:"secret"`

	// +kubebuilder:validation:Required
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:io.kubernetes:StorageClass"}
	// StorageClass -
	StorageClass string `json:"storageClass"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// NodeSelector to target subset of worker nodes running control plane services
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:default={ingress: {enabled: true, ca: {duration: "87600h"}, cert: {duration: "43800h"}}, podLevel: {enabled: true, internal:{ca: {duration: "87600h"}, cert: {duration: "43800h"}}, libvirt: {ca: {duration: "87600h"}, cert: {duration: "43800h"}}, ovn: {ca: {duration: "87600h"}, cert: {duration: "43800h"}}}}
	// TLS - Parameters related to the TLS
	TLS TLSSection `json:"tls"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// DNS - Parameters related to the DNSMasq service
	DNS DNSMasqSection `json:"dns,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Keystone - Parameters related to the Keystone service
	Keystone KeystoneSection `json:"keystone,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Placement - Parameters related to the Placement service
	Placement PlacementSection `json:"placement,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Glance - Parameters related to the Glance service
	Glance GlanceSection `json:"glance,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Cinder - Parameters related to the Cinder service
	Cinder CinderSection `json:"cinder,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Galera - Parameters related to the Galera services
	Galera GaleraSection `json:"galera,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Rabbitmq - Parameters related to the Rabbitmq service
	Rabbitmq RabbitmqSection `json:"rabbitmq,omitempty"`

	// +kubebuilder:validation:Optional
	// MessagingBus configuration (username, vhost, and cluster) for RPC communication.
	// This is the default configuration for all services.
	// Individual services can override by setting their own Template.MessagingBus.
	MessagingBus *rabbitmqv1.RabbitMqConfig `json:"messagingBus,omitempty"`

	// +kubebuilder:validation:Optional
	// NotificationsBusInstance - the name of RabbitMQ Cluster CR to select a Messaging
	// Bus Service instance used by all services that produce or consume notifications.
	// Avoid colocating it with RabbitMQ services used for PRC.
	// That instance will be pushed down for services, unless overriden in templates.
	// Deprecated: Use NotificationsBus.Cluster instead
	NotificationsBusInstance *string `json:"notificationsBusInstance,omitempty"`

	// +kubebuilder:validation:Optional
	// NotificationsBus configuration (username, vhost, and cluster) for notifications.
	// This is the default configuration for all services.
	// Individual services can override by setting their own Template.NotificationsBus.
	// Avoid colocating with MessagingBus used for RPC.
	NotificationsBus *rabbitmqv1.RabbitMqConfig `json:"notificationsBus,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Memcached - Parameters related to the Memcached service
	Memcached MemcachedSection `json:"memcached,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Ovn - Overrides to use when creating the OVN Services
	Ovn OvnSection `json:"ovn,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Neutron - Overrides to use when creating the Neutron Service
	Neutron NeutronSection `json:"neutron,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Nova - Parameters related to the Nova services
	Nova NovaSection `json:"nova,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Heat - Parameters related to the Heat services
	Heat HeatSection `json:"heat,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Ironic - Parameters related to the Ironic services
	Ironic IronicSection `json:"ironic,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Manila - Parameters related to the Manila service
	Manila ManilaSection `json:"manila,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Horizon - Parameters related to the Horizon services
	Horizon HorizonSection `json:"horizon,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Telemetry - Parameters related to the OpenStack Telemetry services
	Telemetry TelemetrySection `json:"telemetry,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Swift - Parameters related to the Swift service
	Swift SwiftSection `json:"swift,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Octavia - Parameters related to the Octavia service
	Octavia OctaviaSection `json:"octavia,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Designate - Parameters related to the Designate service
	Designate DesignateSection `json:"designate,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Barbican - Parameters related to the Barbican service
	Barbican BarbicanSection `json:"barbican,omitempty"`

	// Redis - Parameters related to the Redis service
	Redis RedisSection `json:"redis,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec,displayName="OpenStack Client"
	// OpenStackClient - Parameters related to the OpenStackClient
	OpenStackClient OpenStackClientSection `json:"openstackclient,omitempty"`

	// ExtraMounts containing conf files and credentials that should be provided
	// to the underlying operators.
	// This struct can be defined in the top level CR and propagated to the
	// underlying operators that accept it in their API (e.g., cinder/glance).
	// However, if extraVolumes are specified within the single operator
	// template Section, the globally defined ExtraMounts are ignored and
	// overridden for the operator which has this section already.
	ExtraMounts []OpenStackExtraVolMounts `json:"extraMounts,omitempty"`

	// +kubebuilder:validation:Optional
	// TopologyRef to apply the Topology defined by the associated CR referenced
	// by name
	TopologyRef *topologyv1.TopoRef `json:"topologyRef,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Watcher - Parameters related to the Watcher service
	Watcher WatcherSection `json:"watcher,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// ApplicationCredential - Global configuration for ApplicationCredentials.
	// Both this global section AND the per-service applicationCredential section
	// must be enabled for a service to use ApplicationCredentials.
	// If omitted, defaults to enabled=false with standard expiration/grace periods.
	ApplicationCredential ApplicationCredentialSection `json:"applicationCredential,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Cyborg - Parameters related to the Cyborg service
	Cyborg CyborgSection `json:"cyborg,omitempty"`
}

// TLSSection defines the desired state of TLS configuration
type TLSSection struct {
	// +kubebuilder:validation:optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:default={enabled: true, ca: {duration: "87600h"}, cert: {duration: "43800h"}}
	Ingress TLSIngressConfig `json:"ingress,omitempty"`

	// +kubebuilder:validation:optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:default={enabled: true, internal:{ca: {duration: "87600h"}, cert: {duration: "43800h"}}, libvirt: {ca: {duration: "87600h"}, cert: {duration: "43800h"}}, ovn: {ca: {duration: "87600h"}, cert: {duration: "43800h"}}}
	PodLevel TLSPodLevelConfig `json:"podLevel,omitempty"`

	// +kubebuilder:validation:optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Profile - The TLS security profile the OpenStack services are
	// configured with. "None" (the default) publishes nothing, so the services
	// keep lib-common's built-in defaults. "Inherit" follows whatever the
	// cluster declares on the OpenShift APIServer CR. "Intermediate" and
	// "Modern" pin that profile regardless of what the cluster declares.
	// +kubebuilder:default=None
	Profile TLSProfileType `json:"profile,omitempty"`

	// +kubebuilder:validation:optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Secret containing any additional CA certificates, which should be added to deployment pods.
	// If services get configured to use a custom cert/key, add the CA cert to validate those in this
	// CA secret.
	tls.Ca `json:",inline"`
}

// TLSProfileType - the TLS security profile the OpenStack services are
// configured with, either sourced from the cluster or named here directly.
// The named values are spelled out rather than taken from configv1 so this
// module keeps openshift/api indirect; the functional tests pin the spelling.
// "Old" is not offered, but stays reachable through "Inherit" when the
// cluster itself declares it.
// +kubebuilder:validation:Enum=None;Inherit;Intermediate;Modern
type TLSProfileType string

const (
	// TLSProfileNone - publish nothing; the services keep lib-common's defaults.
	TLSProfileNone TLSProfileType = "None"

	// TLSProfileInherit - follow the profile the cluster declares on the APIServer CR.
	TLSProfileInherit TLSProfileType = "Inherit"

	// TLSProfileIntermediate - pin the OpenShift Intermediate profile.
	TLSProfileIntermediate TLSProfileType = "Intermediate"

	// TLSProfileModern - pin the OpenShift Modern profile.
	TLSProfileModern TLSProfileType = "Modern"
)

// IsEnabled - whether a profile is requested at all. InitConditions and
// ReconcileTLSProfile have to agree on this, or an early-returning reconcile
// leaves an Unknown condition behind for a feature that is off. An unset
// value counts as None.
func (p TLSProfileType) IsEnabled() bool {
	return p != TLSProfileNone && p != ""
}

// TLSIngressConfig defines the desired state of the TLS configuration for the ingress configuration (route)
type TLSIngressConfig struct {
	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether TLS should be enabled for endpoint type
	// +kubebuilder:default=true
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	CertSection `json:",inline"`
}

// TLSPodLevelConfig defines the desired state of the TLS configuration for TLS termination at the pod level
type TLSPodLevelConfig struct {
	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether TLS should be enabled for endpoint type
	// +kubebuilder:default=true
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:default={ca: {duration: "87600h"}, cert: {duration: "43800h"}}
	// Internal - default CA used for all OpenStackControlPlane and OpenStackDataplane endpoints,
	// except OVN related CA and certs
	Internal CertSection `json:"internal"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:default={ca: {duration: "87600h"}, cert: {duration: "43800h"}}
	// Libvirt - CA used for libvirt/qemu services on OpenStackControlPlane and OpenStackDataplane
	Libvirt CertSection `json:"libvirt"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:default={ca: {duration: "87600h"}, cert: {duration: "43800h"}}
	// Ovn - CA used for all OVN services on OpenStackControlPlane and OpenStackDataplane
	Ovn CertSection `json:"ovn"`
}

// CertSection defines details for CA config and its certs
type CertSection struct {
	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:default={duration: "43800h"}
	// Cert - defines details for cert config
	Cert CertConfig `json:"cert"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:default={duration: "87600h"}
	// Ca - defines details for CA cert config
	Ca CACertConfig `json:"ca"`
}

// CACertConfig defines details for ca cert configs
type CACertConfig struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="87600h"
	// The requested 'duration' (i.e. lifetime) of the Certificate.
	// The Certificate will be renewed either 2/3 through its duration or
	// `renewBefore` period before its expiry, whichever is later. Minimum
	// accepted duration is 1 hour. Value must be in units accepted by Go
	// time.ParseDuration https://golang.org/pkg/time/#ParseDuration
	Duration *metav1.Duration `json:"duration"`

	// +kubebuilder:validation:Optional
	// How long before the currently issued certificate's expiry
	// cert-manager should renew the certificate. The default is 2/3 of the
	// issued certificate's duration. Minimum accepted value is 5 minutes.
	// Value must be in units accepted by Go time.ParseDuration
	// https://golang.org/pkg/time/#ParseDuration
	RenewBefore *metav1.Duration `json:"renewBefore,omitempty"`

	// +kubebuilder:validation:Optional
	// CustomIssuer - use pre-created issue for this CA. No CA and issure is being created
	// the CA cert and chain needs to be added using the CaBundleSecretName.
	CustomIssuer *string `json:"customIssuer,omitempty"`
}

// CertConfig defines details for cert configs
type CertConfig struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="43800h"
	// The requested 'duration' (i.e. lifetime) of the Certificate.
	// The Certificate will be renewed either 2/3 through its duration or
	// `renewBefore` period before its expiry, whichever is later. Minimum
	// accepted duration is 1 hour. Value must be in units accepted by Go
	// time.ParseDuration https://golang.org/pkg/time/#ParseDuration
	Duration *metav1.Duration `json:"duration"`

	// +kubebuilder:validation:Optional
	// How long before the currently issued certificate's expiry
	// cert-manager should renew the certificate. The default is 2/3 of the
	// issued certificate's duration. Minimum accepted value is 5 minutes.
	// Value must be in units accepted by Go time.ParseDuration
	// https://golang.org/pkg/time/#ParseDuration
	RenewBefore *metav1.Duration `json:"renewBefore,omitempty"`
}

// DNSMasqSection defines the desired state of DNSMasq service
type DNSMasqSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether DNSMasq service should be deployed and managed
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating the DNSMasq service
	Template *networkv1.DNSMasqSpecCore `json:"template,omitempty"`
}

// KeystoneSection defines the desired state of Keystone service
type KeystoneSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether Keystone service should be deployed and managed
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating the Keystone service
	Template *keystonev1.KeystoneAPISpecCore `json:"template,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// APIOverride, provides the ability to override the generated manifest of several child resources.
	APIOverride Override `json:"apiOverride,omitempty"`
}

// Override to override the generated manifest of several child resources.
type Override struct {
	// +kubebuilder:validation:Optional
	// Route overrides to use when creating the public service endpoint
	Route *route.OverrideSpec `json:"route,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// TLS - overrides tls parameters for public endpoint
	TLS *TLSServiceOverride `json:"tls,omitempty"`
}

// TLSServiceOverride overrides tls parameters for public endpoint
type TLSServiceOverride struct {
	// +kubebuilder:validation:Optional
	// Name of a Secret in the same Namespace as the service, containing the server's private key, public certificate
	// and CA certificate for TLS.
	// The Secret must store these as tls.key, tls.crt and ca.crt respectively.
	SecretName string `json:"secretName,omitempty"`
}

// PlacementSection defines the desired state of Placement service
type PlacementSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether Placement service should be deployed and managed
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating the Placement API
	Template *placementv1.PlacementAPISpecCore `json:"template,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// APIOverride, provides the ability to override the generated manifest of several child resources.
	APIOverride Override `json:"apiOverride,omitempty"`

	// ApplicationCredential allows service-specific overrides of the global AC configuration.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredential *ServiceAppCredSection `json:"applicationCredential"`
}

// GlanceSection defines the desired state of Glance service
type GlanceSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether Glance service should be deployed and managed
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating the Glance Service
	Template *glancev1.GlanceSpecCore `json:"template,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// APIOverride, provides the ability to override the generated manifest of several child resources.
	APIOverride map[string]Override `json:"apiOverrides,omitempty"`

	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	// UniquePodNames - Use a unique prefix for glance CRs to have unique pod names.
	// Convenient to avoid podname (and thus hostname) collision between different deployments.
	// Useful for CI jobs as well as preproduction and production environments that use the same storage backend, etc.
	UniquePodNames bool `json:"uniquePodNames"`

	// +kubebuilder:validation:Optional
	// ServiceName - Cached service name for Glance CR. Set automatically when UniquePodNames is enabled.
	// This field preserves the service name (with UID suffix) across reconciliations and restores,
	// ensuring consistent resource naming even when the CR is recreated. Should not be manually set.
	ServiceName string `json:"serviceName,omitempty"`

	// ApplicationCredential allows service-specific overrides of the global AC configuration.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredential *ServiceAppCredSection `json:"applicationCredential"`
}

// CinderSection defines the desired state of Cinder service
type CinderSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether Cinder service should be deployed and managed
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating Cinder Resources
	Template *cinderv1.CinderSpecCore `json:"template,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// APIOverride, provides the ability to override the generated manifest of several child resources.
	APIOverride Override `json:"apiOverride,omitempty"`

	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	// UniquePodNames - Use a unique prefix for cinder CRs to have unique pod names.
	// Convenient to avoid podname (and thus hostname) collision between different deployments.
	// Useful for CI jobs as well as preproduction and production environments that use the same storage backend, etc.
	UniquePodNames bool `json:"uniquePodNames"`

	// +kubebuilder:validation:Optional
	// ServiceName - Cached service name for Cinder CR. Set automatically when UniquePodNames is enabled.
	// This field preserves the service name (with UID suffix) across reconciliations and restores,
	// ensuring consistent resource naming even when the CR is recreated. Should not be manually set.
	ServiceName string `json:"serviceName,omitempty"`

	// ApplicationCredential allows service-specific overrides of the global AC configuration.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredential *ServiceAppCredSection `json:"applicationCredential"`
}

// GaleraSection defines the desired state of Galera services
type GaleraSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether Galera services should be deployed and managed
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Templates - Overrides to use when creating the Galera databases
	Templates *map[string]mariadbv1.GaleraSpecCore `json:"templates,omitempty"`
}

// RabbitmqSection defines the desired state of RabbitMQ service
type RabbitmqSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether RabbitMQ services should be deployed and managed
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Templates - Overrides to use when creating the Rabbitmq clusters
	Templates *map[string]rabbitmqv1.RabbitMqSpecCore `json:"templates"`
}

// MemcachedSection defines the desired state of Memcached services
type MemcachedSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether Memcached services should be deployed and managed
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Templates - Overrides to use when creating the Memcached databases
	Templates *map[string]memcachedv1.MemcachedSpecCore `json:"templates,omitempty"`
}

// OvnSection defines the desired state of OVN services
type OvnSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether OVN services should be deployed and managed
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating the OVN services
	Template *OvnResources `json:"template,omitempty"`
}

// OvnResources defines the desired state of OVN services
type OvnResources struct {
	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// OVNDBCluster - Overrides to use when creating the OVNDBCluster services
	OVNDBCluster map[string]ovnv1.OVNDBClusterSpecCore `json:"ovnDBCluster,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// OVNNorthd - Overrides to use when creating the OVNNorthd service
	OVNNorthd ovnv1.OVNNorthdSpecCore `json:"ovnNorthd,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// OVNController - Overrides to use when creating the OVNController service
	OVNController ovnv1.OVNControllerSpecCore `json:"ovnController,omitempty"`
}

// NeutronSection defines the desired state of Neutron service
type NeutronSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether Neutron service should be deployed and managed
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating the Neutron Service
	Template *neutronv1.NeutronAPISpecCore `json:"template,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// APIOverride, provides the ability to override the generated manifest of several child resources.
	APIOverride Override `json:"apiOverride,omitempty"`

	// ApplicationCredential allows service-specific overrides of the global AC configuration.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredential *ServiceAppCredSection `json:"applicationCredential"`
}

// NovaSection defines the desired state of Nova services
type NovaSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether Nova services should be deployed and managed
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating the Nova services
	Template *novav1.NovaSpecCore `json:"template,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// APIOverride, provides the ability to override the generated manifest of several child resources.
	APIOverride Override `json:"apiOverride,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// CellOverride, provides the ability to override the generated manifest of several child resources
	// for a nova cell. cell0 never have compute nodes and therefore it won't have a noVNCProxy deployed.
	// Providing an override for cell0 noVNCProxy does not have an effect.
	CellOverride map[string]NovaCellOverrideSpec `json:"cellOverride,omitempty"`

	// ApplicationCredential allows service-specific overrides of the global AC configuration.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredential *ServiceAppCredSection `json:"applicationCredential"`
}

// NovaCellOverrideSpec to override the generated manifest of several child resources.
type NovaCellOverrideSpec struct {
	// +kubebuilder:validation:Optional
	NoVNCProxy Override `json:"noVNCProxy,omitempty"`
}

// HeatSection defines the desired state of Heat services
type HeatSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether Heat services should be deployed and managed
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating the Heat services
	Template *heatv1.HeatSpecCore `json:"template,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// APIOverride, provides the ability to override the generated manifest of several child resources.
	APIOverride Override `json:"apiOverride,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// CfnAPIOverride, provides the ability to override the generated manifest of several child resources.
	CfnAPIOverride Override `json:"cfnAPIOverride,omitempty"`

	// ApplicationCredential allows service-specific overrides of the global AC configuration.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredential *ServiceAppCredSection `json:"applicationCredential"`
}

// IronicSection defines the desired state of Ironic services
type IronicSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether Ironic services should be deployed and managed
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating the Ironic services
	Template *ironicv1.IronicSpecCore `json:"template,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// APIOverride, provides the ability to override the generated manifest of several child resources.
	APIOverride Override `json:"apiOverride,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// InspectorOverride, provides the ability to override the generated manifest of several child resources.
	InspectorOverride Override `json:"inspectorOverride,omitempty"`

	// ApplicationCredential allows service-specific overrides of the global AC configuration.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredential *ServiceAppCredSection `json:"applicationCredential"`
}

// ManilaSection defines the desired state of Manila service
type ManilaSection struct {
	// +kubebuilder:validation:Optional
	// Enabled - Whether Manila service should be deployed and managed
	// +kubebuilder:default=false
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating Manila Resources
	Template *manilav1.ManilaSpecCore `json:"template,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// APIOverride, provides the ability to override the generated manifest of several child resources.
	APIOverride Override `json:"apiOverride,omitempty"`

	// ApplicationCredential allows service-specific overrides of the global AC configuration.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredential *ServiceAppCredSection `json:"applicationCredential"`
}

// HorizonSection defines the desired state of Horizon services
type HorizonSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	// Enabled - Whether Horizon services should be deployed and managed
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating the Horizon services
	Template *horizonv1.HorizonSpecCore `json:"template,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// APIOverride, provides the ability to override the generated manifest of several child resources.
	APIOverride Override `json:"apiOverride,omitempty"`
}

// TelemetrySection defines the desired state of OpenStack Telemetry services
type TelemetrySection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether OpenStack Telemetry services should be deployed and managed
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating the OpenStack Telemetry services
	Template *telemetryv1.TelemetrySpecCore `json:"template,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// AodhAPIOverride, provides the ability to override the generated manifest of several child resources.
	AodhAPIOverride Override `json:"aodhApiOverride,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// CloudKittyAPIOverride, provides the ability to override the generated manifest of several child resources.
	CloudKittyAPIOverride Override `json:"cloudKittyApiOverride,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// AetosOverride, provides the ability to override the generated manifest of several child resources.
	AetosOverride Override `json:"aetosOverride,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// PrometheusOverride, provides the ability to override the generated manifest of several child resources.
	PrometheusOverride Override `json:"prometheusOverride,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// AlertmanagerOverride, provides the ability to override the generated manifest of several child resources.
	AlertmanagerOverride Override `json:"alertmanagerOverride,omitempty"`

	// ApplicationCredentialAetos allows service-specific overrides of the global AC configuration for Aetos.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredentialAetos *ServiceAppCredSection `json:"applicationCredentialAetos"`

	// ApplicationCredentialCeilometer allows service-specific overrides of the global AC configuration for Ceilometer.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredentialCeilometer *ServiceAppCredSection `json:"applicationCredentialCeilometer"`

	// ApplicationCredentialAodh allows service-specific overrides of the global AC configuration for Aodh.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredentialAodh *ServiceAppCredSection `json:"applicationCredentialAodh"`

	// ApplicationCredentialCloudKitty allows service-specific overrides of the global AC configuration for CloudKitty.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredentialCloudKitty *ServiceAppCredSection `json:"applicationCredentialCloudKitty"`
}

// SwiftSection defines the desired state of Swift service
type SwiftSection struct {
	// +kubebuilder:validation:Optional
	// Enabled - Whether Swift service should be deployed and managed
	// +kubebuilder:default=true
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating Swift Resources
	Template *swiftv1.SwiftSpecCore `json:"template,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// ProxyOverride, provides the ability to override the generated manifest of several child resources.
	ProxyOverride Override `json:"proxyOverride,omitempty"`

	// ApplicationCredential allows service-specific overrides of the global AC configuration.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredential *ServiceAppCredSection `json:"applicationCredential"`
}

// OctaviaSection defines the desired state of the Octavia service
type OctaviaSection struct {
	// +kubebuilder:validation:Optional
	// Enabled - Whether the Octavia service should be deployed and managed
	// +kubebuilder:default=false
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	Enabled bool `json:"enabled"`

	// +kubebuilder:valdiation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating Octavia Resources
	Template *octaviav1.OctaviaSpecCore `json:"template,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// APIOverride, provides the ability to override the generated manifest of several child resources.
	APIOverride Override `json:"apiOverride,omitempty"`

	// ApplicationCredential allows service-specific overrides of the global AC configuration.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredential *ServiceAppCredSection `json:"applicationCredential"`
}

// DesignateSection defines the desired state of the Designate service
type DesignateSection struct {
	// +kubebuilder:validation:Optional
	// Enabled - Whether the Designate service should be deployed and managed
	// +kubebuilder:default=false
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	Enabled bool `json:"enabled"`

	// +kubebuilder:valdiation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating Designate Resources
	Template *designatev1.DesignateSpecCore `json:"template,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// APIOverride, provides the ability to override the generated manifest of several child resources.
	APIOverride Override `json:"apiOverride,omitempty"`

	// ApplicationCredential allows service-specific overrides of the global AC configuration.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredential *ServiceAppCredSection `json:"applicationCredential"`
}

// BarbicanSection defines the desired state of Barbican service
type BarbicanSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=true
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether Barbican service should be deployed and managed
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating the Barbican Service
	Template *barbicanv1.BarbicanSpecCore `json:"template,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// APIOverride, provides the ability to override the generated manifest of several child resources.
	APIOverride Override `json:"apiOverride,omitempty"`

	// ApplicationCredential allows service-specific overrides of the global AC configuration.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredential *ServiceAppCredSection `json:"applicationCredential"`
}

// RedisSection defines the desired state of the Redis service
type RedisSection struct {
	// +kubebuilder:validation:Optional
	// Enabled - Whether the Redis service should be deployed and managed
	// +kubebuilder:default=false
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	//+operator-sdk:csv:customresourcedefinitions:type=spec
	// Templates - Overrides to use when creating the Redis Resources
	Templates *map[string]redisv1.RedisSpecCore `json:"templates,omitempty"`
}

// OpenStackClientSection defines the desired state of the OpenStackClient
type OpenStackClientSection struct {
	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating the OpenStackClient Resource
	Template v1beta1.OpenStackClientSpecCore `json:"template,omitempty"`
}

// WatcherSection defines the desired state of Watcher service
type WatcherSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether Watcher service should be deployed and managed
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating the Watcher service
	Template *watcherv1.WatcherSpecCore `json:"template,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// APIOverride, provides the ability to override the generated manifest of several child resources.
	APIOverride Override `json:"apiOverride,omitempty"`

	// ApplicationCredential allows service-specific overrides of the global AC configuration.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredential *ServiceAppCredSection `json:"applicationCredential"`
}

// CyborgSection defines the desired state of Cyborg service
type CyborgSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	// +operator-sdk:csv:customresourcedefinitions:type=spec,xDescriptors={"urn:alm:descriptor:com.tectonic.ui:booleanSwitch"}
	// Enabled - Whether Cyborg service should be deployed and managed
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// Template - Overrides to use when creating the Cyborg service
	Template *cyborgv1.CyborgSpecCore `json:"template,omitempty"`

	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// APIOverride, provides the ability to override the generated manifest of several child resources.
	APIOverride Override `json:"apiOverride,omitempty"`

	// ApplicationCredential allows service-specific overrides of the global AC configuration.
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	// +kubebuilder:validation:Optional
	// +nullable
	// +kubebuilder:default={enabled:false}
	ApplicationCredential *ServiceAppCredSection `json:"applicationCredential"`
}

// +kubebuilder:validation:XValidation:rule="self.gracePeriodDays < self.expirationDays",message="gracePeriodDays must be smaller than expirationDays"
// ApplicationCredentialSection defines the desired configuration for ApplicationCredentials
type ApplicationCredentialSection struct {
	// Enabled indicates whether an ApplicationCredential should be created
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	Enabled bool `json:"enabled"`

	// ExpirationDays sets the lifetime in days for the AC
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=730
	// +kubebuilder:validation:Minimum=2
	ExpirationDays *int `json:"expirationDays"`

	// GracePeriodDays sets how many days before expiration the AC should be rotated
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=364
	// +kubebuilder:validation:Minimum=1
	GracePeriodDays *int `json:"gracePeriodDays"`

	// +kubebuilder:validation:Optional
	// +kubebuilder:default={"admin","service"}
	// +kubebuilder:validation:MinItems=1
	// Roles to assign to the ApplicationCredential
	Roles []string `json:"roles"`

	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	// Whether the AC should be unrestricted
	Unrestricted *bool `json:"unrestricted"`

	// AccessRules lets supply a custom list of rules
	// If unset, no accessRules field is emitted
	// +kubebuilder:validation:Optional
	// +listType=atomic
	AccessRules []ACRule `json:"accessRules,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="!(has(self.expirationDays) && has(self.gracePeriodDays)) || self.gracePeriodDays < self.expirationDays",message="gracePeriodDays must be smaller than expirationDays"
// ServiceAppCredSection allows service-specific overrides of the global AC configuration
type ServiceAppCredSection struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=false
	Enabled bool `json:"enabled"`

	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=2
	ExpirationDays *int `json:"expirationDays,omitempty"`

	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	GracePeriodDays *int `json:"gracePeriodDays,omitempty"`

	// +kubebuilder:validation:Optional
	// Roles to assign to the ApplicationCredential
	Roles []string `json:"roles,omitempty"`

	// +kubebuilder:validation:Optional
	// Whether the AC should be unrestricted
	Unrestricted *bool `json:"unrestricted,omitempty"`

	// AccessRules lets the service override the global AccessRules if specified
	// +kubebuilder:validation:Optional
	// +listType=atomic
	AccessRules []ACRule `json:"accessRules,omitempty"`
}

// ACRule describes a single access rule for an ApplicationCredential
// +k8s:openapi-gen=true
type ACRule struct {
	// Service is the name of the service to target (e.g. "identity").
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Service string `json:"service"`
	// Path is the HTTP path (e.g. "/v3/auth/tokens").
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Path string `json:"path"`
	// Method is the HTTP method to allow (e.g. "POST").
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Method string `json:"method"`
}

// OpenStackControlPlaneStatus defines the observed state of OpenStackControlPlane
type OpenStackControlPlaneStatus struct {
	// +operator-sdk:csv:customresourcedefinitions:type=status,xDescriptors={"urn:alm:descriptor:io.kubernetes.conditions"}
	// Conditions
	Conditions condition.Conditions `json:"conditions,omitempty" optional:"true"`

	// +operator-sdk:csv:customresourcedefinitions:type=status
	// TLS
	TLS TLSStatus `json:"tls,omitempty" optional:"true"`

	// +operator-sdk:csv:customresourcedefinitions:type=status
	// DeployedVersion
	DeployedVersion *string `json:"deployedVersion,omitempty"`

	// +operator-sdk:csv:customresourcedefinitions:type=status
	// DeployedOVNVersion
	DeployedOVNVersion *string `json:"deployedOVNVersion,omitempty"`

	// ContainerImages
	ContainerImages ContainerImages `json:"containerImages,omitempty"`

	//ObservedGeneration - the most recent generation observed for this object.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// TLSStatus defines the observed state of TLS
type TLSStatus struct {
	// Profile describes the last TLS profile successfully published in the
	// openstack-ssl-profile ConfigMap.
	// +optional
	Profile *TLSProfileStatus `json:"profile,omitempty"`
	CAList  []TLSCAStatus     `json:"caList,omitempty"`
	tls.Ca  `json:",inline"`
}

// TLSProfileStatus describes the TLS profile last published for service operators.
type TLSProfileStatus struct {
	// Type is the resolved profile, never the spec selection Inherit or None.
	// +kubebuilder:validation:Enum=Old;Intermediate;Modern;Custom
	// +optional
	Type configv1.TLSProfileType `json:"type,omitempty"`

	// Source identifies whether the profile came from APIServer/cluster or the spec.
	// +kubebuilder:validation:Enum=Cluster;Spec
	// +optional
	Source string `json:"source,omitempty"`

	// MinTLSVersion is the minimum version published in the ConfigMap.
	// +kubebuilder:validation:Enum=VersionTLS10;VersionTLS11;VersionTLS12;VersionTLS13
	// +optional
	MinTLSVersion configv1.TLSProtocolVersion `json:"minTLSVersion,omitempty"`
}

// TLSCAStatus defines the observed state of TLS
type TLSCAStatus struct {
	Name    string `json:"name"`
	Expires string `json:"expires"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +operator-sdk:csv:customresourcedefinitions:displayName="OpenStack ControlPlane"
// +kubebuilder:resource:shortName=osctlplane;osctlplanes;oscp;oscps
// +kubebuilder:printcolumn:name="Status",type="string",JSONPath=".status.conditions[0].status",description="Status"
// +kubebuilder:printcolumn:name="Message",type="string",JSONPath=".status.conditions[0].message",description="Message"
// +kubebuilder:metadata:labels=backup.openstack.org/restore=true
// +kubebuilder:metadata:labels=backup.openstack.org/category=controlplane
// +kubebuilder:metadata:labels=backup.openstack.org/restore-order=30

// OpenStackControlPlane is the Schema for the openstackcontrolplanes API
type OpenStackControlPlane struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   OpenStackControlPlaneSpec   `json:"spec,omitempty"`
	Status OpenStackControlPlaneStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// OpenStackControlPlaneList contains a list of OpenStackControlPlane
type OpenStackControlPlaneList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []OpenStackControlPlane `json:"items"`
}

// OpenStackExtraVolMounts exposes additional parameters processed by the openstack-operator
// and defines the common VolMounts structure provided by the main storage module
type OpenStackExtraVolMounts struct {
	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	Name string `json:"name,omitempty"`
	// +kubebuilder:validation:Optional
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	Region string `json:"region,omitempty"`
	// +kubebuilder:validation:Required
	// +operator-sdk:csv:customresourcedefinitions:type=spec
	VolMounts []storage.VolMounts `json:"extraVol"`
}

func init() {
	SchemeBuilder.Register(&OpenStackControlPlane{}, &OpenStackControlPlaneList{})
}

// IsReady - returns true if service is ready to serve requests
func (instance OpenStackControlPlane) IsReady() bool {
	return instance.Status.Conditions.IsTrue(condition.ReadyCondition)
}

// InitConditions - Initializes Status Conditons
func (instance *OpenStackControlPlane) InitConditions() {
	if instance.Status.Conditions == nil {
		instance.Status.Conditions = condition.Conditions{}
	}

	// Always-on conditions (no Enabled flag)
	cl := condition.CreateList(
		condition.UnknownCondition(OpenStackControlPlaneCAReadyCondition, condition.InitReason, OpenStackControlPlaneCAReadyInitMessage),
		condition.UnknownCondition(OpenStackControlPlaneOpenStackVersionInitializationReadyCondition, condition.InitReason, OpenStackControlPlaneOpenStackVersionInitializationReadyInitMessage),
		condition.UnknownCondition(OpenStackControlPlaneInfrastructureReadyCondition, condition.InitReason, OpenStackControlPlaneInfrastructureReadyInitMessage),
		condition.UnknownCondition(OpenStackControlPlaneBackupConfigReadyCondition, condition.InitReason, OpenStackControlPlaneBackupConfigReadyInitMessage),
		condition.UnknownCondition(OpenStackControlPlaneClientReadyCondition, condition.InitReason, OpenStackControlPlaneClientReadyInitMessage),
		condition.UnknownCondition(condition.ReadyCondition, condition.InitReason, condition.ReadyInitMessage),
	)

	// Only init conditions for enabled services to avoid misleading status
	// when the controller doesn't reach a disabled service's reconciler
	// (e.g., during minor update gating).
	if instance.Spec.Rabbitmq.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneRabbitMQReadyCondition, condition.InitReason, OpenStackControlPlaneRabbitMQReadyInitMessage))
	}
	if instance.Spec.Ovn.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneOVNReadyCondition, condition.InitReason, OpenStackControlPlaneOVNReadyInitMessage))
	}
	if instance.Spec.Neutron.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneNeutronReadyCondition, condition.InitReason, OpenStackControlPlaneNeutronReadyInitMessage))
	}
	if instance.Spec.Galera.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneMariaDBReadyCondition, condition.InitReason, OpenStackControlPlaneMariaDBReadyInitMessage))
	}
	if instance.Spec.Memcached.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneMemcachedReadyCondition, condition.InitReason, OpenStackControlPlaneMemcachedReadyInitMessage))
	}
	if instance.Spec.Keystone.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneKeystoneAPIReadyCondition, condition.InitReason, OpenStackControlPlaneKeystoneAPIReadyInitMessage))
	}
	if instance.Spec.Placement.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlanePlacementAPIReadyCondition, condition.InitReason, OpenStackControlPlanePlacementAPIReadyInitMessage))
	}
	if instance.Spec.Glance.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneGlanceReadyCondition, condition.InitReason, OpenStackControlPlaneGlanceReadyInitMessage))
	}
	if instance.Spec.Cinder.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneCinderReadyCondition, condition.InitReason, OpenStackControlPlaneCinderReadyInitMessage))
	}
	if instance.Spec.Nova.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneNovaReadyCondition, condition.InitReason, OpenStackControlPlaneNovaReadyInitMessage))
	}
	if instance.Spec.Ironic.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneIronicReadyCondition, condition.InitReason, OpenStackControlPlaneIronicReadyInitMessage))
	}
	if instance.Spec.Manila.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneManilaReadyCondition, condition.InitReason, OpenStackControlPlaneManilaReadyInitMessage))
	}
	if instance.Spec.Horizon.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneHorizonReadyCondition, condition.InitReason, OpenStackControlPlaneHorizonReadyInitMessage))
	}
	if instance.Spec.DNS.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneDNSReadyCondition, condition.InitReason, OpenStackControlPlaneDNSReadyInitMessage))
	}
	if instance.Spec.Telemetry.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneTelemetryReadyCondition, condition.InitReason, OpenStackControlPlaneTelemetryReadyInitMessage))
	}
	if instance.Spec.Heat.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneHeatReadyCondition, condition.InitReason, OpenStackControlPlaneHeatReadyInitMessage))
	}
	if instance.Spec.Swift.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneSwiftReadyCondition, condition.InitReason, OpenStackControlPlaneSwiftReadyInitMessage))
	}
	if instance.Spec.Octavia.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneOctaviaReadyCondition, condition.InitReason, OpenStackControlPlaneOctaviaReadyInitMessage))
	}
	if instance.Spec.Designate.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneDesignateReadyCondition, condition.InitReason, OpenStackControlPlaneDesignateReadyInitMessage))
	}
	if instance.Spec.Barbican.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneBarbicanReadyCondition, condition.InitReason, OpenStackControlPlaneBarbicanReadyInitMessage))
	}
	if instance.Spec.Redis.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneRedisReadyCondition, condition.InitReason, OpenStackControlPlaneRedisReadyInitMessage))
	}
	if instance.Spec.Watcher.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneWatcherReadyCondition, condition.InitReason, OpenStackControlPlaneWatcherReadyInitMessage))
	}
	if instance.Spec.Cyborg.Enabled {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneCyborgReadyCondition, condition.InitReason, OpenStackControlPlaneCyborgReadyInitMessage))
	}

	// Only register the condition when a profile is requested: in None mode
	// ReconcileTLSProfile removes it again, but an early return (minor update
	// staging, CA requeue, first-pass finalizer) never gets that far and would
	// persist an Unknown for a feature that is off.
	if instance.Spec.TLS.Profile.IsEnabled() {
		cl.Set(condition.UnknownCondition(OpenStackControlPlaneTLSProfileReadyCondition, condition.InitReason, OpenStackControlPlaneTLSProfileReadyInitMessage))
	}

	// Init Topology condition if there's a reference
	if instance.Spec.TopologyRef != nil {
		cl.Set(condition.UnknownCondition(condition.TopologyReadyCondition, condition.InitReason, condition.TopologyReadyInitMessage))
	}

	// initialize conditions used later as Status=Unknown
	instance.Status.Conditions.Init(&cl)
}

// IsCustomIssuer - returns true if CustomIssuer is provided and not empty string
func (ca CACertConfig) IsCustomIssuer() bool {
	return ca.CustomIssuer != nil && *ca.CustomIssuer != ""
}

// GetPublicIssuer - returns the public CA issuer name or custom if configured
func (instance OpenStackControlPlane) GetPublicIssuer() string {
	// use custom issuer if set
	if instance.Spec.TLS.Ingress.Ca.IsCustomIssuer() {
		return *instance.Spec.TLS.Ingress.Ca.CustomIssuer
	}

	return tls.DefaultCAPrefix + string(service.EndpointPublic)
}

// GetInternalIssuer - returns the internal CA issuer name or custom if configured
func (instance OpenStackControlPlane) GetInternalIssuer() string {
	// use custom issuer if set
	if instance.Spec.TLS.PodLevel.Internal.Ca.IsCustomIssuer() {
		return *instance.Spec.TLS.PodLevel.Internal.Ca.CustomIssuer
	}

	return tls.DefaultCAPrefix + string(service.EndpointInternal)
}

// GetOvnIssuer - returns the ovn CA issuer name or custom if configured
func (instance OpenStackControlPlane) GetOvnIssuer() string {
	// use custom issuer if set
	if instance.Spec.TLS.PodLevel.Ovn.Ca.IsCustomIssuer() {
		return *instance.Spec.TLS.PodLevel.Ovn.Ca.CustomIssuer
	}

	return OvnDbCaName
}

// GetLibvirtIssuer - returns the libvirt CA issuer name or custom if configured
func (instance OpenStackControlPlane) GetLibvirtIssuer() string {
	// use custom issuer if set
	if instance.Spec.TLS.PodLevel.Libvirt.Ca.IsCustomIssuer() {
		return *instance.Spec.TLS.PodLevel.Libvirt.Ca.CustomIssuer
	}

	return LibvirtCaName
}

// GetDurationHours - returns the duration in hours
func (c CertConfig) GetDurationHours() string {
	if c.Duration != nil {
		return c.Duration.Duration.String()
	}

	return ""
}

// GetRenewBeforeHours - returns the renewBefore in hours
func (c CertConfig) GetRenewBeforeHours() string {
	if c.RenewBefore != nil {
		return c.RenewBefore.Duration.String()
	}

	return ""
}

// GetServiceName - returns the name and altName depending if
// UniquePodNames is configured
func (instance OpenStackControlPlane) GetServiceName(name string, uniquePodNames bool) (string, string) {
	// Generate UID suffix only if UID is available and has sufficient length
	var uidSuffix string
	if len(instance.UID) >= 5 {
		uidSuffix = string(instance.UID[:5])
	}

	altName := name
	if uidSuffix != "" {
		altName = fmt.Sprintf("%s-%s", name, uidSuffix)
	}

	if uniquePodNames {
		name, altName = altName, name
	}

	return name, altName
}

// GetServiceNameCached - returns the name and altName depending if UniquePodNames is configured.
// If cachedName is provided (non-empty), it will be used instead of generating a new name with UID.
// This ensures consistent naming across reconciliations and restores.
func (instance OpenStackControlPlane) GetServiceNameCached(name string, uniquePodNames bool, cachedName string) (string, string) {
	// If we have a cached name and uniquePodNames is enabled, use it
	if uniquePodNames && cachedName != "" {
		return cachedName, name
	}

	// Otherwise, fall back to the original logic
	return instance.GetServiceName(name, uniquePodNames)
}
