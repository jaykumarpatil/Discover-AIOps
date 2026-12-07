package server

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
)

const maxLogTailLimit = 2000

// LogLine matches the canonical per-repo log console JSON shape (02 §6.2).
type LogLine struct {
	Seq         uint64 `json:"seq"`
	TS          string `json:"ts"`
	Level       string `json:"level"`
	Pod         string `json:"pod,omitempty"`
	Container   string `json:"container,omitempty"`
	TraceID     string `json:"trace_id,omitempty"`
	Message     string `json:"message"`
	DLPRedacted bool   `json:"dlp_redacted"`
}

// LogTailResponse is returned by GET /api/v1/repos/{owner}/{repo}/logs/tail.
type LogTailResponse struct {
	Lines    []LogLine `json:"lines"`
	LastSeq  uint64    `json:"last_seq"`
	Previous bool      `json:"previous"`
	Env      string    `json:"env"`
	Owner    string    `json:"owner"`
	Repo     string    `json:"repo"`
}

// handleLogsTail implements the Zero-RBAC R-10 split:
//   - previous == "true": reverse-proxies to adk-orchestrator (which reads terminated pod logs
//     via ClusterReader + Boundary #1 DLP), keeping ui-dashboard strictly zero-K8s-RBAC.
//   - previous != "true": hydrates directly from JetStream AIOPS_LOGS via events.Bus.TailLogs.
func (s *Server) handleLogsTail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "GET is required for logs tail.", nil, false)
		return
	}

	q := r.URL.Query()
	if strings.EqualFold(strings.TrimSpace(q.Get("previous")), "true") {
		s.proxyToOrchestrator(w, r)
		return
	}

	if s.bus == nil {
		writeError(w, r, http.StatusServiceUnavailable, "NATS_UNAVAILABLE", "Event bus is not initialized.", nil, true)
		return
	}

	owner := strings.TrimSpace(r.PathValue("owner"))
	repo := strings.TrimSpace(r.PathValue("repo"))
	if owner == "" || repo == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID_REPO_PATH", "Owner and repo path parameters are required.", nil, false)
		return
	}

	env := strings.TrimSpace(q.Get("env"))
	if env == "" {
		env = "dev"
	}

	limit := events.DefaultLogTailLimit
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		if parsed, err := strconv.Atoi(rawLimit); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	if limit > maxLogTailLimit {
		limit = maxLogTailLimit
	}

	podFilter := strings.TrimSpace(q.Get("pod"))
	if strings.EqualFold(podFilter, "all") {
		podFilter = ""
	}
	containerFilter := strings.TrimSpace(q.Get("container"))
	levelFilter := strings.ToUpper(strings.TrimSpace(q.Get("level")))
	if levelFilter == "ALL" {
		levelFilter = ""
	}

	var regexFilter *regexp.Regexp
	if rawRe := strings.TrimSpace(q.Get("regex")); rawRe != "" {
		compiled, err := regexp.Compile("(?i)" + rawRe)
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "INVALID_REGEX", "Invalid log regex filter.", map[string]any{"regex": rawRe}, false)
			return
		}
		regexFilter = compiled
	}

	// Fetch a wider slice when post-filtering by pod/level/regex so we still return up to limit lines.
	fetchLimit := limit
	if podFilter != "" || containerFilter != "" || levelFilter != "" || regexFilter != nil {
		fetchLimit = limit * 4
		if fetchLimit > maxLogTailLimit {
			fetchLimit = maxLogTailLimit
		}
	}

	subject := events.LogFilterSubject(env, owner, repo)
	msgs, err := s.bus.TailLogs(r.Context(), subject, fetchLimit)
	if err != nil {
		writeError(w, r, http.StatusServiceUnavailable, "LOGS_TAIL_FAILED", "Failed to tail logs from JetStream AIOPS_LOGS.", map[string]any{"cause": err.Error()}, true)
		return
	}

	lines := make([]LogLine, 0, len(msgs))
	var lastSeq uint64
	for _, msg := range msgs {
		if msg.Sequence > lastSeq {
			lastSeq = msg.Sequence
		}
		line := parseLogLine(msg)
		if podFilter != "" && line.Pod != podFilter {
			continue
		}
		if containerFilter != "" && line.Container != "" && line.Container != containerFilter {
			continue
		}
		if levelFilter != "" && strings.ToUpper(line.Level) != levelFilter {
			continue
		}
		if regexFilter != nil && !regexFilter.MatchString(line.Message+" "+line.TraceID) {
			continue
		}
		lines = append(lines, line)
	}

	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}

	SetSecurityHeaders(w)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, LogTailResponse{
		Lines:    lines,
		LastSeq:  lastSeq,
		Previous: false,
		Env:      env,
		Owner:    owner,
		Repo:     repo,
	})
}

func parseLogLine(msg events.Message) LogLine {
	line := LogLine{
		Seq:   msg.Sequence,
		TS:    msg.Timestamp.UTC().Format(time.RFC3339Nano),
		Level: inferLevelFromSubject(msg.Subject),
	}
	if len(msg.Data) > 0 {
		var decoded struct {
			Seq         uint64 `json:"seq"`
			TS          string `json:"ts"`
			Timestamp   string `json:"timestamp"`
			Level       string `json:"level"`
			Pod         string `json:"pod"`
			Container   string `json:"container"`
			TraceID     string `json:"trace_id"`
			Message     string `json:"message"`
			Msg         string `json:"msg"`
			DLPRedacted bool   `json:"dlp_redacted"`
		}
		if err := json.Unmarshal(msg.Data, &decoded); err == nil && (decoded.Message != "" || decoded.Msg != "" || decoded.Level != "" || decoded.Pod != "") {
			if decoded.Seq > 0 {
				line.Seq = decoded.Seq
			}
			if decoded.TS != "" {
				line.TS = decoded.TS
			} else if decoded.Timestamp != "" {
				line.TS = decoded.Timestamp
			}
			if decoded.Level != "" {
				line.Level = strings.ToUpper(decoded.Level)
			}
			line.Pod = decoded.Pod
			line.Container = decoded.Container
			line.TraceID = decoded.TraceID
			if decoded.Message != "" {
				line.Message = decoded.Message
			} else {
				line.Message = decoded.Msg
			}
			line.DLPRedacted = decoded.DLPRedacted || strings.Contains(line.Message, "[REDACTED:")
		} else {
			line.Message = string(msg.Data)
			line.DLPRedacted = strings.Contains(line.Message, "[REDACTED:")
		}
	}
	if line.Level == "" {
		line.Level = "INFO"
	}
	return line
}

func inferLevelFromSubject(subject string) string {
	parts := strings.Split(subject, ".")
	// aiops.logs.<env>.<owner>.<repo>.<level>
	if len(parts) >= 6 {
		return strings.ToUpper(parts[5])
	}
	return "INFO"
}
