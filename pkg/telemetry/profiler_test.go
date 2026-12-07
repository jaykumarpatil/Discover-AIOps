package telemetry

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/pprof/profile"
	"github.com/prometheus/client_golang/prometheus"
)

func buildTestGoPprofBytes(t *testing.T) []byte {
	t.Helper()
	fnHot := &profile.Function{ID: 1, Name: "main.leakOrdersHeap", Filename: "orders.go"}
	fnCold := &profile.Function{ID: 2, Name: "net/http.(*Server).Serve", Filename: "server.go"}
	locHot := &profile.Location{ID: 1, Line: []profile.Line{{Function: fnHot, Line: 88}}}
	locCold := &profile.Location{ID: 2, Line: []profile.Line{{Function: fnCold, Line: 10}}}

	prof := &profile.Profile{
		SampleType: []*profile.ValueType{
			{Type: "inuse_objects", Unit: "count"},
			{Type: "inuse_space", Unit: "bytes"},
		},
		Function: []*profile.Function{fnHot, fnCold},
		Location: []*profile.Location{locHot, locCold},
		Sample: []*profile.Sample{
			{Location: []*profile.Location{locHot}, Value: []int64{400, 80_000_000}},
			{Location: []*profile.Location{locCold}, Value: []int64{100, 20_000_000}},
		},
	}

	var buf bytes.Buffer
	if err := prof.Write(&buf); err != nil {
		t.Fatalf("write pprof protobuf: %v", err)
	}
	return buf.Bytes()
}

