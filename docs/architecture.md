# CSO RBAC architecture

The Cluster Storage Operator (CSO) manages platform-specific CSI driver operators,
storage defaults, and supporting components. CSI operators manage the drivers
themselves. [STOR-1459](https://redhat.atlassian.net/browse/STOR-1459) replaces
CSO's direct `cluster-admin` grant with scoped permissions and explicit delegation.
The goal is to reduce CSO's authority while preserving component permissions.

## Ownership and deployment modes

Files in `manifests/` belong to the release payload and are reconciled by the
Cluster Version Operator (CVO). Embedded files in `assets/` are applied by CSO.
Moving component Role and ClusterRole definitions to CVO separates permission
definitions from the controller that assigns them.

| Resource or responsibility | Standalone | HyperShift |
| --- | --- | --- |
| Component Roles and ClusterRoles | CVO | CVO in the guest; CSO retains management Roles |
| Component ServiceAccounts and bindings | CSO | CSO, using the appropriate guest or management client |
| CSI operator Deployments | CSO in `openshift-cluster-csi-drivers` | CSO in the management control plane namespace |
| CSO's own scoped RBAC | CVO | CVO in the guest; management grants remain separate |
| CSO Deployment and guest credentials | CVO deploys CSO locally | Control Plane Operator (CPO) deploys CSO and supplies guest credentials |

```mermaid
flowchart LR
    subgraph Target["Standalone cluster or HyperShift guest"]
        CVO["CVO"] --> Definitions["Roles and ClusterRoles"]
        Bindings["Component bindings"] --> Definitions
        Bindings --> Accounts["Component ServiceAccounts"]
        GuestAssets["Guest or standalone component assets"]
    end
    CSO["CSO"] --> Bindings
    CSO --> Accounts
    CSO --> GuestAssets
    subgraph Management["HyperShift management cluster only"]
        CPO["CPO"] --> Credentials["CSO Deployment and guest kubeconfig"]
        ManagementAssets["CSI operator Deployments and management RBAC"]
    end
    Credentials --> CSO
    CSO --> ManagementAssets
```

Standalone CSO runs in the cluster it manages. In HyperShift, CSO runs in the
management cluster and uses separate clients for management and guest resources.
The diagram shows ownership relationships, not reconciliation order.

CVO installs component role definitions for the applicable release topology.
CSO selects which platform operators and optional components to start; the
presence of a role definition does not start a workload. HyperShift management
Roles remain CSO-managed because the guest CVO cannot reconcile management
cluster resources.

## CSO's own permissions

CSO needs permissions for its own reconciliation work in addition to permission
to assign component roles. It observes OpenShift configuration to configure
operands, publishes operator health, and maintains component resources. Its
runtime also needs leader election, event recording, Pod admission, and delegated
authentication and authorization for its HTTPS server.

Cluster-wide operations belong in the
[main ClusterRole](../manifests/08_0002_cluster_storage_operator_main_clusterrole.yaml).
Namespaced operations use Roles where CSO manages components or reads OpenShift
configuration. Comments in the YAML explain the reasons for individual grants;
see the [operator Role](../manifests/08_0003_cluster_storage_operator_operator_role.yaml)
and [configuration Role](../manifests/08_0003_cluster_storage_operator_config_role.yaml).

Informer registration also determines the required observation scope. Shared
controllers can watch resources beyond the objects they eventually reconcile,
and register informers before platform selection. Narrowing these permissions
requires checking the informer setup as well as the controller's API calls.
The relevant scope constraints are documented beside the RBAC rules.

## Delegation and escalation checks

Creating a binding requires permission to write that binding and authorization
to grant the referenced role. CSO receives `bind` restricted by `resourceNames`
to the component roles it assigns, rather than directly receiving their combined
permissions. [Origin PR #31916](https://github.com/openshift/origin/pull/31916)
allows this pattern in the RBAC escalation monitor while retaining detection of
unrestricted `bind`; it is a general policy change, not a CSO-specific allowlist.

Named `bind` restricts role names, not destination subjects. CSO could assign
these roles to itself or others, so delegation still carries indirect authority.
CVO controls their definitions. Kubernetes checks that callers creating or
updating role definitions already hold the permissions being granted, unless
they have `escalate`. Giving CVO ownership avoids granting CSO `escalate` or the
combined component permissions just to maintain these definitions. HyperShift
management Role creation remains a separate authorization boundary.

For AWS EBS, CVO creates the
[ClusterRole](../manifests/08_0003_aws_ebs_clusterrole.yaml) and
[Role](../manifests/08_0005_aws_ebs_role.yaml). The
[AWS configuration](../pkg/operator/csidriveroperator/csioperatorclient/aws.go)
selects assets through which CSO creates the ServiceAccount and bindings, then
starts the CSI operator. The bindings assign the CVO-managed roles to that
ServiceAccount. This separates defining permissions from assigning them to the
running component.

## Payload prerequisites

Namespaces must exist before CVO can apply their Roles and bindings. Preserve
that prerequisite in release-builder ordering when adding or moving manifests;
the [CSI namespace manifest](../manifests/02_csi_driver_operators_namespace.yaml)
is one example. Topology inclusion annotations and the Storage capability select
the applicable manifests. The
[deletion manifest](../manifests/99_operator_rbac_delete.yaml) removes the legacy
`cluster-storage-operator-role` binding to `cluster-admin` in all topologies.

## HyperShift credential coordination

Scoped guest RBAC only reduces CSO's direct authority if its guest credentials
use the corresponding ServiceAccount identity. CPO must supply a dedicated guest
kubeconfig to the [HyperShift Deployment](../manifests/10_deployment-hypershift.yaml)
through its ServiceAccount kubeconfig framework and configure the availability
prober to use it. The credentials must authenticate as CSO's guest ServiceAccount
with ServiceAccount groups, without administrative groups. CPO is responsible for
certificate renewal and the resulting Deployment rollout. Shared administrative
credentials used by other components remain separate.

Old CPO with a new guest payload still uses administrative credentials. New CPO
with an old payload uses the ServiceAccount's legacy `cluster-admin` binding.
Both changes are needed for scoped guest access; rollback can restore broad
access. Management permissions and indirect authority through management resources
remain separate. CSO source changes alone do not establish deployed CPO behavior.

## Validation

For RBAC changes, run `make update` and `make check`.
[RBAC tests](../pkg/operator/rbac_test.go) and
[HyperShift checks](../pkg/operator/hypershift_rbac_test.go) verify manifest
ownership, delegation, topology, ordering, and permission boundaries. They do
not emulate API-server admission or prove live permissions are sufficient.

Remote installation and upgrade validation must exclude legacy or other
administrative grants that could mask omissions. Verify CVO recreates Roles,
CSO recreates bindings, SCC admission succeeds, storage becomes Available, and
provisioning works without persistent Forbidden, NotFound, or informer errors.
Exercise platform-specific components and the `StoragePathAlert` exporter gate.
HyperShift additionally requires checking the actual guest identity, supported
CPO/payload combinations, certificate renewal, and rollout. Record CI revisions,
platforms, and gates; one passing platform does not establish complete coverage.
