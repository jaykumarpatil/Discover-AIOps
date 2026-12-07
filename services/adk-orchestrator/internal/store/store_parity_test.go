package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestStoreParitySQLite always executes the full dual-driver contract parity test suite
// against a file-backed WAL SQLite database (pure Go, CGO-free).
func TestStoreParitySQLite(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "aiops-parity.db")

	st, err := OpenSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite failed: %v", err)
	}
	defer func() { _ = st.Close() }()

	// Verify mandatory PRAGMA journal_mode=WAL and SetMaxOpenConns(1).
	var mode string
	if err := st.DB().QueryRowContext(ctx, `PRAGMA journal_mode;`).Scan(&mode); err != nil {
		t.Fatalf("PRAGMA journal_mode failed: %v", err)
	}
	if !strings.EqualFold(mode, "wal") {
		t.Fatalf("expected WAL journal_mode, got %q", mode)
	}
	if st.DB().Stats().MaxOpenConnections != 1 {
		t.Fatalf("expected MaxOpenConnections=1, got %d", st.DB().Stats().MaxOpenConnections)
	}

	runStoreParitySuite(t, st, func(fn func() time.Time) { st.SetClock(fn) })
}

// TestStoreParityPostgres runs the exact same contract parity suite against PostgreSQL 17 + pgvector
// when TEST_POSTGRES_DSN is set, AND always runs offline unit tests validating pgxpool AfterConnect,
// CREATE EXTENSION IF NOT EXISTS vector, HNSW index DDL, RRF k=60 SQL, and advisory lock SQL.
func TestStoreParityPostgres(t *testing.T) {
	t.Run("OfflineWiringAndSQLContracts", func(t *testing.T) {
		poolCfg, err := BuildPostgresPoolConfig("postgres://aiops:secret@postgres.storage.svc.cluster.local:5432/aiops?sslmode=disable")
		if err != nil {
			t.Fatalf("BuildPostgresPoolConfig failed: %v", err)
		}
		if poolCfg.AfterConnect == nil {
			t.Fatal("expected AfterConnect to wire pgxvector.RegisterTypes")
		}

		ddl := strings.Join(PostgresSchemaStatements(DefaultEmbeddingDims), "\n")
		for _, mustContain := range []string{
			"CREATE EXTENSION IF NOT EXISTS vector;",
			"USING hnsw (embedding vector_cosine_ops)",
			"USING GIN (tsv)",
			"tsvector GENERATED ALWAYS AS",
		} {
			if !strings.Contains(ddl, mustContain) {
				t.Fatalf("postgres DDL missing %q", mustContain)
			}
		}

		rrfSQL := BuildPostgresHybridRRFQuery(DefaultRRFK)
		for _, mustContain := range []string{
			"ts_rank_cd(tsv, plainto_tsquery('english', $1))",
			"embedding <=> $2",
			"1.0 / (60 + bm25.rank)",
			"1.0 / (60 + vec.rank)",
		} {
			if !strings.Contains(rrfSQL, mustContain) {
				t.Fatalf("postgres RRF SQL missing %q", mustContain)
			}
		}

		if !strings.Contains(AdvisoryLockSQL(), "pg_try_advisory_lock(hashtext($1))") {
			t.Fatalf("unexpected advisory lock SQL: %s", AdvisoryLockSQL())
		}
		if !strings.Contains(AdvisoryUnlockSQL(), "pg_advisory_unlock(hashtext($1))") {
			t.Fatalf("unexpected advisory unlock SQL: %s", AdvisoryUnlockSQL())
		}
	})

	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Log("TEST_POSTGRES_DSN not set; live Postgres execution skipped (offline wiring & SQL contracts verified)")
		return
	}

	ctx := context.Background()
	pg, err := OpenPostgres(ctx, dsn)
	if err != nil {
		t.Fatalf("OpenPostgres failed: %v", err)
	}
	defer func() { _ = pg.Close() }()

	ok, err := pg.TryAdvisoryLock(ctx, "lease.prod.admin.go-gateway-svc")
	if err != nil || !ok {
		t.Fatalf("TryAdvisoryLock failed: ok=%v err=%v", ok, err)
	}
	_, _ = pg.ReleaseAdvisoryLock(ctx, "lease.prod.admin.go-gateway-svc")

	runStoreParitySuite(t, pg, func(fn func() time.Time) { pg.SetClock(fn) })
}

