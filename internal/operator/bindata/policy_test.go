package bindata

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"text/template"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	uns "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// TestSCCCreatorPolicy applies the real policy to an API server and checks who
// may create the resources it guards. Needs KUBEBUILDER_ASSETS.
func TestSCCCreatorPolicy(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS not set")
	}
	ctx := context.Background()
	env := &envtest.Environment{}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = env.Stop() }()

	s := runtime.NewScheme()
	_ = scheme.AddToScheme(s)
	_ = apiextensionsv1.AddToScheme(s)
	admin, err := client.New(cfg, client.Options{Scheme: s})
	if err != nil {
		t.Fatal(err)
	}
	as := func(user string, groups ...string) client.Client {
		c := rest.CopyConfig(cfg)
		c.Impersonate = rest.ImpersonationConfig{UserName: user, Groups: groups}
		cl, err := client.New(c, client.Options{Scheme: s})
		if err != nil {
			t.Fatal(err)
		}
		return cl
	}

	// stand-ins for the guarded CRDs
	for _, g := range []struct{ group, kind, plural string }{
		{"cinder.openstack.org", "Cinder", "cinders"},
		{"core.openstack.org", "OpenStackControlPlane", "openstackcontrolplanes"},
		{"keystone.openstack.org", "KeystoneAPI", "keystoneapis"},
	} {
		preserve := true
		crd := &apiextensionsv1.CustomResourceDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: g.plural + "." + g.group},
			Spec: apiextensionsv1.CustomResourceDefinitionSpec{
				Group: g.group,
				Names: apiextensionsv1.CustomResourceDefinitionNames{Kind: g.kind, Plural: g.plural},
				Scope: apiextensionsv1.NamespaceScoped,
				Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{
					Name: "v1beta1", Served: true, Storage: true,
					Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
						Type: "object", XPreserveUnknownFields: &preserve,
					}},
				}},
			},
		}
		if err := admin.Create(ctx, crd); err != nil {
			t.Fatal(err)
		}
	}

	// render and apply the real policy
	raw, err := os.ReadFile("../../../config/operator/scc-creator-policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var rendered bytes.Buffer
	if err := template.Must(template.New("p").Parse(string(raw))).Execute(&rendered, map[string]string{"OperatorNamespace": "openstack-operators"}); err != nil {
		t.Fatal(err)
	}
	dec := yaml.NewYAMLOrJSONDecoder(&rendered, 4096)
	for {
		obj := &uns.Unstructured{}
		if err := dec.Decode(&obj.Object); err != nil {
			break
		}
		if len(obj.Object) == 0 {
			continue
		}
		if err := admin.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}

	// let every impersonated user create the resources; the policy must be what decides
	if err := admin.Create(ctx, &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "creators"},
		Rules:      []rbacv1.PolicyRule{{APIGroups: []string{"cinder.openstack.org", "core.openstack.org", "keystone.openstack.org"}, Resources: []string{"*"}, Verbs: []string{"create", "update", "patch"}}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := admin.Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "creators"},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "creators"},
		Subjects:   []rbacv1.Subject{{APIGroup: "rbac.authorization.k8s.io", Kind: "Group", Name: "creators"}},
	}); err != nil {
		t.Fatal(err)
	}
	// "scc-user" may also use the privileged SCC
	if err := admin.Create(ctx, &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "scc"},
		Rules:      []rbacv1.PolicyRule{{APIGroups: []string{"security.openshift.io"}, Resources: []string{"securitycontextconstraints"}, ResourceNames: []string{"privileged"}, Verbs: []string{"use"}}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := admin.Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "scc"},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "scc"},
		Subjects:   []rbacv1.Subject{{APIGroup: "rbac.authorization.k8s.io", Kind: "User", Name: "scc-user"}},
	}); err != nil {
		t.Fatal(err)
	}

	cr := func(group, kind, name string) *uns.Unstructured {
		o := &uns.Unstructured{}
		o.SetAPIVersion(group + "/v1beta1")
		o.SetKind(kind)
		o.SetName(name)
		o.SetNamespace("default")
		return o
	}

	// the policy takes a moment to become active: wait until the tenant is rejected
	deadline := time.Now().Add(30 * time.Second)
	for i := 0; ; i++ {
		err := as("tenant", "creators").Create(ctx, cr("cinder.openstack.org", "Cinder", fmt.Sprintf("probe%d", i)))
		if apierrors.IsForbidden(err) || apierrors.IsInvalid(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("policy never became active, last err: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}

	tests := []struct {
		name    string
		c       client.Client
		group   string
		kind    string
		wantErr bool
	}{
		{"tenant cinder", as("tenant", "creators"), "cinder.openstack.org", "Cinder", true},
		{"tenant keystoneapi (any resource of a listed group)", as("tenant", "creators"), "keystone.openstack.org", "KeystoneAPI", true},
		{"operator namespace SA keystoneapi", as("system:serviceaccount:openstack-operators:keystone-operator-controller-manager", "creators"), "keystone.openstack.org", "KeystoneAPI", false},
		{"tenant ctlplane", as("tenant", "creators"), "core.openstack.org", "OpenStackControlPlane", true},
		{"operator namespace SA", as("system:serviceaccount:openstack-operators:openstack-operator-controller-manager", "creators"), "cinder.openstack.org", "Cinder", false},
		{"other namespace SA", as("system:serviceaccount:tenant:builder", "creators"), "cinder.openstack.org", "Cinder", true},
		{"user allowed to use privileged SCC", as("scc-user", "creators"), "cinder.openstack.org", "Cinder", false},
		{"cluster admin", admin, "core.openstack.org", "OpenStackControlPlane", false},
	}
	for i, tc := range tests {
		err := tc.c.Create(ctx, cr(tc.group, tc.kind, fmt.Sprintf("t%d", i)))
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err = %v, wantErr %v", tc.name, err, tc.wantErr)
		}
	}

	// UPDATE only warns, and only when .spec changes
	existing := cr("cinder.openstack.org", "Cinder", "upd")
	existing.Object["spec"] = map[string]any{"image": "a"}
	if err := admin.Create(ctx, existing); err != nil {
		t.Fatal(err)
	}
	update := func(c client.Client, mutate func(*uns.Unstructured)) error {
		o := cr("cinder.openstack.org", "Cinder", "upd")
		if err := admin.Get(ctx, client.ObjectKeyFromObject(o), o); err != nil {
			return err
		}
		mutate(o)
		return c.Update(ctx, o)
	}
	setImage := func(img string) func(*uns.Unstructured) {
		return func(o *uns.Unstructured) { o.Object["spec"] = map[string]any{"image": img} }
	}
	setLabel := func(o *uns.Unstructured) { o.SetLabels(map[string]string{"x": "y"}) }
	updTests := []struct {
		name     string
		user     string
		mutate   func(*uns.Unstructured)
		wantWarn bool
	}{
		{"tenant changes spec", "tenant", setImage("b"), true},
		{"tenant changes only metadata", "tenant", setLabel, false},
		{"operator namespace SA changes spec", "system:serviceaccount:openstack-operators:cinder-operator-controller-manager", setImage("c"), false},
		{"user allowed to use privileged SCC changes spec", "scc-user", setImage("d"), false},
	}
	for _, tc := range updTests {
		var warns *warnRecorder
		var err error
		// the update binding may lag the create binding a little
		for end := time.Now().Add(15 * time.Second); ; time.Sleep(500 * time.Millisecond) {
			c := rest.CopyConfig(cfg)
			c.Impersonate = rest.ImpersonationConfig{UserName: tc.user, Groups: []string{"creators"}}
			warns = &warnRecorder{}
			c.WarningHandler = warns
			var cl client.Client
			if cl, err = client.New(c, client.Options{Scheme: s}); err != nil {
				t.Fatal(err)
			}
			if err = update(cl, tc.mutate); err != nil {
				t.Errorf("%s: update must never be denied, got %v", tc.name, err)
				break
			}
			if warns.has("privileged SecurityContextConstraint") == tc.wantWarn || time.Now().After(end) {
				break
			}
		}
		if got := warns.has("privileged SecurityContextConstraint"); got != tc.wantWarn {
			t.Errorf("%s: warned = %v, want %v", tc.name, got, tc.wantWarn)
		}
	}
}

type warnRecorder struct {
	mu   sync.Mutex
	msgs []string
}

func (w *warnRecorder) HandleWarningHeader(_ int, _ string, text string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.msgs = append(w.msgs, text)
}

func (w *warnRecorder) has(sub string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, m := range w.msgs {
		if strings.Contains(m, sub) {
			return true
		}
	}
	return false
}
