package k8sdeployer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
)

// ScrubbingReadCloser wraps an io.ReadCloser and scrubs every line through Boundary #1
// telemetry.Scrubber before bytes are returned to callers.
type ScrubbingReadCloser struct {
	src      io.ReadCloser
	reader   *bufio.Reader
	scrubber *telemetry.Scrubber
	boundary string
	buf      bytes.Buffer
	eof      bool
}

// NewScrubbingReadCloser wraps rc so every log line passes through scrubber.ScrubWithBoundary.
func NewScrubbingReadCloser(rc io.ReadCloser, scrubber *telemetry.Scrubber, boundary string) io.ReadCloser {
	if scrubber == nil {
		scrubber = telemetry.NewScrubber()
	}
	if boundary == "" {
		boundary = telemetry.BoundaryPodLog
	}
	return &ScrubbingReadCloser{
		src:      rc,
		reader:   bufio.NewReader(rc),
		scrubber: scrubber,
		boundary: boundary,
	}
}

func (s *ScrubbingReadCloser) Read(p []byte) (int, error) {
	for s.buf.Len() == 0 {
		if s.eof {
			return 0, io.EOF
		}
		line, err := s.reader.ReadString('\n')
		if len(line) > 0 {
			hasNL := strings.HasSuffix(line, "\n")
			trimmed := strings.TrimSuffix(line, "\n")
			scrubbed := s.scrubber.ScrubWithBoundary(s.boundary, trimmed)
			s.buf.WriteString(scrubbed)
			if hasNL {
				s.buf.WriteByte('\n')
			}
		}
		if err != nil {
			if err == io.EOF {
				s.eof = true
				if s.buf.Len() == 0 {
					return 0, io.EOF
				}
				break
			}
			return 0, err
		}
	}
	return s.buf.Read(p)
}

func (s *ScrubbingReadCloser) Close() error {
	return s.src.Close()
}

// LokiLogEntry represents a single scrubbed log line pushed to Grafana Loki.
// Labels MUST remain strictly low-cardinality: {env, owner, repo, pod, container, level}.
type LokiLogEntry struct {
	Timestamp time.Time         `json:"timestamp"`
	Line      string            `json:"line"`
	Labels    map[string]string `json:"labels"`
}

// LokiSink receives Boundary #1 scrubbed log entries for historical indexing in Grafana Loki.
type LokiSink interface {
	Push(ctx context.Context, entry LokiLogEntry) error
}

// LogStreamMetadata identifies the workload source of an ingested pod log stream.
type LogStreamMetadata struct {
	Env          string
	Owner        string
	Repo         string
	Pod          string
	Container    string
	DefaultLevel string
}

// LogEventPayload is the JSON envelope published onto JetStream AIOPS_LOGS after Boundary #1 DLP.
type LogEventPayload struct {
	Timestamp time.Time `json:"timestamp"`
	Env       string    `json:"env"`
	Owner     string    `json:"owner"`
	Repo      string    `json:"repo"`
	Pod       string    `json:"pod"`
	Container string    `json:"container"`
	Level     string    `json:"level"`
	Line      string    `json:"line"`
}

// LogIngestor implements the Single-DLP Log Split (01 §4.4):
// scrubs every raw container log line ONCE via Boundary #1 telemetry.Scrubber, then fans out
// cleanly to LokiSink (bounded low-cardinality labels) and events.Publisher (`AIOPS_LOGS`).
type LogIngestor struct {
	scrubber *telemetry.Scrubber
	loki     LokiSink
	pub      events.Publisher
	now      func() time.Time
}

// NewLogIngestor constructs a Boundary #1 log ingestor.
func NewLogIngestor(scrubber *telemetry.Scrubber, loki LokiSink, pub events.Publisher) *LogIngestor {
	if scrubber == nil {
		scrubber = telemetry.NewScrubber()
	}
	return &LogIngestor{
		scrubber: scrubber,
		loki:     loki,
		pub:      pub,
		now:      func() time.Time { return time.Now().UTC() },
	}
}

