package worker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	"github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/train"
)

func TestHeartbeatPublisher_WritesToAiopsHealthA2ASyncAgent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bus := events.NewMemoryMock()
	if err := bus.EnsureTopology(ctx); err != nil {
		t.Fatalf("EnsureTopology: %v", err)
	}

	hb := NewHeartbeatPublisher(HeartbeatConfig{
		KV:         bus,
		InstanceID: "a2a-sync-agent-0",
		Version:    "1.2.3",
		Interval:   25 * time.Millisecond,
	})

	done := make(chan error, 1)
	go func() {
		done <- hb.Run(ctx)
	}()

	// Wait for at least 2 heartbeats.
	time.Sleep(70 * time.Millisecond)
	cancel()
	<-done

	entry, err := bus.Get(context.Background(), events.BucketHealth, events.HealthKeySyncAgent)
	if err != nil {
		t.Fatalf("Get aiops_health/a2a-sync-agent: %v", err)
	}
	if entry.Revision < 2 {
		t.Fatalf("expected >= 2 heartbeat revisions written, got rev=%d", entry.Revision)
	}

	var payload HeartbeatPayload
	if err := json.Unmarshal(entry.Value, &payload); err != nil {
		t.Fatalf("unmarshal heartbeat payload: %v", err)
	}
	if payload.Service != events.HealthKeySyncAgent || payload.Status != "healthy" || payload.InstanceID != "a2a-sync-agent-0" {
		t.Fatalf("unexpected heartbeat payload: %+v", payload)
	}
}

func TestEventConsumer_DurablePullProcessesBreakingContractEvent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bus := events.NewMemoryMock()
	if err := bus.EnsureTopology(ctx); err != nil {
		t.Fatalf("EnsureTopology: %v", err)
	}

	sampleDir := filepath.Join("..", "..", "..", "..", "samples")
	javaOpenAPI, err := os.ReadFile(filepath.Join(sampleDir, "java-inventory-svc", "openapi.yaml"))
	if err != nil {
		t.Fatalf("read java openapi: %v", err)
	}
	mockGitea := giteaadapter.NewMemoryMock()
	for _, svc := range []string{"go-gateway-svc", "node-orders-svc", "java-inventory-svc", "python-ml-risk-svc"} {
		manifest, err := os.ReadFile(filepath.Join(sampleDir, svc, ".aiops.yaml"))
		if err != nil {
			t.Fatalf("read %s .aiops.yaml: %v", svc, err)
		}
		files := map[string][]byte{".aiops.yaml": manifest}
		if svc == "java-inventory-svc" {
			files["openapi.yaml"] = javaOpenAPI
		}
		mockGitea.SeedRepo("admin", svc, "main", files)
	}

	breakingSpec := []byte(strings.ReplaceAll(string(javaOpenAPI), "available_quantity", "stock_available"))
	pr, err := mockGitea.OpenFixPR(ctx, giteaadapter.OpenFixPROptions{
		Owner:      "admin",
		Repo:       "java-inventory-svc",
		BaseBranch: "main",
		HeadBranch: "feat/consumer-event",
		Title:      "breaking change via event",
		Files:      []giteaadapter.FileChange{{Path: "openapi.yaml", Content: breakingSpec}},
	})
	if err != nil {
		t.Fatalf("OpenFixPR: %v", err)
	}

	coord := train.NewCoordinator(train.CoordinatorConfig{Gitea: mockGitea, Bus: bus})
	processedCh := make(chan *train.CheckBreakingResult, 1)
	errCh := make(chan error, 1)

	consumer := NewEventConsumer(ConsumerConfig{
		Bus:         bus,
		Coordinator: coord,
		OnProcessed: func(_ ContractPREvent, res *train.CheckBreakingResult, err error) {
			if err != nil {
				errCh <- err
				return
			}
			processedCh <- res
		},
	})

	sub, err := consumer.Start(ctx)
	if err != nil {
		t.Fatalf("consumer.Start: %v", err)
	}
	defer func() { _ = sub.Stop() }()

	_, err = bus.PublishJSON(ctx, "aiops.events.contracts.pr_opened", ContractPREvent{
		EventType: "contract.pr_opened",
		Service:   "java-inventory-svc",
		Owner:     "admin",
		Repo:      "java-inventory-svc",
		PRNumber:  pr.Number,
		BaseRef:   "main",
		HeadRef:   pr.HeadBranch,
		HeadSHA:   pr.HeadSHA,
		AutoSync:  true,
	})
	if err != nil {
		t.Fatalf("PublishJSON: %v", err)
	}

	select {
	case err := <-errCh:
		t.Fatalf("consumer processing failed: %v", err)
	case res := <-processedCh:
		if res == nil || !res.HasBreaking || res.Train == nil {
			t.Fatalf("expected breaking result with train, got %+v", res)
		}
		// AutoSync should have opened linked PRs in node-orders-svc and go-gateway-svc.
		nodePRs, _ := mockGitea.ListPullRequests(ctx, "admin", "node-orders-svc", "open")
		goPRs, _ := mockGitea.ListPullRequests(ctx, "admin", "go-gateway-svc", "open")
		if len(nodePRs) != 1 || len(goPRs) != 1 {
			t.Fatalf("expected auto-synced PRs in node (%d) and go (%d)", len(nodePRs), len(goPRs))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for JetStream pull consumer to process contract event")
	}
}
