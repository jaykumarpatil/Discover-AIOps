package rca

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	k8sdeployer "github.com/discover-aiops/aiops/pkg/k8s-deployer"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/memory"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/slo"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/topology"
	"github.com/discover-aiops/aiops/services/incident-engine/prompts"
	"gopkg.in/yaml.v3"
)

// Canonical fault categories covering all 5 polyglot chaos scenarios + general signals.
const (
	FaultPython500Cascade   = "python_500_cascade"
	FaultJavaJVMOOM         = "java_jvm_oom"
	FaultGoGoroutineLeak    = "go_goroutine_leak"
	FaultNodeCrashLoopV8    = "node_crashloop_v8_heap"
	FaultK8sGitOpsDrift     = "k8s_gitops_drift"
	FaultSLOBurn            = "slo_burn"
	FaultSyntheticOutage    = "synthetic_outage"
	FaultUnknown            = "runtime_anomaly"
)

// DiagnoseRequest is the input payload for the diagnose_incident A2A skill and watcher pipeline.
type DiagnoseRequest struct {
	IncidentID    string                           `json:"incident_id,omitempty"`
	Env           string                           `json:"env"`
	Owner         string                           `json:"owner,omitempty"`
	Repo          string                           `json:"repo,omitempty"`
	Service       string                           `json:"service,omitempty"`
	Language      string                           `json:"language,omitempty"`
	Pod           string                           `json:"pod,omitempty"`
	PodIP         string                           `json:"pod_ip,omitempty"`
	AdminPort     int                              `json:"admin_port,omitempty"`
	ProfilerURL   string                           `json:"profiler_url,omitempty"`
	SignalType    string                           `json:"signal_type,omitempty"`
	Severity      string                           `json:"severity,omitempty"`
	Summary       string                           `json:"summary,omitempty"`
	Alerts        []topology.AlertSignal           `json:"alerts,omitempty"`
	DesiredSpec   *k8sdeployer.DesiredWorkloadSpec `json:"desired_spec,omitempty"`
	CaptureProfile bool                            `json:"capture_profile,omitempty"`
}

// Incident is the canonical Root Incident record written to aiops_incidents KV
// and published to the AIOPS_INCIDENTS JetStream stream.
type Incident struct {
	ID                     string                    `json:"id"`
	Env                    string                    `json:"env"`
	Owner                  string                    `json:"owner"`
	Repo                   string                    `json:"repo"`
	RootService            string                    `json:"root_service"`
	Language               string                    `json:"language"`
	FaultCategory          string                    `json:"fault_category"`
	Severity               string                    `json:"severity"`
	Status                 string                    `json:"status"` // "open" | "mitigated" | "resolved"
	Summary                string                    `json:"summary"`
	RootCauseAnalysis      string                    `json:"root_cause_analysis"`
	VictimServices         []string                  `json:"victim_services,omitempty"`
	CausalChain            []string                  `json:"causal_chain,omitempty"`
	DeployTraceID          string                    `json:"deploy_trace_id,omitempty"`
	IncidentTraceID        string                    `json:"incident_trace_id,omitempty"`
	IncidentSpanID         string                    `json:"incident_span_id,omitempty"`
	RollbackTraceID        string                    `json:"rollback_trace_id,omitempty"`
	LinkedSpanCount        int                       `json:"linked_span_count,omitempty"`
	ProfilerSnapshot       *telemetry.ProfileSnapshot `json:"profiler_snapshot,omitempty"`
	DriftReport            *k8sdeployer.DriftReport  `json:"drift_report,omitempty"`
	PreviousCrashLogs      string                    `json:"previous_crash_logs,omitempty"`
	RAGReferences          []string                  `json:"rag_references,omitempty"`
	FeedbackOverrideRoot   string                    `json:"feedback_override_root,omitempty"`
	RecommendedActions     []string                  `json:"recommended_actions"`
	PromptVersion          string                    `json:"prompt_version"`
	RenderedPrompt         string                    `json:"rendered_prompt,omitempty"`
	ModelName              string                    `json:"model_name"`
	CorroboratedSignals    []string                  `json:"corroborated_signals,omitempty"`
	DetectedAt             time.Time                 `json:"detected_at"`
	UpdatedAt              time.Time                 `json:"updated_at"`
}

