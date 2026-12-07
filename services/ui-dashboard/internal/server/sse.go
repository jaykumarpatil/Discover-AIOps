package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	"github.com/discover-aiops/aiops/services/ui-dashboard/internal/deadman"
)

type sseEvent struct {
	ID   string
	Name string
	Data []byte
}

type sseFilter struct {
	Buckets []string
	Env     string
	Owner   string
	Repo    string
	Scope   string
	LastSeq uint64
}

func parseSSEFilter(r *http.Request) sseFilter {
	q := r.URL.Query()
	f := sseFilter{
		Env:   strings.ToLower(strings.TrimSpace(q.Get("env"))),
		Owner: strings.ToLower(strings.TrimSpace(q.Get("owner"))),
		Repo:  strings.ToLower(strings.TrimSpace(q.Get("repo"))),
		Scope: strings.ToLower(strings.TrimSpace(q.Get("scope"))),
	}

	// Support ?repo=owner/repo shorthand in addition to separate ?owner=&repo=.
	if f.Owner == "" && strings.Contains(f.Repo, "/") {
		parts := strings.SplitN(f.Repo, "/", 2)
		f.Owner = parts[0]
		f.Repo = parts[1]
	}

	if rawSeq := strings.TrimSpace(r.Header.Get("Last-Event-ID")); rawSeq != "" {
		if parsed, err := strconv.ParseUint(rawSeq, 10, 64); err == nil {
			f.LastSeq = parsed
		}
	}
	if f.LastSeq == 0 {
		if rawSeq := strings.TrimSpace(q.Get("last_seq")); rawSeq != "" {
			if parsed, err := strconv.ParseUint(rawSeq, 10, 64); err == nil {
				f.LastSeq = parsed
			}
		}
	}

	allowed := make(map[string]struct{}, len(events.AllKVBuckets()))
	for _, b := range events.AllKVBuckets() {
		allowed[b] = struct{}{}
	}

	if rawBuckets := strings.TrimSpace(q.Get("buckets")); rawBuckets != "" {
		seen := make(map[string]struct{})
		for _, tok := range strings.Split(rawBuckets, ",") {
			name := strings.TrimSpace(tok)
			if _, ok := allowed[name]; ok {
				if _, dup := seen[name]; !dup {
					seen[name] = struct{}{}
					f.Buckets = append(f.Buckets, name)
				}
			}
		}
	}
	if len(f.Buckets) == 0 {
		f.Buckets = events.AllKVBuckets()
	}

	return f
}

