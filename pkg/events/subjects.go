package events

import (
	"strings"
	"time"
	"unicode"

	"github.com/nats-io/nats.go/jetstream"
)

// Canonical NATS JetStream stream names (01-research-and-blockers.md §4.12).
const (
	StreamEvents    = "AIOPS_EVENTS"
	StreamLogs      = "AIOPS_LOGS"
	StreamIncidents = "AIOPS_INCIDENTS"
	StreamRollouts  = "AIOPS_ROLLOUTS"
)

// Canonical JetStream subject filters.
const (
	SubjectEventsFilter    = "aiops.events.>"
	SubjectLogsFilter      = "aiops.logs.>"
	SubjectIncidentsFilter = "aiops.incidents.>"
	SubjectRolloutsFilter  = "aiops.rollouts.>"

	// WorkspaceSyncFilter is the canonical subscription subject for workspace-sync
	// under AIOPS_EVENTS (resolves R-09).
	WorkspaceSyncFilter = "aiops.events.repos.>"

	// Canonical repo lifecycle event subjects matching WorkspaceSyncFilter.
	SubjectRepoCreated = "aiops.events.repos.created"
	SubjectRepoAdded   = "aiops.events.repos.added"
	SubjectRepoRemoved = "aiops.events.repos.removed"
	SubjectRepoUpdated = "aiops.events.repos.updated"
)

// Canonical JetStream stream retention and capacity limits.
const (
	StreamEventsMaxAge      = 72 * time.Hour
	StreamEventsMaxBytes    = int64(512 << 20) // 512 MiB
	StreamLogsMaxAge        = 6 * time.Hour
	StreamLogsMaxBytes      = int64(1 << 30) // 1 GiB
	StreamIncidentsMaxAge   = 168 * time.Hour
	StreamIncidentsMaxBytes = int64(512 << 20) // 512 MiB
	StreamRolloutsMaxAge    = 168 * time.Hour
	StreamRolloutsMaxBytes  = int64(256 << 20) // 256 MiB
)

// Canonical 11 JetStream KV bucket names (01-research-and-blockers.md §4.12, R-08).
const (
	BucketHealth        = "aiops_health"
	BucketRepos         = "aiops_repos"
	BucketDeployments   = "aiops_deployments"
	BucketCanaries      = "aiops_canaries"
	BucketDrift         = "aiops_drift"
	BucketIntercepts    = "aiops_intercepts"
	BucketApprovals     = "aiops_approvals"
	BucketSyncTrains    = "aiops_sync_trains"
	BucketIncidents     = "aiops_incidents"
	BucketWorkspaceSync = "aiops_workspace_sync"
	BucketLeases        = "aiops_leases"
)

// Canonical 7 aiops_health KV key names (01-research-and-blockers.md §4.12, R-08).
const (
	HealthKeyOrchestrator   = "adk-orchestrator"
	HealthKeySyncAgent      = "a2a-sync-agent"
	HealthKeyIncidentEngine = "incident-engine"
	HealthKeyNATSRaft       = "nats_raft"
	HealthKeyStorageStatus  = "storage_status"
	HealthKeyBackupStatus   = "backup_status"
	HealthKeyTLSExpiry      = "tls_expiry"
)

// Dead-Man's Switch and KV TTL timing constants (R-08).
const (
	HeartbeatInterval     = 10 * time.Second
	HealthBucketTTL       = 60 * time.Second
	InterceptsBucketTTL   = 60 * time.Second
	ApprovalsBucketTTL    = 15 * time.Minute
	LeasesBucketTTL       = 120 * time.Second
	DeadManCheckInterval  = 5 * time.Second
	DeadManStaleThreshold = 30 * time.Second
)

// AllStreams returns the 4 canonical JetStream stream names in deterministic order.
func AllStreams() []string {
	return []string{
		StreamEvents,
		StreamLogs,
		StreamIncidents,
		StreamRollouts,
	}
}

// AllKVBuckets returns all 11 canonical JetStream KV bucket names in deterministic order.
func AllKVBuckets() []string {
	return []string{
		BucketHealth,
		BucketRepos,
		BucketDeployments,
		BucketCanaries,
		BucketDrift,
		BucketIntercepts,
		BucketApprovals,
		BucketSyncTrains,
		BucketIncidents,
		BucketWorkspaceSync,
		BucketLeases,
	}
}

// AllHealthKeys returns all 7 canonical aiops_health KV keys in deterministic order.
func AllHealthKeys() []string {
	return []string{
		HealthKeyOrchestrator,
		HealthKeySyncAgent,
		HealthKeyIncidentEngine,
		HealthKeyNATSRaft,
		HealthKeyStorageStatus,
		HealthKeyBackupStatus,
		HealthKeyTLSExpiry,
	}
}