// ProfileRequest is the input payload for the snapshot_profile A2A skill.
type ProfileRequest struct {
	Env            string                    `json:"env"`
	Owner          string                    `json:"owner,omitempty"`
	Repo           string                    `json:"repo"`
	Pod            string                    `json:"pod,omitempty"`
	PodIP          string                    `json:"pod_ip,omitempty"`
	AdminPort      int                       `json:"admin_port,omitempty"`
	BaseURL        string                    `json:"base_url,omitempty"`
	Language       telemetry.RuntimeLanguage `json:"language,omitempty"`
	Path           string                    `json:"path,omitempty"`
	PrometheusPath string                    `json:"prometheus_path,omitempty"`
	CaptureCPU     bool                      `json:"capture_cpu,omitempty"`
	CPUSeconds     int                       `json:"cpu_seconds,omitempty"`
}

// PostmortemRequest is the input payload for the generate_postmortem A2A skill.
type PostmortemRequest struct {
	IncidentID      string    `json:"incident_id"`
	Incident        *Incident `json:"incident,omitempty"`
	RollbackTraceID string    `json:"rollback_trace_id,omitempty"`
	ResolvedAt      string    `json:"resolved_at,omitempty"`
}

// Postmortem is the deterministic, DLP-scrubbed output of generate_postmortem.
type Postmortem struct {
	IncidentID      string    `json:"incident_id"`
	Title           string    `json:"title"`
	Env             string    `json:"env"`
	RootService     string    `json:"root_service"`
	FaultCategory   string    `json:"fault_category"`
	VictimServices  []string  `json:"victim_services,omitempty"`
	DeployTraceID   string    `json:"deploy_trace_id,omitempty"`
	IncidentTraceID string    `json:"incident_trace_id,omitempty"`
	RollbackTraceID string    `json:"rollback_trace_id,omitempty"`
	TemplateVersion string    `json:"template_version"`
	Markdown        string    `json:"markdown"`
	GeneratedAt     time.Time `json:"generated_at"`
}

// FeedbackRequest submits human operator RCA feedback to improve replay accuracy.
type FeedbackRequest struct {
	IncidentID        string `json:"incident_id"`
	Verdict           string `json:"verdict"` // "accurate" | "wrong" | "partial"
	ActualRootService string `json:"actual_root_service"`
	CorrectionNote    string `json:"correction_note"`
	OperatorID        string `json:"operator_id,omitempty"`
}

// FeedbackResponse confirms persisted operator feedback.
type FeedbackResponse struct {
	IncidentID        string    `json:"incident_id"`
	Verdict           string    `json:"verdict"`
	ActualRootService string    `json:"actual_root_service"`
	IndexedInMemory   bool      `json:"indexed_in_memory"`
	RecordedAt        time.Time `json:"recorded_at"`
}

// EngineConfig wires strictly read-only dependencies into the RCA Engine.
type EngineConfig struct {
	ClusterReader k8sdeployer.ClusterReader // STRICTLY READ-ONLY
	RepoReader    giteaadapter.RepoReader   // STRICTLY READ-ONLY
	Profiler      telemetry.Profiler
	Correlator    *topology.Correlator
	Memory        *memory.Store
	Bus           events.Bus
	Scrubber      *telemetry.Scrubber
	Model         AnalyzerModel
}

// Engine performs strictly read-only incident diagnosis, polyglot runtime
// profiling, Hybrid RAG retrieval, and postmortem synthesis.
type Engine struct {
	clusterReader k8sdeployer.ClusterReader
	repoReader    giteaadapter.RepoReader
	profiler      telemetry.Profiler
	correlator    *topology.Correlator
	memory        *memory.Store
	bus           events.Bus
	scrubber      *telemetry.Scrubber
	model         AnalyzerModel

	seq atomic.Uint64

	mu        sync.RWMutex
	incidents map[string]*Incident
}

// NewEngine constructs a strictly read-only RCA Engine.
func NewEngine(cfg EngineConfig) *Engine {
	scrubber := cfg.Scrubber
	if scrubber == nil {
		scrubber = telemetry.NewScrubber()
	}
	mem := cfg.Memory
	if mem == nil {
		mem = memory.NewStore()
	}
	corr := cfg.Correlator
	if corr == nil {
		corr = topology.NewCorrelator(topology.CorrelatorConfig{RepoReader: cfg.RepoReader})
	}
	prof := cfg.Profiler
	if prof == nil {
		prof = telemetry.NewPolyglotProfiler(nil, scrubber)
	}
	mdl := cfg.Model
	if mdl == nil {
		mdl = NewDeterministicReplayModel(scrubber)
	}
	return &Engine{
		clusterReader: cfg.ClusterReader,
		repoReader:    cfg.RepoReader,
		profiler:      prof,
		correlator:    corr,
		memory:        mem,
		bus:           cfg.Bus,
		scrubber:      scrubber,
		model:         mdl,
		incidents:     make(map[string]*Incident),
	}
}