func (s *Server) handleSSEStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "GET is required for SSE stream.", nil, false)
		return
	}
	if s.bus == nil {
		writeError(w, r, http.StatusServiceUnavailable, "NATS_UNAVAILABLE", "Event bus is not initialized.", nil, true)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, r, http.StatusInternalServerError, "STREAMING_UNSUPPORTED", "Response writer does not support streaming.", nil, false)
		return
	}

	filter := parseSSEFilter(r)

	SetSecurityHeaders(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	s.sseClientsGauge.Inc()
	defer s.sseClientsGauge.Dec()

	// Check for sequence gap against current KV head or configured retained floor.
	if filter.LastSeq > 0 {
		if snap, err := s.bus.SnapshotAll(r.Context()); err == nil && snap != nil {
			gapDetected := false
			reason := ""
			if s.sseMinSeq > 0 && filter.LastSeq < s.sseMinSeq {
				gapDetected = true
				reason = "sequence_behind_retained_window"
			} else if snap.HeadSeq > 0 && filter.LastSeq > snap.HeadSeq {
				gapDetected = true
				reason = "sequence_ahead_of_head"
			} else if s.sseMaxGap > 0 && snap.HeadSeq > filter.LastSeq && snap.HeadSeq-filter.LastSeq > s.sseMaxGap {
				gapDetected = true
				reason = "sequence_gap_exceeded"
			}
			if gapDetected {
				payload, _ := json.Marshal(map[string]any{
					"reason":   reason,
					"last_seq": filter.LastSeq,
					"head_seq": snap.HeadSeq,
				})
				writeSSEFrame(w, flusher, sseEvent{
					Name: "resync_required",
					Data: payload,
				})
			}
		}
	}

	watchCtx, cancelWatch := context.WithCancel(r.Context())
	defer cancelWatch()

	bufSize := s.cfg.SSEBufferSize
	if bufSize <= 0 {
		bufSize = 128
	}
	outCh := make(chan sseEvent, bufSize)
	resyncCh := make(chan struct{}, 1)
	var resyncFlag atomic.Bool
	var seqCounter atomic.Uint64

	enqueue := func(ev sseEvent) {
		select {
		case outCh <- ev:
		default:
			if resyncFlag.CompareAndSwap(false, true) {
				select {
				case resyncCh <- struct{}{}:
				default:
				}
			}
		}
	}

	var wg sync.WaitGroup
	var watchers []events.KVWatcher
	var subs []events.Subscription

	// Watch selected KV buckets.
	for _, bucket := range filter.Buckets {
		watcher, err := s.bus.Watch(watchCtx, bucket, ">")
		if err != nil {
			continue
		}
		watchers = append(watchers, watcher)
		bName := bucket
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-watchCtx.Done():
					return
				case entry, open := <-watcher.Updates():
					if !open {
						return
					}
					if entry == nil {
						continue
					}
					if !matchesSSEFilter(bName, entry, filter) {
						continue
					}
					evName, data := buildKVEvent(bName, entry)
					id := entry.Revision
					if id == 0 {
						id = seqCounter.Add(1)
					}
					enqueue(sseEvent{
						ID:   strconv.FormatUint(id, 10),
						Name: evName,
						Data: data,
					})
				}
			}
		}()
	}

	// Stream live logs when scope=logs and env+owner+repo are provided.
	if filter.Scope == "logs" && filter.Owner != "" && filter.Repo != "" {
		logEnv := filter.Env
		if logEnv == "" {
			logEnv = "dev"
		}
		subject := events.LogFilterSubject(logEnv, filter.Owner, filter.Repo)
		sub, err := s.bus.Consume(watchCtx, events.ConsumerOptions{
			Stream:        events.StreamLogs,
			FilterSubject: subject,
		}, func(_ context.Context, msg events.ConsumerMessage) error {
			line := parseLogLine(events.Message{
				Subject:   msg.Subject(),
				Data:      msg.Data(),
				Headers:   msg.Headers(),
				Sequence:  msg.Sequence(),
				Timestamp: msg.Timestamp(),
			})
			raw, _ := json.Marshal(line)
			enqueue(sseEvent{
				ID:   strconv.FormatUint(msg.Sequence(), 10),
				Name: "log.line",
				Data: raw,
			})
			return nil
		})
		if err == nil && sub != nil {
			subs = append(subs, sub)
		}
	}

	// Subscribe to independent Dead-Man's Switch updates.
	var dmCh <-chan deadman.Status
	var unsubDM func()
	if s.poller != nil {
		cur := s.poller.Status()
		if cur.DeadManAlert {
			emitDeadManEvents(w, flusher, cur)
		}
		dmCh, unsubDM = s.poller.Subscribe()
	}

	defer func() {
		cancelWatch()
		if unsubDM != nil {
			unsubDM()
		}
		for _, wtr := range watchers {
			_ = wtr.Stop()
		}
		for _, sub := range subs {
			_ = sub.Stop()
		}
		wg.Wait()
	}()

	keepaliveDur := s.cfg.SSEKeepaliveInterval
	if keepaliveDur <= 0 {
		keepaliveDur = 15 * time.Second
	}
	keepalive := time.NewTicker(keepaliveDur)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-resyncCh:
			if resyncFlag.Swap(false) {
				payload, _ := json.Marshal(map[string]any{
					"reason": "buffer_overflow",
				})
				writeSSEFrame(w, flusher, sseEvent{
					Name: "resync_required",
					Data: payload,
				})
			}
		case st, open := <-dmCh:
			if !open {
				dmCh = nil
				continue
			}
			emitDeadManEvents(w, flusher, st)
		case ev := <-outCh:
			writeSSEFrame(w, flusher, ev)
		case <-keepalive.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}

func emitDeadManEvents(w http.ResponseWriter, flusher http.Flusher, st deadman.Status) {
	payload, _ := json.Marshal(st)
	writeSSEFrame(w, flusher, sseEvent{
		Name: "dead_man_status",
		Data: payload,
	})
	writeSSEFrame(w, flusher, sseEvent{
		Name: "deadman_state",
		Data: payload,
	})
}