// IngestLine scrubs a single raw pod log line at Boundary #1 and fans it out to Loki and AIOPS_LOGS.
func (li *LogIngestor) IngestLine(ctx context.Context, meta LogStreamMetadata, rawLine string) error {
	cleanLine := li.scrubber.ScrubWithBoundary(telemetry.BoundaryPodLog, strings.TrimRight(rawLine, "\r\n"))
	level := detectLogLevel(cleanLine, meta.DefaultLevel)
	ts := li.now()

	if li.loki != nil {
		// Strictly bounded low-cardinality Loki labels (NEVER trace_id or commit_sha!).
		entry := LokiLogEntry{
			Timestamp: ts,
			Line:      cleanLine,
			Labels: map[string]string{
				"env":       meta.Env,
				"owner":     meta.Owner,
				"repo":      meta.Repo,
				"pod":       meta.Pod,
				"container": meta.Container,
				"level":     level,
			},
		}
		if err := li.loki.Push(ctx, entry); err != nil {
			return fmt.Errorf("k8s-deployer: push scrubbed log to loki: %w", err)
		}
	}

	if li.pub != nil {
		subject := events.LogLevelSubject(meta.Env, meta.Owner, meta.Repo, level)
		payload := LogEventPayload{
			Timestamp: ts,
			Env:       meta.Env,
			Owner:     meta.Owner,
			Repo:      meta.Repo,
			Pod:       meta.Pod,
			Container: meta.Container,
			Level:     level,
			Line:      cleanLine,
		}
		if _, err := li.pub.PublishJSON(ctx, subject, payload); err != nil {
			return fmt.Errorf("k8s-deployer: publish scrubbed log to %s: %w", subject, err)
		}
	}
	return nil
}

// IngestStream reads lines from r, scrubs each via Boundary #1 DLP, and fans out to Loki + AIOPS_LOGS.
func (li *LogIngestor) IngestStream(ctx context.Context, meta LogStreamMetadata, r io.Reader) (int, error) {
	br := bufio.NewReader(r)
	count := 0
	for {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			if pushErr := li.IngestLine(ctx, meta, line); pushErr != nil {
				return count, pushErr
			}
			count++
		}
		if err != nil {
			if err == io.EOF {
				return count, nil
			}
			return count, err
		}
	}
}

func detectLogLevel(line, fallback string) string {
	lower := strings.ToLower(line)
	switch {
	case strings.Contains(lower, `"level":"error"`) || strings.Contains(lower, "level=error") || strings.Contains(lower, " error ") || strings.HasPrefix(lower, "error") || strings.Contains(lower, "panic:") || strings.Contains(lower, "fatal"):
		return "error"
	case strings.Contains(lower, `"level":"warn"`) || strings.Contains(lower, "level=warn") || strings.Contains(lower, " warn ") || strings.HasPrefix(lower, "warn"):
		return "warn"
	case strings.Contains(lower, `"level":"debug"`) || strings.Contains(lower, "level=debug") || strings.Contains(lower, " debug "):
		return "debug"
	default:
		if fallback != "" {
			return strings.ToLower(fallback)
		}
		return "info"
	}
}

// StripTelepresenceArtifacts returns a deep copy of dep with OSS Telepresence sidecars
// (`traffic-agent`), volumes (`traffic-*` / `tel-*`), and `telepresence.getambassador.io/*`
// annotations stripped, along with a boolean indicating whether any Telepresence artifacts
// were present (01 §4.9).
func StripTelepresenceArtifacts(dep *appsv1.Deployment) (*appsv1.Deployment, bool) {
	if dep == nil {
		return nil, false
	}
	clean := dep.DeepCopy()
	stripped := false

	// 1. Strip traffic-agent sidecar containers.
	filteredContainers := make([]corev1.Container, 0, len(clean.Spec.Template.Spec.Containers))
	for _, ctr := range clean.Spec.Template.Spec.Containers {
		if ctr.Name == TrafficAgentContainerName {
			stripped = true
			continue
		}
		filteredContainers = append(filteredContainers, ctr)
	}
	clean.Spec.Template.Spec.Containers = filteredContainers

	// 2. Strip Telepresence volumes (traffic-* or tel-*).
	if len(clean.Spec.Template.Spec.Volumes) > 0 {
		filteredVols := make([]corev1.Volume, 0, len(clean.Spec.Template.Spec.Volumes))
		for _, vol := range clean.Spec.Template.Spec.Volumes {
			if strings.HasPrefix(vol.Name, "traffic-") || strings.HasPrefix(vol.Name, "tel-") {
				stripped = true
				continue
			}
			filteredVols = append(filteredVols, vol)
		}
		clean.Spec.Template.Spec.Volumes = filteredVols
	}

	// 3. Strip telepresence.getambassador.io/* annotations on Deployment & Pod template.
	for k := range clean.Annotations {
		if strings.HasPrefix(k, AnnotationTelepresencePrefix) {
			delete(clean.Annotations, k)
			stripped = true
		}
	}
	for k := range clean.Spec.Template.Annotations {
		if strings.HasPrefix(k, AnnotationTelepresencePrefix) {
			delete(clean.Spec.Template.Annotations, k)
			stripped = true
		}
	}

	return clean, stripped
}

