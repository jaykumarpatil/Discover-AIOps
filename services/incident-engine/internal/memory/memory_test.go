package memory

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeedRunbooksAndHybridSearchRRF(t *testing.T) {
	ctx := context.Background()
	store := NewStore()

	runbooksDir := filepath.Join("..", "..", "..", "..", "runbooks")
	seeded, err := store.SeedRunbooksDir(ctx, runbooksDir)
	if err != nil {
		t.Fatalf("SeedRunbooksDir(%s): %v", runbooksDir, err)
	}
	if seeded < 5 {
		t.Fatalf("expected at least 5 pre-seeded runbooks, got %d", seeded)
	}

	cases := []struct {
		name           string
		query          string
		wantIDContains string
	}{
		{
			name:           "python 500 cascade",
			query:          "python-ml-risk-svc HTTP 500 cascade tracemalloc node-orders-svc victim",
			wantIDContains: "python-tracemalloc-500-cascade",
		},
		{
			name:           "java jvm oom",
			query:          "java-inventory-svc JVM OOM OutOfMemoryError GC pause actuator_threaddump",
			wantIDContains: "java-jvm-oom-gc-deadlock",
		},
		{
			name:           "go pprof goroutine leak",
			query:          "go-gateway-svc goroutine leak pprof heap profile",
			wantIDContains: "go-pprof-goroutine-leak",
		},
		{
			name:           "node crashloop v8 heap",
			query:          "node-orders-svc CrashLoopBackOff v8_heap event loop lag",
			wantIDContains: "node-v8-event-loop-crashloop",
		},
		{
			name:           "k8s gitops drift",
			query:          "kubernetes GitOps drift kubectl scale telepresence networkpolicy",
			wantIDContains: "k8s-gitops-drift-networkpolicy",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits, searchErr := store.HybridSearch(ctx, tc.query, nil, 3)
			if searchErr != nil {
				t.Fatalf("HybridSearch(%q): %v", tc.query, searchErr)
			}
			if len(hits) == 0 {
				t.Fatalf("expected hits for %q, got none", tc.query)
			}
			if !strings.Contains(hits[0].Document.ID, tc.wantIDContains) {
				t.Fatalf("top hit = %q (score=%.4f), want ID containing %q", hits[0].Document.ID, hits[0].RRFScore, tc.wantIDContains)
			}
			if hits[0].RRFScore <= 0 || hits[0].BM25Score <= 0 || hits[0].CosineScore <= 0 {
				t.Fatalf("expected positive BM25, Cosine, and RRF scores; got bm25=%.4f cos=%.4f rrf=%.4f",
					hits[0].BM25Score, hits[0].CosineScore, hits[0].RRFScore)
			}
		})
	}
}

func TestRecordRCAFeedbackImprovesReplayRetrieval(t *testing.T) {
	ctx := context.Background()
	store := NewStore()

	runbooksDir := filepath.Join("..", "..", "..", "..", "runbooks")
	if _, err := store.SeedRunbooksDir(ctx, runbooksDir); err != nil {
		t.Fatalf("SeedRunbooksDir: %v", err)
	}

	symptom := "node-orders-svc returning 502 timeouts during checkout latency spike"
	// Register an initial episode where an incident blamed the wrong service.
	store.RegisterIncidentContext("inc-replay-001", symptom)

	// Operator submits verified human correction blaming java-inventory-svc connection pool exhaustion.
	err := store.RecordRCAFeedback(
		ctx,
		"inc-replay-001",
		VerdictWrong,
		"java-inventory-svc",
		"Checkout 502 timeouts in node-orders-svc were actually caused by java-inventory-svc HikariCP connection pool starvation.",
	)
	if err != nil {
		t.Fatalf("RecordRCAFeedback: %v", err)
	}

	history := store.FeedbackHistory("inc-replay-001")
	if len(history) != 1 || history[0].ActualRootService != "java-inventory-svc" {
		t.Fatalf("unexpected feedback history: %+v", history)
	}

	// Replay search with similar symptoms: verified human feedback MUST rank #1!
	hits, err := store.HybridSearch(ctx, "node-orders-svc 502 timeouts checkout latency spike", nil, 3)
	if err != nil {
		t.Fatalf("HybridSearch replay: %v", err)
	}
	if len(hits) == 0 {
		t.Fatal("expected replay hits, got 0")
	}
	if hits[0].Document.Source != SourceHumanFeedback {
		t.Fatalf("expected top replay hit to be human_feedback, got source=%q id=%q score=%.4f",
			hits[0].Document.Source, hits[0].Document.ID, hits[0].RRFScore)
	}
	if hits[0].Document.ActualRootService != "java-inventory-svc" {
		t.Fatalf("expected top replay actual_root_service=java-inventory-svc, got %q", hits[0].Document.ActualRootService)
	}
}