// DiagnoseIncident correlates incoming alerts (collapsing cascades into 1 Root
// Incident), collects strictly read-only K8s & profiler evidence, retrieves
// Hybrid RAG runbooks & past human feedback, renders prompts/rca_v1.tmpl through
// Boundary #4 DLP, and publishes the Root Incident to AIOPS_INCIDENTS + aiops_incidents KV.
func (e *Engine) DiagnoseIncident(ctx context.Context, req DiagnoseRequest) (*Incident, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	alerts := append([]topology.AlertSignal(nil), req.Alerts...)
	if len(alerts) == 0 {
		svc := strings.TrimSpace(req.Service)
		if svc == "" {
			svc = strings.TrimSpace(req.Repo)
		}
		if svc == "" {
			return nil, fmt.Errorf("rca: either alerts[] or service/repo is required")
		}
		alerts = []topology.AlertSignal{{
			Env:        req.Env,
			Owner:      req.Owner,
			Repo:       req.Repo,
			Service:    svc,
			SignalType: req.SignalType,
			Severity:   req.Severity,
			Summary:    req.Summary,
			Pod:        req.Pod,
			Timestamp:  time.Now().UTC(),
		}}
	}

	// Filter out any alerts belonging to blank/detached/configured repos (Critical Invariant #10).
	activeAlerts := make([]topology.AlertSignal, 0, len(alerts))
	for _, a := range alerts {
		if e.bus != nil && a.Owner != "" && a.Repo != "" {
			paused, _, err := slo.CheckRepoPaused(ctx, e.bus, a.Owner, a.Repo)
			if err == nil && paused {
				continue
			}
		}
		activeAlerts = append(activeAlerts, a)
	}
	if len(activeAlerts) == 0 {
		return nil, nil
	}

	// Collapse correlated alerts via causal topology graph (Jaeger + .aiops.yaml).
	collapsed := e.correlator.CollapseAlerts(ctx, activeAlerts)
	if len(collapsed) == 0 {
		return nil, nil
	}
	primary := collapsed[0]

	env := firstNonEmpty(primary.Env, req.Env, "dev")
	owner := firstNonEmpty(primary.RootOwner, req.Owner, "admin")
	repo := firstNonEmpty(primary.RootRepo, req.Repo, primary.RootService)
	rootService := firstNonEmpty(primary.RootService, repo)
	severity := firstNonEmpty(primary.RootAlert.Severity, req.Severity, "critical")

	// Resolve runtime metadata (language, admin_port, profiler_path) from graph or .aiops.yaml.
	lang, adminPort, profilerPath := e.resolveServiceRuntime(ctx, owner, repo, rootService, req.Language, req.AdminPort)

	// 1. Collect strictly read-only Kubernetes context (pods, events, previous crash logs, drift).
	var (
		podSummaries []string
		eventLines   []string
		crashLogs    string
		driftReport  *k8sdeployer.DriftReport
		driftLines   []string
		targetPod    = req.Pod
		targetPodIP  = req.PodIP
		corroborated []string
	)
	if primary.RootAlert.SignalType != "" {
		corroborated = append(corroborated, primary.RootAlert.SignalType)
	}

	if e.clusterReader != nil {
		labelSel := fmt.Sprintf("%s=%s", k8sdeployer.LabelRepo, repo)
		pods, err := e.clusterReader.ListPods(ctx, env, labelSel)
		if err == nil && len(pods) == 0 {
			pods, _ = e.clusterReader.ListPods(ctx, env, "")
		}
		for _, p := range pods {
			if repo != "" && !strings.Contains(p.Name, repo) && p.Labels[k8sdeployer.LabelRepo] != repo {
				continue
			}
			podSummaries = append(podSummaries, fmt.Sprintf("%s phase=%s ready=%v restarts=%d crashloop=%v ip=%s",
				p.Name, p.Phase, p.Ready, p.Restarts, p.CrashLooping, p.PodIP))
			if targetPod == "" || p.CrashLooping {
				targetPod = p.Name
				if p.PodIP != "" {
					targetPodIP = p.PodIP
				}
			}
			if p.CrashLooping {
				corroborated = appendUnique(corroborated, "k8s_crashloop")
				// Read previous crash logs via strictly read-only ClusterReader.StreamPodLogs(Previous: true) + DLP.
				if crashLogs == "" {
					if rc, logErr := e.clusterReader.StreamPodLogs(ctx, k8sdeployer.PodLogOptions{
						Namespace: env,
						PodName:   p.Name,
						Previous:  true,
						ScrubDLP:  true,
					}); logErr == nil && rc != nil {
						rawLog, _ := io.ReadAll(io.LimitReader(rc, 4096))
						_ = rc.Close()
						crashLogs = e.scrubber.ScrubWithBoundary(telemetry.BoundaryLLMPrompt, strings.TrimSpace(string(rawLog)))
					}
				}
			}
		}

		// Fetch cluster events strictly scoped to the target pod or root service/repo
		// (never leak unrelated services' events in the same namespace into this RCA).
		evList, evErr := e.clusterReader.ListEvents(ctx, env, targetPod)
		if evErr == nil {
			for _, ev := range evList {
				if targetPod != "" && ev.InvolvedName != targetPod && !strings.Contains(ev.InvolvedName, repo) {
					continue
				}
				if targetPod == "" && repo != "" && !strings.Contains(ev.InvolvedName, repo) && !strings.Contains(ev.InvolvedName, rootService) {
					continue
				}
				line := fmt.Sprintf("[%s] %s (%s): %s", ev.Type, ev.Reason, ev.InvolvedName, ev.Message)
				eventLines = append(eventLines, e.scrubber.ScrubWithBoundary(telemetry.BoundaryLLMPrompt, line))
				lowerReason := strings.ToLower(ev.Reason + " " + ev.Message)
				if strings.Contains(lowerReason, "oomkilled") || strings.Contains(lowerReason, "outofmemory") {
					corroborated = appendUnique(corroborated, "k8s_oomkilled")
				}
			}
		}

		// Detect GitOps drift when DesiredSpec is provided or drift signal fired.
		if req.DesiredSpec != nil {
			dr, drErr := e.clusterReader.DetectDrift(ctx, env, repo, *req.DesiredSpec)
			if drErr == nil && dr != nil {
				driftReport = dr
				if dr.Drifted {
					corroborated = appendUnique(corroborated, "k8s_gitops_drift")
					for _, item := range dr.Items {
						driftLines = append(driftLines, fmt.Sprintf("field=%s desired=%s observed=%s", item.Field, item.Desired, item.Observed))
					}
				}
			}
		}
	}

	// 2. Capture bounded polyglot profiler snapshot if requested or endpoint info is present.
	var snap *telemetry.ProfileSnapshot
	if e.profiler != nil && (req.CaptureProfile || req.ProfilerURL != "" || (targetPodIP != "" && adminPort > 0)) {
		profTarget := telemetry.PodProfileTarget{
			Pod:       firstNonEmpty(targetPod, rootService+"-0"),
			PodIP:     targetPodIP,
			AdminPort: adminPort,
			BaseURL:   req.ProfilerURL,
			Language:  telemetry.RuntimeLanguage(lang),
			Path:      profilerPath,
		}
		if captured, pErr := e.profiler.CaptureSnapshot(ctx, profTarget); pErr == nil && captured != nil {
			snap = captured
			corroborated = appendUnique(corroborated, "profiler_"+captured.Source)
		}
	}

	// 3. Classify canonical fault category across all 5 polyglot chaos scenarios.
	signalSummary := e.scrubber.ScrubWithBoundary(telemetry.BoundaryLLMPrompt,
		firstNonEmpty(primary.RootAlert.Summary, req.Summary, fmt.Sprintf("Anomaly detected on %s in %s", rootService, env)))
	faultCategory := classifyFaultCategory(rootService, lang, primary.RootAlert.SignalType, signalSummary, crashLogs, eventLines, snap, driftReport)

	// 4. Query Hybrid RAG memory (pre-seeded runbooks + verified human RCA feedback).
	ragQuery := strings.Join([]string{
		rootService,
		lang,
		faultCategory,
		primary.RootAlert.SignalType,
		signalSummary,
		strings.Join(primary.VictimServices, " "),
		strings.Join(eventLines, " "),
		crashLogs,
	}, " ")
	ragHits, _ := e.memory.HybridSearch(ctx, ragQuery, nil, 4)

	ragViews := make([]prompts.RAGHitView, 0, len(ragHits))
	ragRefs := make([]string, 0, len(ragHits))
	feedbackOverride := ""
	for _, h := range ragHits {
		ragViews = append(ragViews, prompts.RAGHitView{
			Source:  h.Document.Source,
			Title:   h.Document.Title,
			Score:   h.RRFScore,
			Excerpt: h.Excerpt,
		})
		ragRefs = append(ragRefs, fmt.Sprintf("%s (%s)", h.Document.ID, h.Document.Title))
		if h.Document.Source == memory.SourceHumanFeedback && h.Document.ActualRootService != "" && feedbackOverride == "" {
			feedbackOverride = h.Document.ActualRootService
		}
	}

	incidentID := strings.TrimSpace(req.IncidentID)
	if incidentID == "" {
		incidentID = fmt.Sprintf("inc-%s-%d-%d", events.SanitizeToken(rootService), time.Now().UTC().Unix(), e.seq.Add(1))
	}

	// 5. Render versioned prompts/rca_v1.tmpl with Boundary #4 DLP scrubbing.
	promptData := prompts.RCAPromptData{
		IncidentID:      incidentID,
		Env:             env,
		Owner:           owner,
		Repo:            repo,
		RootService:     rootService,
		Language:        lang,
		SignalSummary:   signalSummary,
		VictimServices:  primary.VictimServices,
		CausalChain:     primary.CausalChain,
		DeployTraceID:   primary.DeployTraceID,
		IncidentTraceID: primary.IncidentTraceID,
		PodSummaries:    podSummaries,
		Events:          eventLines,
		CrashLogs:       crashLogs,
		DriftItems:      driftLines,
		RAGHits:         ragViews,
	}
	if snap != nil {
		promptData.ProfilerSource = snap.Source
		promptData.ProfilerPod = snap.Pod
		promptData.HeapUsedBytes = snap.HeapUsedBytes
		promptData.ProfilerSummary = snap.RawSummary
		for _, hs := range snap.TopHotspots {
			promptData.TopHotspots = append(promptData.TopHotspots, fmt.Sprintf("%s (%s=%.1f%%)", hs.Symbol, hs.Metric, hs.Pct))
		}
	}

	renderedPrompt, err := prompts.RenderRCAPrompt(promptData, e.scrubber)
	if err != nil {
		return nil, fmt.Errorf("rca: render rca_v1 prompt: %w", err)
	}

	// 6. Execute pluggable AnalyzerModel (DLPBudgetedLLM or DeterministicReplayModel).
	analysis, err := e.model.Analyze(ctx, renderedPrompt)
	if err != nil {
		// Fail gracefully into deterministic fallback if remote LLM is unavailable,
		// while preserving DLP scrubbing.
		fallback := NewDeterministicReplayModel(e.scrubber)
		analysis, _ = fallback.Analyze(ctx, renderedPrompt)
		analysis = fmt.Sprintf("[LLM fallback: %v] %s", err, analysis)
	}
	analysis = e.scrubber.ScrubWithBoundary(telemetry.BoundaryLLMPrompt, analysis)

	now := time.Now().UTC()
	inc := &Incident{
		ID:                   incidentID,
		Env:                  env,
		Owner:                owner,
		Repo:                 repo,
		RootService:          rootService,
		Language:             lang,
		FaultCategory:        faultCategory,
		Severity:             severity,
		Status:               "open",
		Summary:              signalSummary,
		RootCauseAnalysis:    analysis,
		VictimServices:       primary.VictimServices,
		CausalChain:          primary.CausalChain,
		DeployTraceID:        primary.DeployTraceID,
		IncidentTraceID:      primary.IncidentTraceID,
		IncidentSpanID:       primary.IncidentSpanID,
		LinkedSpanCount:      primary.LinkedSpanCount,
		ProfilerSnapshot:     snap,
		DriftReport:          driftReport,
		PreviousCrashLogs:    crashLogs,
		RAGReferences:        ragRefs,
		FeedbackOverrideRoot: feedbackOverride,
		RecommendedActions:   buildRecommendedActions(env, rootService, faultCategory, primary.VictimServices),
		PromptVersion:        prompts.VersionRCAv1,
		RenderedPrompt:       renderedPrompt,
		ModelName:            e.model.Name(),
		CorroboratedSignals:  corroborated,
		DetectedAt:           now,
		UpdatedAt:            now,
	}

	// 7. Store locally, register symptom context in Hybrid RAG, persist to aiops_incidents KV,
	// and publish to AIOPS_INCIDENTS JetStream stream.
	e.mu.Lock()
	e.incidents[inc.ID] = inc
	e.mu.Unlock()

	e.memory.RegisterIncidentContext(inc.ID, fmt.Sprintf("%s %s %s %s", inc.RootService, inc.FaultCategory, inc.Summary, strings.Join(inc.VictimServices, " ")))

	if e.bus != nil {
		if raw, mErr := json.Marshal(inc); mErr == nil {
			scrubbedJSON := e.scrubber.ScrubJSONWithBoundary(telemetry.BoundaryEventBus, raw)
			_, _ = e.bus.Put(ctx, events.BucketIncidents, inc.ID, scrubbedJSON)
		}
		subj := events.IncidentSubject(env, owner, repo, "created")
		_, _ = e.bus.PublishJSON(ctx, subj, inc)
	}

	return inc, nil
}

