package bindata

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"text/template"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	uns "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

const (
	templateFile      = "../../../config/operator/cr-creation-policy.yaml"
	policyFile        = "../../../bindata/operator/cr-creation-policy.yaml"
	roleFile          = "../../../bindata/operator/trusted-requester-role.yaml"
	initGrantRoleFile = "../../../config/operator/rbac/trusted_requester_grant_role.yaml"
	managerRoleFile   = "../../../config/rbac/role.yaml"
	initRoleFile      = "../../../config/operator/rbac/role.yaml"
	bundleManagerGlob = "../../../config/operator/bundle-rbac/*-manager-role.yaml"
	cinderManagerRole = "../../../config/operator/bundle-rbac/cinder-operator-manager-role.yaml"
	crdsGlob          = "../../../bindata/crds/*.yaml"
	// OLM owned, not in bindata/crds, but guarded too (see hack/gen-cr-guard.sh)
	openstackCRD = "../../../config/crd/bases/operator.openstack.org_openstacks.yaml"
)

// createOnlyGroup is the group of the OpenStack CR: guarded for CREATE only, so that the
// break-glass (spec.crCreationPolicy: off) never depends on the policy.
const createOnlyGroup = "operator.openstack.org"

// crdGroups returns the sorted, unique groups of the CRDs shipped in bindata/crds and
// of the OpenStack CRD, i.e. the groups the policy must guard.
func crdGroups(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(crdsGlob)
	if err != nil || len(files) == 0 {
		t.Fatalf("no CRDs found: %v", err)
	}
	files = append(files, openstackCRD)
	set := map[string]bool{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		dec := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
		for {
			crd := &apiextensionsv1.CustomResourceDefinition{}
			if err := dec.Decode(crd); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				t.Fatalf("failed to decode %s: %v", f, err)
			}
			if crd.Kind == "CustomResourceDefinition" {
				set[crd.Spec.Group] = true
			}
		}
	}
	groups := []string{}
	for g := range set {
		groups = append(groups, g)
	}
	sort.Strings(groups)
	return groups
}

func decodeAll(t *testing.T, raw []byte) []*uns.Unstructured {
	t.Helper()
	out := []*uns.Unstructured{}
	dec := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
	for {
		obj := &uns.Unstructured{}
		if err := dec.Decode(&obj.Object); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("failed to decode: %v", err)
		}
		if len(obj.Object) > 0 {
			out = append(out, obj)
		}
	}
	return out
}

// renderedPolicy renders the generated file the way the controller does, in enforce mode.
func renderedPolicy(t *testing.T) []*uns.Unstructured {
	t.Helper()
	return renderedPolicyWith(t, "Deny")
}

func renderedPolicyWith(t *testing.T, actions string) []*uns.Unstructured {
	t.Helper()
	raw, err := os.ReadFile(policyFile)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := template.Must(template.New("p").Parse(string(raw))).Execute(&b, map[string]string{"CRCreationPolicyActions": actions}); err != nil {
		t.Fatal(err)
	}
	return decodeAll(t, b.Bytes())
}

// policyName returns the name of the generated ValidatingAdmissionPolicy.
func policyName(t *testing.T) string {
	t.Helper()
	for _, o := range renderedPolicy(t) {
		if o.GetKind() == "ValidatingAdmissionPolicy" {
			return o.GetName()
		}
	}
	t.Fatal("no ValidatingAdmissionPolicy in the generated policy file")
	return ""
}

// deniedByPolicy is true only when err is the rejection of this policy, not
// any other failure (RBAC, unknown kind, malformed object, ...).
func deniedByPolicy(err error, policy string) bool {
	return err != nil && apierrors.IsInvalid(err) &&
		strings.Contains(err.Error(), "ValidatingAdmissionPolicy '"+policy+"'") &&
		strings.Contains(err.Error(), "denied request") &&
		// an expression that errors is rejected with failurePolicy Fail too; that is a bug, not a denial
		!strings.Contains(err.Error(), "resulted in error")
}

// expectedPolicy applies to the template what hack/gen-cr-guard.sh does, so a
// template edit that was not regenerated is caught here.
func expectedPolicy(t *testing.T, groups []string) string {
	t.Helper()
	main := []string{}
	for _, g := range groups {
		if g != createOnlyGroup {
			main = append(main, g)
		}
	}
	return expectedPolicyWith(t, main)
}

func expectedPolicyWith(t *testing.T, groups []string) string {
	t.Helper()
	raw, err := os.ReadFile(templateFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := []string{}
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(l, "# TEMPLATE:") {
			continue
		}
		lines = append(lines, l)
	}
	out := strings.Join(lines, "\n")
	out = strings.Replace(out, "# @HEADER_NOTE@", "# NOTE: this file is automatically generated by hack/gen-cr-guard.sh from\n# config/operator/cr-creation-policy.yaml, do not edit it.", 1)
	out = strings.Replace(out, "__CREATE_ONLY_GROUPS__", createOnlyGroup, 1)
	return strings.Replace(out, "__GUARDED_GROUPS__", strings.Join(groups, ", "), 1)
}

