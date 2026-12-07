package k8sdeployer

import (
	"context"
	"fmt"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	schedulingv1 "k8s.io/api/scheduling/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// Canonical PriorityClass names.
const (
	PriorityClassControlPlane = "aiops-control-plane-critical"
	PriorityClassWorkload     = "aiops-workload-standard"
	PriorityClassBatchCI      = "aiops-batch-ci"
)

// HPASpec configures an autoscaling/v2 HorizontalPodAutoscaler.
type HPASpec struct {
	Namespace               string
	Name                    string
	TargetDeployment        string
	MinReplicas             int32
	MaxReplicas             int32
	TargetCPUUtilization    int32
	TargetMemoryUtilization int32
}

// DefaultControlPlaneHPASpecs returns the canonical HA scaling ranges (01 §2.1):
// adk-orchestrator 2..10, a2a-sync-agent 2..10, ui-dashboard 2..10, incident-engine 2..20.
func DefaultControlPlaneHPASpecs() []HPASpec {
	return []HPASpec{
		{Namespace: NamespaceAIOps, Name: "adk-orchestrator-hpa", TargetDeployment: "adk-orchestrator", MinReplicas: 2, MaxReplicas: 10, TargetCPUUtilization: 70, TargetMemoryUtilization: 80},
		{Namespace: NamespaceAIOps, Name: "a2a-sync-agent-hpa", TargetDeployment: "a2a-sync-agent", MinReplicas: 2, MaxReplicas: 10, TargetCPUUtilization: 70, TargetMemoryUtilization: 80},
		{Namespace: NamespaceAIOps, Name: "ui-dashboard-hpa", TargetDeployment: "ui-dashboard", MinReplicas: 2, MaxReplicas: 10, TargetCPUUtilization: 70, TargetMemoryUtilization: 80},
		{Namespace: NamespaceAIOps, Name: "incident-engine-hpa", TargetDeployment: "incident-engine", MinReplicas: 2, MaxReplicas: 20, TargetCPUUtilization: 65, TargetMemoryUtilization: 80},
	}
}

// BuildHPA constructs an autoscaling/v2 HorizontalPodAutoscaler targeting a Deployment.
func BuildHPA(spec HPASpec) *autoscalingv2.HorizontalPodAutoscaler {
	minRep := spec.MinReplicas
	if minRep <= 0 {
		minRep = 2
	}
	maxRep := spec.MaxReplicas
	if maxRep < minRep {
		maxRep = minRep
	}
	cpuUtil := spec.TargetCPUUtilization
	if cpuUtil <= 0 {
		cpuUtil = 70
	}

	metrics := []autoscalingv2.MetricSpec{
		{
			Type: autoscalingv2.ResourceMetricSourceType,
			Resource: &autoscalingv2.ResourceMetricSource{
				Name: corev1.ResourceCPU,
				Target: autoscalingv2.MetricTarget{
					Type:               autoscalingv2.UtilizationMetricType,
					AverageUtilization: &cpuUtil,
				},
			},
		},
	}
	if spec.TargetMemoryUtilization > 0 {
		memUtil := spec.TargetMemoryUtilization
		metrics = append(metrics, autoscalingv2.MetricSpec{
			Type: autoscalingv2.ResourceMetricSourceType,
			Resource: &autoscalingv2.ResourceMetricSource{
				Name: corev1.ResourceMemory,
				Target: autoscalingv2.MetricTarget{
					Type:               autoscalingv2.UtilizationMetricType,
					AverageUtilization: &memUtil,
				},
			},
		})
	}

	name := spec.Name
	if name == "" {
		name = spec.TargetDeployment + "-hpa"
	}

	return &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: spec.Namespace,
			Labels: map[string]string{
				LabelAppName:   spec.TargetDeployment,
				LabelManagedBy: ManagedByValue,
			},
		},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       spec.TargetDeployment,
			},
			MinReplicas: &minRep,
			MaxReplicas: maxRep,
			Metrics:     metrics,
		},
	}
}

// BuildPDB constructs a policy/v1 PodDisruptionBudget (default minAvailable: 1).
func BuildPDB(namespace, name string, matchLabels map[string]string, minAvailable int32) *policyv1.PodDisruptionBudget {
	if minAvailable <= 0 {
		minAvailable = 1
	}
	minAvailVal := intstr.FromInt32(minAvailable)
	return &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels: map[string]string{
				LabelManagedBy: ManagedByValue,
			},
		},
		Spec: policyv1.PodDisruptionBudgetSpec{
			MinAvailable: &minAvailVal,
			Selector: &metav1.LabelSelector{
				MatchLabels: cloneStringMap(matchLabels),
			},
		},
	}
}

