package k8sdeployer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/discover-aiops/aiops/pkg/telemetry"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	gatewayclient "sigs.k8s.io/gateway-api/pkg/client/clientset/versioned"
)

// Canonical Kubernetes namespaces used by the AIOps platform.
const (
	NamespaceDev           = "dev"
	NamespaceStage         = "stage"
	NamespaceProd          = "prod"
	NamespaceAIOps         = "aiops"
	NamespaceGitea         = "gitea"
	NamespaceTraefik       = "traefik"
	NamespaceObservability = "observability"
	NamespaceMessaging     = "messaging"
	NamespaceStorage       = "storage"
	NamespaceAmbassador    = "ambassador"
)

// Canonical labels and annotations stamped by pkg/k8s-deployer.
const (
	LabelOwner           = "aiops.io/owner"
	LabelRepo            = "aiops.io/repo"
	LabelEnv             = "aiops.io/env"
	LabelTrack           = "aiops.io/track"
	LabelPendingApproval = "aiops.io/pending-approval"
	LabelUnmountedSecret = "aiops.io/unmounted"
	LabelAppName         = "app.kubernetes.io/name"
	LabelManagedBy       = "app.kubernetes.io/managed-by"
	ManagedByValue       = "aiops-k8s-deployer"

	AnnotationFencingToken       = "aiops.io/fencing-token"
	AnnotationExpiresAt          = "aiops.io/expires-at"
	AnnotationSecretMetadata     = "aiops.io/secret-metadata"
	AnnotationCommitSHA          = "aiops.io/commit-sha"
	AnnotationCanaryID           = "aiops.io/canary-id"
	AnnotationRevision           = "deployment.kubernetes.io/revision"
	AnnotationTelepresenceInject = "telepresence.getambassador.io/inject-traffic-agent"
	AnnotationTelepresencePrefix = "telepresence.getambassador.io/"

	TelepresenceInjectDisabled = "disabled"
	TrafficAgentContainerName  = "traffic-agent"
	DefaultBaseDomain          = "demo.test"
)

// Sentinel errors returned by ClusterReader, ClusterMutator, and ClusterRegistry.
var (
	ErrStaleFencingToken         = errors.New("k8s-deployer: stale fencing token rejected")
	ErrProdTelepresenceForbidden = errors.New("k8s-deployer: telepresence is forbidden in prod")
	ErrInvalidNamespace          = errors.New("k8s-deployer: invalid namespace")
	ErrInvalidSpec               = errors.New("k8s-deployer: invalid workload specification")
	ErrInvalidWeights            = errors.New("k8s-deployer: invalid canary weights")
	ErrPendingSecretNotFound     = errors.New("k8s-deployer: pending prod secret not found")
	ErrPendingSecretExpired      = errors.New("k8s-deployer: pending prod secret expired")
	ErrSecretKeyNotFound         = errors.New("k8s-deployer: secret key not found")
	ErrResourceVersionConflict   = errors.New("k8s-deployer: kubernetes resourceVersion conflict")
	ErrDeploymentNotFound        = errors.New("k8s-deployer: deployment not found")
	ErrHTTPRouteNotFound         = errors.New("k8s-deployer: httproute not found")
	ErrRevisionNotFound          = errors.New("k8s-deployer: target deployment revision not found")
	ErrUnknownEnvironment        = errors.New("k8s-deployer: unknown environment")
	ErrGatewayClientUnavailable  = errors.New("k8s-deployer: gateway-api client not configured")
)

