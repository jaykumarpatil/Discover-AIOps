package rca

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	k8sdeployer "github.com/discover-aiops/aiops/pkg/k8s-deployer"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/memory"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/topology"
	"github.com/discover-aiops/aiops/services/incident-engine/prompts"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestAllFivePolyglotChaosFaultDiagnostics(t *testing.T) {
	ctx := context.Background()
	bus := events.NewMemoryMock()
	if err := bus.EnsureTopology(ctx); err != nil {
		t.Fatalf("EnsureTopology: %v", err)
	}

	scrubber := telemetry.NewScrubber()
	mem := memory.NewStore()
	runbooksDir := filepath.Join("..", "..", "..", "..", "runbooks")
	if _, err := mem.SeedRunbooksDir(ctx, runbooksDir); err != nil {
		t.Fatalf("SeedRunbooksDir: %v", err)
	}

	// Set up polyglot causal graph: go-gateway-svc -> node-orders-svc -> python-ml-risk-svc + java-inventory-svc.
	graph := topology.NewCausalGraph("dev")
	graph.AddNode(topology.ServiceNode{Name: "go-gateway-svc", Owner: "admin", Repo: "go-gateway-svc", Language: "go", AdminPort: 6060})
	graph.AddNode(topology.ServiceNode{Name: "node-orders-svc", Owner: "admin", Repo: "node-orders-svc", Language: "node", AdminPort: 3002})
	graph.AddNode(topology.ServiceNode{Name: "java-inventory-svc", Owner: "admin", Repo: "java-inventory-svc", Language: "java", AdminPort: 8082})
	graph.AddNode(topology.ServiceNode{Name: "python-ml-risk-svc", Owner: "admin", Repo: "python-ml-risk-svc", Language: "python", AdminPort: 8001})
	graph.AddEdge("go-gateway-svc", "node-orders-svc", "merged", 100)
	graph.AddEdge("go-gateway-svc", "java-inventory-svc", "merged", 80)
	graph.AddEdge("node-orders-svc", "python-ml-risk-svc", "merged", 95)
	graph.AddEdge("node-orders-svc", "java-inventory-svc", "merged", 90)

	correlator := topology.NewCorrelator(topology.CorrelatorConfig{})
	correlator.SetGraph(graph)

	// Fake read-only Kubernetes cluster containing pods, crashlooping Node pod, Java OOM event, and drifted Deployment.
	driftedReplicas := int32(5)
	kube := fake.NewSimpleClientset(
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "node-orders-svc-6c8f9-crash",
				Namespace: "dev",
				Labels:    map[string]string{k8sdeployer.LabelRepo: "node-orders-svc"},
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				PodIP: "10.244.1.12",
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:         "node-orders-svc",
					RestartCount: 6,
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
					},
				}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "java-inventory-svc-7a9b-oom",
				Namespace: "dev",
				Labels:    map[string]string{k8sdeployer.LabelRepo: "java-inventory-svc"},
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				PodIP: "10.244.1.13",
			},
		},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: "java-oom-ev", Namespace: "dev"},
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "java-inventory-svc-7a9b-oom"},
			Type:           "Warning",
			Reason:         "OOMKilled",
			Message:        "java.lang.OutOfMemoryError: Java heap space exceeded 512Mi",
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "go-gateway-svc",
				Namespace: "dev",
				Labels:    map[string]string{k8sdeployer.LabelRepo: "go-gateway-svc"},
			},
			Spec: appsv1.DeploymentSpec{
				Replicas: &driftedReplicas,
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{
							Name:  "go-gateway-svc",
							Image: "gitea.demo.test/admin/go-gateway-svc:v1",
						}},
					},
				},
			},
		},
	)

	// Strictly read-only ClusterReader with previous crash log stream containing a secret to verify DLP scrubbing!
	reader := k8sdeployer.NewReadOnlyClient(
		kube,
		nil,
		k8sdeployer.WithScrubber(scrubber),
		k8sdeployer.WithLogStreamFunc(func(_ context.Context, opts k8sdeployer.PodLogOptions) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader(
				"FATAL ERROR: Reached heap limit Allocation failed - JavaScript heap out of memory; Authorization: Bearer super-secret-jwt-token-99999\n",
			)), nil
		}),
	)

	// Mock polyglot profiler HTTP server serving tracemalloc, actuator_threaddump, v8_heap, and pprof responses.
	profSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/debug/memory":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"heap_used_bytes": 134217728,
				"top_allocations": []map[string]any{
					{"file": "app/scoring.py", "line": 42, "size_bytes": 94371840},
				},
			})
		case "/actuator/threaddump":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"threads": []map[string]any{
					{"threadName": "http-nio-8081-exec-1", "threadState": "BLOCKED", "stackTrace": []map[string]any{{"className": "com.aiops.InventoryService", "methodName": "allocateCache"}}},
				},
			})
		case "/actuator/prometheus":
			_, _ = w.Write([]byte("jvm_memory_used_bytes{area=\"heap\"} 510000000\n"))
		case "/debug/heap":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"used_heap_size": 480000000,
				"hotspots": []map[string]any{
					{"symbol": "OrderService.buildOrderBuffer", "metric": "alloc_bytes", "pct": 78.4},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer profSrv.Close()

	// Wrap PolyglotProfiler with a test adapter for Go pprof (avoiding gzip proto binary boilerplate in test).
	polyProf := telemetry.NewPolyglotProfiler(profSrv.Client(), scrubber)
	testProf := &testProfilerWrapper{inner: polyProf}

	giteaReadOnly := giteaadapter.WrapReadOnly(giteaadapter.NewMemoryMock())

	engine := NewEngine(EngineConfig{
		ClusterReader: reader,
		RepoReader:    giteaReadOnly,
		Profiler:      testProf,
		Correlator:    correlator,
		Memory:        mem,
		Bus:           bus,
		Scrubber:      scrubber,
		Model:         NewDeterministicReplayModel(scrubber),
	})

	// Scenario 1: Python HTTP 500 cascade (python-ml-risk-svc + node & go victims)
	t.Run("1_Python500Cascade", func(t *testing.T) {
		now := time.Now().UTC()
		inc, err := engine.DiagnoseIncident(ctx, DiagnoseRequest{
			Env:            "dev",
			ProfilerURL:    profSrv.URL,
			CaptureProfile: true,
			Alerts: []topology.AlertSignal{
				{Env: "dev", Owner: "admin", Repo: "go-gateway-svc", Service: "go-gateway-svc", SignalType: "http_500", Severity: "critical", Summary: "500 spike", Timestamp: now.Add(2 * time.Second)},
				{Env: "dev", Owner: "admin", Repo: "node-orders-svc", Service: "node-orders-svc", SignalType: "http_500", Severity: "critical", Summary: "upstream 500", Timestamp: now.Add(1 * time.Second)},
				{Env: "dev", Owner: "admin", Repo: "python-ml-risk-svc", Service: "python-ml-risk-svc", SignalType: "http_500", Severity: "critical", Summary: "ZeroDivisionError in /risk/score", Timestamp: now},
			},
		})
		if err != nil {
			t.Fatalf("DiagnoseIncident Python cascade: %v", err)
		}
		if inc.RootService != "python-ml-risk-svc" || inc.FaultCategory != FaultPython500Cascade {
			t.Fatalf("unexpected Python cascade incident: root=%q category=%q", inc.RootService, inc.FaultCategory)
		}
		if len(inc.VictimServices) != 2 || inc.VictimServices[0] != "node-orders-svc" || inc.VictimServices[1] != "go-gateway-svc" {
			t.Fatalf("expected victims [node-orders-svc go-gateway-svc], got %v", inc.VictimServices)
		}
		if inc.ProfilerSnapshot == nil || inc.ProfilerSnapshot.Source != telemetry.SourceTracemalloc {
			t.Fatalf("expected tracemalloc profiler snapshot, got %+v", inc.ProfilerSnapshot)
		}
		// Verify persisted in aiops_incidents KV and AIOPS_INCIDENTS stream!
		if _, kvErr := bus.Get(ctx, events.BucketIncidents, inc.ID); kvErr != nil {
			t.Fatalf("expected incident in aiops_incidents KV: %v", kvErr)
		}
	})

	// Scenario 2: Java JVM OOM
	t.Run("2_JavaJVMOOM", func(t *testing.T) {
		inc, err := engine.DiagnoseIncident(ctx, DiagnoseRequest{
			Env:            "dev",
			Owner:          "admin",
			Repo:           "java-inventory-svc",
			Service:        "java-inventory-svc",
			Language:       "java",
			SignalType:     "jvm_oom",
			Summary:        "Java JVM OOM OutOfMemoryError GC pause storm",
			ProfilerURL:    profSrv.URL,
			CaptureProfile: true,
		})
		if err != nil {
			t.Fatalf("DiagnoseIncident Java OOM: %v", err)
		}
		if inc.FaultCategory != FaultJavaJVMOOM {
			t.Fatalf("category = %q, want %q", inc.FaultCategory, FaultJavaJVMOOM)
		}
		if inc.ProfilerSnapshot == nil || inc.ProfilerSnapshot.Source != telemetry.SourceActuatorThreaddump {
			t.Fatalf("expected actuator_threaddump snapshot, got %+v", inc.ProfilerSnapshot)
		}
	})

	// Scenario 3: Go pprof goroutine leak
	t.Run("3_GoPprofGoroutineLeak", func(t *testing.T) {
		inc, err := engine.DiagnoseIncident(ctx, DiagnoseRequest{
			Env:            "dev",
			Owner:          "admin",
			Repo:           "go-gateway-svc",
			Service:        "go-gateway-svc",
			Language:       "go",
			SignalType:     "goroutine_leak",
			Summary:        "Goroutine leak detected via pprof (>5000 blocked goroutines)",
			ProfilerURL:    profSrv.URL,
			CaptureProfile: true,
		})
		if err != nil {
			t.Fatalf("DiagnoseIncident Go leak: %v", err)
		}
		if inc.FaultCategory != FaultGoGoroutineLeak {
			t.Fatalf("category = %q, want %q", inc.FaultCategory, FaultGoGoroutineLeak)
		}
		if inc.ProfilerSnapshot == nil || inc.ProfilerSnapshot.Source != telemetry.SourcePprof {
			t.Fatalf("expected pprof snapshot, got %+v", inc.ProfilerSnapshot)
		}
	})

	// Scenario 4: Node CrashLoopBackOff with Previous crash logs + Boundary #4 DLP scrubbing!
	t.Run("4_NodeCrashLoopBackOffAndDLP", func(t *testing.T) {
		inc, err := engine.DiagnoseIncident(ctx, DiagnoseRequest{
			Env:            "dev",
			Owner:          "admin",
			Repo:           "node-orders-svc",
			Service:        "node-orders-svc",
			Language:       "node",
			SignalType:     "crashloop",
			Summary:        "CrashLoopBackOff due to V8 heap limit; contact ops@example.com with token AIzaSyA12345678901234567890123456789012",
			ProfilerURL:    profSrv.URL,
			CaptureProfile: true,
		})
		if err != nil {
			t.Fatalf("DiagnoseIncident Node CrashLoop: %v", err)
		}
		if inc.FaultCategory != FaultNodeCrashLoopV8 {
			t.Fatalf("category = %q, want %q", inc.FaultCategory, FaultNodeCrashLoopV8)
		}
		if inc.ProfilerSnapshot == nil || inc.ProfilerSnapshot.Source != telemetry.SourceV8Heap {
			t.Fatalf("expected v8_heap snapshot, got %+v", inc.ProfilerSnapshot)
		}
		if !strings.Contains(inc.PreviousCrashLogs, "JavaScript heap out of memory") {
			t.Fatalf("expected previous crash logs captured, got %q", inc.PreviousCrashLogs)
		}
		// Verify Boundary #4 DLP scrubbed secrets & email from prompt and logs!
		if strings.Contains(inc.RenderedPrompt, "super-secret-jwt-token") || strings.Contains(inc.RenderedPrompt, "ops@example.com") || strings.Contains(inc.RenderedPrompt, "AIzaSyA") {
			t.Fatalf("Boundary #4 DLP failed to scrub prompt:\n%s", inc.RenderedPrompt)
		}
		if !strings.Contains(inc.RenderedPrompt, telemetry.TokenRedactedSecret) || !strings.Contains(inc.RenderedPrompt, telemetry.TokenRedactedEmail) {
			t.Fatalf("expected canonical DLP tokens in rendered prompt:\n%s", inc.RenderedPrompt)
		}
	})

	// Scenario 5: K8s GitOps Drift (out-of-band kubectl scale)
	t.Run("5_K8sGitOpsDrift", func(t *testing.T) {
		inc, err := engine.DiagnoseIncident(ctx, DiagnoseRequest{
			Env:        "dev",
			Owner:      "admin",
			Repo:       "go-gateway-svc",
			Service:    "go-gateway-svc",
			SignalType: "gitops_drift",
			Summary:    "Out-of-band kubectl scale detected on go-gateway-svc",
			DesiredSpec: &k8sdeployer.DesiredWorkloadSpec{
				Namespace: "dev",
				Owner:     "admin",
				Repo:      "go-gateway-svc",
				Image:     "gitea.demo.test/admin/go-gateway-svc:v1",
				Replicas:  2,
			},
		})
		if err != nil {
			t.Fatalf("DiagnoseIncident K8s drift: %v", err)
		}
		if inc.FaultCategory != FaultK8sGitOpsDrift {
			t.Fatalf("category = %q, want %q", inc.FaultCategory, FaultK8sGitOpsDrift)
		}
		if inc.DriftReport == nil || !inc.DriftReport.Drifted {
			t.Fatalf("expected drifted=true in DriftReport, got %+v", inc.DriftReport)
		}

		// Verify deterministic Postmortem generation using prompts/postmortem_v1.tmpl.
		pm, err := engine.GeneratePostmortem(ctx, PostmortemRequest{
			IncidentID:      inc.ID,
			RollbackTraceID: "t3-trace-abc123",
		})
		if err != nil {
			t.Fatalf("GeneratePostmortem: %v", err)
		}
		if pm.TemplateVersion != prompts.VersionPostmortemV1 || !strings.Contains(pm.Markdown, inc.ID) || !strings.Contains(pm.Markdown, "t3-trace-abc123") {
			t.Fatalf("unexpected postmortem: %+v", pm)
		}
	})
}