// BuildTopologySpreadConstraints returns hostname + zone TopologySpreadConstraints
// to distribute HA replicas across the 3-node Kind/production cluster cleanly.
func BuildTopologySpreadConstraints(matchLabels map[string]string) []corev1.TopologySpreadConstraint {
	sel := &metav1.LabelSelector{MatchLabels: cloneStringMap(matchLabels)}
	return []corev1.TopologySpreadConstraint{
		{
			MaxSkew:           1,
			TopologyKey:       "kubernetes.io/hostname",
			WhenUnsatisfiable: corev1.ScheduleAnyway,
			LabelSelector:     sel,
		},
		{
			MaxSkew:           1,
			TopologyKey:       "topology.kubernetes.io/zone",
			WhenUnsatisfiable: corev1.ScheduleAnyway,
			LabelSelector:     sel.DeepCopy(),
		},
	}
}

// BuildPriorityClasses returns the 3 canonical AIOps PriorityClasses.
func BuildPriorityClasses() []*schedulingv1.PriorityClass {
	return []*schedulingv1.PriorityClass{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:   PriorityClassControlPlane,
				Labels: map[string]string{LabelManagedBy: ManagedByValue},
			},
			Value:         100000,
			GlobalDefault: false,
			Description:   "Critical priority for AIOps control-plane services (adk-orchestrator, incident-engine, a2a-sync-agent, ui-dashboard).",
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:   PriorityClassWorkload,
				Labels: map[string]string{LabelManagedBy: ManagedByValue},
			},
			Value:         50000,
			GlobalDefault: false,
			Description:   "Standard priority for deployed application workloads in dev/stage/prod.",
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:   PriorityClassBatchCI,
				Labels: map[string]string{LabelManagedBy: ManagedByValue},
			},
			Value:         10000,
			GlobalDefault: false,
			Description:   "Lower priority for ephemeral Kaniko CI build Jobs and batch backups.",
		},
	}
}

// BuildNamespaceResourceQuota returns a B-04-safe ResourceQuota guarding against
// Docker Desktop 3-node Kind LinuxKit memory double-counting OOM-kills.
func BuildNamespaceResourceQuota(namespace string, profile PlatformProfile) *corev1.ResourceQuota {
	cpuReq, cpuLim := "2", "4"
	memReq, memLim := "2Gi", "4Gi"
	pods := "25"
	if profile == ProfileHA {
		cpuReq, cpuLim = "4", "8"
		memReq, memLim = "6Gi", "10Gi"
		pods = "60"
	}
	return &corev1.ResourceQuota{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "aiops-quota-" + namespace,
			Namespace: namespace,
			Labels: map[string]string{
				LabelEnv:       namespace,
				LabelManagedBy: ManagedByValue,
			},
		},
		Spec: corev1.ResourceQuotaSpec{
			Hard: corev1.ResourceList{
				corev1.ResourceRequestsCPU:    resource.MustParse(cpuReq),
				corev1.ResourceLimitsCPU:      resource.MustParse(cpuLim),
				corev1.ResourceRequestsMemory: resource.MustParse(memReq),
				corev1.ResourceLimitsMemory:   resource.MustParse(memLim),
				corev1.ResourcePods:           resource.MustParse(pods),
			},
		},
	}
}

// BuildNamespaceLimitRange returns default container requests/limits for a namespace.
func BuildNamespaceLimitRange(namespace string) *corev1.LimitRange {
	return &corev1.LimitRange{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "aiops-limits-" + namespace,
			Namespace: namespace,
			Labels: map[string]string{
				LabelEnv:       namespace,
				LabelManagedBy: ManagedByValue,
			},
		},
		Spec: corev1.LimitRangeSpec{
			Limits: []corev1.LimitRangeItem{
				{
					Type: corev1.LimitTypeContainer,
					DefaultRequest: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("50m"),
						corev1.ResourceMemory: resource.MustParse("64Mi"),
					},
					Default: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("500m"),
						corev1.ResourceMemory: resource.MustParse("512Mi"),
					},
				},
			},
		},
	}
}

