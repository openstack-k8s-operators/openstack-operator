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

package operator

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	. "github.com/onsi/gomega" //revive:disable:dot-imports
	condition "github.com/openstack-k8s-operators/lib-common/modules/common/condition"
	operatorv1beta1 "github.com/openstack-k8s-operators/openstack-operator/api/operator/v1beta1"
	"github.com/openstack-k8s-operators/openstack-operator/internal/operator/bindata"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	uns "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/yaml"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	ctrl "sigs.k8s.io/controller-runtime"
)

func isPolicyKind(o client.Object) bool {
	gvk := o.GetObjectKind().GroupVersionKind()
	return gvk.Group == admissionv1.GroupName && strings.HasPrefix(gvk.Kind, "ValidatingAdmissionPolicy")
}

// failWith makes every call on an object return errFor(obj) when it is not nil
func failWith(errFor func(client.Object) error) interceptor.Funcs {
	return interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if err := errFor(obj); err != nil {
				return err
			}
			return c.Get(ctx, key, obj, opts...)
		},
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if err := errFor(obj); err != nil {
				return err
			}
			return c.Create(ctx, obj, opts...)
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if err := errFor(obj); err != nil {
				return err
			}
			return c.Update(ctx, obj, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if err := errFor(obj); err != nil {
				return err
			}
			return c.Delete(ctx, obj, opts...)
		},
	}
}

// failKinds makes every call on objects for which match is true return err
func failKinds(match func(client.Object) bool, err error) interceptor.Funcs {
	return failWith(func(o client.Object) error {
		if match(o) {
			return err
		}
		return nil
	})
}

func noMatchVAP() error {
	return &meta.NoKindMatchError{
		GroupKind:        schema.GroupKind{Group: admissionv1.GroupName, Kind: "ValidatingAdmissionPolicy"},
		SearchedVersions: []string{"v1"},
	}
}

// applyOperatorMode runs the real applyOperator (real bindata/operator) against a fake client
// built with funcs and returns the instance (with conditions), the client and the error.
func applyOperatorMode(t *testing.T, mode operatorv1beta1.CRCreationPolicyMode, funcs interceptor.Funcs) (*operatorv1beta1.OpenStack, client.Client, error) {
	t.Helper()
	t.Setenv("BASE_BINDATA", "../../../bindata")
	old := envRelatedOperatorImages
	envRelatedOperatorImages = map[string]*string{operatorv1beta1.OpenStackOperatorName: ptr.To("quay.io/test/openstack-operator:latest")}
	t.Cleanup(func() { envRelatedOperatorImages = old })

	c := interceptor.NewClient(fakeclient.NewClientBuilder().WithScheme(newTestScheme(t)).Build(), funcs)
	instance := &operatorv1beta1.OpenStack{ObjectMeta: metav1.ObjectMeta{Name: "openstack", Namespace: "openstack-operators"}}
	instance.Spec.CRCreationPolicy = mode
	r := &OpenStackReconciler{Client: c, Scheme: newTestScheme(t)}
	return instance, c, r.applyOperator(context.Background(), instance)
}

func operatorDeploymentsApplied(c client.Client) bool {
	l := &uns.UnstructuredList{}
	l.SetGroupVersionKind(appsv1.SchemeGroupVersion.WithKind("DeploymentList"))
	return c.List(context.Background(), l) == nil && len(l.Items) > 0
}

func trustedRequesterRoleApplied(c client.Client) bool {
	r := &rbacv1.ClusterRole{}
	return c.Get(context.Background(), client.ObjectKey{Name: trustedRequesterRoleName}, r) == nil && len(r.Rules) == 2
}

