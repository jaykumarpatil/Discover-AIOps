// Package topology builds the polyglot service causal dependency graph from
// Jaeger /api/dependencies (telemetry.JaegerClient) and .aiops.yaml contracts
// (via strictly read-only giteaadapter.RepoReader), collapsing correlated
// cascading alerts into 1 Root Incident blaming the deepest upstream failing
// dependency while linking OTel Span Contexts (T1 deploy -> T2 incident -> T3 rollback).
package topology

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"gopkg.in/yaml.v3"
)

// DefaultCorrelationWindow bounds how far apart correlated cascade alerts may fire.
const DefaultCorrelationWindow = 2 * time.Minute

// DependencyFetcher is satisfied by *telemetry.JaegerClient.
type DependencyFetcher interface {
	GetDependencies(ctx context.Context, endTs time.Time, lookback time.Duration) ([]telemetry.DependencyEdge, error)
}

// RepoRef identifies a repository whose .aiops.yaml defines declared service edges.
type RepoRef struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
	Ref   string `json:"ref,omitempty"`
}

// AIOpsSpec is the read-only subset of .aiops.yaml needed for causal topology & profiling.
type AIOpsSpec struct {
	APIVersion string `yaml:"apiVersion"`
	Service    struct {
		Name         string `yaml:"name"`
		Language     string `yaml:"language"`
		Port         int    `yaml:"port"`
		AdminPort    int    `yaml:"admin_port"`
		ProfilerPath string `yaml:"profiler_path"`
	} `yaml:"service"`
	Dependencies []struct {
		Service   string `yaml:"service"`
		Repo      string `yaml:"repo"`
		TimeoutMs int    `yaml:"timeout_ms"`
	} `yaml:"dependencies"`
	SLO struct {
		AvailabilityTarget float64 `yaml:"availability_target"`
		P99LatencyMs       float64 `yaml:"p99_latency_ms"`
	} `yaml:"slo"`
}

// Edge represents a directed runtime/contract dependency: Caller calls Callee
// (so a fault in Callee propagates upstream to Caller as a downstream victim).
type Edge struct {
	Caller    string `json:"caller"`
	Callee    string `json:"callee"`
	CallCount uint64 `json:"call_count,omitempty"`
	Source    string `json:"source"` // "jaeger" | "aiops_yaml" | "merged"
}

// ServiceNode holds metadata for a service in the causal graph.
type ServiceNode struct {
	Name         string `json:"name"`
	Owner        string `json:"owner,omitempty"`
	Repo         string `json:"repo,omitempty"`
	Language     string `json:"language,omitempty"`
	Port         int    `json:"port,omitempty"`
	AdminPort    int    `json:"admin_port,omitempty"`
	ProfilerPath string `json:"profiler_path,omitempty"`
}

// CausalGraph holds directed dependency edges (caller -> callees) and reverse
// impact edges (callee -> callers) for cascade collapse.
type CausalGraph struct {
	Env     string                 `json:"env"`
	BuiltAt time.Time              `json:"built_at"`
	Nodes   map[string]ServiceNode `json:"nodes"`
	Edges   []Edge                 `json:"edges"`
	// callees[caller] = set of dependencies that caller depends on.
	callees map[string]map[string]struct{}
	// callers[callee] = set of upstream callers impacted when callee fails.
	callers map[string]map[string]struct{}
}

// NewCausalGraph creates an empty CausalGraph for env.
func NewCausalGraph(env string) *CausalGraph {
	return &CausalGraph{
		Env:     env,
		BuiltAt: time.Now().UTC(),
		Nodes:   make(map[string]ServiceNode),
		callees: make(map[string]map[string]struct{}),
		callers: make(map[string]map[string]struct{}),
	}
}

// AddNode upserts service metadata into the graph.
func (g *CausalGraph) AddNode(node ServiceNode) {
	name := strings.TrimSpace(node.Name)
	if name == "" {
		return
	}
	node.Name = name
	existing, ok := g.Nodes[name]
	if ok {
		if node.Owner == "" {
			node.Owner = existing.Owner
		}
		if node.Repo == "" {
			node.Repo = existing.Repo
		}
		if node.Language == "" {
			node.Language = existing.Language
		}
		if node.Port == 0 {
			node.Port = existing.Port
		}
		if node.AdminPort == 0 {
			node.AdminPort = existing.AdminPort
		}
		if node.ProfilerPath == "" {
			node.ProfilerPath = existing.ProfilerPath
		}
	}
	g.Nodes[name] = node
}