// PodSummary is a read-only summary of a Kubernetes pod.
type PodSummary struct {
	Name         string            `json:"name"`
	Namespace    string            `json:"namespace"`
	Phase        string            `json:"phase"`
	Ready        bool              `json:"ready"`
	Restarts     int32             `json:"restarts"`
	CrashLooping bool              `json:"crash_looping"`
	PodIP        string            `json:"pod_ip,omitempty"`
	NodeName     string            `json:"node_name,omitempty"`
	Containers   []string          `json:"containers"`
	Labels       map[string]string `json:"labels,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
}

// PodLogOptions configures ClusterReader.StreamPodLogs, including previous crash-log
// inspection (Previous: true) and Boundary #1 DLP scrubbing.
type PodLogOptions struct {
	Namespace     string `json:"namespace"`
	PodName       string `json:"pod_name"`
	Container     string `json:"container,omitempty"`
	Previous      bool   `json:"previous,omitempty"`
	Follow        bool   `json:"follow,omitempty"`
	TailLines     *int64 `json:"tail_lines,omitempty"`
	SinceSeconds  *int64 `json:"since_seconds,omitempty"`
	Timestamps    bool   `json:"timestamps,omitempty"`
	ScrubDLP      bool   `json:"scrub_dlp,omitempty"`
	RawUnscrubbed bool   `json:"raw_unscrubbed,omitempty"`
}

// DeploymentState represents the observed state of a Kubernetes Deployment.
type DeploymentState struct {
	Name                 string            `json:"name"`
	Namespace            string            `json:"namespace"`
	Owner                string            `json:"owner,omitempty"`
	Repo                 string            `json:"repo,omitempty"`
	Image                string            `json:"image"`
	Replicas             int32             `json:"replicas"`
	ReadyReplicas        int32             `json:"ready_replicas"`
	UpdatedReplicas      int32             `json:"updated_replicas"`
	AvailableReplicas    int32             `json:"available_replicas"`
	Revision             int64             `json:"revision"`
	FencingToken         uint64            `json:"fencing_token"`
	ResourceVersion      string            `json:"resource_version"`
	TelepresenceDisabled bool              `json:"telepresence_disabled"`
	Annotations          map[string]string `json:"annotations,omitempty"`
	Labels               map[string]string `json:"labels,omitempty"`
}

// BackendWeight describes a weighted backend target inside a Gateway API HTTPRoute.
type BackendWeight struct {
	ServiceName string `json:"service_name"`
	Port        int32  `json:"port"`
	Weight      int32  `json:"weight"`
}

// HTTPRouteState summarizes a Gateway API HTTPRoute including canary backend weights.
type HTTPRouteState struct {
	Name            string          `json:"name"`
	Namespace       string          `json:"namespace"`
	Hostnames       []string        `json:"hostnames"`
	PathPrefix      string          `json:"path_prefix"`
	RewritePrefix   string          `json:"rewrite_prefix,omitempty"`
	Backends        []BackendWeight `json:"backends"`
	FencingToken    uint64          `json:"fencing_token"`
	ResourceVersion string          `json:"resource_version"`
}

// ClusterEvent is a read-only representation of a Kubernetes core/v1 Event.
type ClusterEvent struct {
	Namespace      string    `json:"namespace"`
	Name           string    `json:"name"`
	InvolvedKind   string    `json:"involved_kind"`
	InvolvedName   string    `json:"involved_name"`
	Type           string    `json:"type"`
	Reason         string    `json:"reason"`
	Message        string    `json:"message"`
	Count          int32     `json:"count"`
	LastTimestamp  time.Time `json:"last_timestamp"`
	FirstTimestamp time.Time `json:"first_timestamp"`
}

// DesiredWorkloadSpec defines the GitOps desired state for a service workload.
type DesiredWorkloadSpec struct {
	Namespace               string                      `json:"namespace"`
	Owner                   string                      `json:"owner"`
	Repo                    string                      `json:"repo"`
	DeploymentName          string                      `json:"deployment_name,omitempty"`
	Track                   string                      `json:"track,omitempty"` // "stable" (default) or "canary"
	Image                   string                      `json:"image"`
	Replicas                int32                       `json:"replicas"`
	Port                    int32                       `json:"port"`
	AdminPort               int32                       `json:"admin_port,omitempty"`
	ServiceAccountName      string                      `json:"service_account_name,omitempty"`
	Env                     map[string]string           `json:"env,omitempty"`
	Labels                  map[string]string           `json:"labels,omitempty"`
	Annotations             map[string]string           `json:"annotations,omitempty"`
	PodAnnotations          map[string]string           `json:"pod_annotations,omitempty"`
	Resources               corev1.ResourceRequirements `json:"resources,omitempty"`
	ImagePullSecrets        []string                    `json:"image_pull_secrets,omitempty"`
	ExpectedResourceVersion string                      `json:"expected_resource_version,omitempty"`
	CommitSHA               string                      `json:"commit_sha,omitempty"`
	ExposeRoute             bool                        `json:"expose_route,omitempty"`
	BaseDomain              string                      `json:"base_domain,omitempty"`
	HealthPath              string                      `json:"health_path,omitempty"`
	ReadyPath               string                      `json:"ready_path,omitempty"`
}

// EffectiveDeploymentName returns the canonical Deployment name for the workload spec.
func (s DesiredWorkloadSpec) EffectiveDeploymentName() string {
	if s.DeploymentName != "" {
		return s.DeploymentName
	}
	base := sanitizeK8sName(s.Repo)
	if s.Track == "canary" {
		return base + "-canary"
	}
	return base
}

// DriftItem describes a single field mismatch between desired GitOps spec and live K8s state.
type DriftItem struct {
	Field    string `json:"field"`
	Desired  string `json:"desired"`
	Observed string `json:"observed"`
}

// DriftReport summarizes GitOps drift detection results for a workload.
type DriftReport struct {
	Namespace           string      `json:"namespace"`
	Repo                string      `json:"repo"`
	DeploymentName      string      `json:"deployment_name"`
	Drifted             bool        `json:"drifted"`
	TelepresenceActive  bool        `json:"telepresence_active"`
	TelepresenceIgnored bool        `json:"telepresence_ignored"`
	LiveResourceVersion string      `json:"live_resource_version,omitempty"`
	Items               []DriftItem `json:"items,omitempty"`
	CheckedAt           time.Time   `json:"checked_at"`
}

// ActiveIntercept describes an active OSS Telepresence intercept observed in a non-prod namespace.
type ActiveIntercept struct {
	Namespace   string    `json:"namespace"`
	Owner       string    `json:"owner,omitempty"`
	Repo        string    `json:"repo,omitempty"`
	ServiceName string    `json:"service_name"`
	PodName     string    `json:"pod_name"`
	InterceptID string    `json:"intercept_id,omitempty"`
	Client      string    `json:"client,omitempty"`
	DetectedAt  time.Time `json:"detected_at"`
}

// ClusterReader is strictly read-only. Imported by incident-engine (compile-time AST isolation)
// and embedded by ClusterMutator.
type ClusterReader interface {
	ListPods(ctx context.Context, namespace, labelSelector string) ([]PodSummary, error)
	StreamPodLogs(ctx context.Context, opts PodLogOptions) (io.ReadCloser, error)
	GetDeploymentState(ctx context.Context, namespace, name string) (*DeploymentState, error)
	GetHTTPRoute(ctx context.Context, namespace, name string) (*HTTPRouteState, error)
	ListEvents(ctx context.Context, namespace, involvedObjectName string) ([]ClusterEvent, error)
	DetectDrift(ctx context.Context, namespace, repo string, desired DesiredWorkloadSpec) (*DriftReport, error)
	ListActiveIntercepts(ctx context.Context, namespaces []string) ([]ActiveIntercept, error)
}

// LogStreamFunc is an optional override for opening pod log streams (useful for unit tests
// and custom streaming transports).
type LogStreamFunc func(ctx context.Context, opts PodLogOptions) (io.ReadCloser, error)

// ClientOption configures a Client or read-only ClusterReader.
type ClientOption func(*Client)

// WithScrubber attaches a Boundary #1 DLP Scrubber for pod log streams.
func WithScrubber(s *telemetry.Scrubber) ClientOption {
	return func(c *Client) {
		c.scrubber = s
	}
}

// WithClock overrides the clock used for timestamps and TTL checks (useful in tests).
func WithClock(fn func() time.Time) ClientOption {
	return func(c *Client) {
		if fn != nil {
			c.now = fn
		}
	}
}

// WithBaseDomain sets the dynamic base domain (default "demo.test") for Gateway API routes.
func WithBaseDomain(domain string) ClientOption {
	return func(c *Client) {
		if strings.TrimSpace(domain) != "" {
			c.baseDomain = strings.TrimSpace(domain)
		}
	}
}

// WithLogStreamFunc overrides pod log stream opening.
func WithLogStreamFunc(fn LogStreamFunc) ClientOption {
	return func(c *Client) {
		c.logStreamFn = fn
	}
}

// Client implements both ClusterReader and ClusterMutator over pure-Go client-go
// and sigs.k8s.io/gateway-api clientsets (zero Helm, zero os/exec).
type Client struct {
	kube        kubernetes.Interface
	gw          gatewayclient.Interface
	scrubber    *telemetry.Scrubber
	baseDomain  string
	now         func() time.Time
	logStreamFn LogStreamFunc
}

// NewClient constructs a Client backed by kubernetes.Interface and gatewayclient.Interface.
func NewClient(kube kubernetes.Interface, gw gatewayclient.Interface, opts ...ClientOption) *Client {
	c := &Client{
		kube:       kube,
		gw:         gw,
		scrubber:   telemetry.NewScrubber(),
		baseDomain: DefaultBaseDomain,
		now:        func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// NewClientFromRESTConfig builds a live Client from a Kubernetes rest.Config.
func NewClientFromRESTConfig(cfg *rest.Config, opts ...ClientOption) (*Client, error) {
	if cfg == nil {
		return nil, fmt.Errorf("%w: rest.Config is nil", ErrInvalidSpec)
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: build kubernetes clientset: %w", err)
	}
	gw, err := gatewayclient.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: build gateway-api clientset: %w", err)
	}
	return NewClient(kube, gw, opts...), nil
}

// Kube returns the underlying kubernetes.Interface.
func (c *Client) Kube() kubernetes.Interface { return c.kube }

// Gateway returns the underlying Gateway API clientset interface.
func (c *Client) Gateway() gatewayclient.Interface { return c.gw }

// BaseDomain returns the configured dynamic base domain.
func (c *Client) BaseDomain() string { return c.baseDomain }

// readOnlyClient wraps a *Client exposing ONLY ClusterReader methods so callers
// cannot type-assert a read-only handle into ClusterMutator.
type readOnlyClient struct {
	inner *Client
}

// NewReadOnlyClient creates a strictly read-only ClusterReader that cannot be
// type-asserted to ClusterMutator.
func NewReadOnlyClient(kube kubernetes.Interface, gw gatewayclient.Interface, opts ...ClientOption) ClusterReader {
	return &readOnlyClient{inner: NewClient(kube, gw, opts...)}
}

// AsReadOnly wraps an existing Client into a strictly read-only ClusterReader
// that cannot be type-asserted to ClusterMutator.
func AsReadOnly(c *Client) ClusterReader {
	return &readOnlyClient{inner: c}
}

func (r *readOnlyClient) ListPods(ctx context.Context, namespace, labelSelector string) ([]PodSummary, error) {
	return r.inner.ListPods(ctx, namespace, labelSelector)
}

func (r *readOnlyClient) StreamPodLogs(ctx context.Context, opts PodLogOptions) (io.ReadCloser, error) {
	return r.inner.StreamPodLogs(ctx, opts)
}

func (r *readOnlyClient) GetDeploymentState(ctx context.Context, namespace, name string) (*DeploymentState, error) {
	return r.inner.GetDeploymentState(ctx, namespace, name)
}

func (r *readOnlyClient) GetHTTPRoute(ctx context.Context, namespace, name string) (*HTTPRouteState, error) {
	return r.inner.GetHTTPRoute(ctx, namespace, name)
}

func (r *readOnlyClient) ListEvents(ctx context.Context, namespace, involvedObjectName string) ([]ClusterEvent, error) {
	return r.inner.ListEvents(ctx, namespace, involvedObjectName)
}

func (r *readOnlyClient) DetectDrift(ctx context.Context, namespace, repo string, desired DesiredWorkloadSpec) (*DriftReport, error) {
	return r.inner.DetectDrift(ctx, namespace, repo, desired)
}

func (r *readOnlyClient) ListActiveIntercepts(ctx context.Context, namespaces []string) ([]ActiveIntercept, error) {
	return r.inner.ListActiveIntercepts(ctx, namespaces)
}

// ListPods lists pods in namespace optionally filtered by labelSelector.
func (c *Client) ListPods(ctx context.Context, namespace, labelSelector string) ([]PodSummary, error) {
	if strings.TrimSpace(namespace) == "" {
		return nil, fmt.Errorf("%w: namespace is required", ErrInvalidNamespace)
	}
	list, err := c.kube.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: labelSelector,
	})
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: list pods in %s: %w", namespace, err)
	}
	out := make([]PodSummary, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, summarizePod(&list.Items[i]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func summarizePod(p *corev1.Pod) PodSummary {
	containers := make([]string, 0, len(p.Spec.Containers))
	for _, ctr := range p.Spec.Containers {
		containers = append(containers, ctr.Name)
	}
	var restarts int32
	crashLooping := false
	allReady := len(p.Status.ContainerStatuses) > 0
	for _, st := range p.Status.ContainerStatuses {
		restarts += st.RestartCount
		if !st.Ready {
			allReady = false
		}
		if st.State.Waiting != nil && st.State.Waiting.Reason == "CrashLoopBackOff" {
			crashLooping = true
		}
		if st.LastTerminationState.Terminated != nil && st.LastTerminationState.Terminated.ExitCode != 0 && st.RestartCount > 0 {
			crashLooping = true
		}
	}
	return PodSummary{
		Name:         p.Name,
		Namespace:    p.Namespace,
		Phase:        string(p.Status.Phase),
		Ready:        allReady,
		Restarts:     restarts,
		CrashLooping: crashLooping,
		PodIP:        p.Status.PodIP,
		NodeName:     p.Spec.NodeName,
		Containers:   containers,
		Labels:       cloneStringMap(p.Labels),
		CreatedAt:    p.CreationTimestamp.Time,
	}
}

// StreamPodLogs opens a pod log stream supporting Previous: true (crash-log inspection)
// and Boundary #1 DLP scrubbing via pkg/telemetry.Scrubber.
func (c *Client) StreamPodLogs(ctx context.Context, opts PodLogOptions) (io.ReadCloser, error) {
	if strings.TrimSpace(opts.Namespace) == "" {
		return nil, fmt.Errorf("%w: namespace is required", ErrInvalidNamespace)
	}
	if strings.TrimSpace(opts.PodName) == "" {
		return nil, fmt.Errorf("%w: pod name is required", ErrInvalidSpec)
	}

	var (
		raw io.ReadCloser
		err error
	)
	if c.logStreamFn != nil {
		raw, err = c.logStreamFn(ctx, opts)
	} else {
		k8sOpts := &corev1.PodLogOptions{
			Container:    opts.Container,
			Previous:     opts.Previous,
			Follow:       opts.Follow,
			TailLines:    opts.TailLines,
			SinceSeconds: opts.SinceSeconds,
			Timestamps:   opts.Timestamps,
		}
		raw, err = c.kube.CoreV1().Pods(opts.Namespace).GetLogs(opts.PodName, k8sOpts).Stream(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: stream logs %s/%s: %w", opts.Namespace, opts.PodName, err)
	}

	shouldScrub := !opts.RawUnscrubbed && (opts.ScrubDLP || c.scrubber != nil)
	if shouldScrub {
		scrubber := c.scrubber
		if scrubber == nil {
			scrubber = telemetry.NewScrubber()
		}
		return NewScrubbingReadCloser(raw, scrubber, telemetry.BoundaryPodLog), nil
	}
	return raw, nil
}

// GetDeploymentState fetches a read-only summary of a Kubernetes Deployment.
func (c *Client) GetDeploymentState(ctx context.Context, namespace, name string) (*DeploymentState, error) {
	if strings.TrimSpace(namespace) == "" {
		return nil, fmt.Errorf("%w: namespace is required", ErrInvalidNamespace)
	}
	dep, err := c.kube.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: %s/%s", ErrDeploymentNotFound, namespace, name)
		}
		return nil, fmt.Errorf("k8s-deployer: get deployment %s/%s: %w", namespace, name, err)
	}
	return deploymentToState(dep), nil
}

func deploymentToState(dep *appsv1.Deployment) *DeploymentState {
	var replicas int32 = 1
	if dep.Spec.Replicas != nil {
		replicas = *dep.Spec.Replicas
	}
	var image string
	for _, ctr := range dep.Spec.Template.Spec.Containers {
		if ctr.Name != TrafficAgentContainerName {
			image = ctr.Image
			break
		}
	}
	rev, _ := strconv.ParseInt(dep.Annotations[AnnotationRevision], 10, 64)
	fencing, _ := parseFencingToken(dep.Annotations)
	tpDisabled := dep.Spec.Template.Annotations[AnnotationTelepresenceInject] == TelepresenceInjectDisabled

	return &DeploymentState{
		Name:                 dep.Name,
		Namespace:            dep.Namespace,
		Owner:                dep.Labels[LabelOwner],
		Repo:                 dep.Labels[LabelRepo],
		Image:                image,
		Replicas:             replicas,
		ReadyReplicas:        dep.Status.ReadyReplicas,
		UpdatedReplicas:      dep.Status.UpdatedReplicas,
		AvailableReplicas:    dep.Status.AvailableReplicas,
		Revision:             rev,
		FencingToken:         fencing,
		ResourceVersion:      dep.ResourceVersion,
		TelepresenceDisabled: tpDisabled,
		Annotations:          cloneStringMap(dep.Annotations),
		Labels:               cloneStringMap(dep.Labels),
	}
}

// GetHTTPRoute fetches a read-only summary of a Gateway API HTTPRoute.
func (c *Client) GetHTTPRoute(ctx context.Context, namespace, name string) (*HTTPRouteState, error) {
	if strings.TrimSpace(namespace) == "" {
		return nil, fmt.Errorf("%w: namespace is required", ErrInvalidNamespace)
	}
	if c.gw == nil {
		return nil, ErrGatewayClientUnavailable
	}
	route, err := c.gw.GatewayV1().HTTPRoutes(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: %s/%s", ErrHTTPRouteNotFound, namespace, name)
		}
		return nil, fmt.Errorf("k8s-deployer: get httproute %s/%s: %w", namespace, name, err)
	}
	return httpRouteToState(route), nil
}

// ListEvents returns Kubernetes Events in namespace, optionally filtered to involvedObjectName.
func (c *Client) ListEvents(ctx context.Context, namespace, involvedObjectName string) ([]ClusterEvent, error) {
	if strings.TrimSpace(namespace) == "" {
		return nil, fmt.Errorf("%w: namespace is required", ErrInvalidNamespace)
	}
	listOpts := metav1.ListOptions{}
	if involvedObjectName != "" {
		listOpts.FieldSelector = "involvedObject.name=" + involvedObjectName
	}
	list, err := c.kube.CoreV1().Events(namespace).List(ctx, listOpts)
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: list events in %s: %w", namespace, err)
	}
	out := make([]ClusterEvent, 0, len(list.Items))
	for _, ev := range list.Items {
		// Fake client-go does not evaluate FieldSelector; apply deterministic filter in Go too.
		if involvedObjectName != "" && ev.InvolvedObject.Name != involvedObjectName {
			continue
		}
		out = append(out, ClusterEvent{
			Namespace:      ev.Namespace,
			Name:           ev.Name,
			InvolvedKind:   ev.InvolvedObject.Kind,
			InvolvedName:   ev.InvolvedObject.Name,
			Type:           ev.Type,
			Reason:         ev.Reason,
			Message:        ev.Message,
			Count:          ev.Count,
			LastTimestamp:  ev.LastTimestamp.Time,
			FirstTimestamp: ev.FirstTimestamp.Time,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastTimestamp.Equal(out[j].LastTimestamp) {
			return out[i].Name < out[j].Name
		}
		return out[i].LastTimestamp.After(out[j].LastTimestamp)
	})
	return out, nil
}

// DetectDrift compares live Kubernetes Deployment state against the desired GitOps workload spec.
// In non-prod namespaces (dev/stage), Telepresence traffic-agent sidecar containers, traffic-/tel-
// volumes, and telepresence.getambassador.io/* annotations are stripped so active Telepresence
// intercepts NEVER trigger false Drift alarms.
func (c *Client) DetectDrift(ctx context.Context, namespace, repo string, desired DesiredWorkloadSpec) (*DriftReport, error) {
	if strings.TrimSpace(namespace) == "" {
		return nil, fmt.Errorf("%w: namespace is required", ErrInvalidNamespace)
	}
	if desired.Namespace == "" {
		desired.Namespace = namespace
	}
	if desired.Repo == "" {
		desired.Repo = repo
	}
	depName := desired.EffectiveDeploymentName()
	if depName == "" {
		return nil, fmt.Errorf("%w: repo or deployment_name is required", ErrInvalidSpec)
	}

	dep, err := c.kube.AppsV1().Deployments(namespace).Get(ctx, depName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return &DriftReport{
				Namespace:      namespace,
				Repo:           desired.Repo,
				DeploymentName: depName,
				Drifted:        true,
				Items: []DriftItem{
					{Field: "deployment", Desired: "present", Observed: "missing"},
				},
				CheckedAt: c.now(),
			}, nil
		}
		return nil, fmt.Errorf("k8s-deployer: get deployment for drift %s/%s: %w", namespace, depName, err)
	}

	report := CompareDeploymentDrift(dep, desired, c.now())
	return report, nil
}

// ListActiveIntercepts discovers pods with active OSS Telepresence traffic-agent sidecars or
// Telepresence intercept annotations across the given namespaces (defaults to dev, stage).
func (c *Client) ListActiveIntercepts(ctx context.Context, namespaces []string) ([]ActiveIntercept, error) {
	if len(namespaces) == 0 {
		namespaces = []string{NamespaceDev, NamespaceStage}
	}
	var out []ActiveIntercept
	now := c.now()
	for _, ns := range namespaces {
		if strings.TrimSpace(ns) == "" {
			continue
		}
		pods, err := c.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, fmt.Errorf("k8s-deployer: list pods for intercepts in %s: %w", ns, err)
		}
		for i := range pods.Items {
			pod := &pods.Items[i]
			if intercept, ok := detectPodIntercept(pod, now); ok {
				out = append(out, intercept)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		if out[i].ServiceName != out[j].ServiceName {
			return out[i].ServiceName < out[j].ServiceName
		}
		return out[i].PodName < out[j].PodName
	})
	return out, nil
}

func detectPodIntercept(pod *corev1.Pod, now time.Time) (ActiveIntercept, bool) {
	hasTrafficAgent := false
	for _, ctr := range pod.Spec.Containers {
		if ctr.Name == TrafficAgentContainerName {
			hasTrafficAgent = true
			break
		}
	}
	interceptID := pod.Annotations[AnnotationTelepresencePrefix+"intercept-id"]
	client := pod.Annotations[AnnotationTelepresencePrefix+"intercepted-by"]
	hasTPAnn := interceptID != "" || client != "" || pod.Annotations[AnnotationTelepresencePrefix+"injected-at"] != ""

	// Ignore pods explicitly marked disabled (e.g. prod) unless a sidecar somehow exists.
	if !hasTrafficAgent && !hasTPAnn {
		return ActiveIntercept{}, false
	}

	svcName := pod.Labels[LabelRepo]
	if svcName == "" {
		svcName = pod.Labels[LabelAppName]
	}
	if svcName == "" {
		svcName = pod.Name
	}
	return ActiveIntercept{
		Namespace:   pod.Namespace,
		Owner:       pod.Labels[LabelOwner],
		Repo:        pod.Labels[LabelRepo],
		ServiceName: svcName,
		PodName:     pod.Name,
		InterceptID: interceptID,
		Client:      client,
		DetectedAt:  now,
	}, true
}

func parseFencingToken(annotations map[string]string) (uint64, bool) {
	if len(annotations) == 0 {
		return 0, false
	}
	raw, ok := annotations[AnnotationFencingToken]
	if !ok || strings.TrimSpace(raw) == "" {
		return 0, false
	}
	val, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return 0, false
	}
	return val, true
}

func checkFencingToken(annotations map[string]string, incoming uint64) error {
	current, ok := parseFencingToken(annotations)
	if !ok || current == 0 {
		return nil
	}
	if incoming < current {
		return fmt.Errorf("%w: incoming=%d current=%d", ErrStaleFencingToken, incoming, current)
	}
	return nil
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func sanitizeK8sName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	lastDash := false
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	res := strings.Trim(b.String(), "-")
	if len(res) > 63 {
		res = strings.TrimRight(res[:63], "-")
	}
	return res
}
