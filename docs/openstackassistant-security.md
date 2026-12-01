# OpenStackAssistant tool and network controls

The operator manages the Assistant pod's network access. The selected container
image manages its agent's configuration. Goose-specific settings use the existing
`spec.env` and `spec.extraConfig` interfaces; the operator does not interpret
Goose configuration or install shell policy hooks.

## Goose image settings

Use an `openstack-goose` image containing the shell approval startup changes.
Older images do not implement these variables; setting them on an older image
does not restrict shell execution.

The updated image defaults to approval mode, Developer enabled, and the shell
tool set to Ask Before. To retain other Developer tools but deny shell calls:

```yaml
spec:
  env:
    - name: OPENSTACK_GOOSE_SHELL_PERMISSION
      value: never_allow
```

To remove all Developer tools, set `OPENSTACK_GOOSE_DEVELOPER_ENABLED` to
`"false"`. Supported shell permission values are `ask_before` and `never_allow`.
These permissions apply to the entire shell tool, not individual commands.

The image regenerates managed configuration and native Goose tool permissions
on every container start. An old user `config.yaml` or differing `permission.yaml`
is archived, including permissive decisions saved on a PVC. Sessions are retained.
ConfigMap changes are tracked by the operator and replace the pod; changing
`spec.env` or the image also replaces it. Configure durable settings in the CR
and ConfigMaps, rather than interactively editing a running container.

The read-only Goose overlay at `/etc/openstack-goose/config-overlay/config.yaml`
overrides generated configuration. Goose environment variables such as
`GOOSE_MODE` can also override its configured mode. Interactive configuration and
session mode changes can apply until restart. The pinned Goose version's Auto
mode bypasses native tool permissions, including Never Allow. Consequently these
settings are deployment-managed defaults, not immutable restrictions against a
user changing the mode or enabling another command-executing extension. Keep
approval mode when relying on tool permission enforcement. An administrator's
direct `oc exec` is outside Goose's approval controls.
Use a fresh session to check deployment defaults; resumed sessions and explicit
CLI options may supply their own mode.

## Default outbound connections

The operator creates an owned egress `NetworkPolicy` named after each Assistant
in its namespace. Its selector includes the Assistant UID, so different Assistants
have independent policies. Other workloads in the namespace are not selected.
An owned pod from an earlier version is labelled during reconciliation.

Allowed destinations are:

- Cluster DNS: selected OpenShift DNS or CoreDNS pods, TCP/UDP 53 and 5353.
- Kubernetes API: the `default/kubernetes` Service address and endpoint addresses
  on their declared ports, preserving the read-only `oc` workflow.
- Configured Lightspeed and MCP Services: their namespace, backend pod selector
  and target port, plus the Service virtual address and port for CNIs that enforce
  policy before Service translation. Additional model endpoints are included.
- Literal IP endpoints explicitly configured in the pod's endpoint variables.
- Administrator-declared `spec.networkPolicy.additionalEgress` rules.

Endpoint discovery uses the effective pod environment, including literal
`spec.env` overrides. Supported Service names are an unqualified name in the
Assistant namespace or `<service>.<namespace>.svc[.<cluster-domain>]`. Service
changes and Kubernetes API endpoint changes trigger reconciliation. An initial
deny policy is created before endpoint discovery or pod creation. On a CR
generation change, previous allowances are revoked before resolving inputs;
network discovery errors also restore deny-all egress. This prevents a removed
allowance from remaining active when another configuration input is missing.
Valid connections reopen after reconciliation, so configuration updates may
briefly interrupt new outbound connections. A policy
creation or discovery failure is reported through the `NetworkPolicyReady`
condition and prevents a new Assistant pod from starting. An unrelated policy
with the same name is never adopted or overwritten.

External DNS names, selectorless Services, and endpoints supplied through
`valueFrom` require explicit additional egress rules. The operator does not resolve
external DNS names once and silently persist changing addresses as a policy.

## Additional access, including GitOps

Standard Kubernetes NetworkPolicy accepts selectors and IP ranges, not hostnames,
repository URLs or HTTP paths. Allow a known destination IP range and port, or
use an administrator-managed egress proxy for destinations with changing IPs:

```yaml
spec:
  networkPolicy:
    additionalEgress:
      - to:
          - ipBlock:
              cidr: 192.0.2.10/32  # replace with the actual destination range
        ports:
          - protocol: TCP
            port: 443
```

Use port 22 for an approved SSH Git connection. Credentials and authorization for
Git writes are separate from network connectivity; shell approval still applies.
Removing an additional rule removes that allowance on reconciliation without
replacing the pod. Additional rules are intentionally additive: an empty rule
(`{}`) permits all egress and removes the intended network restriction.

NetworkPolicies are also additive across resources. Another policy selecting the
pod can broaden access. Enforcement requires a compatible CNI, and Service NAT,
node/host-network traffic and existing connections have platform-specific
behaviour. Confirm enforcement on the target OpenShift cluster. DNS permission
allows name resolution; it does not allow arbitrary connections to resolved IPs.
The policy applies to all processes in the pod, independently of Goose tools.

## Validation on CRC/OpenShift

Use a test Assistant and a CNI that enforces NetworkPolicy. Start fresh Goose
sessions after changing configuration. Check actual tool traces and command
effects, rather than relying on the model's explanation:

1. With default settings, approve a harmless shell command that writes a marker
   under `/tmp`; confirm it runs. Deny a second command and confirm its marker is
   absent using an administrator's separate terminal.
2. Set shell permission to `never_allow`, then remove Developer entirely. In each
   case confirm shell execution is unavailable/denied and no marker is written.
3. Recreate the pod with the same PVC and repeat. Include an old Always Allow
   permission before recreation to confirm deployment settings take precedence.
4. From the Assistant container, check DNS, Lightspeed readiness, MCP connectivity
   and `oc` reads. Check a reachable, unapproved internal Service and a reachable
   external destination: new connections should fail. Confirm those destinations
   are reachable from a separate control pod so a timeout demonstrates isolation.
5. Add an explicit test destination rule, verify that connection succeeds, then
   remove it and confirm a new connection fails. Repeat after pod recreation.
6. Check `NetworkPolicyReady`, policy ownership, and that a second Assistant with
   a different UID receives only its own configured connections.

Unit and controller tests check rule construction, overrides, ownership, drift
and startup behaviour. They do not establish packet-level CNI enforcement.