func TestPolyglotProfilerAllFourRuntimes(t *testing.T) {
	pprofBytes := buildTestGoPprofBytes(t)
	largeSecretText := strings.Repeat("x", 5000) + " Bearer supersecrettoken123456 email=admin@example.com"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/debug/pprof/heap":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(pprofBytes)
		case "/debug/heap":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"used_heap_size": 42000000,
				"allocations": [
					{"functionName": "buildOrderCache", "url": "orders.ts", "bytes": 30000000},
					{"functionName": "parsePayload", "url": "handler.ts", "bytes": 10000000}
				],
				"summary": "` + largeSecretText + `"
			}`))
		case "/actuator/threaddump":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"threads": [
					{"threadName":"http-nio-1","threadState":"BLOCKED","stackTrace":[{"className":"com.aiops.InventoryLock","methodName":"reserve","lineNumber":42}]},
					{"threadName":"http-nio-2","threadState":"BLOCKED","stackTrace":[{"className":"com.aiops.InventoryLock","methodName":"reserve","lineNumber":42}]},
					{"threadName":"http-nio-3","threadState":"RUNNABLE","stackTrace":[{"className":"com.aiops.HealthController","methodName":"livez","lineNumber":15}]}
				]
			}`))
		case "/actuator/prometheus":
			_, _ = w.Write([]byte("# TYPE jvm_memory_used_bytes gauge\njvm_memory_used_bytes{area=\"heap\",id=\"G1 Eden Space\"} 104857600\njvm_memory_used_bytes{area=\"heap\",id=\"G1 Old Gen\"} 209715200\njvm_memory_used_bytes{area=\"nonheap\",id=\"Metaspace\"} 50000000\n"))
		case "/debug/memory":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"current_bytes": 64000000,
				"top_stats": [
					{"file": "risk_model.py", "line": 71, "size_bytes": 48000000},
					{"file": "feature_store.py", "line": 22, "size_bytes": 16000000}
				],
				"summary": "tracemalloc snapshot with password=python_secret_pass"
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	reg := prometheus.NewRegistry()
	scrubber := NewScrubber(WithRegistry(reg))
	profiler := NewPolyglotProfiler(srv.Client(), scrubber)

	// 1. Go pprof
	goSnap, err := profiler.CaptureSnapshot(context.Background(), PodProfileTarget{
		Pod:      "go-gateway-svc-abc",
		BaseURL:  srv.URL,
		Language: LangGo,
	})
	if err != nil {
		t.Fatalf("Go CaptureSnapshot error = %v", err)
	}
	if goSnap.Source != SourcePprof || goSnap.Language != LangGo {
		t.Errorf("Go snapshot metadata = %+v", goSnap)
	}
	if goSnap.HeapUsedBytes != 100_000_000 {
		t.Errorf("Go HeapUsedBytes = %d, want 100000000", goSnap.HeapUsedBytes)
	}
	if len(goSnap.TopHotspots) < 2 || goSnap.TopHotspots[0].Symbol != "main.leakOrdersHeap" || goSnap.TopHotspots[0].Pct != 80 {
		t.Errorf("Go TopHotspots = %+v", goSnap.TopHotspots)
	}

	// 2. Node v8_heap (also validates <= 4KB cap & DLP scrubbing!)
	nodeSnap, err := profiler.CaptureSnapshot(context.Background(), PodProfileTarget{
		Pod:      "node-orders-svc-def",
		BaseURL:  srv.URL,
		Language: LangNode,
	})
	if err != nil {
		t.Fatalf("Node CaptureSnapshot error = %v", err)
	}
	if nodeSnap.Source != SourceV8Heap || nodeSnap.HeapUsedBytes != 42_000_000 {
		t.Errorf("Node snapshot = %+v", nodeSnap)
	}
	if len(nodeSnap.RawSummary) > MaxRawSummaryBytes {
		t.Errorf("Node RawSummary length %d exceeds %d", len(nodeSnap.RawSummary), MaxRawSummaryBytes)
	}
	if strings.Contains(nodeSnap.RawSummary, "supersecrettoken123456") || strings.Contains(nodeSnap.RawSummary, "admin@example.com") {
		t.Errorf("Node RawSummary leaked secret/PII")
	}

	// 3. Java actuator_threaddump + /actuator/prometheus heap bytes
	javaSnap, err := profiler.CaptureSnapshot(context.Background(), PodProfileTarget{
		Pod:      "java-inventory-svc-ghi",
		BaseURL:  srv.URL,
		Language: LangJava,
	})
	if err != nil {
		t.Fatalf("Java CaptureSnapshot error = %v", err)
	}
	if javaSnap.Source != SourceActuatorThreaddump || javaSnap.HeapUsedBytes != 314572800 {
		t.Errorf("Java snapshot source=%q heap=%d", javaSnap.Source, javaSnap.HeapUsedBytes)
	}
	if len(javaSnap.TopHotspots) == 0 || javaSnap.TopHotspots[0].Metric != "blocked_threads" {
		t.Errorf("Java TopHotspots = %+v", javaSnap.TopHotspots)
	}

	// 4. Python tracemalloc
	pySnap, err := profiler.CaptureSnapshot(context.Background(), PodProfileTarget{
		Pod:      "python-ml-risk-svc-jkl",
		BaseURL:  srv.URL,
		Language: LangPython,
	})
	if err != nil {
		t.Fatalf("Python CaptureSnapshot error = %v", err)
	}
	if pySnap.Source != SourceTracemalloc || pySnap.HeapUsedBytes != 64_000_000 {
		t.Errorf("Python snapshot = %+v", pySnap)
	}
	if len(pySnap.TopHotspots) < 2 || pySnap.TopHotspots[0].Symbol != "risk_model.py:71" || pySnap.TopHotspots[0].Pct != 75 {
		t.Errorf("Python TopHotspots = %+v", pySnap.TopHotspots)
	}
	if strings.Contains(pySnap.RawSummary, "python_secret_pass") || !strings.Contains(pySnap.RawSummary, TokenRedactedSecret) {
		t.Errorf("Python RawSummary was not DLP scrubbed: %q", pySnap.RawSummary)
	}
}

func TestPolyglotProfilerSingleConcurrentCapturePerPod(t *testing.T) {
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		inFlight.Add(-1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"current_bytes":1024,"top_stats":[{"file":"app.py","line":1,"size_bytes":1024}]}`))
	}))
	defer srv.Close()

	profiler := NewPolyglotProfiler(srv.Client(), NewScrubber(WithRegistry(prometheus.NewRegistry())))

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := profiler.CaptureSnapshot(context.Background(), PodProfileTarget{
				Pod:      "same-pod-1",
				BaseURL:  srv.URL,
				Language: LangPython,
			}); err != nil {
				t.Errorf("CaptureSnapshot error: %v", err)
			}
		}()
	}
	wg.Wait()

	if max := maxInFlight.Load(); max != 1 {
		t.Fatalf("expected max 1 concurrent capture for same pod, observed %d", max)
	}
}