// AddEdge records a directed call edge (caller -> callee), merging sources cleanly.
func (g *CausalGraph) AddEdge(caller, callee, source string, callCount uint64) {
	caller = strings.TrimSpace(caller)
	callee = strings.TrimSpace(callee)
	if caller == "" || callee == "" || caller == callee {
		return
	}
	g.AddNode(ServiceNode{Name: caller})
	g.AddNode(ServiceNode{Name: callee})

	if g.callees[caller] == nil {
		g.callees[caller] = make(map[string]struct{})
	}
	g.callees[caller][callee] = struct{}{}

	if g.callers[callee] == nil {
		g.callers[callee] = make(map[string]struct{})
	}
	g.callers[callee][caller] = struct{}{}

	for i := range g.Edges {
		if g.Edges[i].Caller == caller && g.Edges[i].Callee == callee {
			if callCount > g.Edges[i].CallCount {
				g.Edges[i].CallCount = callCount
			}
			if g.Edges[i].Source != source && source != "" {
				g.Edges[i].Source = "merged"
			}
			return
		}
	}
	g.Edges = append(g.Edges, Edge{
		Caller:    caller,
		Callee:    callee,
		CallCount: callCount,
		Source:    source,
	})
}

// DependsOn reports whether caller transitively depends on callee (i.e., a directed
// path caller -> ... -> callee exists in the dependency graph).
func (g *CausalGraph) DependsOn(caller, callee string) bool {
	if caller == callee || caller == "" || callee == "" {
		return false
	}
	visited := make(map[string]bool)
	queue := []string{caller}
	visited[caller] = true

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for next := range g.callees[cur] {
			if next == callee {
				return true
			}
			if !visited[next] {
				visited[next] = true
				queue = append(queue, next)
			}
		}
	}
	return false
}

// ImpactedCallers returns all services that transitively call rootService
// ordered by BFS hop distance (closest caller first, deterministic alphabetical tie-break).
func (g *CausalGraph) ImpactedCallers(rootService string) []string {
	visited := map[string]bool{rootService: true}
	queue := []string{rootService}
	var result []string

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		direct := make([]string, 0, len(g.callers[cur]))
		for c := range g.callers[cur] {
			if !visited[c] {
				direct = append(direct, c)
			}
		}
		sort.Strings(direct)
		for _, c := range direct {
			visited[c] = true
			result = append(result, c)
			queue = append(queue, c)
		}
	}
	return result
}

// ShortestDependencyPath returns a shortest call path from caller down to callee
// (e.g., ["go-gateway-svc", "node-orders-svc", "python-ml-risk-svc"]).
func (g *CausalGraph) ShortestDependencyPath(caller, callee string) []string {
	if caller == callee {
		return []string{caller}
	}
	type item struct {
		node string
		path []string
	}
	visited := map[string]bool{caller: true}
	queue := []item{{node: caller, path: []string{caller}}}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		nexts := make([]string, 0, len(g.callees[cur.node]))
		for n := range g.callees[cur.node] {
			nexts = append(nexts, n)
		}
		sort.Strings(nexts)
		for _, n := range nexts {
			nextPath := append(append([]string(nil), cur.path...), n)
			if n == callee {
				return nextPath
			}
			if !visited[n] {
				visited[n] = true
				queue = append(queue, item{node: n, path: nextPath})
			}
		}
	}
	return nil
}

// AlertSignal represents a single anomaly/alert firing for a service within a correlation window.
type AlertSignal struct {
	ID                string            `json:"id,omitempty"`
	Env               string            `json:"env"`
	Owner             string            `json:"owner"`
	Repo              string            `json:"repo"`
	Service           string            `json:"service"`
	SignalType        string            `json:"signal_type"` // "http_500" | "slo_fast_burn" | "crashloop" | "jvm_oom" | "goroutine_leak" | "gitops_drift" | "synthetic_down"
	Severity          string            `json:"severity"`    // "critical" | "warning"
	ErrorRate         float64           `json:"error_rate,omitempty"`
	BurnRate5m        float64           `json:"burn_rate_5m,omitempty"`
	Summary           string            `json:"summary"`
	Pod               string            `json:"pod,omitempty"`
	TraceID           string            `json:"trace_id,omitempty"`
	DeploySpanContext trace.SpanContext `json:"-"` // Optional T1 deploy span context for OTel Span Link (T1 -> T2)
	Timestamp         time.Time         `json:"timestamp"`
}

