package events

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

func TestSanitizeToken(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"already_clean", "go-gateway_svc-01", "go-gateway_svc-01"},
		{"uppercase", "AdminProd", "adminprod"},
		{"dots_and_slashes", "my.org/repo.name", "my-org-repo-name"},
		{"nats_wildcards", "foo*bar>baz", "foo-bar-baz"},
		{"whitespace", "hello world\tfoo\nbar", "hello-world-foo-bar"},
		{"mixed_specials", "Org.A/Svc * > v1@prod:8080", "org-a-svc-----v1-prod-8080"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeToken(tc.in)
			if got != tc.want {
				t.Fatalf("SanitizeToken(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestCanonicalStreamsAndConfigs(t *testing.T) {
	streams := AllStreams()
	wantStreams := []string{StreamEvents, StreamLogs, StreamIncidents, StreamRollouts}
	if len(streams) != 4 {
		t.Fatalf("expected 4 streams, got %d", len(streams))
	}
	for i, w := range wantStreams {
		if streams[i] != w {
			t.Fatalf("stream[%d] = %q, want %q", i, streams[i], w)
		}
	}

	cfgs := DefaultStreamConfigs(0) // clamps to 1
	if len(cfgs) != 4 {
		t.Fatalf("expected 4 stream configs, got %d", len(cfgs))
	}
	byName := make(map[string]jetstream.StreamConfig, len(cfgs))
	for _, sc := range cfgs {
		if sc.Replicas != 1 {
			t.Fatalf("stream %s replicas = %d, want 1", sc.Name, sc.Replicas)
		}
		if sc.Retention != jetstream.LimitsPolicy {
			t.Fatalf("stream %s retention = %v, want LimitsPolicy", sc.Name, sc.Retention)
		}
		byName[sc.Name] = sc
	}

	// Verify exact AIOPS_LOGS 6h / 1GB limits.
	logsCfg := byName[StreamLogs]
	if logsCfg.MaxAge != 6*time.Hour {
		t.Fatalf("AIOPS_LOGS MaxAge = %v, want 6h", logsCfg.MaxAge)
	}
	if logsCfg.MaxBytes != 1<<30 {
		t.Fatalf("AIOPS_LOGS MaxBytes = %d, want %d (1 GiB)", logsCfg.MaxBytes, 1<<30)
	}
	if len(logsCfg.Subjects) != 1 || logsCfg.Subjects[0] != "aiops.logs.>" {
		t.Fatalf("AIOPS_LOGS Subjects = %v, want [aiops.logs.>]", logsCfg.Subjects)
	}

	// Verify HA replicas=3 propagation.
	for _, sc := range DefaultStreamConfigs(3) {
		if sc.Replicas != 3 {
			t.Fatalf("stream %s HA replicas = %d, want 3", sc.Name, sc.Replicas)
		}
	}
}

func TestCanonical11KVBucketsAnd7HealthKeys(t *testing.T) {
	wantBuckets := []string{
		"aiops_health",
		"aiops_repos",
		"aiops_deployments",
		"aiops_canaries",
		"aiops_drift",
		"aiops_intercepts",
		"aiops_approvals",
		"aiops_sync_trains",
		"aiops_incidents",
		"aiops_workspace_sync",
		"aiops_leases",
	}
	gotBuckets := AllKVBuckets()
	if len(gotBuckets) != 11 {
		t.Fatalf("expected 11 KV buckets, got %d", len(gotBuckets))
	}
	for i, w := range wantBuckets {
		if gotBuckets[i] != w {
			t.Fatalf("bucket[%d] = %q, want %q", i, gotBuckets[i], w)
		}
	}

	kvCfgs := DefaultKVConfigs(3)
	if len(kvCfgs) != 11 {
		t.Fatalf("expected 11 KV configs, got %d", len(kvCfgs))
	}
	kvMap := make(map[string]jetstream.KeyValueConfig, 11)
	for _, cfg := range kvCfgs {
		if cfg.Replicas != 3 {
			t.Fatalf("bucket %s replicas = %d, want 3", cfg.Bucket, cfg.Replicas)
		}
		kvMap[cfg.Bucket] = cfg
	}

	if kvMap[BucketHealth].TTL != 60*time.Second {
		t.Fatalf("aiops_health TTL = %v, want 60s (R-08)", kvMap[BucketHealth].TTL)
	}
	if kvMap[BucketIntercepts].TTL != 60*time.Second {
		t.Fatalf("aiops_intercepts TTL = %v, want 60s", kvMap[BucketIntercepts].TTL)
	}
	if kvMap[BucketApprovals].TTL != 15*time.Minute {
		t.Fatalf("aiops_approvals TTL = %v, want 15m", kvMap[BucketApprovals].TTL)
	}
	if kvMap[BucketLeases].TTL != 120*time.Second {
		t.Fatalf("aiops_leases TTL = %v, want 120s", kvMap[BucketLeases].TTL)
	}

	wantHealthKeys := []string{
		"adk-orchestrator",
		"a2a-sync-agent",
		"incident-engine",
		"nats_raft",
		"storage_status",
		"backup_status",
		"tls_expiry",
	}
	gotHealthKeys := AllHealthKeys()
	if len(gotHealthKeys) != 7 {
		t.Fatalf("expected 7 health keys, got %d", len(gotHealthKeys))
	}
	for i, w := range wantHealthKeys {
		if gotHealthKeys[i] != w {
			t.Fatalf("healthKey[%d] = %q, want %q", i, gotHealthKeys[i], w)
		}
	}
}

func TestSubjectAndLeaseKeyBuilders(t *testing.T) {
	if WorkspaceSyncFilter != "aiops.events.repos.>" {
		t.Fatalf("WorkspaceSyncFilter = %q, want aiops.events.repos.>", WorkspaceSyncFilter)
	}
	if got := RepoEventSubject("created"); got != "aiops.events.repos.created" {
		t.Fatalf("RepoEventSubject = %q", got)
	}
	if !MatchSubject(WorkspaceSyncFilter, RepoEventSubject("created")) {
		t.Fatalf("RepoEventSubject(created) must match WorkspaceSyncFilter")
	}
	if got := DeployEventSubject("prod", "Admin.Org", "go/gateway*svc"); got != "aiops.events.deploy.prod.admin-org.go-gateway-svc" {
		t.Fatalf("DeployEventSubject = %q", got)
	}
	if got := SyncTrainEventSubject("train.42"); got != "aiops.events.sync.train-42" {
		t.Fatalf("SyncTrainEventSubject = %q", got)
	}
	if got := LogSubject("dev", "admin", "node.orders/svc"); got != "aiops.logs.dev.admin.node-orders-svc" {
		t.Fatalf("LogSubject = %q", got)
	}
	if got := LogLevelSubject("dev", "admin", "node-orders-svc", "ERROR"); got != "aiops.logs.dev.admin.node-orders-svc.error" {
		t.Fatalf("LogLevelSubject = %q", got)
	}
	if got := LogFilterSubject("dev", "admin", "node-orders-svc"); got != "aiops.logs.dev.admin.node-orders-svc.>" {
		t.Fatalf("LogFilterSubject = %q", got)
	}
	if got := IncidentSubject("stage", "admin", "python-ml-risk-svc", "opened"); got != "aiops.incidents.stage.admin.python-ml-risk-svc.opened" {
		t.Fatalf("IncidentSubject = %q", got)
	}
	if got := RolloutSubject("prod", "admin", "java-inventory-svc", "canary_50"); got != "aiops.rollouts.prod.admin.java-inventory-svc.canary_50" {
		t.Fatalf("RolloutSubject = %q", got)
	}
	if got := TargetLeaseKey("prod", "Admin.Team", "go/gateway>svc"); got != "lease.prod.admin-team.go-gateway-svc" {
		t.Fatalf("TargetLeaseKey = %q", got)
	}
	if got := TrainLeaseKey("sync.train/001"); got != "train.sync-train-001" {
		t.Fatalf("TrainLeaseKey = %q", got)
	}
	if got := RepoKey("Admin", "my.svc"); got != "admin.my-svc" {
		t.Fatalf("RepoKey = %q", got)
	}
	if got := EnvRepoKey("dev", "Admin", "my.svc"); got != "dev.admin.my-svc" {
		t.Fatalf("EnvRepoKey = %q", got)
	}

	stream, ok := StreamForSubject(SubjectRepoCreated)
	if !ok || stream != StreamEvents {
		t.Fatalf("StreamForSubject(%s) = (%q, %v), want (AIOPS_EVENTS, true)", SubjectRepoCreated, stream, ok)
	}
	if _, ok := StreamForSubject("unrelated.subject"); ok {
		t.Fatalf("expected unrelated.subject not to match any stream")
	}
}

func TestMatchSubject(t *testing.T) {
	cases := []struct {
		pattern string
		subject string
		want    bool
	}{
		{">", "a.b.c", true},
		{"aiops.events.repos.>", "aiops.events.repos.created", true},
		{"aiops.events.repos.>", "aiops.events.repos.admin.svc", true},
		{"aiops.events.repos.>", "aiops.events.repos", false},
		{"aiops.logs.*.admin.*", "aiops.logs.dev.admin.svc", true},
		{"aiops.logs.*.admin.*", "aiops.logs.dev.admin.svc.error", false},
		{"exact.match", "exact.match", true},
		{"exact.match", "exact.other", false},
		{"", "a.b", false},
		{"a.b", "", false},
	}
	for _, tc := range cases {
		if got := MatchSubject(tc.pattern, tc.subject); got != tc.want {
			t.Errorf("MatchSubject(%q, %q) = %v, want %v", tc.pattern, tc.subject, got, tc.want)
		}
	}
}