func writeSSEFrame(w http.ResponseWriter, flusher http.Flusher, ev sseEvent) {
	if ev.ID != "" {
		_, _ = fmt.Fprintf(w, "id: %s\n", ev.ID)
	}
	if ev.Name != "" {
		_, _ = fmt.Fprintf(w, "event: %s\n", ev.Name)
	}
	_, _ = fmt.Fprintf(w, "data: %s\n\n", string(ev.Data))
	flusher.Flush()
}

func buildKVEvent(bucket string, entry *events.KVEntry) (string, []byte) {
	evName := bucketEventName(bucket, entry.Operation)

	obj := make(map[string]any)
	if len(entry.Value) > 0 {
		_ = json.Unmarshal(entry.Value, &obj)
	}
	if _, ok := obj["key"]; !ok {
		obj["key"] = entry.Key
	}
	obj["bucket"] = bucket
	obj["revision"] = entry.Revision
	obj["operation"] = string(entry.Operation)

	if bucket == events.BucketIntercepts && (entry.Operation == events.KVDelete || entry.Operation == events.KVPurge) {
		obj["active"] = false
	}
	if bucket == events.BucketApprovals {
		if _, ok := obj["approval_id"]; !ok {
			obj["approval_id"] = entry.Key
		}
	}
	if bucket == events.BucketSyncTrains {
		if _, ok := obj["train_id"]; !ok {
			obj["train_id"] = entry.Key
		}
	}
	if bucket == events.BucketIncidents {
		if _, ok := obj["id"]; !ok {
			obj["id"] = entry.Key
		}
	}

	raw, _ := json.Marshal(obj)
	return evName, raw
}

func bucketEventName(bucket string, op events.KVOperation) string {
	switch bucket {
	case events.BucketHealth:
		return "health.updated"
	case events.BucketRepos:
		return "repo.state_changed"
	case events.BucketDeployments:
		return "deployment.updated"
	case events.BucketCanaries:
		return "canary.progressed"
	case events.BucketDrift:
		return "drift.detected"
	case events.BucketIntercepts:
		return "intercept.changed"
	case events.BucketApprovals:
		if op == events.KVDelete || op == events.KVPurge {
			return "approval.resolved"
		}
		return "approval.created"
	case events.BucketSyncTrains:
		return "sync_train.updated"
	case events.BucketIncidents:
		return "incident.updated"
	case events.BucketWorkspaceSync:
		return "workspace_sync.updated"
	case events.BucketLeases:
		return "lease.updated"
	default:
		return "kv.updated"
	}
}

func matchesSSEFilter(bucket string, entry *events.KVEntry, f sseFilter) bool {
	if f.Env == "" && f.Owner == "" && f.Repo == "" {
		return true
	}
	// Health status updates are global unless explicitly excluded via ?buckets=.
	if bucket == events.BucketHealth {
		return true
	}

	keyLower := strings.ToLower(entry.Key)
	var payload map[string]any
	if len(entry.Value) > 0 {
		_ = json.Unmarshal(entry.Value, &payload)
	}

	if f.Env != "" {
		pEnv := strings.ToLower(stringField(payload, "env"))
		keyMatchesEnv := strings.HasPrefix(keyLower, f.Env+".") || strings.HasPrefix(keyLower, "lease."+f.Env+".")
		if pEnv != "" {
			if pEnv != f.Env {
				return false
			}
		} else if !keyMatchesEnv {
			// For buckets keyed by env.<owner>.<repo>, require matching env.
			if bucket == events.BucketDeployments || bucket == events.BucketCanaries || bucket == events.BucketDrift || bucket == events.BucketIntercepts || bucket == events.BucketLeases {
				return false
			}
		}
	}

	if f.Owner != "" {
		pOwner := strings.ToLower(stringField(payload, "owner"))
		if pOwner != "" {
			if pOwner != f.Owner {
				return false
			}
		} else if !containsToken(keyLower, f.Owner) {
			return false
		}
	}

	if f.Repo != "" {
		pRepo := strings.ToLower(stringField(payload, "repo"))
		if pRepo != "" {
			if pRepo != f.Repo {
				return false
			}
		} else if !containsToken(keyLower, f.Repo) {
			return false
		}
	}

	return true
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func containsToken(dotKey, want string) bool {
	want = events.SanitizeToken(want)
	for _, part := range strings.Split(dotKey, ".") {
		if part == want {
			return true
		}
	}
	return false
}