// CollapsedIncident is the output of Causal Cascade Collapse: 1 Root Incident
// blaming the deepest upstream failing dependency with all victim alerts folded in.
type CollapsedIncident struct {
	Env                 string            `json:"env"`
	RootService         string            `json:"root_service"`
	RootOwner           string            `json:"root_owner"`
	RootRepo            string            `json:"root_repo"`
	RootAlert           AlertSignal       `json:"root_alert"`
	VictimServices      []string          `json:"victim_services"`
	VictimAlerts        []AlertSignal     `json:"victim_alerts,omitempty"`
	CausalChain         []string          `json:"causal_chain"`
	DeployTraceID       string            `json:"deploy_trace_id,omitempty"`
	DeploySpanID        string            `json:"deploy_span_id,omitempty"`
	IncidentTraceID     string            `json:"incident_trace_id,omitempty"`
	IncidentSpanID      string            `json:"incident_span_id,omitempty"`
	IncidentSpanContext trace.SpanContext `json:"-"` // T2 span context to link to T3 rollback
	LinkedSpanCount     int               `json:"linked_span_count"`
	CollapsedAlertCount int               `json:"collapsed_alert_count"`
	CollapsedAt         time.Time         `json:"collapsed_at"`
}

// TopologyQueryResult is returned by the A2A skill query_causal_topology.
type TopologyQueryResult struct {
	Env             string        `json:"env"`
	RootService     string        `json:"root_service,omitempty"`
	Nodes           []ServiceNode `json:"nodes"`
	Edges           []Edge        `json:"edges"`
	ImpactedCallers []string      `json:"impacted_callers,omitempty"`
	BuiltAt         time.Time     `json:"built_at"`
}

// Correlator builds and caches the combined Jaeger + .aiops.yaml causal graph
// and performs Causal Cascade Collapse with OTel Span Links.
type Correlator struct {
	jaeger            DependencyFetcher
	repoReader        giteaadapter.RepoReader
	correlationWindow time.Duration
	tracer            trace.Tracer

	mu    sync.RWMutex
	graph *CausalGraph
}

// CorrelatorConfig configures a Correlator.
type CorrelatorConfig struct {
	Jaeger            DependencyFetcher
	RepoReader        giteaadapter.RepoReader
	CorrelationWindow time.Duration
	Tracer            trace.Tracer
}

// NewCorrelator creates a new causal topology Correlator.
func NewCorrelator(cfg CorrelatorConfig) *Correlator {
	win := cfg.CorrelationWindow
	if win <= 0 {
		win = DefaultCorrelationWindow
	}
	tr := cfg.Tracer
	if tr == nil {
		tr = otel.Tracer("github.com/discover-aiops/aiops/services/incident-engine/internal/topology")
	}
	return &Correlator{
		jaeger:            cfg.Jaeger,
		repoReader:        cfg.RepoReader,
		correlationWindow: win,
		tracer:            tr,
		graph:             NewCausalGraph("dev"),
	}
}

// SetGraph replaces the active cached causal graph (useful for deterministic seeding or tests).
func (c *Correlator) SetGraph(g *CausalGraph) {
	if g == nil {
		return
	}
	c.mu.Lock()
	c.graph = g
	c.mu.Unlock()
}

// Graph returns the current cached causal graph.
func (c *Correlator) Graph() *CausalGraph {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.graph
}

