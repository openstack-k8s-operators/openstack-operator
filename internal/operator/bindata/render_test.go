package bindata

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func TestToYamlIndent(t *testing.T) {
	optional := true

	testCases := []struct {
		name     string
		env      []corev1.EnvVar
		contains []string
	}{
		{
			// A value containing a quote broke hand written '{{ .Value }}' quoting,
			// and the whole manifest then failed to parse.
			name:     "Value containing a single quote",
			env:      []corev1.EnvVar{{Name: "MSG", Value: "it's enabled"}},
			contains: []string{"name: MSG", `value: it's enabled`},
		},
		{
			name: "Field path containing single quotes",
			env: []corev1.EnvVar{{Name: "ANN", ValueFrom: &corev1.EnvVarSource{
				FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.annotations['example.com/key']"},
			}}},
			contains: []string{"fieldPath: metadata.annotations['example.com/key']"},
		},
		{
			name: "Resource field ref keeps its selector",
			env: []corev1.EnvVar{{Name: "CPU", ValueFrom: &corev1.EnvVarSource{
				ResourceFieldRef: &corev1.ResourceFieldSelector{
					Resource: "limits.cpu",
					Divisor:  resource.MustParse("1"),
				},
			}}},
			contains: []string{"resourceFieldRef:", "resource: limits.cpu"},
		},
		{
			// Dropping optional turns a reference the pod may run without into one
			// that stops the container from starting.
			name: "Secret ref keeps optional",
			env: []corev1.EnvVar{{Name: "S", ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: "s"},
					Key:                  "k",
					Optional:             &optional,
				},
			}}},
			contains: []string{"secretKeyRef:", "optional: true"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := toYamlIndent(8, tc.env)
			if err != nil {
				t.Fatalf("toYamlIndent() error: %v", err)
			}
			for _, want := range tc.contains {
				if !strings.Contains(got, want) {
					t.Errorf("toYamlIndent() missing %q in:\n%s", want, got)
				}
			}
			for _, line := range strings.Split(got, "\n") {
				if line != "" && !strings.HasPrefix(line, "        ") {
					t.Errorf("toYamlIndent() line not indented by 8: %q", line)
				}
			}
		})
	}
}