// SnapshotProfile performs a strictly read-only bounded profiler capture for a
// Go (pprof), Node (v8_heap), Java (actuator_threaddump), or Python (tracemalloc) pod.
func (e *Engine) SnapshotProfile(ctx context.Context, req ProfileRequest) (*telemetry.ProfileSnapshot, error) {
	if e.profiler == nil {
		return nil, fmt.Errorf("rca: telemetry.Profiler is not configured")
	}
	env := firstNonEmpty(req.Env, "dev")
	owner := firstNonEmpty(req.Owner, "admin")
	repo := strings.TrimSpace(req.Repo)
	if repo == "" && req.Pod == "" && req.BaseURL == "" {
		return nil, fmt.Errorf("rca: repo, pod, or base_url is required for snapshot_profile")
	}

	langStr, adminPort, profPath := e.resolveServiceRuntime(ctx, owner, repo, repo, string(req.Language), req.AdminPort)
	if req.Path != "" {
		profPath = req.Path
	}

	podName := strings.TrimSpace(req.Pod)
	podIP := strings.TrimSpace(req.PodIP)
	if (podName == "" || podIP == "") && req.BaseURL == "" && e.clusterReader != nil && repo != "" {
		pods, err := e.clusterReader.ListPods(ctx, env, fmt.Sprintf("%s=%s", k8sdeployer.LabelRepo, repo))
		if err == nil && len(pods) == 0 {
			pods, _ = e.clusterReader.ListPods(ctx, env, "")
		}
		for _, p := range pods {
			if strings.Contains(p.Name, repo) || p.Labels[k8sdeployer.LabelRepo] == repo {
				if podName == "" {
					podName = p.Name
				}
				if podIP == "" {
					podIP = p.PodIP
				}
				break
			}
		}
	}

	target := telemetry.PodProfileTarget{
		Pod:            firstNonEmpty(podName, repo+"-0"),
		PodIP:          podIP,
		AdminPort:      adminPort,
		BaseURL:        req.BaseURL,
		Language:       telemetry.RuntimeLanguage(langStr),
		Path:           profPath,
		PrometheusPath: req.PrometheusPath,
		CaptureCPU:     req.CaptureCPU,
		CPUSeconds:     req.CPUSeconds,
	}
	return e.profiler.CaptureSnapshot(ctx, target)
}