// BuildGraph refreshes the causal dependency graph by merging:
//  1. Live runtime edges from Jaeger GET /api/dependencies
//  2. Declared contract edges from .aiops.yaml via giteaadapter.RepoReader
func (c *Correlator) BuildGraph(ctx context.Context, env string, repos []RepoRef, lookback time.Duration) (*CausalGraph, error) {
	if env == "" {
		env = "dev"
	}
	if lookback <= 0 {
		lookback = time.Hour
	}

	g := NewCausalGraph(env)

	// 1. Fetch runtime edges from Jaeger /api/dependencies (best-effort if Jaeger is configured).
	if c.jaeger != nil {
		edges, err := c.jaeger.GetDependencies(ctx, time.Now().UTC(), lookback)
		if err == nil {
			for _, e := range edges {
				g.AddEdge(e.Parent, e.Child, "jaeger", e.CallCount)
			}
		}
	}

	// 2. Discover repos and parse .aiops.yaml via strictly read-only RepoReader.
	if c.repoReader != nil {
		targetRepos := repos
		if len(targetRepos) == 0 {
			discovered, err := c.repoReader.DiscoverRepos(ctx)
			if err == nil {
				for _, r := range discovered {
					if r.Empty || r.Archived {
						continue
					}
					ref := r.DefaultBranch
					if ref == "" {
						ref = "main"
					}
					targetRepos = append(targetRepos, RepoRef{Owner: r.Owner, Repo: r.Name, Ref: ref})
				}
			}
		}

		for _, rr := range targetRepos {
			ref := rr.Ref
			if ref == "" {
				ref = "main"
			}
			raw, err := c.repoReader.GetFileContents(ctx, rr.Owner, rr.Repo, ref, ".aiops.yaml")
			if err != nil {
				continue
			}
			var spec AIOpsSpec
			if yamlErr := yaml.Unmarshal(raw, &spec); yamlErr != nil {
				continue
			}
			svcName := strings.TrimSpace(spec.Service.Name)
			if svcName == "" {
				svcName = rr.Repo
			}
			g.AddNode(ServiceNode{
				Name:         svcName,
				Owner:        rr.Owner,
				Repo:         rr.Repo,
				Language:     strings.TrimSpace(spec.Service.Language),
				Port:         spec.Service.Port,
				AdminPort:    spec.Service.AdminPort,
				ProfilerPath: strings.TrimSpace(spec.Service.ProfilerPath),
			})
			for _, dep := range spec.Dependencies {
				depSvc := strings.TrimSpace(dep.Service)
				if depSvc == "" {
					continue
				}
				depOwner, depRepo := splitOwnerRepo(dep.Repo, rr.Owner, depSvc)
				g.AddNode(ServiceNode{
					Name:  depSvc,
					Owner: depOwner,
					Repo:  depRepo,
				})
				g.AddEdge(svcName, depSvc, "aiops_yaml", 0)
			}
		}
	}

	sort.Slice(g.Edges, func(i, j int) bool {
		if g.Edges[i].Caller != g.Edges[j].Caller {
			return g.Edges[i].Caller < g.Edges[j].Caller
		}
		return g.Edges[i].Callee < g.Edges[j].Callee
	})

	c.SetGraph(g)
	return g, nil
}

// QueryCausalTopology returns a serializable view of the causal graph and impacted callers.
func (c *Correlator) QueryCausalTopology(ctx context.Context, env, rootService string, repos []RepoRef) (*TopologyQueryResult, error) {
	var g *CausalGraph
	if c.jaeger != nil || c.repoReader != nil {
		built, err := c.BuildGraph(ctx, env, repos, time.Hour)
		if err != nil {
			return nil, err
		}
		g = built
	} else {
		g = c.Graph()
		if g == nil {
			g = NewCausalGraph(env)
		}
	}

	nodes := make([]ServiceNode, 0, len(g.Nodes))
	for _, n := range g.Nodes {
		nodes = append(nodes, n)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })

	res := &TopologyQueryResult{
		Env:         g.Env,
		RootService: rootService,
		Nodes:       nodes,
		Edges:       append([]Edge(nil), g.Edges...),
		BuiltAt:     g.BuiltAt,
	}
	if strings.TrimSpace(rootService) != "" {
		res.ImpactedCallers = g.ImpactedCallers(strings.TrimSpace(rootService))
	}
	return res, nil
}