func TestApplyOperatorPolicyAPINotServed(t *testing.T) {
	for _, mode := range []operatorv1beta1.CRCreationPolicyMode{"", operatorv1beta1.CRCreationPolicyEnforce, operatorv1beta1.CRCreationPolicyWarn, operatorv1beta1.CRCreationPolicyOff} {
		g := NewWithT(t)
		// a pkg/errors wrapped no-match must be recognised too (ApplyObject wraps)
		instance, c, err := applyOperatorMode(t, mode, failKinds(isPolicyKind, noMatchVAP()))
		g.Expect(err).ToNot(HaveOccurred(), mode)
		// the rest of bindata/operator was still applied (including openstack-operator-trusted-requester)
		g.Expect(operatorDeploymentsApplied(c)).To(BeTrue(), mode)
		g.Expect(trustedRequesterRoleApplied(c)).To(BeTrue(), mode)
		cond := instance.Status.Conditions.Get(operatorv1beta1.CRCreationPolicyReadyCondition)
		g.Expect(cond).ToNot(BeNil())
		if mode == operatorv1beta1.CRCreationPolicyOff {
			// nothing to remove without the API
			g.Expect(cond.Status).To(Equal(corev1.ConditionTrue))
			continue
		}
		g.Expect(cond.Status).To(Equal(corev1.ConditionFalse), mode)
		g.Expect(cond.Reason).To(Equal(operatorv1beta1.CRCreationPolicySkippedReason), mode)
		g.Expect(cond.Severity).To(Equal(condition.SeverityInfo), mode)
		g.Expect(cond.Message).To(ContainSubstring("not served"), mode)
	}
}

func TestApplyOperatorOtherErrorsStillFail(t *testing.T) {
	boom := errors.New("boom")
	for _, mode := range []operatorv1beta1.CRCreationPolicyMode{operatorv1beta1.CRCreationPolicyEnforce, operatorv1beta1.CRCreationPolicyOff} {
		g := NewWithT(t)
		instance, c, err := applyOperatorMode(t, mode, failKinds(isPolicyKind, boom))
		g.Expect(err).To(HaveOccurred(), mode)
		// a failing policy does not block the other manifests, its error is returned at the end
		g.Expect(operatorDeploymentsApplied(c)).To(BeTrue(), mode)
		g.Expect(err.Error()).To(ContainSubstring("boom"), mode)
		cond := instance.Status.Conditions.Get(operatorv1beta1.CRCreationPolicyReadyCondition)
		g.Expect(cond.Status).To(Equal(corev1.ConditionFalse), mode)
		g.Expect(cond.Reason).To(Equal(condition.Reason(condition.ErrorReason)), mode)
		g.Expect(cond.Severity).To(Equal(condition.SeverityError), mode)
		g.Expect(cond.Message).To(ContainSubstring("boom"), mode)
	}
	// an error on any other object still fails fast, and is not reported as a policy error
	g := NewWithT(t)
	instance, c, err := applyOperatorMode(t, operatorv1beta1.CRCreationPolicyEnforce, failKinds(func(o client.Object) bool {
		return o.GetObjectKind().GroupVersionKind().Kind == "Deployment"
	}, boom))
	g.Expect(err).To(MatchError(ContainSubstring("boom")))
	var pe *policyApplyError
	g.Expect(errors.As(err, &pe)).To(BeFalse())
	g.Expect(operatorDeploymentsApplied(c)).To(BeFalse())
	g.Expect(instance.Status.Conditions.Get(operatorv1beta1.CRCreationPolicyReadyCondition).Status).To(Equal(corev1.ConditionUnknown))
	// a policy failure stays in the condition when another manifest fails in the same render
	policyBoom := errors.New("policy boom")
	deployBoom := errors.New("deployment boom")
	instance, _, err = applyOperatorMode(t, operatorv1beta1.CRCreationPolicyEnforce, failWith(func(o client.Object) error {
		switch {
		case isPolicyKind(o):
			return policyBoom
		case o.GetObjectKind().GroupVersionKind().Kind == "Deployment":
			return deployBoom
		}
		return nil
	}))
	g.Expect(err).To(HaveOccurred())
	g.Expect(errors.Is(err, policyBoom)).To(BeTrue())
	g.Expect(errors.Is(err, deployBoom)).To(BeTrue())
	g.Expect(errors.As(err, &pe)).To(BeTrue())
	cond := instance.Status.Conditions.Get(operatorv1beta1.CRCreationPolicyReadyCondition)
	g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
	g.Expect(cond.Reason).To(Equal(condition.Reason(condition.ErrorReason)))
	g.Expect(cond.Message).To(ContainSubstring("policy boom"))
	// mode off keeps the confirmed removal when another manifest fails
	instance, _, err = applyOperatorMode(t, operatorv1beta1.CRCreationPolicyOff, failKinds(func(o client.Object) bool {
		return o.GetObjectKind().GroupVersionKind().Kind == "Deployment"
	}, boom))
	g.Expect(err).To(HaveOccurred())
	cond = instance.Status.Conditions.Get(operatorv1beta1.CRCreationPolicyReadyCondition)
	g.Expect(cond.Status).To(Equal(corev1.ConditionTrue))
	g.Expect(cond.Message).To(ContainSubstring("removed"))
	// a no-match error for any other kind is not swallowed
	_, _, err = applyOperatorMode(t, operatorv1beta1.CRCreationPolicyEnforce, failKinds(func(o client.Object) bool {
		return o.GetObjectKind().GroupVersionKind().Kind == "Deployment"
	}, &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: "apps", Kind: "Deployment"}}))
	g.Expect(err).To(HaveOccurred())
	g.Expect(meta.IsNoMatchError(err)).To(BeTrue())
}