func TestDualLLMRouter_DevLMStudioAndStageProdFailClosed(t *testing.T) {
	ctx := context.Background()

	// dev -> LM Studio Qwen 4 via APIChatCompletions (must succeed without Gemini key).
	devLLM, err := NewEnvironmentLLM(ctx, LLMRouterConfig{
		Env:             "dev",
		LMStudioBaseURL: "http://localhost:1234/v1",
		LMStudioModel:   "qwen-4",
	})
	if err != nil {
		t.Fatalf("NewEnvironmentLLM(dev): %v", err)
	}
	if devLLM.Provider() != "lmstudio" || devLLM.Name() != "qwen-4" {
		t.Fatalf("unexpected dev LLM: provider=%q name=%q", devLLM.Provider(), devLLM.Name())
	}

	// stage & prod without GEMINI_API_KEY MUST fail closed (never fall back to LM Studio!).
	for _, env := range []string{"stage", "prod"} {
		_, err := NewEnvironmentLLM(ctx, LLMRouterConfig{Env: env, GeminiAPIKey: ""})
		if !errors.Is(err, ErrGeminiKeyRequired) {
			t.Fatalf("env=%s without key: got err=%v, want ErrGeminiKeyRequired", env, err)
		}
	}
}

type testProfilerWrapper struct {
	inner telemetry.Profiler
}

func (w *testProfilerWrapper) CaptureSnapshot(ctx context.Context, target telemetry.PodProfileTarget) (*telemetry.ProfileSnapshot, error) {
	if target.Language == telemetry.LangGo {
		return &telemetry.ProfileSnapshot{
			Language:      telemetry.LangGo,
			Source:        telemetry.SourcePprof,
			Pod:           target.Pod,
			CapturedAt:    time.Now().UTC().Format(time.RFC3339),
			HeapUsedBytes: 268435456,
			TopHotspots: []telemetry.HotspotEntry{
				{Symbol: "gateway.(*Client).leakWorker", Metric: "goroutines", Pct: 84.5},
			},
			RawSummary: "pprof goroutine leak in gateway.(*Client).leakWorker",
		}, nil
	}
	return w.inner.CaptureSnapshot(ctx, target)
}