// CollapseAlerts applies Causal Cascade Collapse across correlated alerts firing
// within the correlation window:
//   - If service A transitively depends on service B (A -> ... -> B) and both alert
//     within the window, B is identified as the deepest failing root culprit and A is
//     collapsed into B's VictimServices.
//   - Creates an Incident Trace Span (T2) linked via telemetry.StartLinkedSpan to any
//     available Deploy SpanContext (T1), enabling T1 -> T2 -> T3 cross-trace causality.
func (c *Correlator) CollapseAlerts(ctx context.Context, alerts []AlertSignal) []CollapsedIncident {
	if len(alerts) == 0 {
		return nil
	}
	g := c.Graph()
	if g == nil {
		g = NewCausalGraph(alerts[0].Env)
	}

	// Normalize timestamps and deduplicate alerts per service (keeping the strongest signal).
	now := time.Now().UTC()
	byService := make(map[string]AlertSignal, len(alerts))
	for _, a := range alerts {
		svc := strings.TrimSpace(a.Service)
		if svc == "" {
			svc = strings.TrimSpace(a.Repo)
		}
		if svc == "" {
			continue
		}
		a.Service = svc
		if a.Timestamp.IsZero() {
			a.Timestamp = now
		}
		if existing, ok := byService[svc]; ok {
			// Keep highest severity/error rate while preserving valid DeploySpanContext.
			merged := pickStrongerAlert(existing, a)
			byService[svc] = merged
		} else {
			byService[svc] = a
		}
	}

	services := make([]string, 0, len(byService))
	for svc := range byService {
		services = append(services, svc)
	}
	sort.Strings(services)

	// A failing service S is a root culprit if NO other failing service D within the
	// correlation window is a transitive dependency of S (S -> ... -> D).
	isRoot := make(map[string]bool, len(services))
	for _, svc := range services {
		isRoot[svc] = true
		for _, other := range services {
			if svc == other {
				continue
			}
			if !withinWindow(byService[svc].Timestamp, byService[other].Timestamp, c.correlationWindow) {
				continue
			}
			if g.DependsOn(svc, other) {
				// svc depends on other, and other is also failing -> svc is a victim!
				isRoot[svc] = false
				break
			}
		}
	}

	roots := make([]string, 0)
	for _, svc := range services {
		if isRoot[svc] {
			roots = append(roots, svc)
		}
	}
	// Defensive fallback for cyclic graphs: pick deterministic deepest/first service.
	if len(roots) == 0 && len(services) > 0 {
		roots = append(roots, services[0])
	}

	// Assign every victim service to the root culprit it depends on (closest hop order).
	victimsByRoot := make(map[string][]string, len(roots))
	assigned := make(map[string]bool, len(services))
	for _, r := range roots {
		assigned[r] = true
	}

	for _, r := range roots {
		// ImpactedCallers returns BFS order (closest caller first, e.g., node-orders-svc then go-gateway-svc).
		for _, caller := range g.ImpactedCallers(r) {
			if _, failing := byService[caller]; !failing {
				continue
			}
			if assigned[caller] {
				continue
			}
			if !withinWindow(byService[r].Timestamp, byService[caller].Timestamp, c.correlationWindow) {
				continue
			}
			victimsByRoot[r] = append(victimsByRoot[r], caller)
			assigned[caller] = true
		}
	}

	// Build 1 CollapsedIncident per root culprit, linking T1 Deploy -> T2 Incident spans.
	incidents := make([]CollapsedIncident, 0, len(roots))
	for _, r := range roots {
		rootAlert := byService[r]
		victims := victimsByRoot[r]
		victimAlerts := make([]AlertSignal, 0, len(victims))
		for _, v := range victims {
			victimAlerts = append(victimAlerts, byService[v])
		}

		// Determine longest causal chain from furthest victim down to root culprit.
		chain := []string{r}
		for i := len(victims) - 1; i >= 0; i-- {
			if path := g.ShortestDependencyPath(victims[i], r); len(path) > len(chain) {
				chain = path
			}
		}

		// Collect valid T1 deploy span contexts to link into the T2 incident span.
		var linkedCtxs []trace.SpanContext
		var deployTraceID, deploySpanID string
		if rootAlert.DeploySpanContext.IsValid() {
			linkedCtxs = append(linkedCtxs, rootAlert.DeploySpanContext)
			deployTraceID = rootAlert.DeploySpanContext.TraceID().String()
			deploySpanID = rootAlert.DeploySpanContext.SpanID().String()
		}
		for _, va := range victimAlerts {
			if va.DeploySpanContext.IsValid() {
				linkedCtxs = append(linkedCtxs, va.DeploySpanContext)
				if deployTraceID == "" {
					deployTraceID = va.DeploySpanContext.TraceID().String()
					deploySpanID = va.DeploySpanContext.SpanID().String()
				}
			}
		}

		attrs := []attribute.KeyValue{
			attribute.String("aiops.env", rootAlert.Env),
			attribute.String("aiops.root_service", r),
			attribute.Int("aiops.victim_count", len(victims)),
			attribute.StringSlice("aiops.victim_services", victims),
			attribute.String("aiops.causal_chain", strings.Join(chain, " -> ")),
		}
		var span trace.Span
		if len(linkedCtxs) == 1 {
			_, span = telemetry.StartLinkedSpan(ctx, c.tracer, "incident.cascade_collapse", linkedCtxs[0], trace.WithAttributes(attrs...))
		} else if len(linkedCtxs) > 1 {
			_, span = telemetry.StartLinkedSpanMulti(ctx, c.tracer, "incident.cascade_collapse", linkedCtxs, trace.WithAttributes(attrs...))
		} else {
			_, span = c.tracer.Start(ctx, "incident.cascade_collapse", trace.WithAttributes(attrs...))
		}
		incSC := span.SpanContext()
		span.End()

		owner := rootAlert.Owner
		repo := rootAlert.Repo
		if node, ok := g.Nodes[r]; ok {
			if owner == "" {
				owner = node.Owner
			}
			if repo == "" {
				repo = node.Repo
			}
		}
		if repo == "" {
			repo = r
		}

		inc := CollapsedIncident{
			Env:                 rootAlert.Env,
			RootService:         r,
			RootOwner:           owner,
			RootRepo:            repo,
			RootAlert:           rootAlert,
			VictimServices:      victims,
			VictimAlerts:        victimAlerts,
			CausalChain:         chain,
			DeployTraceID:       deployTraceID,
			DeploySpanID:        deploySpanID,
			IncidentSpanContext: incSC,
			LinkedSpanCount:     len(linkedCtxs),
			CollapsedAlertCount: 1 + len(victimAlerts),
			CollapsedAt:         now,
		}
		if incSC.IsValid() {
			inc.IncidentTraceID = incSC.TraceID().String()
			inc.IncidentSpanID = incSC.SpanID().String()
		}
		incidents = append(incidents, inc)
	}

	return incidents
}

