package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DependencyEdge represents a directed service-to-service call edge returned by
// Jaeger v2 GET /api/dependencies.
type DependencyEdge struct {
	Parent    string `json:"parent"`
	Child     string `json:"child"`
	CallCount uint64 `json:"callCount"`
}

type jaegerDependenciesResponse struct {
	Data   []DependencyEdge `json:"data"`
	Total  int              `json:"total"`
	Limit  int              `json:"limit"`
	Offset int              `json:"offset"`
	Errors []jaegerError    `json:"errors"`
}

type jaegerError struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
}

// JaegerClient queries Jaeger v2 HTTP APIs (e.g. /api/dependencies).
type JaegerClient struct {
	baseURL    string
	httpClient *http.Client
}

// NewJaegerClient constructs a JaegerClient targeting baseURL
// (e.g. http://jaeger-query.observability.svc.cluster.local:16686).
func NewJaegerClient(baseURL string, httpClient *http.Client) *JaegerClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &JaegerClient{
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		httpClient: httpClient,
	}
}

// GetDependencies fetches directed service dependency edges from Jaeger v2
// GET /api/dependencies?endTs=<unix_ms>&lookback=<ms>.
// If endTs is zero, time.Now().UTC() is used; if lookback <= 0, 1 hour is used.
func (c *JaegerClient) GetDependencies(ctx context.Context, endTs time.Time, lookback time.Duration) ([]DependencyEdge, error) {
	if c == nil || c.baseURL == "" {
		return nil, fmt.Errorf("telemetry: JaegerClient baseURL is empty")
	}
	if endTs.IsZero() {
		endTs = time.Now().UTC()
	}
	if lookback <= 0 {
		lookback = time.Hour
	}

	params := url.Values{}
	params.Set("endTs", strconv.FormatInt(endTs.UnixMilli(), 10))
	params.Set("lookback", strconv.FormatInt(lookback.Milliseconds(), 10))

	endpoint := c.baseURL + "/api/dependencies?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("telemetry: build Jaeger request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("telemetry: execute Jaeger request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("telemetry: read Jaeger response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("telemetry: Jaeger /api/dependencies HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var decoded jaegerDependenciesResponse
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, fmt.Errorf("telemetry: decode Jaeger dependencies: %w", err)
	}
	if len(decoded.Errors) > 0 {
		return nil, fmt.Errorf("telemetry: Jaeger API error (%d): %s", decoded.Errors[0].Code, decoded.Errors[0].Msg)
	}
	if decoded.Data == nil {
		return []DependencyEdge{}, nil
	}
	return decoded.Data, nil
}

// BuildAdjacencyMap indexes dependency edges by parent service name.
func BuildAdjacencyMap(edges []DependencyEdge) map[string][]DependencyEdge {
	adj := make(map[string][]DependencyEdge, len(edges))
	for _, edge := range edges {
		adj[edge.Parent] = append(adj[edge.Parent], edge)
	}
	return adj
}