func TestApplyOperatorPolicyCondition(t *testing.T) {
	for mode, want := range map[operatorv1beta1.CRCreationPolicyMode]string{
		"":                                      "mode enforce",
		operatorv1beta1.CRCreationPolicyEnforce: "mode enforce",
		operatorv1beta1.CRCreationPolicyWarn:    "mode warn",
		operatorv1beta1.CRCreationPolicyOff:     "mode off",
	} {
		g := NewWithT(t)
		instance, _, err := applyOperatorMode(t, mode, interceptor.Funcs{})
		g.Expect(err).ToNot(HaveOccurred(), mode)
		cond := instance.Status.Conditions.Get(operatorv1beta1.CRCreationPolicyReadyCondition)
		g.Expect(cond).ToNot(BeNil(), mode)
		g.Expect(cond.Status).To(Equal(corev1.ConditionTrue), mode)
		g.Expect(cond.Message).To(ContainSubstring(want), mode)
	}
}

// the policy condition decides the overall Ready condition only when applying the policy failed
func TestAllSubConditionsIgnoresPolicy(t *testing.T) {
	g := NewWithT(t)
	cl := condition.CreateList(
		condition.TrueCondition(operatorv1beta1.OpenStackOperatorReadyCondition, "ok"),
		condition.FalseCondition(operatorv1beta1.CRCreationPolicyReadyCondition, operatorv1beta1.CRCreationPolicySkippedReason, condition.SeverityInfo, "skipped"),
	)
	g.Expect(allSubConditionsTrue(cl)).To(BeTrue())
	cl.Set(condition.UnknownCondition(operatorv1beta1.CRCreationPolicyReadyCondition, condition.InitReason, "not evaluated"))
	g.Expect(allSubConditionsTrue(cl)).To(BeTrue())
	// a real apply error must surface in Ready
	cl.Set(condition.FalseCondition(operatorv1beta1.CRCreationPolicyReadyCondition, condition.ErrorReason, condition.SeverityError, "failed"))
	g.Expect(allSubConditionsTrue(cl)).To(BeFalse())
	cl.Set(condition.FalseCondition(operatorv1beta1.OpenStackOperatorReadyCondition, condition.ErrorReason, condition.SeverityWarning, "x"))
	g.Expect(allSubConditionsTrue(cl)).To(BeFalse())
}

