package k8sdeployer

import (
	"context"
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

const (
	ProdDefaultDenyPolicyName = "prod-default-deny-ingress"
	LabelNamespaceMetadata    = "kubernetes.io/metadata.name"
)

// BuildProdDefaultDenyIngressPolicy builds the Layer 3 prod default-deny ingress
// NetworkPolicy (01 §4.3) that drops all cross-namespace and unauthorized intra-prod traffic.
func BuildProdDefaultDenyIngressPolicy() *networkingv1.NetworkPolicy {
	return &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ProdDefaultDenyPolicyName,
			Namespace: NamespaceProd,
			Labels: map[string]string{
				LabelEnv:       NamespaceProd,
				LabelManagedBy: ManagedByValue,
			},
		},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress:     []networkingv1.NetworkPolicyIngressRule{},
		},
	}
}

type targetNetPolSpec struct {
	service     string
	appPorts    map[int32]struct{}
	adminPorts  map[int32]struct{}
	metricPorts map[int32]struct{}
	callers     map[string]map[int32]struct{} // fromService -> set of target ports
}

// BuildContractNetworkPolicies synthesizes least-privilege NetworkPolicies for namespace from
// `.aiops.yaml` contract dependency edges (01 §4.3 & §4.10):
//   - In prod: includes `prod-default-deny-ingress`.
//   - Per target service: allows Traefik on app port, Observability on metrics port,
//     `aiops/incident-engine` on admin/profiler port, and ONLY declared intra-namespace
//     `.aiops.yaml` dependency callers on the service's app port.
func BuildContractNetworkPolicies(namespace string, edges []ContractDependencyEdge) []*networkingv1.NetworkPolicy {
	var policies []*networkingv1.NetworkPolicy
	if namespace == NamespaceProd {
		policies = append(policies, BuildProdDefaultDenyIngressPolicy())
	}

	targets := map[string]*targetNetPolSpec{}
	ensureTarget := func(svc string) *targetNetPolSpec {
		s := sanitizeK8sName(svc)
		t, ok := targets[s]
		if !ok {
			t = &targetNetPolSpec{
				service:     s,
				appPorts:    map[int32]struct{}{},
				adminPorts:  map[int32]struct{}{},
				metricPorts: map[int32]struct{}{},
				callers:     map[string]map[int32]struct{}{},
			}
			targets[s] = t
		}
		return t
	}

	for _, e := range edges {
		to := sanitizeK8sName(e.ToService)
		if to == "" {
			continue
		}
		t := ensureTarget(to)
		appPort := e.ToPort
		if appPort <= 0 {
			appPort = 8080
		}
		t.appPorts[appPort] = struct{}{}

		metricsPort := e.ToMetricsPort
		if metricsPort <= 0 {
			metricsPort = appPort
		}
		t.metricPorts[metricsPort] = struct{}{}

		if e.ToAdminPort > 0 {
			t.adminPorts[e.ToAdminPort] = struct{}{}
			t.metricPorts[e.ToAdminPort] = struct{}{}
		}

		from := sanitizeK8sName(e.FromService)
		if from != "" {
			if _, ok := t.callers[from]; !ok {
				t.callers[from] = map[int32]struct{}{}
			}
			t.callers[from][appPort] = struct{}{}
		}
	}

	svcNames := make([]string, 0, len(targets))
	for name := range targets {
		svcNames = append(svcNames, name)
	}
	sort.Strings(svcNames)

	tcp := corev1.ProtocolTCP
	for _, svc := range svcNames {
		t := targets[svc]
		var ingress []networkingv1.NetworkPolicyIngressRule

		// 1. Traefik ingress on public app port(s).
		if ports := sortedNetPolPorts(t.appPorts, tcp); len(ports) > 0 {
			ingress = append(ingress, networkingv1.NetworkPolicyIngressRule{
				From: []networkingv1.NetworkPolicyPeer{
					{
						NamespaceSelector: &metav1.LabelSelector{
							MatchLabels: map[string]string{LabelNamespaceMetadata: NamespaceTraefik},
						},
					},
				},
				Ports: ports,
			})
		}

		// 2. Observability (VictoriaMetrics / OTel) on metrics port(s).
		if ports := sortedNetPolPorts(t.metricPorts, tcp); len(ports) > 0 {
			ingress = append(ingress, networkingv1.NetworkPolicyIngressRule{
				From: []networkingv1.NetworkPolicyPeer{
					{
						NamespaceSelector: &metav1.LabelSelector{
							MatchLabels: map[string]string{LabelNamespaceMetadata: NamespaceObservability},
						},
					},
				},
				Ports: ports,
			})
		}

		// 3. incident-engine in aiops namespace on internal admin/profiler port(s).
		if ports := sortedNetPolPorts(t.adminPorts, tcp); len(ports) > 0 {
			ingress = append(ingress, networkingv1.NetworkPolicyIngressRule{
				From: []networkingv1.NetworkPolicyPeer{
					{
						NamespaceSelector: &metav1.LabelSelector{
							MatchLabels: map[string]string{LabelNamespaceMetadata: NamespaceAIOps},
						},
						PodSelector: &metav1.LabelSelector{
							MatchLabels: map[string]string{LabelAppName: "incident-engine"},
						},
					},
				},
				Ports: ports,
			})
		}

		// 4. Contract-verified intra-namespace callers from `.aiops.yaml` dependencies[].
		callerNames := make([]string, 0, len(t.callers))
		for cName := range t.callers {
			callerNames = append(callerNames, cName)
		}
		sort.Strings(callerNames)
		for _, caller := range callerNames {
			ports := sortedNetPolPorts(t.callers[caller], tcp)
			if len(ports) == 0 {
				continue
			}
			ingress = append(ingress, networkingv1.NetworkPolicyIngressRule{
				From: []networkingv1.NetworkPolicyPeer{
					{
						PodSelector: &metav1.LabelSelector{
							MatchLabels: map[string]string{LabelAppName: caller},
						},
					},
				},
				Ports: ports,
			})
		}

		policies = append(policies, &networkingv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "contract-allow-" + svc,
				Namespace: namespace,
				Labels: map[string]string{
					LabelAppName:   svc,
					LabelEnv:       namespace,
					LabelManagedBy: ManagedByValue,
				},
			},
			Spec: networkingv1.NetworkPolicySpec{
				PodSelector: metav1.LabelSelector{
					MatchLabels: map[string]string{LabelAppName: svc},
				},
				PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
				Ingress:     ingress,
			},
		})
	}

	return policies
}

