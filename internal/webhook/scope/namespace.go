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

// Package scope implements the admission side of OpenStack.Spec.AllowedNamespaces.
//
// When the OpenStack CR restricts the deployment to a set of allowed namespaces,
// every operator manager, including the one serving these webhooks, caches and
// watches only those namespaces. A resource created anywhere else would never
// be reconciled and would sit without status or conditions forever, so creation
// is rejected at admission time instead.
package scope

import (
	"fmt"
	"slices"

	common_operator "github.com/openstack-k8s-operators/lib-common/modules/common/operator"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// AllowedNamespaces returns the namespaces this operator is restricted to. An
// empty result means no restriction is configured and the operator is cluster
// scoped.
func AllowedNamespaces() ([]string, error) {
	return common_operator.GetAllowedNamespaces()
}

// outOfScope reports whether namespace falls outside what the operators watch.
// It also returns the configured allowed namespaces for use in messages.
//
// The namespace the operators run in counts as in scope even though it is not
// in the allowed list. lib-common operator.SetManagerOptions always adds it to
// the manager cache, so a resource there is watched and reconciled, and
// rejecting it would be rejecting something that works. It stays out of the
// message, which is about the deployment rather than about the cache.
func outOfScope(namespace string) (bool, []string, error) {
	allowedNamespaces, err := AllowedNamespaces()
	if err != nil {
		return false, nil, err
	}

	if len(allowedNamespaces) == 0 {
		return false, nil, nil
	}

	if slices.Contains(allowedNamespaces, namespace) {
		return false, allowedNamespaces, nil
	}

	if operatorNamespace := common_operator.GetOperatorNamespace(); operatorNamespace != "" && operatorNamespace == namespace {
		return false, allowedNamespaces, nil
	}

	return true, allowedNamespaces, nil
}

// ValidateCreate rejects the creation of a resource in a namespace the operator
// does not watch. It is a no-op when no allowed namespaces are configured.
func ValidateCreate(gr schema.GroupResource, name string, namespace string) error {
	outside, allowedNamespaces, err := outOfScope(namespace)
	if err != nil {
		return apierrors.NewInternalError(err)
	}
	if !outside {
		return nil
	}

	return apierrors.NewForbidden(gr, name, &field.Error{
		Type:     field.ErrorTypeForbidden,
		Field:    "metadata.namespace",
		BadValue: namespace,
		Detail: fmt.Sprintf(
			"%s may only be created in a namespace listed in the OpenStack CR "+
				"spec.allowedNamespaces: %v. No operator watches namespace %q, so "+
				"the resource would never be reconciled.",
			gr.Resource, allowedNamespaces, namespace),
	})
}

// WarnUpdate returns a warning when an existing resource lives outside the
// configured allowed namespaces.
//
// Updates are deliberately not rejected. A resource that predates the
// restriction, or one left behind after the list was narrowed, still has to be
// editable, otherwise its finalizers could not be removed and it could not be
// deleted.
func WarnUpdate(kind string, name string, namespace string) (admission.Warnings, error) {
	outside, allowedNamespaces, err := outOfScope(namespace)
	if err != nil {
		return nil, apierrors.NewInternalError(err)
	}
	if !outside {
		return nil, nil
	}

	return admission.Warnings{fmt.Sprintf(
		"%s %s/%s is outside the OpenStack CR spec.allowedNamespaces %v. "+
			"No operator watches this namespace, so the resource is not being reconciled.",
		kind, namespace, name, allowedNamespaces)}, nil
}