// what a real controller-runtime client returns for a group the server does not serve
// (stub API server with empty discovery) is recognised as a no-match error, also wrapped by ApplyObject.
func TestRealClientNoMatchForMissingVAPGroup(t *testing.T) {
	g := NewWithT(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api":
			_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"]}`))
		case "/apis":
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`))
		case "/api/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"v1","resources":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		}
	}))
	defer srv.Close()
	c, err := client.New(&rest.Config{Host: srv.URL}, client.Options{Scheme: newTestScheme(t)})
	g.Expect(err).ToNot(HaveOccurred())

	obj := &uns.Unstructured{}
	obj.SetGroupVersionKind(admissionv1.SchemeGroupVersion.WithKind("ValidatingAdmissionPolicy"))
	obj.SetName(crCreationPolicyName)
	err = bindata.ApplyObject(context.Background(), c, obj)
	g.Expect(err).To(HaveOccurred())
	g.Expect(meta.IsNoMatchError(err)).To(BeTrue(), err.Error())
	err = c.Delete(context.Background(), obj)
	g.Expect(meta.IsNoMatchError(err)).To(BeTrue(), err.Error())
}

// hidingMapper hides the VAP kinds while hide is set
type hidingMapper struct {
	meta.RESTMapper
	hide atomic.Bool
}

func (m *hidingMapper) RESTMapping(gk schema.GroupKind, versions ...string) (*meta.RESTMapping, error) {
	if m.hide.Load() && gk.Group == admissionv1.GroupName && strings.HasPrefix(gk.Kind, "ValidatingAdmissionPolicy") {
		return nil, &meta.NoKindMatchError{GroupKind: gk, SearchedVersions: versions}
	}
	return m.RESTMapper.RESTMapping(gk, versions...)
}

func testVAP(name string) *admissionv1.ValidatingAdmissionPolicy {
	return &admissionv1.ValidatingAdmissionPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: admissionv1.ValidatingAdmissionPolicySpec{
			FailurePolicy: ptr.To(admissionv1.Ignore),
			MatchConstraints: &admissionv1.MatchResources{ResourceRules: []admissionv1.NamedRuleWithOperations{{
				RuleWithOperations: admissionv1.RuleWithOperations{
					Operations: []admissionv1.OperationType{admissionv1.Create},
					Rule:       admissionv1.Rule{APIGroups: []string{"example.invalid"}, APIVersions: []string{"*"}, Resources: []string{"*"}},
				},
			}}},
			Validations: []admissionv1.Validation{{Expression: "true"}},
		},
	}
}

// TestSetupWithManagerPolicyWatch runs the real SetupWithManager in a manager against envtest and
// counts how often the policy events reach allOpenStacks (it lists OpenStack CRs through the
// counting client; no OpenStack CR exists so nothing is reconciled).
func TestSetupWithManagerPolicyWatch(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS not set")
	}
	g := NewWithT(t)
	env := &envtest.Environment{CRDDirectoryPaths: []string{"../../../config/crd/bases/operator.openstack.org_openstacks.yaml"}, ErrorIfCRDPathMissing: true}
	cfg, err := env.Start()
	g.Expect(err).ToNot(HaveOccurred())
	defer func() { _ = env.Stop() }()
	scheme := newTestScheme(t)
	g.Expect(appsv1.AddToScheme(scheme)).To(Succeed())
	direct, err := client.New(cfg, client.Options{Scheme: scheme})
	g.Expect(err).ToNot(HaveOccurred())
	ctx := context.Background()

	// start runs SetupWithManager with the mapper hiding the VAP kinds iff hideAtSetup, then
	// reveals them (the API server always serves them), starts the manager and returns a counter
	// of the allOpenStacks calls, i.e. of the policy events that passed the watch.
	start := func(hideAtSetup bool) (*atomic.Int32, context.CancelFunc) {
		mapper := &hidingMapper{}
		mapper.hide.Store(hideAtSetup)
		mgr, err := ctrl.NewManager(cfg, manager.Options{
			Scheme:                 scheme,
			Metrics:                metricsserver.Options{BindAddress: "0"},
			HealthProbeBindAddress: "0",
			Controller:             config.Controller{SkipNameValidation: ptr.To(true)},
			MapperProvider: func(c *rest.Config, h *http.Client) (meta.RESTMapper, error) {
				m, err := apiutil.NewDynamicRESTMapper(c, h)
				mapper.RESTMapper = m
				return mapper, err
			},
		})
		g.Expect(err).ToNot(HaveOccurred())
		calls := &atomic.Int32{}
		counting, err := client.NewWithWatch(cfg, client.Options{Scheme: scheme})
		g.Expect(err).ToNot(HaveOccurred())
		r := &OpenStackReconciler{
			Scheme: scheme,
			Client: interceptor.NewClient(counting, interceptor.Funcs{
				List: func(ctx context.Context, c client.WithWatch, l client.ObjectList, opts ...client.ListOption) error {
					if _, ok := l.(*operatorv1beta1.OpenStackList); ok {
						calls.Add(1)
					}
					return c.List(ctx, l, opts...)
				},
			}),
		}
		g.Expect(r.SetupWithManager(mgr)).To(Succeed())
		mapper.hide.Store(false)
		mctx, cancel := context.WithCancel(ctx)
		go func() {
			if err := mgr.Start(mctx); err != nil {
				cancel() // unblocks WaitForCacheSync; the BeTrue check below fails the test
			}
		}()
		g.Expect(mgr.GetCache().WaitForCacheSync(mctx)).To(BeTrue())
		return calls, cancel
	}
	mk := func(name string) {
		g.Expect(direct.Create(ctx, testVAP(name))).To(Succeed())
		t.Cleanup(func() { _ = direct.Delete(ctx, testVAP(name)) })
	}

	t.Run("watch is registered and filtered by the generated name", func(t *testing.T) {
		g := NewWithT(t)
		calls, cancel := start(false)
		defer cancel()
		mk("some-other-policy")
		g.Consistently(calls.Load, 2*time.Second, 200*time.Millisecond).Should(BeZero())
		mk(crCreationPolicyName)
		g.Eventually(calls.Load, 10*time.Second, 100*time.Millisecond).Should(BeNumerically(">", 0))
		// the predicate drops the status-only Updates the API server writes, so from here only
		// the Delete can move the counter past the baseline
		before := calls.Load()
		g.Expect(direct.Delete(ctx, testVAP(crCreationPolicyName))).To(Succeed())
		g.Eventually(calls.Load, 10*time.Second, 100*time.Millisecond).Should(BeNumerically(">", before))
	})

	t.Run("no watch and no error when the VAP API is not served", func(t *testing.T) {
		g := NewWithT(t)
		calls, cancel := start(true) // SetupWithManager returned nil (asserted in start)
		defer cancel()
		mk(crCreationPolicyName)
		g.Consistently(calls.Load, 3*time.Second, 200*time.Millisecond).Should(BeZero())
	})
}

// TestPolicyModeDefaultAgrees checks that the default of crCreationPolicy is the same in the Go type
// marker, config/crd/bases and api/bases, and is enforce.
func TestPolicyModeDefaultAgrees(t *testing.T) {
	g := NewWithT(t)
	src, err := os.ReadFile("../../../api/operator/v1beta1/openstack_types.go")
	g.Expect(err).ToNot(HaveOccurred())
	m := regexp.MustCompile(`\+kubebuilder:default=(\w+)\n(?:\s*//[^\n]*\n)*\s*CRCreationPolicy CRCreationPolicyMode`).FindSubmatch(src)
	g.Expect(m).ToNot(BeNil(), "default marker of CRCreationPolicy not found")
	got := map[string]string{"go marker": string(m[1])}

	for _, f := range []string{"config/crd/bases", "api/bases"} {
		raw, err := os.ReadFile("../../../" + f + "/operator.openstack.org_openstacks.yaml")
		g.Expect(err).ToNot(HaveOccurred())
		crd := struct {
			Spec struct {
				Versions []struct {
					Schema struct {
						OpenAPIV3Schema struct {
							Properties struct {
								Spec struct {
									Properties struct {
										CRCreationPolicy struct {
											Default string `json:"default"`
										} `json:"crCreationPolicy"`
									} `json:"properties"`
								} `json:"spec"`
							} `json:"properties"`
						} `json:"openAPIV3Schema"`
					} `json:"schema"`
				} `json:"versions"`
			} `json:"spec"`
		}{}
		g.Expect(yaml.Unmarshal(raw, &crd)).To(Succeed())
		got[f] = crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties.Spec.Properties.CRCreationPolicy.Default
	}
	for k, v := range got {
		g.Expect(v).To(Equal(string(operatorv1beta1.CRCreationPolicyEnforce)), k)
	}
}

// the error of ApplyObject dumps the whole object: the condition message is short, the returned error is full
func TestPolicyErrorConditionIsTruncated(t *testing.T) {
	g := NewWithT(t)
	long := strings.Repeat("x", 3000)
	instance, _, err := applyOperatorMode(t, operatorv1beta1.CRCreationPolicyEnforce, failKinds(isPolicyKind, errors.New(long)))
	g.Expect(err).To(HaveOccurred())
	g.Expect(err.Error()).To(ContainSubstring(long))
	cond := instance.Status.Conditions.Get(operatorv1beta1.CRCreationPolicyReadyCondition)
	g.Expect(cond.Reason).To(Equal(condition.Reason(condition.ErrorReason)))
	g.Expect(len(cond.Message)).To(BeNumerically("<", 400))
	g.Expect(cond.Message).To(HaveSuffix(strings.Repeat("x", 10) + "..."))
	g.Expect(cond.Message).To(ContainSubstring("failed to apply ValidatingAdmissionPolicy"))
	g.Expect(truncate("short", 256)).To(Equal("short"))
}

// applyCRDs fails before applyOperator is reached: a value from an earlier reconcile must not stay
func TestApplyManifestsResetsStaleCondition(t *testing.T) {
	g := NewWithT(t)
	t.Setenv("BASE_BINDATA", t.TempDir()) // nothing to render: applyCRDs fails
	instance := &operatorv1beta1.OpenStack{ObjectMeta: metav1.ObjectMeta{Name: "openstack", Namespace: "openstack-operators"}}
	instance.Status.Conditions.MarkTrue(operatorv1beta1.CRCreationPolicyReadyCondition, operatorv1beta1.CRCreationPolicyAppliedMessage, "enforce")
	r := &OpenStackReconciler{Client: fakeclient.NewClientBuilder().WithScheme(newTestScheme(t)).Build(), Scheme: newTestScheme(t)}
	g.Expect(r.applyManifests(context.Background(), instance)).ToNot(Succeed())
	cond := instance.Status.Conditions.Get(operatorv1beta1.CRCreationPolicyReadyCondition)
	g.Expect(cond.Status).To(Equal(corev1.ConditionUnknown))
	g.Expect(cond.Message).To(Equal(operatorv1beta1.CRCreationPolicyNotEvaluatedMessage))
}

// an early return of Reconcile (here: new instance, finalizer added) leaves the condition Unknown, not absent
func TestReconcileInitsPolicyCondition(t *testing.T) {
	g := NewWithT(t)
	instance := &operatorv1beta1.OpenStack{ObjectMeta: metav1.ObjectMeta{Name: "openstack", Namespace: "openstack-operators"}}
	c := fakeclient.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(instance).
		WithStatusSubresource(&operatorv1beta1.OpenStack{}).Build()
	r := &OpenStackReconciler{Client: c, Scheme: newTestScheme(t)}
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(instance)})
	g.Expect(err).ToNot(HaveOccurred())
	got := &operatorv1beta1.OpenStack{}
	g.Expect(c.Get(context.Background(), client.ObjectKeyFromObject(instance), got)).To(Succeed())
	cond := got.Status.Conditions.Get(operatorv1beta1.CRCreationPolicyReadyCondition)
	g.Expect(cond).ToNot(BeNil())
	g.Expect(cond.Status).To(Equal(corev1.ConditionUnknown))
}

