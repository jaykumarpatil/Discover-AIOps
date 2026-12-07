package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/reports"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/store"
)

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id"`
	Result  any       `json:"result,omitempty"`
	Error   *mcpError `json:"error,omitempty"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	ReadOnly    bool           `json:"readOnly"`
	InputSchema map[string]any `json:"inputSchema"`
}

// readOnlyMCPTools returns the strictly read-only SRE tool inventory exposed on POST /mcp.
// ZERO mutating tools are ever registered on /mcp (01 §4.12 B).
func readOnlyMCPTools() []mcpToolDef {
	return []mcpToolDef{
		{
			Name:        "list_repos",
			Description: "List all AIOps-managed repositories and their lifecycle state (read-only).",
			ReadOnly:    true,
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "get_deployment_state",
			Description: "Inspect live Kubernetes Deployment state, image, replicas, and resourceVersion (read-only).",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"env":  map[string]any{"type": "string", "enum": []string{"dev", "stage", "prod"}},
					"repo": map[string]any{"type": "string"},
				},
				"required": []string{"env", "repo"},
			},
		},
		{
			Name:        "list_incidents",
			Description: "List causal root-cause incidents and collapsed victims (read-only).",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"status": map[string]any{"type": "string"},
					"env":    map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "get_report",
			Description: "Generate a deterministic executive report (dora, slo, security, finops, postmortems, ai-eval) in JSON or Markdown (read-only).",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"type":   map[string]any{"type": "string", "enum": []string{"dora", "slo", "security", "finops", "postmortems", "ai-eval"}},
					"format": map[string]any{"type": "string", "enum": []string{"json", "md"}},
					"range":  map[string]any{"type": "string"},
				},
				"required": []string{"type"},
			},
		},
		{
			Name:        "query_topology",
			Description: "Query the polyglot service dependency and traffic graph for an environment (read-only).",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"env": map[string]any{"type": "string", "enum": []string{"dev", "stage", "prod"}},
				},
			},
		},
	}
}

// handleMCP serves the strictly Read-Only SRE Model Context Protocol JSON-RPC 2.0 endpoint.
func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, r, http.StatusMethodNotAllowed, ErrCodeBadRequest, "POST required for /mcp", nil, false)
		return
	}
	if _, ok := s.requireAuth(w, r); !ok {
		return
	}

	var req mcpRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, mcpResponse{
			JSONRPC: "2.0",
			Error:   &mcpError{Code: -32700, Message: "parse error: " + err.Error()},
		})
		return
	}
	if req.JSONRPC == "" {
		req.JSONRPC = "2.0"
	}

	switch req.Method {
	case "initialize":
		writeJSON(w, http.StatusOK, mcpResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2025-03-26",
				"serverInfo": map[string]any{
					"name":    "discover-aiops-readonly-sre-mcp",
					"version": "1.0.0",
				},
				"capabilities": map[string]any{
					"tools": map[string]any{"listChanged": false},
				},
			},
		})
	case "tools/list":
		writeJSON(w, http.StatusOK, mcpResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": readOnlyMCPTools()},
		})
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			writeJSON(w, http.StatusBadRequest, mcpResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &mcpError{Code: -32602, Message: "invalid params: " + err.Error()},
			})
			return
		}
		result, err := s.executeReadOnlyMCPTool(r.Context(), params.Name, params.Arguments)
		if err != nil {
			writeJSON(w, http.StatusOK, mcpResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &mcpError{Code: -32601, Message: err.Error()},
			})
			return
		}
		rawText, _ := json.Marshal(result)
		writeJSON(w, http.StatusOK, mcpResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": string(rawText)},
				},
				"isError": false,
			},
		})
	default:
		writeJSON(w, http.StatusOK, mcpResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &mcpError{Code: -32601, Message: "method not found: " + req.Method},
		})
	}
}

func (s *Server) executeReadOnlyMCPTool(ctx context.Context, name string, args map[string]any) (any, error) {
	strArg := func(k string) string {
		if v, ok := args[k]; ok {
			if sv, ok := v.(string); ok {
				return strings.TrimSpace(sv)
			}
		}
		return ""
	}
	switch name {
	case "list_repos":
		if s.store == nil {
			return []store.ManagedRepo{}, nil
		}
		return s.store.ListRepos(ctx)
	case "get_deployment_state":
		env := strArg("env")
		repo := strArg("repo")
		if env == "" || repo == "" {
			return nil, fmt.Errorf("env and repo arguments are required")
		}
		if s.mutator == nil {
			return map[string]any{"env": env, "repo": repo, "status": "unavailable"}, nil
		}
		return s.mutator.GetDeploymentState(ctx, env, repo)
	case "list_incidents":
		if s.store == nil {
			return []store.Incident{}, nil
		}
		return s.store.ListIncidents(ctx, store.IncidentFilter{
			Status: strArg("status"),
			Env:    strArg("env"),
			Limit:  50,
		})
	case "get_report":
		repType := strings.ToLower(strArg("type"))
		format := strings.ToLower(strArg("format"))
		if format == "" {
			format = "json"
		}
		f := reports.ReportFilter{Range: strArg("range"), Env: "all", Repo: "all", BaseDomain: s.cfg.BaseDomain}
		return s.buildReportPayload(ctx, repType, format, f)
	case "query_topology":
		env := strArg("env")
		if env == "" {
			env = "dev"
		}
		return s.buildTopology(ctx, env), nil
	default:
		return nil, fmt.Errorf("tool %q is not permitted on read-only SRE /mcp endpoint", name)
	}
}