func scope(cluster bool) apiextensionsv1.ResourceScope {
	if cluster {
		return apiextensionsv1.ClusterScoped
	}
	return apiextensionsv1.NamespaceScoped
}

func loadClusterRole(t *testing.T, path string) *rbacv1.ClusterRole {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	role := &rbacv1.ClusterRole{}
	if err := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096).Decode(role); err != nil {
		t.Fatal(err)
	}
	return role
}

func loadRole(t *testing.T) *rbacv1.ClusterRole {
	t.Helper()
	return loadClusterRole(t, roleFile)
}

func hasRule(role *rbacv1.ClusterRole, group, resource, verb string) bool {
	contains := func(list []string, target string) bool {
		for _, v := range list {
			if v == target || v == "*" {
				return true
			}
		}
		return false
	}
	for _, r := range role.Rules {
		if contains(r.APIGroups, group) && contains(r.Resources, resource) && contains(r.Verbs, verb) {
			return true
		}
	}
	return false
}

// TestGeneratedGuardFiles checks that the committed policy and role carry
// exactly the groups of bindata/crds (run hack/gen-cr-guard.sh if this fails).
func TestGeneratedGuardFiles(t *testing.T) {
	want := strings.Join(crdGroups(t), ",")

	var policyGroups []string
	for _, o := range renderedPolicy(t) {
		if o.GetKind() != "ValidatingAdmissionPolicy" {
			continue
		}
		rules, _, _ := uns.NestedSlice(o.Object, "spec", "matchConstraints", "resourceRules")
		if len(rules) != 2 {
			t.Fatalf("want exactly two resource rules, got %d", len(rules))
		}
		for i, ops := range []string{"CREATE,UPDATE", "CREATE"} {
			r := rules[i].(map[string]any)
			g, _, _ := uns.NestedStringSlice(r, "apiGroups")
			policyGroups = append(policyGroups, g...)
			if i == 1 && strings.Join(g, ",") != createOnlyGroup {
				t.Errorf("second rule groups = %v, want only %s", g, createOnlyGroup)
			}
			for field, want := range map[string]string{"apiVersions": "*", "operations": ops, "resources": "*"} {
				if got, _, _ := uns.NestedStringSlice(r, field); strings.Join(got, ",") != want {
					t.Errorf("policy rule %d %s = %v, want %s", i, field, got, want)
				}
			}
		}
	}
	sort.Strings(policyGroups)
	if got := strings.Join(policyGroups, ","); got != want {
		t.Errorf("policy groups out of date:\n got %s\nwant %s", got, want)
	}

	got, err := os.ReadFile(policyFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != expectedPolicy(t, crdGroups(t)) {
		t.Errorf("%s does not match %s, run hack/gen-cr-guard.sh", policyFile, templateFile)
	}

	// what the design promises about the policy itself
	for _, o := range renderedPolicy(t) {
		switch o.GetKind() {
		case "ValidatingAdmissionPolicy":
			if fp, _, _ := uns.NestedString(o.Object, "spec", "failurePolicy"); fp != "Fail" {
				t.Errorf("failurePolicy = %q, the design says Fail", fp)
			}
		case "ValidatingAdmissionPolicyBinding":
			// the rendered enforce mode; the mode is set by the OpenStack CR (see the controller test)
			if a, _, _ := uns.NestedStringSlice(o.Object, "spec", "validationActions"); strings.Join(a, ",") != "Deny" {
				t.Errorf("validationActions = %v, want [Deny]", a)
			}
		}
	}

	role := loadRole(t)
	if role.Name != "openstack-operator-trusted-requester" {
		t.Errorf("trusted requester role name = %q, want openstack-operator-trusted-requester", role.Name)
	}
	if len(role.Rules) != 2 || strings.Join(role.Rules[1].APIGroups, ",") != want {
		t.Errorf("trusted requester role groups out of date, run hack/gen-cr-guard.sh")
	}
	if len(role.Labels) != 0 {
		t.Errorf("trusted requester role must not carry labels (OLM aggregation): %v", role.Labels)
	}
	initGrantRole := loadClusterRole(t, initGrantRoleFile)
	if !reflect.DeepEqual(initGrantRole.Rules, role.Rules) {
		t.Errorf("%s rules differ from %s, run hack/gen-cr-guard.sh", initGrantRoleFile, roleFile)
	}

	// Sub-operator manager roles and openstack-operator manager-role must grant create on
	// operator.openstack.org/trusted-requesters so operator SAs pass the policy via RBAC.
	bundleRoles, err := filepath.Glob(bundleManagerGlob)
	if err != nil || len(bundleRoles) == 0 {
		t.Fatalf("no bundle manager roles found: %v", err)
	}
	for _, path := range bundleRoles {
		if !hasRule(loadClusterRole(t, path), createOnlyGroup, "trusted-requesters", "create") {
			t.Errorf("%s does not grant create on %s/trusted-requesters, run hack/gen-cr-guard.sh", path, createOnlyGroup)
		}
	}
	mgrRole := loadClusterRole(t, managerRoleFile)
	if !hasRule(mgrRole, createOnlyGroup, "trusted-requesters", "create") {
		t.Errorf("%s does not grant create on %s/trusted-requesters, run make manifests", managerRoleFile, createOnlyGroup)
	}
	// Only the init controller manages ValidatingAdmissionPolicy resources; openstack-operator-controller-manager must not.
	initRole := loadClusterRole(t, initRoleFile)
	for _, res := range []string{"validatingadmissionpolicies", "validatingadmissionpolicybindings"} {
		if hasRule(mgrRole, "admissionregistration.k8s.io", res, "create") || hasRule(mgrRole, "admissionregistration.k8s.io", res, "delete") {
			t.Errorf("%s must not grant write access on admissionregistration.k8s.io/%s", managerRoleFile, res)
		}
		if !hasRule(initRole, "admissionregistration.k8s.io", res, "create") {
			t.Errorf("%s must grant create on admissionregistration.k8s.io/%s", initRoleFile, res)
		}
	}
	// The init controller reconciles openstack-operator-trusted-requester without RBAC escalate.
	for _, verb := range []string{"create", "get", "update", "delete"} {
		if !hasRule(initRole, "rbac.authorization.k8s.io", "clusterroles", verb) {
			t.Errorf("%s must grant %s on rbac.authorization.k8s.io/clusterroles", initRoleFile, verb)
		}
	}
	if hasRule(initRole, "rbac.authorization.k8s.io", "clusterroles", "escalate") {
		t.Errorf("%s must not grant escalate on rbac.authorization.k8s.io/clusterroles", initRoleFile)
	}
}

// TestMakefileCoversManagerRBACControllers ensures every internal/controller/<domain>
// package that defines +kubebuilder:rbac markers (except the init controller under
// internal/controller/operator) is listed in Makefile's manager-role generation paths.
func TestMakefileCoversManagerRBACControllers(t *testing.T) {
	makefile, err := os.ReadFile("../../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	var mgrLine string
	for _, line := range strings.Split(string(makefile), "\n") {
		if strings.Contains(line, "rbac:roleName=manager-role") {
			mgrLine = line
			break
		}
	}
	if mgrLine == "" {
		t.Fatal("manager-role controller-gen line not found in Makefile")
	}
	if strings.Contains(mgrLine, "./internal/controller/operator/") || strings.Contains(mgrLine, "./internal/...") {
		t.Errorf("Makefile manager-role paths must not include internal/controller/operator or ./internal/...: %s", mgrLine)
	}
	entries, err := os.ReadDir("../../../internal/controller")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "operator" {
			continue
		}
		dir := filepath.Join("../../../internal/controller", e.Name())
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		hasMarker := false
		for _, f := range files {
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "+kubebuilder:rbac:") {
				hasMarker = true
				break
			}
		}
		if hasMarker {
			want := "./internal/controller/" + e.Name() + "/..."
			if !strings.Contains(mgrLine, want) {
				t.Errorf("internal/controller/%s has +kubebuilder:rbac markers but %q is missing from Makefile manager-role paths", e.Name(), want)
			}
		}
	}
}

