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

package functional_test

import (
	"fmt"
	"os"
	"strings"

	. "github.com/onsi/ginkgo/v2" //revive:disable:dot-imports
	. "github.com/onsi/gomega"    //revive:disable:dot-imports

	//revive:disable-next-line:dot-imports
	. "github.com/openstack-k8s-operators/lib-common/modules/common/test/helpers"

	ocp_configv1 "github.com/openshift/api/config/v1"
	"github.com/openstack-k8s-operators/lib-common/modules/common/condition"
	"github.com/openstack-k8s-operators/lib-common/modules/common/util"
	corev1 "github.com/openstack-k8s-operators/openstack-operator/api/core/v1beta1"
	k8s_corev1 "k8s.io/api/core/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// createAPIServer - create the cluster-scoped APIServer CR carrying the
// cluster-wide TLS security profile, and remove it again after the spec
func createAPIServer(profile *ocp_configv1.TLSSecurityProfile) *ocp_configv1.APIServer {
	apiServer := &ocp_configv1.APIServer{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
		Spec:       ocp_configv1.APIServerSpec{TLSSecurityProfile: profile},
	}
	// The Go type serializes an empty Type as "type": "", which admission
	// rejects. Use a raw patch to represent the valid omitted type in {}.
	emptyProfile := profile != nil && profile.Type == ""
	if emptyProfile {
		apiServer.Spec.TLSSecurityProfile = nil
	}
	Expect(k8sClient.Create(ctx, apiServer)).Should(Succeed())
	// tolerate specs that delete the singleton themselves
	DeferCleanup(deleteAPIServer, apiServer)
	if emptyProfile {
		Expect(k8sClient.Patch(ctx, apiServer, client.RawPatch(types.MergePatchType,
			[]byte(`{"spec":{"tlsSecurityProfile":{}}}`)))).To(Succeed())
	}
	return apiServer
}

// deleteAPIServer - drop the cluster-scoped singleton, tolerating its absence
func deleteAPIServer(apiServer *ocp_configv1.APIServer) {
	err := k8sClient.Delete(ctx, apiServer)
	if err != nil && !k8s_errors.IsNotFound(err) {
		Expect(err).ShouldNot(HaveOccurred())
	}
}

// expectNoTLSProfileConfigMap - the operator publishes nothing, so lib-common
// renders its own built-in defaults
func expectNoTLSProfileConfigMap() {
	cm := &k8s_corev1.ConfigMap{}
	Eventually(func(g Gomega) {
		err := k8sClient.Get(ctx, types.NamespacedName{
			Name:      util.TLSProfileConfigMap,
			Namespace: names.Namespace,
		}, cm)
		g.Expect(k8s_errors.IsNotFound(err)).To(BeTrue())
	}, timeout, interval).Should(Succeed())
}

// getTLSProfileConfigMap - read back the ConfigMap the operator publishes for
// lib-common to merge into every rendered Template
func getTLSProfileConfigMap() *k8s_corev1.ConfigMap {
	cm := &k8s_corev1.ConfigMap{}
	Eventually(func(g Gomega) {
		g.Expect(k8sClient.Get(ctx, types.NamespacedName{
			Name:      util.TLSProfileConfigMap,
			Namespace: names.Namespace,
		}, cm)).Should(Succeed())
	}, timeout, interval).Should(Succeed())
	return cm
}

// profileCiphers - joins all cipher names from a built-in OpenShift profile,
// as the operator publishes them (no prefixing, no stripping).
func profileCiphers(profileType ocp_configv1.TLSProfileType) string {
	return strings.Join(ocp_configv1.TLSProfiles[profileType].Ciphers, ":")
}

// modernCipherSuite - for Modern profiles the producer prefixes the cipher
// list with "TLSv1.3 " so the ConfigMap value differs from the raw profile.
func modernCipherSuite() string {
	return "TLSv1.3 " + strings.Join(ocp_configv1.TLSProfiles[ocp_configv1.TLSProfileModernType].Ciphers, ":")
}

// customProfile - an APIServer Custom profile carrying the given minimum and
// cipher names, the only way a profile can mismatch the two.
func customProfile(
	minTLSVersion ocp_configv1.TLSProtocolVersion, ciphers ...string,
) *ocp_configv1.TLSSecurityProfile {
	return &ocp_configv1.TLSSecurityProfile{
		Type: ocp_configv1.TLSProfileCustomType,
		Custom: &ocp_configv1.CustomTLSProfile{
			TLSProfileSpec: ocp_configv1.TLSProfileSpec{
				Ciphers:       ciphers,
				MinTLSVersion: minTLSVersion,
			},
		},
	}
}

// modernSSLProtocol - Modern publishes no SSLCipherSuite, so SSLProtocol is
// what identifies it in the ConfigMap.
const modernSSLProtocol = "all -SSLv2 -SSLv3 -TLSv1 -TLSv1.1 -TLSv1.2"

// tlsProfileSpec - the default control plane spec asking for a given TLS
// profile; the CRD defaults to None, so every spec has to ask
func tlsProfileSpec(profile corev1.TLSProfileType) map[string]any {
	spec := GetDefaultOpenStackControlPlaneSpec()
	spec["tls"] = map[string]any{"profile": string(profile)}
	return spec
}

// defaultInheritingSpec - shorthand for the cluster-sourced path
func defaultInheritingSpec() map[string]any {
	return tlsProfileSpec(corev1.TLSProfileInherit)
}

// hasTLSProfileCondition - whether the control plane status still carries
// the TLS profile condition
func hasTLSProfileCondition(cp *corev1.OpenStackControlPlane) bool {
	for _, c := range cp.Status.Conditions {
		if c.Type == corev1.OpenStackControlPlaneTLSProfileReadyCondition {
			return true
		}
	}
	return false
}

// expectTLSProfileStatus reads persisted status, allowing for the status patch
// to follow the ConfigMap write in a separate API request.
func expectTLSProfileStatus(expected *corev1.TLSProfileStatus) {
	Eventually(func(g Gomega) {
		cp := &corev1.OpenStackControlPlane{}
		g.Expect(k8sClient.Get(ctx, names.OpenStackControlplaneName, cp)).To(Succeed())
		g.Expect(cp.Status.TLS.Profile).To(Equal(expected))
	}, timeout, interval).Should(Succeed())
}

var _ = Describe("OpenStackOperator TLS profile", func() {
	BeforeEach(func() {
		err := os.Setenv("OPERATOR_TEMPLATES", "../../templates")
		Expect(err).NotTo(HaveOccurred())

		DeferCleanup(k8sClient.Delete, ctx, CreateClusterConfigCM())

		// (mschuppert) create root CA secrets as there is no certmanager
		// running. ReconcileCAs requeues until they all exist, and
		// ReconcileTLSProfile runs right after it.
		DeferCleanup(k8sClient.Delete, ctx, CreateCertSecret(names.RootCAPublicName))
		DeferCleanup(k8sClient.Delete, ctx, CreateCertSecret(names.RootCAInternalName))
		DeferCleanup(k8sClient.Delete, ctx, CreateCertSecret(names.RootCAOvnName))
		DeferCleanup(k8sClient.Delete, ctx, CreateCertSecret(names.RootCALibvirtName))
		// create cert secrets for galera instances
		DeferCleanup(k8sClient.Delete, ctx, th.CreateCertSecret(names.DBCertName))
		DeferCleanup(k8sClient.Delete, ctx, th.CreateCertSecret(names.DBCell1CertName))
		// rabbitmq is reconciled before galera and errors out without these,
		// which would stop the reconcile short of every later service
		DeferCleanup(k8sClient.Delete, ctx, th.CreateCertSecret(names.RabbitMQCertName))
		DeferCleanup(k8sClient.Delete, ctx, th.CreateCertSecret(names.RabbitMQCell1CertName))
		DeferCleanup(k8sClient.Delete, ctx, th.CreateCertSecret(names.RabbitMQNotificationsCertName))
	})

	// Every cluster TLS profile has to land in the ConfigMap as the httpd
	// directives the service operators template into ssl.conf, plus the
	// minimum version in neutral form for the services that are not httpd.
	DescribeTable("publishes the resolved httpd directives as a ConfigMap",
		func(
			profile *ocp_configv1.TLSSecurityProfile,
			cipherSuite string,
			sslProtocol string,
			minTLSVersion ocp_configv1.TLSProtocolVersion,
		) {
			createAPIServer(profile)
			DeferCleanup(
				th.DeleteInstance,
				CreateOpenStackControlPlane(names.OpenStackControlplaneName, defaultInheritingSpec()),
			)

			th.ExpectCondition(
				names.OpenStackControlplaneName,
				ConditionGetterFunc(OpenStackControlPlaneConditionGetter),
				corev1.OpenStackControlPlaneTLSProfileReadyCondition,
				k8s_corev1.ConditionTrue,
			)

			cm := getTLSProfileConfigMap()
			// a profile with no TLSv1.2-and-below ciphers, i.e. Modern,
			// leaves the key out so ssl.conf stays on its fallback
			if cipherSuite == "" {
				Expect(cm.Data).NotTo(HaveKey("SSLCipherSuite"))
			} else {
				Expect(cm.Data).To(HaveKeyWithValue("SSLCipherSuite", cipherSuite))
			}
			Expect(cm.Data).To(HaveKeyWithValue("SSLProtocol", sslProtocol))
			Expect(cm.Data).To(HaveKeyWithValue("MinTLSVersion", string(minTLSVersion)))

			// owned by the control plane, so it is garbage-collected
			// together with it
			cp := &corev1.OpenStackControlPlane{}
			Expect(k8sClient.Get(ctx, names.OpenStackControlplaneName, cp)).To(Succeed())
			Expect(metav1.IsControlledBy(cm, cp)).To(BeTrue())
			publishedType := ocp_configv1.TLSProfileIntermediateType
			if profile != nil && profile.Type != "" {
				publishedType = profile.Type
			}
			expectTLSProfileStatus(&corev1.TLSProfileStatus{
				Type: publishedType, Source: "Cluster", MinTLSVersion: minTLSVersion,
			})
		},
		Entry("with no profile set, falling back to Intermediate",
			nil,
			profileCiphers(ocp_configv1.TLSProfileIntermediateType),
			"all -SSLv2 -SSLv3 -TLSv1 -TLSv1.1",
			ocp_configv1.VersionTLS12),
		Entry("with an empty profile type, falling back to Intermediate",
			&ocp_configv1.TLSSecurityProfile{},
			profileCiphers(ocp_configv1.TLSProfileIntermediateType),
			"all -SSLv2 -SSLv3 -TLSv1 -TLSv1.1",
			ocp_configv1.VersionTLS12),
		Entry("with the Old profile",
			&ocp_configv1.TLSSecurityProfile{Type: ocp_configv1.TLSProfileOldType},
			profileCiphers(ocp_configv1.TLSProfileOldType),
			"all -SSLv2 -SSLv3",
			ocp_configv1.VersionTLS10),
		Entry("with the Intermediate profile",
			&ocp_configv1.TLSSecurityProfile{Type: ocp_configv1.TLSProfileIntermediateType},
			profileCiphers(ocp_configv1.TLSProfileIntermediateType),
			"all -SSLv2 -SSLv3 -TLSv1 -TLSv1.1",
			ocp_configv1.VersionTLS12),
		// Modern uses the "TLSv1.3 <list>" form: all profiles' TLS_* suites pass through.
		Entry("with the Modern profile",
			&ocp_configv1.TLSSecurityProfile{Type: ocp_configv1.TLSProfileModernType},
			modernCipherSuite(),
			"all -SSLv2 -SSLv3 -TLSv1 -TLSv1.1 -TLSv1.2",
			ocp_configv1.VersionTLS13),
		Entry("with a Custom profile, carrying the administrator's own ciphers and minimum version",
			customProfile(ocp_configv1.VersionTLS11,
				"ECDHE-RSA-AES256-GCM-SHA384", "DHE-RSA-AES256-GCM-SHA384"),
			"ECDHE-RSA-AES256-GCM-SHA384:DHE-RSA-AES256-GCM-SHA384",
			"all -SSLv2 -SSLv3 -TLSv1",
			ocp_configv1.VersionTLS11),
		// OpenSSL drops the TLS 1.2 name from the TLSv1.3 directive instead of
		// rejecting it, so the profile is published whole and httpd starts.
		Entry("with a Custom profile at TLS 1.3 that also lists a TLS 1.2 cipher",
			customProfile(ocp_configv1.VersionTLS13,
				"TLS_AES_256_GCM_SHA384", "ECDHE-RSA-AES256-GCM-SHA384"),
			"TLSv1.3 TLS_AES_256_GCM_SHA384:ECDHE-RSA-AES256-GCM-SHA384",
			modernSSLProtocol,
			ocp_configv1.VersionTLS13),
	)

	// A list with nothing usable at its own minimum would reach httpd as a
	// directive OpenSSL cannot fill, and every service rendering it would fail
	// to start. The producer rejects the profile instead of publishing it.
	DescribeTable("rejects a Custom profile whose ciphers do not match its minimum",
		func(profile *ocp_configv1.TLSSecurityProfile) {
			createAPIServer(profile)
			DeferCleanup(
				th.DeleteInstance,
				CreateOpenStackControlPlane(names.OpenStackControlplaneName, defaultInheritingSpec()),
			)

			th.ExpectCondition(
				names.OpenStackControlplaneName,
				ConditionGetterFunc(OpenStackControlPlaneConditionGetter),
				corev1.OpenStackControlPlaneTLSProfileReadyCondition,
				k8s_corev1.ConditionFalse,
			)

			expectNoTLSProfileConfigMap()
			expectTLSProfileStatus(nil)
		},
		Entry("below TLS 1.3 with only TLS 1.3 suites, which the plain directive cannot use",
			customProfile(ocp_configv1.VersionTLS12, "TLS_AES_128_GCM_SHA256")),
		Entry("at TLS 1.3 with no TLS 1.3 suite, which the TLSv1.3 directive cannot use",
			customProfile(ocp_configv1.VersionTLS13, "ECDHE-RSA-AES256-GCM-SHA384")),
	)

	// No APIServer CR exists in these specs: the named profiles resolve from
	// the OpenShift table alone. Comparing against configv1 also pins the enum
	// spelling to the OpenShift constants, which corev1 writes out by hand.
	DescribeTable("publishes a directly named profile without consulting the cluster",
		func(
			profile corev1.TLSProfileType,
			cipherSuite string,
			sslProtocol string,
			minTLSVersion ocp_configv1.TLSProtocolVersion,
		) {
			DeferCleanup(
				th.DeleteInstance,
				CreateOpenStackControlPlane(names.OpenStackControlplaneName, tlsProfileSpec(profile)),
			)

			th.ExpectCondition(
				names.OpenStackControlplaneName,
				ConditionGetterFunc(OpenStackControlPlaneConditionGetter),
				corev1.OpenStackControlPlaneTLSProfileReadyCondition,
				k8s_corev1.ConditionTrue,
			)

			cm := getTLSProfileConfigMap()
			Expect(cm.Data).To(HaveKeyWithValue("SSLCipherSuite", cipherSuite))
			Expect(cm.Data).To(HaveKeyWithValue("SSLProtocol", sslProtocol))
			Expect(cm.Data).To(HaveKeyWithValue("MinTLSVersion", string(minTLSVersion)))
			expectTLSProfileStatus(&corev1.TLSProfileStatus{
				Type: ocp_configv1.TLSProfileType(profile), Source: "Spec", MinTLSVersion: minTLSVersion,
			})
		},
		Entry("with the Intermediate profile",
			corev1.TLSProfileIntermediate,
			profileCiphers(ocp_configv1.TLSProfileIntermediateType),
			"all -SSLv2 -SSLv3 -TLSv1 -TLSv1.1",
			ocp_configv1.VersionTLS12),
		Entry("with the Modern profile",
			corev1.TLSProfileModern,
			modernCipherSuite(),
			"all -SSLv2 -SSLv3 -TLSv1 -TLSv1.1 -TLSv1.2",
			ocp_configv1.VersionTLS13),
	)

	When("a profile is named directly and the cluster declares a different one", func() {
		BeforeEach(func() {
			createAPIServer(&ocp_configv1.TLSSecurityProfile{
				Type: ocp_configv1.TLSProfileOldType,
			})
			DeferCleanup(
				th.DeleteInstance,
				CreateOpenStackControlPlane(
					names.OpenStackControlplaneName, tlsProfileSpec(corev1.TLSProfileModern)),
			)
		})

		It("keeps the named profile and ignores the cluster", func() {
			// the spec is authoritative outside Inherit
			cm := getTLSProfileConfigMap()
			Expect(cm.Data).To(HaveKeyWithValue(
				"SSLProtocol", modernSSLProtocol))

			// and stays so: the cluster's Old never takes over
			Consistently(func(g Gomega) {
				current := &k8s_corev1.ConfigMap{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      util.TLSProfileConfigMap,
					Namespace: names.Namespace,
				}, current)).Should(Succeed())
				g.Expect(current.Data).To(HaveKeyWithValue(
					"SSLProtocol", modernSSLProtocol))
			}, timeout, interval).Should(Succeed())
		})
	})

	When("the APIServer CR does not exist", func() {
		BeforeEach(func() {
			DeferCleanup(
				th.DeleteInstance,
				CreateOpenStackControlPlane(names.OpenStackControlplaneName, defaultInheritingSpec()),
			)
		})

		It("publishes no ConfigMap and leaves lib-common on its own defaults", func() {
			th.ExpectCondition(
				names.OpenStackControlplaneName,
				ConditionGetterFunc(OpenStackControlPlaneConditionGetter),
				corev1.OpenStackControlPlaneTLSProfileReadyCondition,
				k8s_corev1.ConditionTrue,
			)

			cm := &k8s_corev1.ConfigMap{}
			Consistently(func(g Gomega) {
				err := k8sClient.Get(ctx, types.NamespacedName{
					Name:      util.TLSProfileConfigMap,
					Namespace: names.Namespace,
				}, cm)
				g.Expect(k8s_errors.IsNotFound(err)).To(BeTrue())
			}, timeout, interval).Should(Succeed())
		})
	})

	When("the cluster asks for a Custom profile but provides no custom section", func() {
		BeforeEach(func() {
			createAPIServer(&ocp_configv1.TLSSecurityProfile{
				Type: ocp_configv1.TLSProfileCustomType,
			})
			DeferCleanup(
				th.DeleteInstance,
				CreateOpenStackControlPlane(names.OpenStackControlplaneName, defaultInheritingSpec()),
			)
		})

		It("reports the profile as not ready and publishes nothing", func() {
			th.ExpectCondition(
				names.OpenStackControlplaneName,
				ConditionGetterFunc(OpenStackControlPlaneConditionGetter),
				corev1.OpenStackControlPlaneTLSProfileReadyCondition,
				k8s_corev1.ConditionFalse,
			)

			cm := &k8s_corev1.ConfigMap{}
			err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      util.TLSProfileConfigMap,
				Namespace: names.Namespace,
			}, cm)
			Expect(k8s_errors.IsNotFound(err)).To(BeTrue())
		})

		It("keeps reconciling the rest of the control plane", func() {
			// a cluster-level TLS mistake must not hold up every service:
			// ReconcileTLSProfile runs before all of them
			th.ExpectCondition(
				names.OpenStackControlplaneName,
				ConditionGetterFunc(OpenStackControlPlaneConditionGetter),
				corev1.OpenStackControlPlaneCAReadyCondition,
				k8s_corev1.ConditionTrue,
			)
			mariadb.GetGalera(names.DBName)
		})
	})

	When("the cluster switches to a different TLS security profile", func() {
		var apiServer *ocp_configv1.APIServer

		BeforeEach(func() {
			apiServer = createAPIServer(&ocp_configv1.TLSSecurityProfile{
				Type: ocp_configv1.TLSProfileOldType,
			})
			DeferCleanup(
				th.DeleteInstance,
				CreateOpenStackControlPlane(names.OpenStackControlplaneName, defaultInheritingSpec()),
			)
		})

		It("republishes the ConfigMap with the new directives", func() {
			cm := getTLSProfileConfigMap()
			Expect(cm.Data).To(HaveKeyWithValue(
				"SSLCipherSuite", profileCiphers(ocp_configv1.TLSProfileOldType)))

			// an admin tightening the cluster profile has to reach the
			// services: the watch on the APIServer CR is what makes the
			// controlplane notice
			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx,
					types.NamespacedName{Name: "cluster"}, apiServer)).Should(Succeed())
				apiServer.Spec.TLSSecurityProfile = &ocp_configv1.TLSSecurityProfile{
					Type: ocp_configv1.TLSProfileModernType,
				}
				g.Expect(k8sClient.Update(ctx, apiServer)).Should(Succeed())
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				updated := &k8s_corev1.ConfigMap{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      util.TLSProfileConfigMap,
					Namespace: names.Namespace,
				}, updated)).Should(Succeed())
				g.Expect(updated.Data).To(HaveKeyWithValue(
					"SSLProtocol", modernSSLProtocol))
				g.Expect(updated.Data).To(HaveKeyWithValue(
					"SSLCipherSuite", modernCipherSuite()))
			}, timeout, interval).Should(Succeed())
			expectTLSProfileStatus(&corev1.TLSProfileStatus{
				Type: ocp_configv1.TLSProfileModernType, Source: "Cluster", MinTLSVersion: ocp_configv1.VersionTLS13,
			})
		})
	})

	When("the cluster switches from Modern to an empty profile type", func() {
		It("publishes Intermediate and updates the status", func() {
			apiServer := createAPIServer(&ocp_configv1.TLSSecurityProfile{
				Type: ocp_configv1.TLSProfileModernType,
			})
			DeferCleanup(th.DeleteInstance,
				CreateOpenStackControlPlane(names.OpenStackControlplaneName, defaultInheritingSpec()))
			expectTLSProfileStatus(&corev1.TLSProfileStatus{
				Type: ocp_configv1.TLSProfileModernType, Source: "Cluster", MinTLSVersion: ocp_configv1.VersionTLS13,
			})
			Expect(getTLSProfileConfigMap().Data).To(HaveKeyWithValue("SSLProtocol", modernSSLProtocol))

			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "cluster"}, apiServer)).To(Succeed())
				g.Expect(k8sClient.Patch(ctx, apiServer, client.RawPatch(types.JSONPatchType,
					[]byte(`[{"op":"replace","path":"/spec/tlsSecurityProfile","value":{}}]`)))).To(Succeed())
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				cm := &k8s_corev1.ConfigMap{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name: util.TLSProfileConfigMap, Namespace: names.Namespace,
				}, cm)).To(Succeed())
				g.Expect(cm.Data).To(Equal(map[string]string{
					"SSLCipherSuite": profileCiphers(ocp_configv1.TLSProfileIntermediateType),
					"SSLProtocol":    "all -SSLv2 -SSLv3 -TLSv1 -TLSv1.1",
					"MinTLSVersion":  string(ocp_configv1.VersionTLS12),
				}))
			}, timeout, interval).Should(Succeed())
			expectTLSProfileStatus(&corev1.TLSProfileStatus{
				Type: ocp_configv1.TLSProfileIntermediateType, Source: "Cluster", MinTLSVersion: ocp_configv1.VersionTLS12,
			})
			th.ExpectCondition(names.OpenStackControlplaneName,
				ConditionGetterFunc(OpenStackControlPlaneConditionGetter),
				corev1.OpenStackControlPlaneTLSProfileReadyCondition, k8s_corev1.ConditionTrue)
		})
	})

	When("the cluster switches from a valid profile to an unresolvable one", func() {
		var apiServer *ocp_configv1.APIServer

		BeforeEach(func() {
			apiServer = createAPIServer(&ocp_configv1.TLSSecurityProfile{
				Type: ocp_configv1.TLSProfileOldType,
			})
			DeferCleanup(
				th.DeleteInstance,
				CreateOpenStackControlPlane(names.OpenStackControlplaneName, defaultInheritingSpec()),
			)
		})

		It("keeps the last published ConfigMap and reports the profile as not ready", func() {
			published := getTLSProfileConfigMap().Data
			Expect(published).To(HaveKeyWithValue(
				"SSLCipherSuite", profileCiphers(ocp_configv1.TLSProfileOldType)))

			// Custom with no custom: block is the one profile the resolver rejects
			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx,
					types.NamespacedName{Name: "cluster"}, apiServer)).Should(Succeed())
				apiServer.Spec.TLSSecurityProfile = &ocp_configv1.TLSSecurityProfile{
					Type: ocp_configv1.TLSProfileCustomType,
				}
				g.Expect(k8sClient.Update(ctx, apiServer)).Should(Succeed())
			}, timeout, interval).Should(Succeed())

			th.ExpectConditionWithDetails(
				names.OpenStackControlplaneName,
				ConditionGetterFunc(OpenStackControlPlaneConditionGetter),
				corev1.OpenStackControlPlaneTLSProfileReadyCondition,
				k8s_corev1.ConditionFalse,
				condition.ErrorReason,
				fmt.Sprintf(corev1.OpenStackControlPlaneTLSProfileReadyInvalidMessage,
					"custom TLS profile type specified but no custom profile provided"),
			)

			// withdrawing it would silently widen every service back to the
			// built-in defaults, past what the cluster last mandated
			Consistently(func(g Gomega) {
				current := &k8s_corev1.ConfigMap{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      util.TLSProfileConfigMap,
					Namespace: names.Namespace,
				}, current)).Should(Succeed())
				g.Expect(current.Data).To(Equal(published))
				cp := &corev1.OpenStackControlPlane{}
				g.Expect(k8sClient.Get(ctx, names.OpenStackControlplaneName, cp)).To(Succeed())
				g.Expect(cp.Status.TLS.Profile).To(Equal(&corev1.TLSProfileStatus{
					Type: ocp_configv1.TLSProfileOldType, Source: "Cluster", MinTLSVersion: ocp_configv1.VersionTLS10,
				}))
			}, timeout, interval).Should(Succeed())
		})
	})

	When("the published ConfigMap is deleted out from under the operator", func() {
		BeforeEach(func() {
			createAPIServer(&ocp_configv1.TLSSecurityProfile{
				Type: ocp_configv1.TLSProfileOldType,
			})
			DeferCleanup(
				th.DeleteInstance,
				CreateOpenStackControlPlane(names.OpenStackControlplaneName, defaultInheritingSpec()),
			)
		})

		It("republishes it with the current profile", func() {
			cm := getTLSProfileConfigMap()
			Expect(cm.Data).To(HaveKeyWithValue(
				"SSLCipherSuite", profileCiphers(ocp_configv1.TLSProfileOldType)))

			Expect(k8sClient.Delete(ctx, cm)).Should(Succeed())

			// nothing else fires for the control plane at this point: the
			// watch on the ConfigMap itself is what has to bring it back
			updated := getTLSProfileConfigMap()
			Expect(updated.Data).To(HaveKeyWithValue(
				"SSLCipherSuite", profileCiphers(ocp_configv1.TLSProfileOldType)))
		})
	})

	When("the cluster stops declaring a TLS security profile", func() {
		var apiServer *ocp_configv1.APIServer

		BeforeEach(func() {
			apiServer = createAPIServer(&ocp_configv1.TLSSecurityProfile{
				Type: ocp_configv1.TLSProfileModernType,
			})
			DeferCleanup(
				th.DeleteInstance,
				CreateOpenStackControlPlane(names.OpenStackControlplaneName, defaultInheritingSpec()),
			)
		})

		It("withdraws the ConfigMap so lib-common falls back to its defaults", func() {
			// the profile is published first
			cm := getTLSProfileConfigMap()
			Expect(cm.Data).To(HaveKeyWithValue(
				"SSLProtocol", modernSSLProtocol))

			// removing the cluster-wide profile has to withdraw it again,
			// otherwise services stay pinned to a profile the cluster no
			// longer declares
			deleteAPIServer(apiServer)

			expectNoTLSProfileConfigMap()
			expectTLSProfileStatus(nil)

			// ready, but for the "cluster mandates nothing" reason: the
			// message has to say so rather than claim a ConfigMap exists
			th.ExpectConditionWithDetails(
				names.OpenStackControlplaneName,
				ConditionGetterFunc(OpenStackControlPlaneConditionGetter),
				corev1.OpenStackControlPlaneTLSProfileReadyCondition,
				k8s_corev1.ConditionTrue,
				condition.ReadyReason,
				corev1.OpenStackControlPlaneTLSProfileReadyNoProfileMessage,
			)
		})
	})

	When("the control plane does not inherit the cluster TLS profile", func() {
		BeforeEach(func() {
			// the cluster declares a profile that would otherwise be
			// published, and the default spec leaves inheritance off
			createAPIServer(&ocp_configv1.TLSSecurityProfile{
				Type: ocp_configv1.TLSProfileModernType,
			})
			DeferCleanup(
				th.DeleteInstance,
				CreateOpenStackControlPlane(names.OpenStackControlplaneName, GetDefaultOpenStackControlPlaneSpec()),
			)
		})

		It("publishes no ConfigMap and sets no TLS profile condition", func() {
			Consistently(func(g Gomega) {
				err := k8sClient.Get(ctx, types.NamespacedName{
					Name:      util.TLSProfileConfigMap,
					Namespace: names.Namespace,
				}, &k8s_corev1.ConfigMap{})
				g.Expect(k8s_errors.IsNotFound(err)).To(BeTrue())

				cp := &corev1.OpenStackControlPlane{}
				g.Expect(k8sClient.Get(ctx, names.OpenStackControlplaneName, cp)).To(Succeed())
				g.Expect(hasTLSProfileCondition(cp)).To(BeFalse())
				g.Expect(cp.Status.TLS.Profile).To(BeNil())
			}, timeout, interval).Should(Succeed())
		})
	})

	When("inheritance is switched off while a profile is published", func() {
		BeforeEach(func() {
			createAPIServer(&ocp_configv1.TLSSecurityProfile{
				Type: ocp_configv1.TLSProfileOldType,
			})
			DeferCleanup(
				th.DeleteInstance,
				CreateOpenStackControlPlane(names.OpenStackControlplaneName, defaultInheritingSpec()),
			)
		})

		It("withdraws the ConfigMap and removes the TLS profile condition", func() {
			cm := getTLSProfileConfigMap()
			Expect(cm.Data).To(HaveKeyWithValue(
				"SSLCipherSuite", profileCiphers(ocp_configv1.TLSProfileOldType)))

			// an admin keeping the feature disabled, e.g. through a minor
			// update: the services must go back to the built-in defaults
			Eventually(func(g Gomega) {
				cp := &corev1.OpenStackControlPlane{}
				g.Expect(k8sClient.Get(ctx, names.OpenStackControlplaneName, cp)).Should(Succeed())
				cp.Spec.TLS.Profile = corev1.TLSProfileNone
				g.Expect(k8sClient.Update(ctx, cp)).Should(Succeed())
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				err := k8sClient.Get(ctx, types.NamespacedName{
					Name:      util.TLSProfileConfigMap,
					Namespace: names.Namespace,
				}, &k8s_corev1.ConfigMap{})
				g.Expect(k8s_errors.IsNotFound(err)).To(BeTrue())

				cp := &corev1.OpenStackControlPlane{}
				g.Expect(k8sClient.Get(ctx, names.OpenStackControlplaneName, cp)).To(Succeed())
				g.Expect(hasTLSProfileCondition(cp)).To(BeFalse())
				g.Expect(cp.Status.TLS.Profile).To(BeNil())
			}, timeout, interval).Should(Succeed())
		})
	})
})