// CompareDeploymentDrift evaluates drift between live Deployment state and desired GitOps spec.
// In non-prod namespaces (dev/stage), Telepresence traffic-agent sidecars and annotations are
// stripped so active intercepts NEVER trigger false Drift alarms.
func CompareDeploymentDrift(live *appsv1.Deployment, desired DesiredWorkloadSpec, now time.Time) *DriftReport {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	report := &DriftReport{
		Namespace:           live.Namespace,
		Repo:                desired.Repo,
		DeploymentName:      live.Name,
		LiveResourceVersion: live.ResourceVersion,
		CheckedAt:           now,
	}

	effectiveLive := live
	if live.Namespace != NamespaceProd {
		var hadTP bool
		effectiveLive, hadTP = StripTelepresenceArtifacts(live)
		report.TelepresenceActive = hadTP
		report.TelepresenceIgnored = hadTP
	} else {
		// In prod, Telepresence MUST be disabled and traffic-agent MUST never be present.
		if live.Spec.Template.Annotations[AnnotationTelepresenceInject] != TelepresenceInjectDisabled {
			report.Items = append(report.Items, DriftItem{
				Field:    "pod.annotations." + AnnotationTelepresenceInject,
				Desired:  TelepresenceInjectDisabled,
				Observed: live.Spec.Template.Annotations[AnnotationTelepresenceInject],
			})
		}
		for _, ctr := range live.Spec.Template.Spec.Containers {
			if ctr.Name == TrafficAgentContainerName {
				report.TelepresenceActive = true
				report.Items = append(report.Items, DriftItem{
					Field:    "pod.containers",
					Desired:  "no traffic-agent in prod",
					Observed: TrafficAgentContainerName,
				})
			}
		}
	}

	// Compare replicas.
	var liveReplicas int32 = 1
	if effectiveLive.Spec.Replicas != nil {
		liveReplicas = *effectiveLive.Spec.Replicas
	}
	if desired.Replicas > 0 && liveReplicas != desired.Replicas {
		report.Items = append(report.Items, DriftItem{
			Field:    "spec.replicas",
			Desired:  strconv.FormatInt(int64(desired.Replicas), 10),
			Observed: strconv.FormatInt(int64(liveReplicas), 10),
		})
	}

	// Compare primary container image, port, and env vars.
	if len(effectiveLive.Spec.Template.Spec.Containers) == 0 {
		report.Items = append(report.Items, DriftItem{
			Field:    "spec.template.spec.containers",
			Desired:  desired.Image,
			Observed: "<none>",
		})
	} else {
		ctr := effectiveLive.Spec.Template.Spec.Containers[0]
		if desired.Image != "" && ctr.Image != desired.Image {
			report.Items = append(report.Items, DriftItem{
				Field:    "container.image",
				Desired:  desired.Image,
				Observed: ctr.Image,
			})
		}
		if desired.Port > 0 && !containerHasPort(ctr, desired.Port) {
			report.Items = append(report.Items, DriftItem{
				Field:    "container.port",
				Desired:  strconv.FormatInt(int64(desired.Port), 10),
				Observed: formatContainerPorts(ctr.Ports),
			})
		}
		if len(desired.Env) > 0 {
			liveEnv := make(map[string]string, len(ctr.Env))
			for _, e := range ctr.Env {
				liveEnv[e.Name] = e.Value
			}
			keys := make([]string, 0, len(desired.Env))
			for k := range desired.Env {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if liveEnv[k] != desired.Env[k] {
					report.Items = append(report.Items, DriftItem{
						Field:    "container.env." + k,
						Desired:  desired.Env[k],
						Observed: liveEnv[k],
					})
				}
			}
		}
	}

	report.Drifted = len(report.Items) > 0
	return report
}

func containerHasPort(ctr corev1.Container, port int32) bool {
	for _, p := range ctr.Ports {
		if p.ContainerPort == port {
			return true
		}
	}
	return false
}

func formatContainerPorts(ports []corev1.ContainerPort) string {
	if len(ports) == 0 {
		return "<none>"
	}
	vals := make([]string, 0, len(ports))
	for _, p := range ports {
		vals = append(vals, strconv.FormatInt(int64(p.ContainerPort), 10))
	}
	return strings.Join(vals, ",")
}

// PublishDriftReport persists a DriftReport into JetStream KV bucket `aiops_drift`.
func PublishDriftReport(ctx context.Context, kv events.KVStore, owner string, report *DriftReport) error {
	if kv == nil || report == nil {
		return fmt.Errorf("%w: kv and report are required", ErrInvalidSpec)
	}
	data, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("k8s-deployer: marshal drift report: %w", err)
	}
	key := events.EnvRepoKey(report.Namespace, owner, report.Repo)
	_, err = kv.Put(ctx, events.BucketDrift, key, data)
	if err != nil {
		return fmt.Errorf("k8s-deployer: put drift report %s: %w", key, err)
	}
	return nil
}