// TestCSVGroupsAreGuarded checks that every API group the CSV owns is in a rule of the generated
// policy, and that operator.openstack.org (the OpenStack CR) is only in the CREATE only rule.
func TestCSVGroupsAreGuarded(t *testing.T) {
	raw, err := os.ReadFile("../../../config/manifests/bases/openstack-operator.clusterserviceversion.yaml")
	if err != nil {
		t.Fatal(err)
	}
	csv := &struct {
		Spec struct {
			CRDs struct {
				Owned []struct {
					Name string `json:"name"`
				} `json:"owned"`
			} `json:"customresourcedefinitions"`
		} `json:"spec"`
	}{}
	if err := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096).Decode(csv); err != nil {
		t.Fatal(err)
	}
	if len(csv.Spec.CRDs.Owned) == 0 {
		t.Fatal("no owned CRDs found in the CSV")
	}
	guarded := map[string]bool{}
	for _, o := range renderedPolicy(t) {
		if o.GetKind() == "ValidatingAdmissionPolicy" {
			rules, _, _ := uns.NestedSlice(o.Object, "spec", "matchConstraints", "resourceRules")
			for _, r := range rules {
				groups, _, _ := uns.NestedStringSlice(r.(map[string]any), "apiGroups")
				ops, _, _ := uns.NestedStringSlice(r.(map[string]any), "operations")
				for _, g := range groups {
					guarded[g] = true
					if g == createOnlyGroup && strings.Join(ops, ",") != "CREATE" {
						t.Errorf("%s must only be in a CREATE only rule, found in a rule with operations %v", g, ops)
					}
				}
			}
		}
	}
	if len(guarded) == 0 {
		t.Fatal("no guarded groups in the generated policy")
	}
	if !guarded[createOnlyGroup] {
		t.Errorf("%s is not guarded at all", createOnlyGroup)
	}
	for _, c := range csv.Spec.CRDs.Owned {
		_, group, ok := strings.Cut(c.Name, ".")
		if !ok {
			continue
		}
		if !guarded[group] {
			t.Errorf("CSV owns %s but group %s is not guarded by the policy", c.Name, group)
		}
	}
}