// ApplyHPA idempotently creates or updates an autoscaling/v2 HorizontalPodAutoscaler.
func (c *Client) ApplyHPA(ctx context.Context, hpa *autoscalingv2.HorizontalPodAutoscaler) error {
	existing, err := c.kube.AutoscalingV2().HorizontalPodAutoscalers(hpa.Namespace).Get(ctx, hpa.Name, metav1.GetOptions{})
	if err == nil {
		hpa.ResourceVersion = existing.ResourceVersion
		_, err = c.kube.AutoscalingV2().HorizontalPodAutoscalers(hpa.Namespace).Update(ctx, hpa, metav1.UpdateOptions{})
	} else if apierrors.IsNotFound(err) {
		_, err = c.kube.AutoscalingV2().HorizontalPodAutoscalers(hpa.Namespace).Create(ctx, hpa, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("k8s-deployer: apply hpa %s/%s: %w", hpa.Namespace, hpa.Name, err)
	}
	return nil
}

// ApplyPDB idempotently creates or updates a policy/v1 PodDisruptionBudget.
func (c *Client) ApplyPDB(ctx context.Context, pdb *policyv1.PodDisruptionBudget) error {
	existing, err := c.kube.PolicyV1().PodDisruptionBudgets(pdb.Namespace).Get(ctx, pdb.Name, metav1.GetOptions{})
	if err == nil {
		pdb.ResourceVersion = existing.ResourceVersion
		_, err = c.kube.PolicyV1().PodDisruptionBudgets(pdb.Namespace).Update(ctx, pdb, metav1.UpdateOptions{})
	} else if apierrors.IsNotFound(err) {
		_, err = c.kube.PolicyV1().PodDisruptionBudgets(pdb.Namespace).Create(ctx, pdb, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("k8s-deployer: apply pdb %s/%s: %w", pdb.Namespace, pdb.Name, err)
	}
	return nil
}

// ApplyPriorityClasses idempotently applies all 3 canonical AIOps PriorityClasses.
func (c *Client) ApplyPriorityClasses(ctx context.Context) error {
	for _, pc := range BuildPriorityClasses() {
		existing, err := c.kube.SchedulingV1().PriorityClasses().Get(ctx, pc.Name, metav1.GetOptions{})
		if err == nil {
			pc.ResourceVersion = existing.ResourceVersion
			_, err = c.kube.SchedulingV1().PriorityClasses().Update(ctx, pc, metav1.UpdateOptions{})
		} else if apierrors.IsNotFound(err) {
			_, err = c.kube.SchedulingV1().PriorityClasses().Create(ctx, pc, metav1.CreateOptions{})
		}
		if err != nil {
			return fmt.Errorf("k8s-deployer: apply priorityclass %s: %w", pc.Name, err)
		}
	}
	return nil
}

// ApplyResourceQuota idempotently creates or updates a namespace ResourceQuota.
func (c *Client) ApplyResourceQuota(ctx context.Context, rq *corev1.ResourceQuota) error {
	existing, err := c.kube.CoreV1().ResourceQuotas(rq.Namespace).Get(ctx, rq.Name, metav1.GetOptions{})
	if err == nil {
		rq.ResourceVersion = existing.ResourceVersion
		_, err = c.kube.CoreV1().ResourceQuotas(rq.Namespace).Update(ctx, rq, metav1.UpdateOptions{})
	} else if apierrors.IsNotFound(err) {
		_, err = c.kube.CoreV1().ResourceQuotas(rq.Namespace).Create(ctx, rq, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("k8s-deployer: apply resourcequota %s/%s: %w", rq.Namespace, rq.Name, err)
	}
	return nil
}

// ApplyLimitRange idempotently creates or updates a namespace LimitRange.
func (c *Client) ApplyLimitRange(ctx context.Context, lr *corev1.LimitRange) error {
	existing, err := c.kube.CoreV1().LimitRanges(lr.Namespace).Get(ctx, lr.Name, metav1.GetOptions{})
	if err == nil {
		lr.ResourceVersion = existing.ResourceVersion
		_, err = c.kube.CoreV1().LimitRanges(lr.Namespace).Update(ctx, lr, metav1.UpdateOptions{})
	} else if apierrors.IsNotFound(err) {
		_, err = c.kube.CoreV1().LimitRanges(lr.Namespace).Create(ctx, lr, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("k8s-deployer: apply limitrange %s/%s: %w", lr.Namespace, lr.Name, err)
	}
	return nil
}

// ApplyProfileScaling applies PriorityClasses, namespace ResourceQuotas/LimitRanges,
// and (for HA profile) control-plane HPAs + PDBs.
func (c *Client) ApplyProfileScaling(ctx context.Context, profile PlatformProfile) error {
	if err := c.ApplyPriorityClasses(ctx); err != nil {
		return err
	}
	for _, ns := range []string{NamespaceDev, NamespaceStage, NamespaceProd, NamespaceAIOps} {
		if err := c.ApplyResourceQuota(ctx, BuildNamespaceResourceQuota(ns, profile)); err != nil {
			return err
		}
		if err := c.ApplyLimitRange(ctx, BuildNamespaceLimitRange(ns)); err != nil {
			return err
		}
	}
	if profile == ProfileHA {
		for _, spec := range DefaultControlPlaneHPASpecs() {
			if err := c.ApplyHPA(ctx, BuildHPA(spec)); err != nil {
				return err
			}
			pdb := BuildPDB(spec.Namespace, spec.TargetDeployment+"-pdb", map[string]string{LabelAppName: spec.TargetDeployment}, 1)
			if err := c.ApplyPDB(ctx, pdb); err != nil {
				return err
			}
		}
	}
	return nil
}