// GeneratePostmortem renders a deterministic, DLP-scrubbed Markdown postmortem
// from prompts/postmortem_v1.tmpl for the specified incident.
func (e *Engine) GeneratePostmortem(ctx context.Context, req PostmortemRequest) (*Postmortem, error) {
	inc := req.Incident
	if inc == nil && strings.TrimSpace(req.IncidentID) != "" {
		inc = e.GetIncident(ctx, req.IncidentID)
	}
	if inc == nil {
		return nil, fmt.Errorf("rca: incident %q not found", req.IncidentID)
	}

	rollbackTraceID := firstNonEmpty(req.RollbackTraceID, inc.RollbackTraceID)
	data := prompts.PostmortemPromptData{
		IncidentID:           inc.ID,
		Title:                fmt.Sprintf("%s (%s) — %s", inc.RootService, inc.Env, inc.FaultCategory),
		Env:                  inc.Env,
		Severity:             inc.Severity,
		Status:               inc.Status,
		DetectedAt:           inc.DetectedAt.UTC().Format(time.RFC3339),
		ResolvedAt:           req.ResolvedAt,
		Owner:                inc.Owner,
		Repo:                 inc.Repo,
		RootService:          inc.RootService,
		Language:             inc.Language,
		FaultCategory:        inc.FaultCategory,
		VictimServices:       inc.VictimServices,
		CausalChain:          inc.CausalChain,
		Summary:              inc.Summary,
		DeployTraceID:        inc.DeployTraceID,
		IncidentTraceID:      inc.IncidentTraceID,
		RollbackTraceID:      rollbackTraceID,
		RootCauseExplanation: inc.RootCauseAnalysis,
		RecommendedActions:   inc.RecommendedActions,
		RunbookReferences:    inc.RAGReferences,
	}
	if inc.ProfilerSnapshot != nil {
		data.ProfilerSource = inc.ProfilerSnapshot.Source
		data.ProfilerPod = inc.ProfilerSnapshot.Pod
		data.HeapUsedBytes = inc.ProfilerSnapshot.HeapUsedBytes
		for _, h := range inc.ProfilerSnapshot.TopHotspots {
			data.TopHotspots = append(data.TopHotspots, fmt.Sprintf("`%s`: %s = %.1f%%", h.Symbol, h.Metric, h.Pct))
		}
	}

	md, err := prompts.RenderPostmortemPrompt(data, e.scrubber)
	if err != nil {
		return nil, fmt.Errorf("rca: render postmortem_v1: %w", err)
	}

	return &Postmortem{
		IncidentID:      inc.ID,
		Title:           data.Title,
		Env:             inc.Env,
		RootService:     inc.RootService,
		FaultCategory:   inc.FaultCategory,
		VictimServices:  inc.VictimServices,
		DeployTraceID:   inc.DeployTraceID,
		IncidentTraceID: inc.IncidentTraceID,
		RollbackTraceID: rollbackTraceID,
		TemplateVersion: prompts.VersionPostmortemV1,
		Markdown:        md,
		GeneratedAt:     time.Now().UTC(),
	}, nil
}