// TestCRCreationPolicy applies the real generated policy and role to an API
// server and checks who may create or change the guarded resources.
// Needs KUBEBUILDER_ASSETS.
func TestCRCreationPolicy(t *testing.T) {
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
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// stand-ins for guarded CRDs; topology and test are groups no hand list ever named
	standins := []struct {
		group, kind, plural string
		cluster             bool
	}{
		{"cinder.openstack.org", "Cinder", "cinders", false},
		{"cinder.openstack.org", "CinderVolume", "cindervolumes", false},
		{"core.openstack.org", "OpenStackControlPlane", "openstackcontrolplanes", false},
		{"topology.openstack.org", "Topology", "topologies", false},
		{"test.openstack.org", "Tempest", "tempests", false},
		{"unrelated.example.com", "Thing", "things", false},
		{"cinder.openstack.org", "ClusterThing", "clusterthings", true},
		{"operator.openstack.org", "OpenStack", "openstacks", false},
	}
	for _, g := range standins {
		preserve := true
		must(admin.Create(ctx, &apiextensionsv1.CustomResourceDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: g.plural + "." + g.group},
			Spec: apiextensionsv1.CustomResourceDefinitionSpec{
				Group: g.group,
				Names: apiextensionsv1.CustomResourceDefinitionNames{Kind: g.kind, Plural: g.plural},
				Scope: scope(g.cluster),
				Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{
					Name: "v1beta1", Served: true, Storage: true,
					Subresources: &apiextensionsv1.CustomResourceSubresources{Status: &apiextensionsv1.CustomResourceSubresourceStatus{}},
					Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
						Type: "object", XPreserveUnknownFields: &preserve,
					}},
				}},
			},
		}))
	}
	// the matrix below hits every stand-in endpoint; wait until each CRD is served
	for _, g := range standins {
		name := g.plural + "." + g.group
		if err := wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
			crd := &apiextensionsv1.CustomResourceDefinition{}
			if err := admin.Get(ctx, types.NamespacedName{Name: name}, crd); err != nil {
				return false, err
			}
			for _, c := range crd.Status.Conditions {
				if c.Type == apiextensionsv1.Established && c.Status == apiextensionsv1.ConditionTrue {
					return true, nil
				}
			}
			return false, nil
		}); err != nil {
			t.Fatalf("CRD %s not established: %v", name, err)
		}
	}
	for _, ns := range []string{"a", "b"} {
		must(admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}))
	}

	for _, o := range renderedPolicy(t) {
		must(admin.Create(ctx, o))
	}

	// the shipped trusted requester role, as the admin binds it
	role := loadRole(t)
	must(admin.Create(ctx, role))
	bind := func(name, kind, subject, ns string) {
		rb := &rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: kind},
			Subjects:   []rbacv1.Subject{{APIGroup: "rbac.authorization.k8s.io", Kind: "User", Name: subject}},
		}
		must(admin.Create(ctx, rb))
	}
	// "crs" stands in for what OLM aggregates into edit/admin: plain CRUD on the CRs.
	// The policy, not RBAC, must be what stops these users.
	must(admin.Create(ctx, &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "crs"},
		Rules: []rbacv1.PolicyRule{{
			APIGroups: []string{"cinder.openstack.org", "core.openstack.org", "topology.openstack.org", "test.openstack.org", "unrelated.example.com"},
			Resources: []string{"*", "*/status"}, Verbs: []string{"create", "update", "patch", "get", "delete"},
		}, {
			// not "*": that would include the virtual resource trusted-requesters
			APIGroups: []string{"operator.openstack.org"},
			Resources: []string{"openstacks", "openstacks/status"}, Verbs: []string{"create", "update", "patch", "get", "delete"},
		}},
	}))
	must(admin.Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "crs"},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "crs"},
		Subjects:   []rbacv1.Subject{{APIGroup: "rbac.authorization.k8s.io", Kind: "Group", Name: "crs-users"}},
	}))
	bind("trusted", role.Name, "trusted-a", "a")
	bind("edit", "edit", "editor-a", "a")
	bind("admin", "admin", "admin-a", "a")
	// a user that is cluster-admin through the ClusterRole (not system:masters),
	// like the default kubeadmin: passes through the wildcard rule only
	must(admin.Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "kubeadmin"},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "cluster-admin"},
		Subjects:   []rbacv1.Subject{{APIGroup: "rbac.authorization.k8s.io", Kind: "User", Name: "kubeadmin"}},
	}))
	// "scc-user" may use the privileged SCC
	must(admin.Create(ctx, &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "scc"},
		Rules:      []rbacv1.PolicyRule{{APIGroups: []string{"security.openshift.io"}, Resources: []string{"securitycontextconstraints"}, ResourceNames: []string{"privileged"}, Verbs: []string{"use"}}},
	}))
	must(admin.Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "scc"},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "scc"},
		Subjects:   []rbacv1.Subject{{APIGroup: "rbac.authorization.k8s.io", Kind: "User", Name: "scc-user"}},
	}))
	// Operator controller-manager SAs pass the policy through their real generated ClusterRoles
	// (granting create on operator.openstack.org/trusted-requesters), not username pattern matching.
	for _, op := range []struct {
		rolePath, sa string
	}{
		{cinderManagerRole, "cinder-operator-controller-manager"},
		{managerRoleFile, "openstack-operator-controller-manager"},
	} {
		r := loadClusterRole(t, op.rolePath)
		must(admin.Create(ctx, r))
		must(admin.Create(ctx, &rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: r.Name},
			RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: r.Name},
			Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: op.sa, Namespace: "openstack-operators"}},
		}))
	}

	cr := func(group, kind, ns, name string) *uns.Unstructured {
		o := &uns.Unstructured{}
		o.SetAPIVersion(group + "/v1beta1")
		o.SetKind(kind)
		o.SetName(name)
		o.SetNamespace(ns)
		return o
	}

	// the policy takes a moment to become active: wait until a plain user is
	// rejected by the policy
	policy := policyName(t)
	deadline := time.Now().Add(30 * time.Second)
	for i := 0; ; i++ {
		err := as("tenant", "crs-users").Create(ctx, cr("cinder.openstack.org", "Cinder", "default", fmt.Sprintf("probe%d", i)))
		if deniedByPolicy(err, policy) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("policy never became active, last err: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}

	opSA := "system:serviceaccount:openstack-operators:cinder-operator-controller-manager"
	const opNS = "system:serviceaccount:openstack-operators:"
	tests := []struct {
		name            string
		c               client.Client
		group, kind, ns string
		wantErr         bool
	}{
		{"tenant cinder", as("tenant", "crs-users"), "cinder.openstack.org", "Cinder", "a", true},
		{"tenant sub-CR kind not named anywhere", as("tenant", "crs-users"), "cinder.openstack.org", "CinderVolume", "a", true},
		{"tenant ctlplane", as("tenant", "crs-users"), "core.openstack.org", "OpenStackControlPlane", "a", true},
		{"tenant CR of a group no hand list named (topology)", as("tenant", "crs-users"), "topology.openstack.org", "Topology", "a", true},
		{"tenant CR of a group no hand list named (test)", as("tenant", "crs-users"), "test.openstack.org", "Tempest", "a", true},
		{"tenant CR of an unrelated group", as("tenant", "crs-users"), "unrelated.example.com", "Thing", "a", false},
		{"operator namespace SA", as(opSA, "crs-users"), "cinder.openstack.org", "Cinder", "a", false},
		{"openstack-operator SA", as(opNS+"openstack-operator-controller-manager", "crs-users"), "cinder.openstack.org", "Cinder", "a", false},
		{"unbound SA in operator namespace with operator suffix", as(opNS+"rogue-operator-controller-manager", "crs-users"), "cinder.openstack.org", "Cinder", "a", true},
		{"default SA of the operator namespace", as(opNS+"default", "crs-users"), "cinder.openstack.org", "Cinder", "a", true},
		{"builder SA of the operator namespace", as(opNS+"builder", "crs-users"), "cinder.openstack.org", "Cinder", "a", true},
		{"unbound init-like SA creates no CRs", as(opNS+"openstack-operator-controller-init-unbound", "crs-users"), "cinder.openstack.org", "Cinder", "a", true},
		{"SA of another namespace with the operator suffix", as("system:serviceaccount:tenant:cinder-operator-controller-manager", "crs-users"), "cinder.openstack.org", "Cinder", "a", true},
		{"operator suffix without the SA prefix", as("cinder-operator-controller-manager", "crs-users"), "cinder.openstack.org", "Cinder", "a", true},
		{"tenant OpenStack CR", as("tenant", "crs-users"), "operator.openstack.org", "OpenStack", "a", true},
		{"edit user OpenStack CR", as("editor-a", "crs-users"), "operator.openstack.org", "OpenStack", "a", true},
		{"controller SA OpenStack CR", as(opSA, "crs-users"), "operator.openstack.org", "OpenStack", "a", false},
		{"trusted requester OpenStack CR", as("trusted-a"), "operator.openstack.org", "OpenStack", "a", false},
		{"cluster-admin OpenStack CR", as("kubeadmin"), "operator.openstack.org", "OpenStack", "a", false},
		{"SA of another namespace", as("system:serviceaccount:tenant:builder", "crs-users"), "cinder.openstack.org", "Cinder", "a", true},
		{"user allowed to use privileged SCC", as("scc-user", "crs-users"), "cinder.openstack.org", "Cinder", "a", false},
		{"trusted requester in a, namespace a", as("trusted-a"), "cinder.openstack.org", "Cinder", "a", false},
		{"trusted requester in a, namespace b", as("trusted-a", "crs-users"), "cinder.openstack.org", "Cinder", "b", true},
		{"edit user in a", as("editor-a", "crs-users"), "cinder.openstack.org", "Cinder", "a", true},
		{"admin user in a", as("admin-a", "crs-users"), "cinder.openstack.org", "Cinder", "a", true},
		{"envtest admin (system:masters)", admin, "core.openstack.org", "OpenStackControlPlane", "b", false},
		{"cluster-admin through the ClusterRole (kubeadmin)", as("kubeadmin"), "core.openstack.org", "OpenStackControlPlane", "b", false},
		{"cluster-admin through the ClusterRole (kubeadmin), service CR", as("kubeadmin"), "cinder.openstack.org", "Cinder", "a", false},
	}
	for i, tc := range tests {
		err := tc.c.Create(ctx, cr(tc.group, tc.kind, tc.ns, fmt.Sprintf("t%d", i)))
		if tc.wantErr && !deniedByPolicy(err, policy) {
			t.Errorf("%s: want a rejection by the policy, got %v", tc.name, err)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("%s: want it allowed, got %v", tc.name, err)
		}
	}

	// UPDATE is denied only when .spec changes
	existing := cr("cinder.openstack.org", "Cinder", "a", "upd")
	existing.Object["spec"] = map[string]any{"image": "a"}
	must(admin.Create(ctx, existing))
	update := func(c client.Client, mutate func(*uns.Unstructured)) error {
		o := cr("cinder.openstack.org", "Cinder", "a", "upd")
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
		name    string
		c       client.Client
		mutate  func(*uns.Unstructured)
		wantErr bool
	}{
		{"tenant changes spec", as("editor-a", "crs-users"), setImage("b"), true},
		{"tenant changes only metadata", as("editor-a", "crs-users"), setLabel, false},
		{"operator namespace SA changes spec", as(opSA, "crs-users"), setImage("c"), false},
		{"trusted requester changes spec", as("trusted-a"), setImage("e"), false},
		{"cluster-admin through the ClusterRole changes spec", as("kubeadmin"), setImage("f"), false},
		{"user allowed to use privileged SCC changes spec", as("scc-user", "crs-users"), setImage("d"), false},
	}
	for _, tc := range updTests {
		err := update(tc.c, tc.mutate)
		if tc.wantErr && !deniedByPolicy(err, policy) {
			t.Errorf("%s: want a rejection by the policy, got %v", tc.name, err)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("%s: want it allowed, got %v", tc.name, err)
		}
	}

	// what the policy must not touch: status, finalizers, deletes, objects without a spec
	editor := as("editor-a", "crs-users")
	{
		o := cr("cinder.openstack.org", "Cinder", "a", "upd")
		must(admin.Get(ctx, client.ObjectKeyFromObject(o), o))
		o.Object["status"] = map[string]any{"phase": "x"}
		if err := editor.Status().Update(ctx, o); err != nil {
			t.Errorf("status update by an untrusted user must not be evaluated: %v", err)
		}
		must(admin.Get(ctx, client.ObjectKeyFromObject(o), o))
		o.SetFinalizers([]string{"example.com/test"})
		if err := editor.Update(ctx, o); err != nil {
			t.Errorf("finalizer-only update by an untrusted user must not be evaluated: %v", err)
		}
		must(admin.Get(ctx, client.ObjectKeyFromObject(o), o))
		o.SetFinalizers(nil)
		must(admin.Update(ctx, o))
	}
	{
		// owner references only: metadata, must not be evaluated
		owner := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "owner", Namespace: "a"}}
		must(admin.Create(ctx, owner))
		o := cr("cinder.openstack.org", "Cinder", "a", "upd")
		must(admin.Get(ctx, client.ObjectKeyFromObject(o), o))
		o.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "v1", Kind: "ConfigMap", Name: owner.Name, UID: owner.UID}})
		if err := editor.Update(ctx, o); err != nil {
			t.Errorf("owner-reference-only update by an untrusted user must not be evaluated: %v", err)
		}
	}
	{
		// the shipped role must also allow deleting what it allows to create
		del := cr("cinder.openstack.org", "Cinder", "a", "del-trusted")
		must(admin.Create(ctx, del))
		if err := as("trusted-a").Delete(ctx, del); err != nil {
			t.Errorf("a user bound to the trusted requester role must be able to delete: %v", err)
		}
	}
	{
		del := cr("cinder.openstack.org", "Cinder", "a", "del")
		must(admin.Create(ctx, del))
		if err := editor.Delete(ctx, del); err != nil {
			t.Errorf("delete by an untrusted user must not be evaluated: %v", err)
		}
	}
	{
		nospec := cr("cinder.openstack.org", "Cinder", "a", "nospec")
		must(admin.Create(ctx, nospec))
		o := cr("cinder.openstack.org", "Cinder", "a", "nospec")
		must(admin.Get(ctx, client.ObjectKeyFromObject(o), o))
		o.SetLabels(map[string]string{"x": "y"})
		if err := editor.Update(ctx, o); err != nil {
			t.Errorf("metadata-only update of an object without a spec: %v", err)
		}
		must(admin.Get(ctx, client.ObjectKeyFromObject(o), o))
		o.Object["spec"] = map[string]any{"image": "a"}
		if err := editor.Update(ctx, o); !deniedByPolicy(err, policy) {
			t.Errorf("adding a spec must be rejected by the policy, got %v", err)
		}
	}

	// the OpenStack CR is guarded for CREATE only: spec.crCreationPolicy switches the policy, and the
	// mode patch (off) is the break-glass, so an UPDATE of it is by design never evaluated by the policy
	// (update rights on this CR are administrative anyway).
	{
		osCR := func() *uns.Unstructured { return cr("operator.openstack.org", "OpenStack", "a", "openstack") }
		o := osCR()
		o.Object["spec"] = map[string]any{"crCreationPolicy": "enforce"}
		must(admin.Create(ctx, o))
		o = osCR()
		must(admin.Get(ctx, client.ObjectKeyFromObject(o), o))
		o.Object["spec"] = map[string]any{"crCreationPolicy": "off"}
		if err := editor.Update(ctx, o); err != nil {
			t.Errorf("spec update of the OpenStack CR by an edit user must not be evaluated by the policy (break-glass): %v", err)
		}
		// the same spec change on a guarded service CR is still rejected
		if err := update(editor, setImage("zz")); !deniedByPolicy(err, policy) {
			t.Errorf("spec change of a guarded service CR must still be rejected, got %v", err)
		}
		initSA := as(opNS+"openstack-operator-controller-init", "crs-users")
		// status (subresource) update, like the init controller
		o = osCR()
		must(admin.Get(ctx, client.ObjectKeyFromObject(o), o))
		o.Object["status"] = map[string]any{"deployedOperatorCount": int64(1)}
		if err := initSA.Status().Update(ctx, o); err != nil {
			t.Errorf("status update by the init controller SA must not be evaluated: %v", err)
		}
		// a merge patch of the metadata, how PatchInstance writes the finalizer
		if err := initSA.Patch(ctx, osCR(), client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"labels":{"a":"b"}}}`))); err != nil {
			t.Errorf("metadata patch by the init controller SA must not be evaluated: %v", err)
		}
	}

	// cluster scoped CR: no namespace to scope the permission to, must not make the expression error
	clusterThing := func(name string) *uns.Unstructured {
		o := &uns.Unstructured{}
		o.SetAPIVersion("cinder.openstack.org/v1beta1")
		o.SetKind("ClusterThing")
		o.SetName(name)
		return o
	}
	for i, tc := range []struct {
		name    string
		c       client.Client
		wantErr bool
	}{
		{"tenant, cluster scoped CR", as("tenant", "crs-users"), true},
		{"role bound in a namespace, cluster scoped CR", as("trusted-a", "crs-users"), true},
		{"operator namespace SA, cluster scoped CR", as(opSA, "crs-users"), false},
		{"cluster-admin through the ClusterRole, cluster scoped CR", as("kubeadmin"), false},
	} {
		err := tc.c.Create(ctx, clusterThing(fmt.Sprintf("ct%d", i)))
		if tc.wantErr && !deniedByPolicy(err, policy) {
			t.Errorf("%s: want a rejection by the policy, got %v", tc.name, err)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("%s: want it allowed, got %v", tc.name, err)
		}
	}

	// Verify against real Kubernetes RBAC privilege-escalation checks that the init controller
	// (with config/operator/rbac/role.yaml + trusted_requester_grant_role.yaml, and NO escalate)
	// can create, update, and delete ClusterRole/openstack-operator-trusted-requester, and cannot
	// modify an unrelated ClusterRole.
	{
		initRole := loadClusterRole(t, initRoleFile)
		initGrantRole := loadClusterRole(t, initGrantRoleFile)
		must(admin.Create(ctx, initRole))
		must(admin.Create(ctx, initGrantRole))
		initSubject := []rbacv1.Subject{{Kind: rbacv1.UserKind, Name: opNS + "openstack-operator-controller-init"}}
		must(admin.Create(ctx, &rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: "init-operator-role"},
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: initRole.Name},
			Subjects:   initSubject,
		}))
		must(admin.Create(ctx, &rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: "init-trusted-requester-grant"},
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: initGrantRole.Name},
			Subjects:   initSubject,
		}))
		initClient := as(opNS + "openstack-operator-controller-init")

		// Remove the pre-created role so initClient exercises the real Create path first.
		must(admin.Delete(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: role.Name}}))

		rawRole, err := os.ReadFile(roleFile)
		must(err)
		for _, step := range []string{"create", "update"} {
			objs := decodeAll(t, rawRole)
			if len(objs) != 1 {
				t.Fatalf("want 1 object in %s, got %d", roleFile, len(objs))
			}
			if step == "update" {
				// Mutate existing role (simulating an older release missing a group) and verify ApplyObject refreshes it.
				existingRole := &rbacv1.ClusterRole{}
				must(admin.Get(ctx, types.NamespacedName{Name: role.Name}, existingRole))
				existingRole.Rules[1].APIGroups = existingRole.Rules[1].APIGroups[:1]
				must(admin.Update(ctx, existingRole))
			}
			if err := ApplyObject(ctx, initClient, objs[0]); err != nil {
				t.Fatalf("init controller %s of %s failed without escalate: %v", step, role.Name, err)
			}
		}
		// Unrelated ClusterRole must not be modifiable by the init controller (resourceNames scoping).
		other := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "unrelated-role"}}
		must(admin.Create(ctx, other))
		if err := initClient.Delete(ctx, other); !apierrors.IsForbidden(err) {
			t.Errorf("init controller must not be able to delete unrelated ClusterRole, got %v", err)
		}
		// Deleting the managed role itself must succeed.
		if err := initClient.Delete(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: role.Name}}); err != nil {
			t.Errorf("init controller must be able to delete %s: %v", role.Name, err)
		}
	}
}

// TestCRCreationPolicyModes checks the effect of the validationActions of the
// binding per mode against an API server: enforce rejects an untrusted user,
// warn lets the request through with a warning, and without the policy
// (mode off) it is allowed. Needs KUBEBUILDER_ASSETS.
func TestCRCreationPolicyModes(t *testing.T) {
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
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	preserve := true
	must(admin.Create(ctx, &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "cinders.cinder.openstack.org"},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: "cinder.openstack.org",
			Names: apiextensionsv1.CustomResourceDefinitionNames{Kind: "Cinder", Plural: "cinders"},
			Scope: apiextensionsv1.NamespaceScoped,
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{
				Name: "v1beta1", Served: true, Storage: true,
				Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
					Type: "object", XPreserveUnknownFields: &preserve,
				}},
			}},
		},
	}))
	must(admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "a"}}))
	must(admin.Create(ctx, &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "crs"},
		Rules:      []rbacv1.PolicyRule{{APIGroups: []string{"cinder.openstack.org"}, Resources: []string{"*"}, Verbs: []string{"*"}}},
	}))
	must(admin.Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "crs"},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "crs"},
		Subjects:   []rbacv1.Subject{{APIGroup: "rbac.authorization.k8s.io", Kind: "Group", Name: "crs-users"}},
	}))

	warnings := &warningRecorder{}
	c := rest.CopyConfig(cfg)
	c.Impersonate = rest.ImpersonationConfig{UserName: "tenant", Groups: []string{"crs-users"}}
	c.WarningHandler = warnings
	tenant, err := client.New(c, client.Options{Scheme: s})
	if err != nil {
		t.Fatal(err)
	}
	cr := func(name string) *uns.Unstructured {
		o := &uns.Unstructured{}
		o.SetAPIVersion("cinder.openstack.org/v1beta1")
		o.SetKind("Cinder")
		o.SetName(name)
		o.SetNamespace("a")
		return o
	}
	policy := policyName(t)
	apply := func(actions string) {
		for _, o := range renderedPolicyWith(t, actions) {
			if err := admin.Create(ctx, o); err != nil {
				t.Fatal(err)
			}
		}
	}
	remove := func() {
		for _, o := range renderedPolicy(t) {
			must(client.IgnoreNotFound(admin.Delete(ctx, o)))
		}
	}
	// the policy takes a moment to become active, a change of the binding too
	eventually := func(what string, ok func(i int) bool) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for i := 0; !ok(i); i++ {
			if time.Now().After(deadline) {
				t.Fatalf("%s: condition not reached", what)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}

	apply("Deny")
	eventually("enforce", func(i int) bool {
		return deniedByPolicy(tenant.Create(ctx, cr(fmt.Sprintf("enforce%d", i))), policy)
	})

	remove()
	apply("Warn, Audit")
	eventually("warn", func(i int) bool {
		warnings.reset()
		err := tenant.Create(ctx, cr(fmt.Sprintf("warn%d", i)))
		if err != nil && !deniedByPolicy(err, policy) {
			t.Fatalf("warn: unexpected error %v", err)
		}
		// the stale binding (no warning, or still Deny) may be cached for a moment
		return err == nil && warnings.contains(policy)
	})
	// a warn mode request goes through with a warning of this policy
	warnings.reset()
	must(tenant.Create(ctx, cr("warn-final")))
	if !warnings.contains(policy) {
		t.Errorf("warn: no warning for %s returned, got %v", policy, warnings.list())
	}

	remove()
	eventually("off", func(i int) bool {
		warnings.reset()
		return tenant.Create(ctx, cr(fmt.Sprintf("off%d", i))) == nil && !warnings.contains(policy)
	})
}

type warningRecorder struct {
	mu sync.Mutex
	w  []string
}

func (r *warningRecorder) HandleWarningHeader(_ int, _ string, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.w = append(r.w, text)
}
func (r *warningRecorder) reset() { r.mu.Lock(); r.w = nil; r.mu.Unlock() }
func (r *warningRecorder) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.w...)
}
func (r *warningRecorder) contains(sub string) bool {
	for _, w := range r.list() {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}