func osInstance(ns, name string, mode operatorv1beta1.CRCreationPolicyMode, finalizer bool, age time.Duration) *operatorv1beta1.OpenStack {
	o := &operatorv1beta1.OpenStack{ObjectMeta: metav1.ObjectMeta{
		Name: name, Namespace: ns, CreationTimestamp: metav1.NewTime(time.Now().Add(-age))}}
	o.Spec.CRCreationPolicy = mode
	o.Status.Conditions.MarkTrue(condition.ReadyCondition, condition.ReadyMessage)
	if finalizer {
		o.Finalizers = []string{"openstack.org/openstack"}
	}
	return o
}

func reconcileOS(r *OpenStackReconciler, o *operatorv1beta1.OpenStack) error {
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(o)})
	return err
}

func osGone(c client.Client, o *operatorv1beta1.OpenStack) bool {
	return apierrors.IsNotFound(c.Get(context.Background(), client.ObjectKeyFromObject(o), &operatorv1beta1.OpenStack{}))
}

// an OpenStack CR outside the operator namespace is deleted (also with our finalizer) before any
// mode is read: the policy applied by the real instance is neither touched nor removed
func TestReconcileForeignNamespaceInstanceDeleted(t *testing.T) {
	for _, finalizer := range []bool{false, true} {
		g := NewWithT(t)
		var mutated atomic.Int32
		track := func(o client.Object) error {
			if isPolicyKind(o) {
				mutated.Add(1)
			}
			return nil
		}
		_, c, err := applyOperatorMode(t, operatorv1beta1.CRCreationPolicyEnforce, interceptor.Funcs{
			Create: func(ctx context.Context, cl client.WithWatch, o client.Object, opts ...client.CreateOption) error {
				_ = track(o)
				return cl.Create(ctx, o, opts...)
			},
			Delete: func(ctx context.Context, cl client.WithWatch, o client.Object, opts ...client.DeleteOption) error {
				_ = track(o)
				return cl.Delete(ctx, o, opts...)
			},
			Update: func(ctx context.Context, cl client.WithWatch, o client.Object, opts ...client.UpdateOption) error {
				_ = track(o)
				return cl.Update(ctx, o, opts...)
			},
		})
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(c.List(context.Background(), &admissionv1.ValidatingAdmissionPolicyList{})).To(Succeed())
		authoritative := osInstance("openstack-operators", "openstack", operatorv1beta1.CRCreationPolicyEnforce, false, time.Hour)
		foreign := osInstance("tenant", "openstack", operatorv1beta1.CRCreationPolicyOff, finalizer, time.Minute)
		g.Expect(c.Create(context.Background(), authoritative)).To(Succeed())
		g.Expect(c.Create(context.Background(), foreign)).To(Succeed())
		before := &admissionv1.ValidatingAdmissionPolicyList{}
		g.Expect(c.List(context.Background(), before)).To(Succeed())
		g.Expect(before.Items).ToNot(BeEmpty())
		mutated.Store(0)

		r := &OpenStackReconciler{Client: c, Scheme: newTestScheme(t), Kclient: k8sfake.NewSimpleClientset(), OperatorNamespace: "openstack-operators"}
		g.Expect(reconcileOS(r, foreign)).To(Succeed())

		g.Expect(osGone(c, foreign)).To(BeTrue(), "finalizer=%v", finalizer)
		g.Expect(osGone(c, authoritative)).To(BeFalse())
		g.Expect(mutated.Load()).To(BeZero())
		after := &admissionv1.ValidatingAdmissionPolicyList{}
		g.Expect(c.List(context.Background(), after)).To(Succeed())
		g.Expect(after.Items).To(HaveLen(len(before.Items)))
	}
}