// RecordFeedback stores operator RCA accuracy/correction feedback in Hybrid RAG
// memory so subsequent replay diagnostics rank the verified root cause higher.
func (e *Engine) RecordFeedback(ctx context.Context, req FeedbackRequest) (*FeedbackResponse, error) {
	symptomCtx := ""
	if inc := e.GetIncident(ctx, req.IncidentID); inc != nil {
		symptomCtx = fmt.Sprintf("%s %s %s %s", inc.RootService, inc.FaultCategory, inc.Summary, strings.Join(inc.VictimServices, " "))
	}
	if err := e.memory.RecordRCAFeedbackWithOperator(
		ctx,
		req.IncidentID,
		req.Verdict,
		req.ActualRootService,
		req.CorrectionNote,
		req.OperatorID,
		symptomCtx,
	); err != nil {
		return nil, err
	}
	return &FeedbackResponse{
		IncidentID:        req.IncidentID,
		Verdict:           req.Verdict,
		ActualRootService: req.ActualRootService,
		IndexedInMemory:   true,
		RecordedAt:        time.Now().UTC(),
	}, nil
}

// GetIncident fetches an incident from local cache or aiops_incidents KV.
func (e *Engine) GetIncident(ctx context.Context, id string) *Incident {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	e.mu.RLock()
	inc, ok := e.incidents[id]
	e.mu.RUnlock()
	if ok {
		return inc
	}
	if e.bus != nil {
		entry, err := e.bus.Get(ctx, events.BucketIncidents, id)
		if err == nil && entry != nil && len(entry.Value) > 0 {
			var decoded Incident
			if json.Unmarshal(entry.Value, &decoded) == nil {
				return &decoded
			}
		}
	}
	return nil
}