// SanitizeToken normalizes a string into a safe lowercase NATS subject/KV token
// (`[a-z0-9_-]`), replacing `.`, `/`, `*`, `>`, whitespace, and other unsafe
// characters with `-` so repository/environment names never break NATS wildcards.
func SanitizeToken(token string) string {
	if token == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(token))
	for _, r := range token {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + ('a' - 'A'))
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_':
			b.WriteRune(r)
		case r == '.' || r == '/' || r == '*' || r == '>' || unicode.IsSpace(r):
			b.WriteByte('-')
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// RepoEventSubject builds a subject under WorkspaceSyncFilter (`aiops.events.repos.<action>`).
func RepoEventSubject(action string) string {
	return "aiops.events.repos." + SanitizeToken(action)
}

// DeployEventSubject builds `aiops.events.deploy.<env>.<owner>.<repo>`.
func DeployEventSubject(env, owner, repo string) string {
	return "aiops.events.deploy." + SanitizeToken(env) + "." + SanitizeToken(owner) + "." + SanitizeToken(repo)
}

// SyncTrainEventSubject builds `aiops.events.sync.<train_id>`.
func SyncTrainEventSubject(trainID string) string {
	return "aiops.events.sync." + SanitizeToken(trainID)
}

// LogSubject builds `aiops.logs.<env>.<owner>.<repo>`.
func LogSubject(env, owner, repo string) string {
	return "aiops.logs." + SanitizeToken(env) + "." + SanitizeToken(owner) + "." + SanitizeToken(repo)
}

// LogLevelSubject builds `aiops.logs.<env>.<owner>.<repo>.<level>`.
func LogLevelSubject(env, owner, repo, level string) string {
	base := LogSubject(env, owner, repo)
	if lvl := SanitizeToken(level); lvl != "" {
		return base + "." + lvl
	}
	return base
}

// LogFilterSubject builds a wildcard filter `aiops.logs.<env>.<owner>.<repo>.>`
// matching all log levels for a repository in an environment.
func LogFilterSubject(env, owner, repo string) string {
	return LogSubject(env, owner, repo) + ".>"
}

// IncidentSubject builds `aiops.incidents.<env>.<owner>.<repo>.<event>` (or
// omits the trailing event token when event is empty).
func IncidentSubject(env, owner, repo, event string) string {
	base := "aiops.incidents." + SanitizeToken(env) + "." + SanitizeToken(owner) + "." + SanitizeToken(repo)
	if ev := SanitizeToken(event); ev != "" {
		return base + "." + ev
	}
	return base
}

// RolloutSubject builds `aiops.rollouts.<env>.<owner>.<repo>.<step>` (or
// omits the trailing step token when step is empty).
func RolloutSubject(env, owner, repo, step string) string {
	base := "aiops.rollouts." + SanitizeToken(env) + "." + SanitizeToken(owner) + "." + SanitizeToken(repo)
	if st := SanitizeToken(step); st != "" {
		return base + "." + st
	}
	return base
}

// RepoKey builds `<owner>.<repo>` for buckets keyed by repository (e.g., aiops_repos, aiops_workspace_sync).
func RepoKey(owner, repo string) string {
	return SanitizeToken(owner) + "." + SanitizeToken(repo)
}

// EnvRepoKey builds `<env>.<owner>.<repo>` for buckets keyed by environment and repository
// (e.g., aiops_deployments, aiops_canaries, aiops_drift, aiops_intercepts).
func EnvRepoKey(env, owner, repo string) string {
	return SanitizeToken(env) + "." + SanitizeToken(owner) + "." + SanitizeToken(repo)
}

// TargetLeaseKey builds `lease.<env>.<owner>.<repo>` (sanitized) for per-target deploy leases.
func TargetLeaseKey(env, owner, repo string) string {
	return "lease." + SanitizeToken(env) + "." + SanitizeToken(owner) + "." + SanitizeToken(repo)
}

// TrainLeaseKey builds `train.<sync_train_id>` (sanitized) for cross-repo A2A Sync Train leases.
func TrainLeaseKey(trainID string) string {
	return "train." + SanitizeToken(trainID)
}

