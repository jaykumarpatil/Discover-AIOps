package k8sdeployer

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Canonical 5+2 least-privilege ServiceAccount names (01 §4.1).
const (
	SAOrchestrator   = "aiops-orchestrator-sa"
	SAIncidentEngine = "aiops-incident-engine-sa"
	SAA2ASync        = "aiops-a2a-sync-sa"
	SAUIDashboard    = "aiops-ui-dashboard-sa"
	SACode           = "aiops-code-sa"
	SAActRunner      = "act-runner-builder-sa"
	SATelepresence   = "telepresence-traffic-manager-sa"

	SecretCosignPrivKey = "cosign-priv-key"
	SecretCosignPubKey  = "cosign-pub-key"
)

// RBACBundle contains all 5+2 least-privilege ServiceAccounts, namespace-scoped Roles,
// and RoleBindings (ZERO ClusterRoles / ZERO cluster-admin!).
type RBACBundle struct {
	ServiceAccounts []*corev1.ServiceAccount
	Roles           []*rbacv1.Role
	RoleBindings    []*rbacv1.RoleBinding
}

// BuildPlatformRBAC constructs the complete 5+2 least-privilege RBAC model per 01 §4.1:
//   - aiops-orchestrator-sa: ns-scoped Roles in dev/stage/prod/aiops + batch/v1 cronjobs in aiops (NO cluster-admin, NO gitea ns!)
//   - aiops-incident-engine-sa: STRICTLY read-only (get/list/watch) in dev/stage/prod/aiops, ZERO write verbs, ZERO secrets!
//   - aiops-a2a-sync-sa, aiops-ui-dashboard-sa, aiops-code-sa: ZERO K8s RBAC, automountServiceAccountToken=false!
//   - act-runner-builder-sa: gitea ns ONLY (jobs, pods, pods/log, cosign-priv-key)!
//   - telepresence-traffic-manager-sa: dev/stage/aiops ONLY — ZERO RBAC in prod!
func BuildPlatformRBAC() *RBACBundle {
	automountTrue := true
	automountFalse := false

	bundle := &RBACBundle{
		ServiceAccounts: []*corev1.ServiceAccount{
			buildSA(SAOrchestrator, NamespaceAIOps, &automountTrue),
			buildSA(SAIncidentEngine, NamespaceAIOps, &automountTrue),
			buildSA(SAA2ASync, NamespaceAIOps, &automountFalse),
			buildSA(SAUIDashboard, NamespaceAIOps, &automountFalse),
			buildSA(SACode, NamespaceAIOps, &automountFalse),
			buildSA(SAActRunner, NamespaceGitea, &automountTrue),
			buildSA(SATelepresence, NamespaceAmbassador, &automountTrue),
		},
	}

	// 1. aiops-orchestrator-sa: namespace-scoped Roles in dev, stage, prod, aiops (NEVER gitea or kube-system).
	orchNamespaces := []string{NamespaceDev, NamespaceStage, NamespaceProd, NamespaceAIOps}
	for _, ns := range orchNamespaces {
		rules := []rbacv1.PolicyRule{
			{
				APIGroups: []string{"apps"},
				Resources: []string{"deployments", "replicasets"},
				Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
			},
			{
				APIGroups: []string{""},
				Resources: []string{"services", "configmaps", "secrets"},
				Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
			},
			{
				APIGroups: []string{""},
				Resources: []string{"pods", "pods/log", "events"},
				Verbs:     []string{"get", "list", "watch"},
			},
			{
				APIGroups: []string{"gateway.networking.k8s.io"},
				Resources: []string{"httproutes"},
				Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
			},
			{
				APIGroups: []string{"networking.k8s.io"},
				Resources: []string{"networkpolicies"},
				Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
			},
			{
				APIGroups: []string{"autoscaling"},
				Resources: []string{"horizontalpodautoscalers"},
				Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
			},
			{
				APIGroups: []string{"policy"},
				Resources: []string{"poddisruptionbudgets"},
				Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
			},
		}
		if ns == NamespaceAIOps {
			rules = append(rules, rbacv1.PolicyRule{
				APIGroups: []string{"batch"},
				Resources: []string{"cronjobs"},
				Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
			})
		}
		roleName := "aiops-orchestrator-role"
		bundle.Roles = append(bundle.Roles, buildRole(roleName, ns, rules))
		bundle.RoleBindings = append(bundle.RoleBindings, buildRoleBinding(roleName+"-binding", ns, roleName, SAOrchestrator, NamespaceAIOps))
	}

	// 2. aiops-incident-engine-sa: STRICTLY read-only (get/list/watch), ZERO write verbs, ZERO secrets!
	for _, ns := range orchNamespaces {
		rules := []rbacv1.PolicyRule{
			{
				APIGroups: []string{""},
				Resources: []string{"pods", "pods/log", "events", "services"},
				Verbs:     []string{"get", "list", "watch"},
			},
			{
				APIGroups: []string{"apps"},
				Resources: []string{"deployments", "replicasets"},
				Verbs:     []string{"get", "list", "watch"},
			},
			{
				APIGroups: []string{"gateway.networking.k8s.io"},
				Resources: []string{"httproutes"},
				Verbs:     []string{"get", "list", "watch"},
			},
			{
				APIGroups: []string{"autoscaling"},
				Resources: []string{"horizontalpodautoscalers"},
				Verbs:     []string{"get", "list", "watch"},
			},
		}
		roleName := "aiops-incident-engine-readonly"
		bundle.Roles = append(bundle.Roles, buildRole(roleName, ns, rules))
		bundle.RoleBindings = append(bundle.RoleBindings, buildRoleBinding(roleName+"-binding", ns, roleName, SAIncidentEngine, NamespaceAIOps))
	}

	// 3/4/5. aiops-a2a-sync-sa, aiops-ui-dashboard-sa, aiops-code-sa receive ZERO Roles or RoleBindings.

	// 6. act-runner-builder-sa: gitea namespace ONLY (Kaniko jobs, pods, pods/log, cosign-priv-key).
	actRules := []rbacv1.PolicyRule{
		{
			APIGroups: []string{"batch"},
			Resources: []string{"jobs"},
			Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
		},
		{
			APIGroups: []string{""},
			Resources: []string{"pods", "pods/log"},
			Verbs:     []string{"get", "list", "watch", "create", "delete"},
		},
		{
			APIGroups:     []string{""},
			Resources:     []string{"secrets"},
			ResourceNames: []string{SecretCosignPrivKey},
			Verbs:         []string{"get"},
		},
	}
	bundle.Roles = append(bundle.Roles, buildRole("act-runner-builder-role", NamespaceGitea, actRules))
	bundle.RoleBindings = append(bundle.RoleBindings, buildRoleBinding("act-runner-builder-binding", NamespaceGitea, "act-runner-builder-role", SAActRunner, NamespaceGitea))

	// 7. telepresence-traffic-manager-sa: dev, stage, aiops ONLY — ZERO RBAC in prod!
	tpNamespaces := []string{NamespaceDev, NamespaceStage, NamespaceAIOps}
	for _, ns := range tpNamespaces {
		tpRules := []rbacv1.PolicyRule{
			{
				APIGroups: []string{""},
				Resources: []string{"pods", "services", "endpoints", "configmaps", "events"},
				Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
			},
			{
				APIGroups: []string{"apps"},
				Resources: []string{"deployments", "replicasets"},
				Verbs:     []string{"get", "list", "watch", "update", "patch"},
			},
		}
		roleName := "telepresence-traffic-manager-role"
		bundle.Roles = append(bundle.Roles, buildRole(roleName, ns, tpRules))
		bundle.RoleBindings = append(bundle.RoleBindings, buildRoleBinding(roleName+"-binding", ns, roleName, SATelepresence, NamespaceAmbassador))
	}

	return bundle
}