// ListIncidents returns all cached incidents sorted newest-first.
func (e *Engine) ListIncidents() []*Incident {
	e.mu.RLock()
	out := make([]*Incident, 0, len(e.incidents))
	for _, inc := range e.incidents {
		out = append(out, inc)
	}
	e.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		return out[i].DetectedAt.After(out[j].DetectedAt)
	})
	return out
}

func (e *Engine) resolveServiceRuntime(ctx context.Context, owner, repo, svc, langHint string, adminPortHint int) (lang string, adminPort int, profPath string) {
	lang = strings.ToLower(strings.TrimSpace(langHint))
	adminPort = adminPortHint

	// Check topology graph node metadata first.
	if g := e.correlator.Graph(); g != nil {
		if node, ok := g.Nodes[svc]; ok {
			if lang == "" {
				lang = strings.ToLower(node.Language)
			}
			if adminPort == 0 {
				adminPort = node.AdminPort
			}
			if profPath == "" {
				profPath = node.ProfilerPath
			}
		}
	}

	// Read .aiops.yaml via strictly read-only RepoReader when metadata is still missing.
	if e.repoReader != nil && owner != "" && repo != "" && (lang == "" || adminPort == 0 || profPath == "") {
		if raw, err := e.repoReader.GetFileContents(ctx, owner, repo, "main", ".aiops.yaml"); err == nil {
			var spec topology.AIOpsSpec
			if yaml.Unmarshal(raw, &spec) == nil {
				if lang == "" {
					lang = strings.ToLower(strings.TrimSpace(spec.Service.Language))
				}
				if adminPort == 0 {
					adminPort = spec.Service.AdminPort
				}
				if profPath == "" {
					profPath = strings.TrimSpace(spec.Service.ProfilerPath)
				}
			}
		}
	}

	// Infer canonical polyglot defaults from service/repo naming.
	lowerSvc := strings.ToLower(svc + " " + repo)
	if lang == "" {
		switch {
		case strings.Contains(lowerSvc, "python"):
			lang = string(telemetry.LangPython)
		case strings.Contains(lowerSvc, "java"):
			lang = string(telemetry.LangJava)
		case strings.Contains(lowerSvc, "node"):
			lang = string(telemetry.LangNode)
		default:
			lang = string(telemetry.LangGo)
		}
	}
	if adminPort == 0 {
		switch telemetry.RuntimeLanguage(lang) {
		case telemetry.LangGo:
			adminPort = 6060
		case telemetry.LangNode:
			adminPort = 3002
		case telemetry.LangJava:
			adminPort = 8082
		case telemetry.LangPython:
			adminPort = 8001
		}
	}
	return lang, adminPort, profPath
}