// DefaultStreamConfigs returns the JetStream StreamConfig definitions for all 4
// canonical AIOps streams with exact retention limits and replica count.
func DefaultStreamConfigs(replicas int) []jetstream.StreamConfig {
	if replicas < 1 {
		replicas = 1
	}
	return []jetstream.StreamConfig{
		{
			Name:      StreamEvents,
			Subjects:  []string{SubjectEventsFilter},
			Retention: jetstream.LimitsPolicy,
			MaxAge:    StreamEventsMaxAge,
			MaxBytes:  StreamEventsMaxBytes,
			Discard:   jetstream.DiscardOld,
			Storage:   jetstream.FileStorage,
			Replicas:  replicas,
		},
		{
			Name:      StreamLogs,
			Subjects:  []string{SubjectLogsFilter},
			Retention: jetstream.LimitsPolicy,
			MaxAge:    StreamLogsMaxAge,
			MaxBytes:  StreamLogsMaxBytes,
			Discard:   jetstream.DiscardOld,
			Storage:   jetstream.FileStorage,
			Replicas:  replicas,
		},
		{
			Name:      StreamIncidents,
			Subjects:  []string{SubjectIncidentsFilter},
			Retention: jetstream.LimitsPolicy,
			MaxAge:    StreamIncidentsMaxAge,
			MaxBytes:  StreamIncidentsMaxBytes,
			Discard:   jetstream.DiscardOld,
			Storage:   jetstream.FileStorage,
			Replicas:  replicas,
		},
		{
			Name:      StreamRollouts,
			Subjects:  []string{SubjectRolloutsFilter},
			Retention: jetstream.LimitsPolicy,
			MaxAge:    StreamRolloutsMaxAge,
			MaxBytes:  StreamRolloutsMaxBytes,
			Discard:   jetstream.DiscardOld,
			Storage:   jetstream.FileStorage,
			Replicas:  replicas,
		},
	}
}

// DefaultKVConfigs returns the JetStream KeyValueConfig definitions for all 11
// canonical AIOps KV buckets with exact TTLs and history limits per 01 §4.12 and R-08.
func DefaultKVConfigs(replicas int) []jetstream.KeyValueConfig {
	if replicas < 1 {
		replicas = 1
	}
	return []jetstream.KeyValueConfig{
		{
			Bucket:   BucketHealth,
			TTL:      HealthBucketTTL,
			History:  5,
			Storage:  jetstream.FileStorage,
			Replicas: replicas,
		},
		{
			Bucket:   BucketRepos,
			History:  5,
			Storage:  jetstream.FileStorage,
			Replicas: replicas,
		},
		{
			Bucket:   BucketDeployments,
			History:  10,
			Storage:  jetstream.FileStorage,
			Replicas: replicas,
		},
		{
			Bucket:   BucketCanaries,
			History:  10,
			Storage:  jetstream.FileStorage,
			Replicas: replicas,
		},
		{
			Bucket:   BucketDrift,
			History:  5,
			Storage:  jetstream.FileStorage,
			Replicas: replicas,
		},
		{
			Bucket:   BucketIntercepts,
			TTL:      InterceptsBucketTTL,
			History:  5,
			Storage:  jetstream.FileStorage,
			Replicas: replicas,
		},
		{
			Bucket:   BucketApprovals,
			TTL:      ApprovalsBucketTTL,
			History:  5,
			Storage:  jetstream.FileStorage,
			Replicas: replicas,
		},
		{
			Bucket:   BucketSyncTrains,
			History:  10,
			Storage:  jetstream.FileStorage,
			Replicas: replicas,
		},
		{
			Bucket:   BucketIncidents,
			History:  10,
			Storage:  jetstream.FileStorage,
			Replicas: replicas,
		},
		{
			Bucket:   BucketWorkspaceSync,
			History:  3,
			Storage:  jetstream.FileStorage,
			Replicas: replicas,
		},
		{
			Bucket:   BucketLeases,
			TTL:      LeasesBucketTTL,
			History:  5,
			Storage:  jetstream.FileStorage,
			Replicas: replicas,
		},
	}
}

// StreamForSubject resolves the canonical JetStream stream name for a subject.
func StreamForSubject(subject string) (string, bool) {
	switch {
	case MatchSubject(SubjectEventsFilter, subject):
		return StreamEvents, true
	case MatchSubject(SubjectLogsFilter, subject):
		return StreamLogs, true
	case MatchSubject(SubjectIncidentsFilter, subject):
		return StreamIncidents, true
	case MatchSubject(SubjectRolloutsFilter, subject):
		return StreamRollouts, true
	default:
		return "", false
	}
}

// MatchSubject evaluates NATS subject wildcard matching (`*` matches one token;
// trailing `>` matches one or more tokens).
func MatchSubject(pattern, subject string) bool {
	if pattern == "" || subject == "" {
		return false
	}
	if pattern == ">" {
		return true
	}
	pTokens := strings.Split(pattern, ".")
	sTokens := strings.Split(subject, ".")

	for i, pt := range pTokens {
		if pt == ">" {
			return i == len(pTokens)-1 && len(sTokens) > i
		}
		if i >= len(sTokens) {
			return false
		}
		if pt != "*" && pt != sTokens[i] {
			return false
		}
	}
	return len(pTokens) == len(sTokens)
}
