package server

import (
	"encoding/json"
	"net/http"
	"sort"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	"github.com/discover-aiops/aiops/services/ui-dashboard/internal/deadman"
)

// SnapshotResponse combines all 11 JetStream KV buckets with the independent Dead-Man's Switch
// status. It preserves both the canonical frontend store fields (02 §6.2) and the complete
// per-bucket map across all 11 buckets so all consumers stay hydrated even while
// adk-orchestrator is unreachable.
type SnapshotResponse struct {
	HeadSeq                uint64                    `json:"head_seq"`
	TakenAt                time.Time                 `json:"taken_at"`
	OrchestratorAgeSeconds int64                     `json:"orchestrator_age_seconds"`
	DeadManAlert           bool                      `json:"dead_man_alert"`
	DeadMan                deadman.Status            `json:"deadman"`
	Health                 map[string]any            `json:"health"`
	Repos                  []any                     `json:"repos"`
	Deployments            map[string]any            `json:"deployments"`
	Canaries               map[string]any            `json:"canaries"`
	Drift                  map[string]any            `json:"drift"`
	Intercepts             map[string]any            `json:"intercepts"`
	Approvals              []any                     `json:"approvals"`
	SyncTrains             []any                     `json:"sync_trains"`
	OpenIncidents          []any                     `json:"open_incidents"`
	WorkspaceSync          map[string]any            `json:"workspace_sync"`
	Leases                 map[string]any            `json:"leases"`
	Buckets                map[string]map[string]any `json:"buckets"`
}

func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "GET is required for state snapshot.", nil, false)
		return
	}
	if s.bus == nil {
		writeError(w, r, http.StatusServiceUnavailable, "NATS_UNAVAILABLE", "Event bus is not initialized.", nil, true)
		return
	}

	snap, err := s.bus.SnapshotAll(r.Context())
	if err != nil {
		writeError(w, r, http.StatusServiceUnavailable, "KV_SNAPSHOT_FAILED", "Failed to hydrate state snapshot from JetStream KV.", map[string]any{"cause": err.Error()}, true)
		return
	}

	// Evaluate Dead-Man's Switch freshness directly against the snapshot's aiops_health entry
	// so responses are immediately consistent even between background 5s ticks.
	var dm deadman.Status
	if s.poller != nil {
		var orchEntry *events.KVEntry
		if healthBucket, ok := snap.Buckets[events.BucketHealth]; ok {
			orchEntry = healthBucket[events.HealthKeyOrchestrator]
		}
		if orchEntry == nil {
			dm = s.poller.EvaluateEntry(nil, events.ErrKeyNotFound)
		} else {
			dm = s.poller.EvaluateEntry(orchEntry, nil)
		}
	}

	bucketsDecoded := make(map[string]map[string]any, len(events.AllKVBuckets()))
	for _, bucketName := range events.AllKVBuckets() {
		decoded := make(map[string]any)
		if entries, ok := snap.Buckets[bucketName]; ok {
			for k, entry := range entries {
				decoded[k] = decodeKVValue(k, entry)
			}
		}
		bucketsDecoded[bucketName] = decoded
	}

	resp := SnapshotResponse{
		HeadSeq:                snap.HeadSeq,
		TakenAt:                snap.TakenAt,
		OrchestratorAgeSeconds: dm.OrchestratorAgeSeconds,
		DeadManAlert:           dm.DeadManAlert,
		DeadMan:                dm,
		Health:                 bucketsDecoded[events.BucketHealth],
		Repos:                  mapValuesSorted(bucketsDecoded[events.BucketRepos]),
		Deployments:            bucketsDecoded[events.BucketDeployments],
		Canaries:               bucketsDecoded[events.BucketCanaries],
		Drift:                  bucketsDecoded[events.BucketDrift],
		Intercepts:             bucketsDecoded[events.BucketIntercepts],
		Approvals:              mapValuesSorted(bucketsDecoded[events.BucketApprovals]),
		SyncTrains:             mapValuesSorted(bucketsDecoded[events.BucketSyncTrains]),
		OpenIncidents:          mapValuesSorted(bucketsDecoded[events.BucketIncidents]),
		WorkspaceSync:          bucketsDecoded[events.BucketWorkspaceSync],
		Leases:                 bucketsDecoded[events.BucketLeases],
		Buckets:                bucketsDecoded,
	}

	SetSecurityHeaders(w)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

func decodeKVValue(key string, entry *events.KVEntry) any {
	if entry == nil {
		return nil
	}
	if len(entry.Value) > 0 {
		var obj map[string]any
		if err := json.Unmarshal(entry.Value, &obj); err == nil && obj != nil {
			if _, exists := obj["key"]; !exists {
				obj["key"] = key
			}
			return obj
		}
		var generic any
		if err := json.Unmarshal(entry.Value, &generic); err == nil {
			return generic
		}
	}
	return map[string]any{
		"key":      key,
		"raw":      string(entry.Value),
		"revision": entry.Revision,
		"created":  entry.Created.UTC().Format(time.RFC3339),
	}
}

func mapValuesSorted(m map[string]any) []any {
	if len(m) == 0 {
		return []any{}
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]any, 0, len(keys))
	for _, k := range keys {
		out = append(out, m[k])
	}
	return out
}