func runStoreParitySuite(t *testing.T, st FullStore, setClock func(func() time.Time)) {
	t.Helper()
	ctx := context.Background()
	baseNow := time.Date(2026, 12, 7, 17, 0, 0, 0, time.UTC)
	setClock(func() time.Time { return baseNow })

	// 1. Repos lifecycle
	repo := ManagedRepo{
		Owner:          "admin",
		Repo:           "python-ml-risk-svc",
		Language:       "python",
		State:          RepoStateBlank,
		InitMode:       "blank_minimal",
		MigrationPaths: []string{"migrations/*.sql"},
		RollbackPolicy: "safe",
	}
	if err := st.UpsertRepo(ctx, repo); err != nil {
		t.Fatalf("UpsertRepo: %v", err)
	}
	gotRepo, err := st.GetRepo(ctx, "admin", "python-ml-risk-svc")
	if err != nil || gotRepo.State != RepoStateBlank {
		t.Fatalf("GetRepo mismatch: got=%+v err=%v", gotRepo, err)
	}
	if err := st.UpdateRepoState(ctx, "admin", "python-ml-risk-svc", RepoStateActive); err != nil {
		t.Fatalf("UpdateRepoState: %v", err)
	}
	repos, err := st.ListRepos(ctx)
	if err != nil || len(repos) == 0 || repos[0].State != RepoStateActive {
		t.Fatalf("ListRepos mismatch: %+v err=%v", repos, err)
	}

	// 2. Deployments
	dep := DeploymentRecord{
		ID:                  "DEP-1",
		Env:                 "prod",
		Owner:               "admin",
		Repo:                "python-ml-risk-svc",
		CommitSHA:           "7788ef0",
		ImageDigest:         "gitea.demo.test/admin/python-ml-risk-svc@sha256:" + strings.Repeat("a", 64),
		Revision:            3,
		Status:              "succeeded",
		CosignVerified:      true,
		TrivyCritical:       0,
		RiskScore:           25,
		NonAutoRollbackable: false,
		LeadTimeSeconds:     900,
		OperatorID:          "jay",
	}
	if err := st.SaveDeployment(ctx, dep); err != nil {
		t.Fatalf("SaveDeployment: %v", err)
	}
	deps, err := st.ListDeployments(ctx, "prod", "admin", "python-ml-risk-svc", 10)
	if err != nil || len(deps) != 1 || !deps[0].CosignVerified {
		t.Fatalf("ListDeployments mismatch: %+v err=%v", deps, err)
	}

	// 3. Checkpointed Canaries & SyncTrains
	cp := RolloutCheckpoint{
		CanaryID:         "CAN-100",
		Env:              "stage",
		Owner:            "admin",
		Repo:             "python-ml-risk-svc",
		CommitSHA:        "7788ef0",
		RiskScore:        74,
		Steps:            []int32{5, 25, 50, 100},
		CurrentStepIndex: 1,
		StableWeight:     75,
		CanaryWeight:     25,
		Status:           "running",
		FencingToken:     42,
	}
	if err := st.SaveRolloutCheckpoint(ctx, cp); err != nil {
		t.Fatalf("SaveRolloutCheckpoint: %v", err)
	}
	activeCP, err := st.GetActiveRollout(ctx, "stage", "admin", "python-ml-risk-svc")
	if err != nil || activeCP.CanaryID != "CAN-100" || activeCP.FencingToken != 42 {
		t.Fatalf("GetActiveRollout mismatch: %+v err=%v", activeCP, err)
	}

	train := SyncTrain{
		TrainID:          "TRAIN-18",
		RootOwner:        "admin",
		RootRepo:         "java-inventory-svc",
		RootPRNumber:     14,
		Status:           "pending",
		TopologicalOrder: []string{"java-inventory-svc", "node-orders-svc", "go-gateway-svc"},
		LinkedPRs:        map[string]int64{"java-inventory-svc": 14, "node-orders-svc": 29, "go-gateway-svc": 11},
	}
	if err := st.SaveSyncTrain(ctx, train); err != nil {
		t.Fatalf("SaveSyncTrain: %v", err)
	}
	gotTrain, err := st.GetSyncTrain(ctx, "TRAIN-18")
	if err != nil || len(gotTrain.TopologicalOrder) != 3 {
		t.Fatalf("GetSyncTrain mismatch: %+v err=%v", gotTrain, err)
	}

	// 4. HITL Approvals (RV check + 15m TTL expiry + Consume)
	apr := PendingApproval{
		ApprovalID:      "APR-1",
		ActionType:      "promote",
		Env:             "prod",
		Owner:           "admin",
		Repo:            "python-ml-risk-svc",
		CommitSHA:       "7788ef0",
		ResourceVersion: "rv-100",
		RequestedBy:     "jay",
		CreatedAt:       baseNow,
		ExpiresAt:       baseNow.Add(15 * time.Minute),
	}
	if err := st.CreatePendingApproval(ctx, apr); err != nil {
		t.Fatalf("CreatePendingApproval: %v", err)
	}
	if _, err := st.ConsumeApproval(ctx, "APR-1", "jay", "rv-STALE"); !errors.Is(err, ErrStaleRV) {
		t.Fatalf("expected ErrStaleRV, got %v", err)
	}
	consumed, err := st.ConsumeApproval(ctx, "APR-1", "jay", "rv-100")
	if err != nil || consumed.Status != "approved" || consumed.ResolvedBy != "jay" {
		t.Fatalf("ConsumeApproval failed: %+v err=%v", consumed, err)
	}
	if _, err := st.ConsumeApproval(ctx, "APR-1", "jay", "rv-100"); !errors.Is(err, ErrAlreadyConsumed) {
		t.Fatalf("expected ErrAlreadyConsumed on replay, got %v", err)
	}

	// Expired approval check (16m elapsed > 15m TTL)
	aprExp := apr
	aprExp.ApprovalID = "APR-EXP"
	if err := st.CreatePendingApproval(ctx, aprExp); err != nil {
		t.Fatalf("CreatePendingApproval expired: %v", err)
	}
	setClock(func() time.Time { return baseNow.Add(16 * time.Minute) })
	if _, err := st.ConsumeApproval(ctx, "APR-EXP", "jay", "rv-100"); !errors.Is(err, ErrApprovalExpired) {
		t.Fatalf("expected ErrApprovalExpired, got %v", err)
	}
	setClock(func() time.Time { return baseNow })

	// 5. Incidents, Postmortems, EvalRuns, LLMSpend, AuditLog
	inc := Incident{
		ID:               "INC-402",
		Env:              "dev",
		Owner:            "admin",
		Repo:             "python-ml-risk-svc",
		Severity:         "critical",
		Status:           "open",
		RootService:      "python-ml-risk-svc",
		Summary:          "HTTP 500 burst in scorer.py",
		CollapsedVictims: []string{"node-orders-svc", "go-gateway-svc"},
		ChaosScenario:    "http_500",
		MTTDSeconds:      12,
		MTTRSeconds:      95,
	}
	if err := st.UpsertIncident(ctx, inc); err != nil {
		t.Fatalf("UpsertIncident: %v", err)
	}
	pm := Postmortem{
		ID:          "PM-402",
		IncidentID:  "INC-402",
		Env:         "dev",
		Owner:       "admin",
		Repo:        "python-ml-risk-svc",
		Title:       "Python ML Risk 500 Cascade",
		RootCause:   "Unhandled empty feature array in scorer.py",
		TimelineMD:  "- 17:00 Fault injected\n- 17:01 Mitigated",
		ActionItems: []string{"Add input validation guard"},
		MTTRSeconds: 95,
	}
	if err := st.SavePostmortem(ctx, pm); err != nil {
		t.Fatalf("SavePostmortem: %v", err)
	}
	if gotPM, err := st.GetPostmortem(ctx, "PM-402"); err != nil || gotPM.IncidentID != "INC-402" {
		t.Fatalf("GetPostmortem mismatch: %+v err=%v", gotPM, err)
	}

	if err := st.RecordLLMSpend(ctx, LLMSpendRecord{
		Provider: "gemini", Model: "gemini-2.5-pro", Env: "prod", DayYYYYMMDD: "2026-12-07",
		PromptTokens: 1000, CompletionTokens: 400, CostUSD: 1.25,
	}); err != nil {
		t.Fatalf("RecordLLMSpend: %v", err)
	}
	if spent, err := st.GetDailySpendUSD(ctx, "gemini", "2026-12-07"); err != nil || spent < 1.24 {
		t.Fatalf("GetDailySpendUSD mismatch: spent=%v err=%v", spent, err)
	}

	if err := st.SaveEvalRun(ctx, EvalRun{
		RunID: "EV-1", Scenario: "http_500", Env: "dev", Provider: "lm_studio_qwen4", Model: "qwen-4",
		GroundTruth: "python-ml-risk-svc", Predicted: "python-ml-risk-svc", Accurate: true, MTTDSeconds: 11, MTTRSeconds: 90,
	}); err != nil {
		t.Fatalf("SaveEvalRun: %v", err)
	}
	if runs, err := st.ListEvalRuns(ctx, 10); err != nil || len(runs) != 1 {
		t.Fatalf("ListEvalRuns mismatch: %+v err=%v", runs, err)
	}

	if err := st.AppendAuditLog(ctx, AuditEntry{Actor: "jay", Action: "approve", Env: "prod", Owner: "admin", Repo: "python-ml-risk-svc", Outcome: "ok"}); err != nil {
		t.Fatalf("AppendAuditLog: %v", err)
	}
	if logs, err := st.ListAuditLog(ctx, 10); err != nil || len(logs) == 0 {
		t.Fatalf("ListAuditLog mismatch: %+v err=%v", logs, err)
	}

	// 6. Hybrid BM25 + Vector RRF (k=60) & Human RCA Feedback
	doc1 := MemoryDocument{
		ID:      "rb-java-oom",
		Kind:    "runbook",
		Title:   "Java JVM OOM Heap Exhaustion",
		Content: "When java-inventory-svc throws OutOfMemoryError inspect /actuator/threaddump and heap limits.",
		Service: "java-inventory-svc",
	}
	doc2 := MemoryDocument{
		ID:      "rb-python-500",
		Kind:    "runbook",
		Title:   "Python FastAPI 500 Feature Guard",
		Content: "When python-ml-risk-svc raises HTTP 500 in scorer.py check empty features and tracemalloc.",
		Service: "python-ml-risk-svc",
	}
	if err := st.IndexDocument(ctx, doc1, nil); err != nil {
		t.Fatalf("IndexDocument 1: %v", err)
	}
	if err := st.IndexDocument(ctx, doc2, nil); err != nil {
		t.Fatalf("IndexDocument 2: %v", err)
	}

	hits, err := st.HybridSearch(ctx, "python-ml-risk-svc HTTP 500 scorer.py", nil, 5)
	if err != nil || len(hits) == 0 {
		t.Fatalf("HybridSearch failed: hits=%+v err=%v", hits, err)
	}
	if hits[0].Document.ID != "rb-python-500" {
		t.Fatalf("expected rb-python-500 ranked #1, got %s", hits[0].Document.ID)
	}
	if hits[0].RRFScore <= 0 {
		t.Fatalf("expected positive RRF score, got %v", hits[0].RRFScore)
	}

	if err := st.RecordRCAFeedback(ctx, "INC-402", false, "node-orders-svc", "Upstream timeout misconfigured causing retry storm", "jay"); err != nil {
		t.Fatalf("RecordRCAFeedback: %v", err)
	}
	fbs, err := st.ListRCAFeedback(ctx, "INC-402")
	if err != nil || len(fbs) != 1 || fbs[0].ActualRootService != "node-orders-svc" || fbs[0].Verdict != "wrong" {
		t.Fatalf("ListRCAFeedback mismatch: %+v err=%v", fbs, err)
	}
	fbHits, err := st.HybridSearch(ctx, "Upstream timeout misconfigured retry storm node-orders-svc", nil, 5)
	if err != nil || len(fbHits) == 0 || fbHits[0].Document.ID != "feedback-INC-402" {
		t.Fatalf("expected feedback-INC-402 indexed in HybridSearch, got %+v err=%v", fbHits, err)
	}
}