// ApplyPlatformRBAC idempotently creates or updates all 5+2 ServiceAccounts, Roles, and RoleBindings.
func (c *Client) ApplyPlatformRBAC(ctx context.Context) (*RBACBundle, error) {
	bundle := BuildPlatformRBAC()
	for _, sa := range bundle.ServiceAccounts {
		existing, err := c.kube.CoreV1().ServiceAccounts(sa.Namespace).Get(ctx, sa.Name, metav1.GetOptions{})
		if err == nil {
			sa.ResourceVersion = existing.ResourceVersion
			_, err = c.kube.CoreV1().ServiceAccounts(sa.Namespace).Update(ctx, sa, metav1.UpdateOptions{})
		} else if apierrors.IsNotFound(err) {
			_, err = c.kube.CoreV1().ServiceAccounts(sa.Namespace).Create(ctx, sa, metav1.CreateOptions{})
		}
		if err != nil {
			return nil, fmt.Errorf("k8s-deployer: apply serviceaccount %s/%s: %w", sa.Namespace, sa.Name, err)
		}
	}

	for _, role := range bundle.Roles {
		existing, err := c.kube.RbacV1().Roles(role.Namespace).Get(ctx, role.Name, metav1.GetOptions{})
		if err == nil {
			role.ResourceVersion = existing.ResourceVersion
			_, err = c.kube.RbacV1().Roles(role.Namespace).Update(ctx, role, metav1.UpdateOptions{})
		} else if apierrors.IsNotFound(err) {
			_, err = c.kube.RbacV1().Roles(role.Namespace).Create(ctx, role, metav1.CreateOptions{})
		}
		if err != nil {
			return nil, fmt.Errorf("k8s-deployer: apply role %s/%s: %w", role.Namespace, role.Name, err)
		}
	}

	for _, rb := range bundle.RoleBindings {
		existing, err := c.kube.RbacV1().RoleBindings(rb.Namespace).Get(ctx, rb.Name, metav1.GetOptions{})
		if err == nil {
			rb.ResourceVersion = existing.ResourceVersion
			_, err = c.kube.RbacV1().RoleBindings(rb.Namespace).Update(ctx, rb, metav1.UpdateOptions{})
		} else if apierrors.IsNotFound(err) {
			_, err = c.kube.RbacV1().RoleBindings(rb.Namespace).Create(ctx, rb, metav1.CreateOptions{})
		}
		if err != nil {
			return nil, fmt.Errorf("k8s-deployer: apply rolebinding %s/%s: %w", rb.Namespace, rb.Name, err)
		}
	}

	return bundle, nil
}

func buildSA(name, namespace string, automount *bool) *corev1.ServiceAccount {
	return &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels: map[string]string{
				LabelManagedBy: ManagedByValue,
			},
		},
		AutomountServiceAccountToken: automount,
	}
}

func buildRole(name, namespace string, rules []rbacv1.PolicyRule) *rbacv1.Role {
	return &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels: map[string]string{
				LabelManagedBy: ManagedByValue,
			},
		},
		Rules: rules,
	}
}

func buildRoleBinding(name, namespace, roleName, saName, saNamespace string) *rbacv1.RoleBinding {
	return &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels: map[string]string{
				LabelManagedBy: ManagedByValue,
			},
		},
		Subjects: []rbacv1.Subject{
			{
				Kind:      rbacv1.ServiceAccountKind,
				Name:      saName,
				Namespace: saNamespace,
			},
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "Role",
			Name:     roleName,
		},
	}
}