// the authoritative instance in the operator namespace is reconciled as before
func TestReconcileOperatorNamespaceInstanceReconciled(t *testing.T) {
	g := NewWithT(t)
	authoritative := &operatorv1beta1.OpenStack{ObjectMeta: metav1.ObjectMeta{Name: "openstack", Namespace: "openstack-operators"}}
	c := fakeclient.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(authoritative).
		WithStatusSubresource(&operatorv1beta1.OpenStack{}).Build()
	r := &OpenStackReconciler{Client: c, Scheme: newTestScheme(t), OperatorNamespace: "openstack-operators"}
	g.Expect(reconcileOS(r, authoritative)).To(Succeed())
	got := &operatorv1beta1.OpenStack{}
	g.Expect(c.Get(context.Background(), client.ObjectKeyFromObject(authoritative), got)).To(Succeed())
	g.Expect(got.Finalizers).ToNot(BeEmpty())
	g.Expect(got.Status.Conditions.Get(operatorv1beta1.CRCreationPolicyReadyCondition)).ToNot(BeNil())
}

// a foreign instance older than the authoritative one must not make it delete itself
func TestReconcileSingletonIgnoresForeignInstances(t *testing.T) {
	g := NewWithT(t)
	foreign := osInstance("tenant", "openstack", operatorv1beta1.CRCreationPolicyOff, true, time.Hour)
	authoritative := osInstance("openstack-operators", "openstack", operatorv1beta1.CRCreationPolicyEnforce, true, time.Minute)
	c := fakeclient.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(foreign, authoritative).
		WithStatusSubresource(&operatorv1beta1.OpenStack{}).Build()
	r := &OpenStackReconciler{Client: c, Scheme: newTestScheme(t), Kclient: k8sfake.NewSimpleClientset(), OperatorNamespace: "openstack-operators"}
	// the rest of the reconcile may fail without bindata; the CR must survive the singleton check
	_ = reconcileOS(r, authoritative)
	// a rejected CR keeps its finalizer and stays readable with a deletion timestamp, so check
	// the timestamp, not just that it exists
	got := &operatorv1beta1.OpenStack{}
	g.Expect(c.Get(context.Background(), client.ObjectKeyFromObject(authoritative), got)).To(Succeed())
	g.Expect(got.DeletionTimestamp.IsZero()).To(BeTrue())
	g.Expect(c.Get(context.Background(), client.ObjectKeyFromObject(foreign), got)).To(Succeed())
	g.Expect(got.DeletionTimestamp.IsZero()).To(BeTrue())
}