// SyncActiveIntercepts discovers active Telepresence intercepts across non-prod namespaces
// and synchronizes them into JetStream KV bucket `aiops_intercepts` (deleting stale entries).
func SyncActiveIntercepts(ctx context.Context, reader ClusterReader, kv events.KVStore, namespaces []string) ([]ActiveIntercept, error) {
	if reader == nil || kv == nil {
		return nil, fmt.Errorf("%w: reader and kv are required", ErrInvalidSpec)
	}
	if len(namespaces) == 0 {
		namespaces = []string{NamespaceDev, NamespaceStage}
	}
	intercepts, err := reader.ListActiveIntercepts(ctx, namespaces)
	if err != nil {
		return nil, err
	}

	activeKeys := make(map[string]struct{}, len(intercepts))
	for _, ic := range intercepts {
		owner := ic.Owner
		if owner == "" {
			owner = "default"
		}
		repo := ic.Repo
		if repo == "" {
			repo = ic.ServiceName
		}
		key := events.EnvRepoKey(ic.Namespace, owner, repo)
		activeKeys[key] = struct{}{}
		payload, err := json.Marshal(ic)
		if err != nil {
			return nil, fmt.Errorf("k8s-deployer: marshal active intercept: %w", err)
		}
		if _, err := kv.Put(ctx, events.BucketIntercepts, key, payload); err != nil {
			return nil, fmt.Errorf("k8s-deployer: put intercept %s: %w", key, err)
		}
	}

	existingKeys, err := kv.Keys(ctx, events.BucketIntercepts)
	if err == nil {
		for _, k := range existingKeys {
			if _, ok := activeKeys[k]; !ok {
				_ = kv.Delete(ctx, events.BucketIntercepts, k)
			}
		}
	}

	return intercepts, nil
}

// InformerHandlers configures callbacks invoked by InformerWatcher on pod/deployment changes.
type InformerHandlers struct {
	OnPodChange        func(pod *corev1.Pod)
	OnDeploymentChange func(dep *appsv1.Deployment)
}

// InformerWatcher manages namespace-scoped Kubernetes SharedInformerFactories for live
// cluster drift detection and Telepresence intercept tracking.
type InformerWatcher struct {
	factories []informers.SharedInformerFactory
}

// NewInformerWatcher constructs SharedInformerFactories for the specified namespaces.
func NewInformerWatcher(kube kubernetes.Interface, namespaces []string, resync time.Duration, handlers InformerHandlers) *InformerWatcher {
	if len(namespaces) == 0 {
		namespaces = []string{NamespaceDev, NamespaceStage, NamespaceProd}
	}
	if resync <= 0 {
		resync = 30 * time.Second
	}
	w := &InformerWatcher{
		factories: make([]informers.SharedInformerFactory, 0, len(namespaces)),
	}
	for _, ns := range namespaces {
		factory := informers.NewSharedInformerFactoryWithOptions(kube, resync, informers.WithNamespace(ns))
		if handlers.OnPodChange != nil {
			cb := handlers.OnPodChange
			_, _ = factory.Core().V1().Pods().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
				AddFunc:    func(obj any) { if p, ok := obj.(*corev1.Pod); ok { cb(p) } },
				UpdateFunc: func(_, obj any) { if p, ok := obj.(*corev1.Pod); ok { cb(p) } },
				DeleteFunc: func(obj any) { if p, ok := obj.(*corev1.Pod); ok { cb(p) } },
			})
		}
		if handlers.OnDeploymentChange != nil {
			cb := handlers.OnDeploymentChange
			_, _ = factory.Apps().V1().Deployments().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
				AddFunc:    func(obj any) { if d, ok := obj.(*appsv1.Deployment); ok { cb(d) } },
				UpdateFunc: func(_, obj any) { if d, ok := obj.(*appsv1.Deployment); ok { cb(d) } },
				DeleteFunc: func(obj any) { if d, ok := obj.(*appsv1.Deployment); ok { cb(d) } },
			})
		}
		w.factories = append(w.factories, factory)
	}
	return w
}

// Start launches all SharedInformerFactories and waits for cache sync until ctx is cancelled.
func (w *InformerWatcher) Start(ctx context.Context) bool {
	synced := true
	for _, f := range w.factories {
		f.Start(ctx.Done())
	}
	for _, f := range w.factories {
		for _, ok := range f.WaitForCacheSync(ctx.Done()) {
			if !ok {
				synced = false
			}
		}
	}
	return synced
}