func classifyFaultCategory(service, lang, signalType, summary, crashLogs string, events []string, snap *telemetry.ProfileSnapshot, drift *k8sdeployer.DriftReport) string {
	combined := strings.ToLower(strings.Join([]string{service, lang, signalType, summary, crashLogs, strings.Join(events, " ")}, " "))
	svcLower := strings.ToLower(service)
	if drift != nil && drift.Drifted {
		return FaultK8sGitOpsDrift
	}
	if strings.Contains(signalType, "drift") || strings.Contains(combined, "gitops drift") || strings.Contains(combined, "kubectl scale") {
		return FaultK8sGitOpsDrift
	}
	if (lang == string(telemetry.LangJava) || strings.Contains(svcLower, "java")) &&
		(strings.Contains(combined, "oom") || strings.Contains(combined, "outofmemory") || strings.Contains(combined, "gc pause") || strings.Contains(combined, "jvm") || (snap != nil && snap.Source == telemetry.SourceActuatorThreaddump)) {
		return FaultJavaJVMOOM
	}
	if (lang == string(telemetry.LangGo) || strings.Contains(svcLower, "go-gateway")) &&
		(strings.Contains(combined, "goroutine") || strings.Contains(combined, "pprof") || (snap != nil && snap.Source == telemetry.SourcePprof)) {
		return FaultGoGoroutineLeak
	}
	if (lang == string(telemetry.LangNode) || strings.Contains(svcLower, "node-orders")) &&
		(strings.Contains(combined, "crashloop") || strings.Contains(combined, "v8") || strings.Contains(combined, "javascript heap") || (snap != nil && snap.Source == telemetry.SourceV8Heap)) {
		return FaultNodeCrashLoopV8
	}
	if (lang == string(telemetry.LangPython) || strings.Contains(svcLower, "python-ml")) &&
		(strings.Contains(combined, "500") || strings.Contains(combined, "cascade") || strings.Contains(combined, "zerodivision") || strings.Contains(combined, "tracemalloc") || (snap != nil && snap.Source == telemetry.SourceTracemalloc)) {
		return FaultPython500Cascade
	}
	switch signalType {
	case "slo_fast_burn", "slo_slow_burn":
		return FaultSLOBurn
	case "synthetic_down":
		return FaultSyntheticOutage
	default:
		return FaultUnknown
	}
}

func buildRecommendedActions(env, rootService, faultCategory string, victims []string) []string {
	actions := make([]string, 0, 4)
	if len(victims) > 0 {
		actions = append(actions, fmt.Sprintf("Do NOT roll back healthy upstream victim services (%s); isolate remediation strictly to %s.", strings.Join(victims, ", "), rootService))
	}
	switch faultCategory {
	case FaultK8sGitOpsDrift:
		actions = append(actions, fmt.Sprintf("Invoke adk-orchestrator drift reconciliation for %s in %s to restore Git desired state.", rootService, env))
	case FaultJavaJVMOOM:
		actions = append(actions, fmt.Sprintf("Inspect Java actuator threaddump/heap metrics for %s and open a FinOps JVM memory right-sizing PR or rollback via adk-orchestrator.", rootService))
	case FaultGoGoroutineLeak:
		actions = append(actions, fmt.Sprintf("Review Go pprof goroutine/heap hotspots in %s and roll back leaking revision via adk-orchestrator.", rootService))
	case FaultNodeCrashLoopV8:
		actions = append(actions, fmt.Sprintf("Inspect Node.js previous crash logs & v8_heap sampling for %s and roll back crashing revision via adk-orchestrator.", rootService))
	default:
		actions = append(actions, fmt.Sprintf("Execute corroborated targeted rollback or fix PR for %s via adk-orchestrator.", rootService))
	}
	if strings.EqualFold(env, "prod") {
		actions = append(actions, "Environment is prod: route remediation through HITL Confirmation Drawer (Bearer + X-Operator-ID + live resourceVersion).")
	} else {
		actions = append(actions, fmt.Sprintf("Environment is %s: autonomous rollback permitted by adk-orchestrator when corroborated and touches_migrations==false.", env))
	}
	return actions
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func appendUnique(slice []string, item string) []string {
	for _, s := range slice {
		if s == item {
			return slice
		}
	}
	return append(slice, item)
}
