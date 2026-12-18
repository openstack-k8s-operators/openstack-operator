package bindata

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/template"

	//sprig "github.com/go-task/slim-sprig/v3"
	"github.com/pkg/errors"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/yaml"
	sigsyaml "sigs.k8s.io/yaml"
)

// RenderData -
type RenderData struct {
	Funcs template.FuncMap
	Data  map[string]interface{}
}

// MakeRenderData -
func MakeRenderData() RenderData {
	return RenderData{
		Funcs: template.FuncMap{},
		Data:  map[string]interface{}{},
	}
}

// RenderDir will render all manifests in a directory, descending in to subdirectories
// It will perform template substitutions based on the data supplied by the RenderData
func RenderDir(manifestDir string, d *RenderData) ([]*unstructured.Unstructured, error) {
	out := []*unstructured.Unstructured{}

	if err := filepath.Walk(manifestDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}

		// Skip non-manifest files
		if !strings.HasSuffix(path, ".yml") && !strings.HasSuffix(path, ".yaml") && !strings.HasSuffix(path, ".json") {
			return nil
		}

		objs, err := RenderTemplate(path, d)
		if err != nil {
			return err
		}
		out = append(out, objs...)
		return nil
	}); err != nil {
		return nil, errors.Wrap(err, "error rendering manifests")
	}

	return out, nil
}

// hasEnvVar checks if an EnvVar with a specific name exists in a slice.
func hasEnvVar(envVars []corev1.EnvVar, name string) bool {
	for _, env := range envVars {
		if env.Name == name {
			return true
		}
	}
	return false
}

// isEnvVarTrue checks if an EnvVar with a specific name exists
// and if its value is "true" (case-insensitive).
func isEnvVarTrue(envVars []corev1.EnvVar, name string) bool {
	for _, env := range envVars {
		if env.Name == name {
			// Found the right env var, now check its value.
			// Using ToLower for a case-insensitive comparison ("true", "True", etc.)
			return strings.ToLower(env.Value) == "true"
		}
	}
	// Return false if the env var was not found at all.
	return false
}

// isEnvVarFalse checks if an EnvVar with a specific name exists
// and if its value is "true" (case-insensitive).
func isEnvVarFalse(envVars []corev1.EnvVar, name string) bool {
	for _, env := range envVars {
		if env.Name == name {
			// Found the right env var, now check its value.
			// Using ToLower for a case-insensitive comparison ("true", "True", etc.)
			return strings.ToLower(env.Value) == "false"
		}
	}
	// Return true if the env var was not found at all.
	return true
}

// toYamlIndent marshals v to YAML and indents every line by indent spaces, so a
// structure can be embedded in a template at a fixed indentation.
//
// Templates should use this rather than writing a field at a time. Hand written
// fields quote their values with single quotes, which a value containing a quote
// breaks, and the resulting manifest then fails to parse: the whole directory being
// rendered is lost, not just the one field. Marshalling also keeps a struct and its
// template from drifting apart as fields are added.
func toYamlIndent(indent int, v interface{}) (string, error) {
	out, err := sigsyaml.Marshal(v)
	if err != nil {
		return "", errors.Wrap(err, "failed to marshal value to yaml")
	}

	prefix := strings.Repeat(" ", indent)
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = prefix + line
		}
	}

	return strings.Join(lines, "\n"), nil
}

// RenderTemplate reads, renders, and attempts to parse a yaml or
// json file representing one or more k8s api objects
func RenderTemplate(path string, d *RenderData) ([]*unstructured.Unstructured, error) {
	// Create a FuncMap to register our function.
	funcMap := template.FuncMap{
		"hasEnvVar":     hasEnvVar,
		"isEnvVarTrue":  isEnvVarTrue,
		"isEnvVarFalse": isEnvVarFalse,
		"toYamlIndent":  toYamlIndent,
	}

	tmpl := template.New(path).Option("missingkey=error").Funcs(funcMap)
	if d.Funcs != nil {
		tmpl.Funcs(d.Funcs)
	}

	// Add universal functions
	//tmpl.Funcs(sprig.TxtFuncMap())

	source, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to read manifest %s", path)
	}

	if _, err := tmpl.Parse(string(source)); err != nil {
		return nil, errors.Wrapf(err, "failed to parse manifest %s as template", path)
	}

	rendered := bytes.Buffer{}
	if err := tmpl.Execute(&rendered, d.Data); err != nil {
		return nil, errors.Wrapf(err, "failed to render manifest %s", path)
	}

	out := []*unstructured.Unstructured{}

	// special case - if the entire file is whitespace, skip
	if len(strings.TrimSpace(rendered.String())) == 0 {
		return out, nil
	}

	decoder := yaml.NewYAMLOrJSONDecoder(&rendered, 4096)
	for {
		u := unstructured.Unstructured{}
		if err := decoder.Decode(&u); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, errors.Wrapf(err, "failed to unmarshal manifest %s", path)
		}
		out = append(out, &u)
	}

	return out, nil
}