// mode off removes the policy even when legacy cleanup fails before applyManifests
func TestReconcileOffModeRemovesPolicyBeforeCleanupError(t *testing.T) {
	g := NewWithT(t)
	instance := osInstance("openstack-operators", "openstack", operatorv1beta1.CRCreationPolicyOff, true, time.Minute)
	policy := &admissionv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: crCreationPolicyName}}
	binding := &admissionv1.ValidatingAdmissionPolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: crCreationPolicyName}}
	base := fakeclient.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(instance, policy, binding).
		WithStatusSubresource(&operatorv1beta1.OpenStack{}).Build()
	c := interceptor.NewClient(base, interceptor.Funcs{
		List: func(ctx context.Context, cl client.WithWatch, l client.ObjectList, opts ...client.ListOption) error {
			if _, ok := l.(*uns.UnstructuredList); ok {
				return errors.New("csv list boom")
			}
			return cl.List(ctx, l, opts...)
		},
	})
	r := &OpenStackReconciler{Client: c, Scheme: newTestScheme(t), Kclient: k8sfake.NewSimpleClientset(), OperatorNamespace: "openstack-operators"}
	g.Expect(reconcileOS(r, instance)).To(MatchError(ContainSubstring("csv list boom")))
	key := client.ObjectKey{Name: crCreationPolicyName}
	g.Expect(apierrors.IsNotFound(base.Get(context.Background(), key, &admissionv1.ValidatingAdmissionPolicy{}))).To(BeTrue())
	g.Expect(apierrors.IsNotFound(base.Get(context.Background(), key, &admissionv1.ValidatingAdmissionPolicyBinding{}))).To(BeTrue())
}

// unknown operator namespace: a same named instance in another namespace is rejected when an older one exists
func TestReconcileUnknownNamespaceSingletonChecksNamespace(t *testing.T) {
	g := NewWithT(t)
	older := osInstance("openstack-operators", "openstack", "", true, time.Hour)
	newer := osInstance("tenant", "openstack", "", true, time.Minute)
	c := fakeclient.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(older, newer).
		WithStatusSubresource(&operatorv1beta1.OpenStack{}).Build()
	r := &OpenStackReconciler{Client: c, Scheme: newTestScheme(t)}
	g.Expect(reconcileOS(r, newer)).To(Succeed())
	// the rejected CR is deleted and must not stay Terminating on our finalizer
	g.Expect(osGone(c, newer)).To(BeTrue())
	got := &operatorv1beta1.OpenStack{}
	g.Expect(c.Get(context.Background(), client.ObjectKeyFromObject(older), got)).To(Succeed())
	g.Expect(got.DeletionTimestamp.IsZero()).To(BeTrue())
}