func withinWindow(a, b time.Time, window time.Duration) bool {
	if window <= 0 {
		return true
	}
	diff := a.Sub(b)
	if diff < 0 {
		diff = -diff
	}
	return diff <= window
}

func pickStrongerAlert(a, b AlertSignal) AlertSignal {
	chosen := a
	if b.Severity == "critical" && a.Severity != "critical" {
		chosen = b
	} else if b.ErrorRate > a.ErrorRate || b.BurnRate5m > a.BurnRate5m {
		chosen = b
	}
	if !chosen.DeploySpanContext.IsValid() && b.DeploySpanContext.IsValid() {
		chosen.DeploySpanContext = b.DeploySpanContext
	}
	if !chosen.DeploySpanContext.IsValid() && a.DeploySpanContext.IsValid() {
		chosen.DeploySpanContext = a.DeploySpanContext
	}
	return chosen
}

func splitOwnerRepo(full, fallbackOwner, fallbackRepo string) (string, string) {
	full = strings.TrimSpace(full)
	if idx := strings.Index(full, "/"); idx > 0 && idx < len(full)-1 {
		return full[:idx], full[idx+1:]
	}
	if full != "" {
		return fallbackOwner, full
	}
	return fallbackOwner, fallbackRepo
}

// LinkRollbackSpan creates a T3 rollback span linked to T2 IncidentSpanContext,
// completing the T1 (Deploy) -> T2 (Incident) -> T3 (Rollback) cross-trace chain.
func LinkRollbackSpan(ctx context.Context, tracer trace.Tracer, incidentSC trace.SpanContext, rootService, env string) (context.Context, trace.Span) {
	if tracer == nil {
		tracer = otel.Tracer("github.com/discover-aiops/aiops/services/incident-engine/internal/topology")
	}
	return telemetry.StartLinkedSpan(
		ctx,
		tracer,
		"incident.rollback_recommendation",
		incidentSC,
		trace.WithAttributes(
			attribute.String("aiops.root_service", rootService),
			attribute.String("aiops.env", env),
			attribute.String("aiops.trace_link.stage", "T2_to_T3"),
		),
	)
}

// FormatChain formats a service dependency chain for logs and reports.
func FormatChain(chain []string) string {
	if len(chain) == 0 {
		return ""
	}
	return fmt.Sprintf("%s", strings.Join(chain, " -> "))
}
