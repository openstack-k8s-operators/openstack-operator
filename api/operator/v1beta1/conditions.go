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

package v1beta1

import (
	condition "github.com/openstack-k8s-operators/lib-common/modules/common/condition"
)

// OpenStack Condition Types used by API objects.
const (
	// OpenStackOperatorReadyCondition Status=True condition which indicates if operators have been deployed
	OpenStackOperatorReadyCondition condition.Type = "OpenStackOperatorReadyCondition"

	// OpenStackOperatorDeploymentsReadyCondition Status=True condition which indicates if operator deployments are ready
	OpenStackOperatorDeploymentsReadyCondition condition.Type = "OpenStackOperatorDeploymentsReadyCondition"

	// CRCreationPolicyReadyCondition Status=True condition which indicates that the CR creation policy
	// is in the state of the effective spec.crCreationPolicy mode (applied for enforce/warn, removed
	// for off). A mode skipped because the VAP API is not served is informational and not part of the
	// overall Ready condition; a failure to apply the policy is.
	CRCreationPolicyReadyCondition condition.Type = "CRCreationPolicyReady"
)

// CRCreationPolicySkippedReason - the ValidatingAdmissionPolicy API is not served (Kubernetes < 1.30)
const CRCreationPolicySkippedReason condition.Reason = "PolicyAPINotServed"

// Common Messages used by Openstack operator
const (
	//
	// OpenStackOperatorReady condition messages
	//

	// OpenStackOperatorErrorMessage
	OpenStackOperatorErrorMessage = "OpenStackOperator error occured %s"

	// OpenStackOperatorReadyInitMessage
	OpenStackOperatorReadyInitMessage = "OpenStackOperator not started"

	// OpenStackOperatorReadyRunningMessage
	OpenStackOperatorReadyRunningMessage = "OpenStackOperator in progress"

	// OpenStackOperatorReadyMessage
	OpenStackOperatorReadyMessage = "OpenStackOperator completed"

	//
	// OpenStackOperatorDeploymentsReady condition messages
	//

	// OpenStackOperatorDeploymentsErrorMessage
	OpenStackOperatorDeploymentsErrorMessage = "OpenStackOperatorDeployments error occured %s"

	// OpenStackOperatorDeploymentsReadyInitMessage
	OpenStackOperatorDeploymentsReadyInitMessage = "OpenStackOperatorDeployments not started"

	// OpenStackOperatorDeploymentsReadyRunningMessage
	OpenStackOperatorDeploymentsReadyRunningMessage = "OpenStackOperatorDeployments still in progress: %s"

	// OpenStackOperatorDeploymentsReadyMessage
	OpenStackOperatorDeploymentsReadyMessage = "OpenStackOperatorDeployments completed"

	//
	// CRCreationPolicyReady condition messages
	//

	// CRCreationPolicyReadyInitMessage
	CRCreationPolicyReadyInitMessage = "CR creation policy not applied yet"

	// CRCreationPolicyNotEvaluatedMessage
	CRCreationPolicyNotEvaluatedMessage = "CR creation policy not evaluated"

	// CRCreationPolicyAppliedMessage - arg: mode (enforce or warn)
	CRCreationPolicyAppliedMessage = "CR creation policy applied, mode %s"

	// CRCreationPolicyOffMessage
	CRCreationPolicyOffMessage = "CR creation policy mode off, policy and binding removed"

	// CRCreationPolicySkippedMessage - arg: mode
	CRCreationPolicySkippedMessage = "CR creation policy mode %s not applied: admissionregistration.k8s.io/v1 ValidatingAdmissionPolicy API is not served (Kubernetes < 1.30)"

	// CRCreationPolicyErrorMessage - args: mode, error
	CRCreationPolicyErrorMessage = "CR creation policy mode %s: error %s"
)