func sortedNetPolPorts(portSet map[int32]struct{}, proto corev1.Protocol) []networkingv1.NetworkPolicyPort {
	if len(portSet) == 0 {
		return nil
	}
	nums := make([]int, 0, len(portSet))
	for p := range portSet {
		nums = append(nums, int(p))
	}
	sort.Ints(nums)
	out := make([]networkingv1.NetworkPolicyPort, 0, len(nums))
	for _, n := range nums {
		p := proto
		portVal := intstr.FromInt32(int32(n))
		out = append(out, networkingv1.NetworkPolicyPort{
			Protocol: &p,
			Port:     &portVal,
		})
	}
	return out
}

// SyncContractNetworkPolicy reconciles default-deny (in prod) and contract-synthesized
// NetworkPolicies for namespace in Kubernetes.
func (c *Client) SyncContractNetworkPolicy(ctx context.Context, namespace string, edges []ContractDependencyEdge) error {
	if strings.TrimSpace(namespace) == "" {
		return fmt.Errorf("%w: namespace is required", ErrInvalidNamespace)
	}
	policies := BuildContractNetworkPolicies(namespace, edges)
	for _, np := range policies {
		existing, err := c.kube.NetworkingV1().NetworkPolicies(namespace).Get(ctx, np.Name, metav1.GetOptions{})
		if err == nil {
			np.ResourceVersion = existing.ResourceVersion
			_, err = c.kube.NetworkingV1().NetworkPolicies(namespace).Update(ctx, np, metav1.UpdateOptions{})
		} else if apierrors.IsNotFound(err) {
			_, err = c.kube.NetworkingV1().NetworkPolicies(namespace).Create(ctx, np, metav1.CreateOptions{})
		}
		if err != nil {
			return fmt.Errorf("k8s-deployer: apply networkpolicy %s/%s: %w", namespace, np.Name, err)
		}
	}
	return nil
}
