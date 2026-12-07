// Package graph builds the polyglot service dependency DAG from .aiops.yaml
// manifests and computes Kahn's topological rollout order (providers before
// consumers) and reverse-topological rollback order (consumers before providers).
package graph

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	"github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/contracts"
)

// ErrCycleDetected indicates that the service dependency graph contains a cycle
// and therefore cannot be topologically ordered.
var ErrCycleDetected = errors.New("graph: dependency cycle detected")

// Node represents a single microservice in the polyglot dependency DAG.
type Node struct {
	Service  string              `json:"service"`
	Owner    string              `json:"owner"`
	Repo     string              `json:"repo"`
	Language string              `json:"language"`
	Manifest *contracts.Manifest `json:"manifest,omitempty"`
}

// Edge represents a directed call dependency from Consumer -> Provider.
type Edge struct {
	Consumer   string `json:"consumer"`
	Provider   string `json:"provider"`
	Repo       string `json:"repo,omitempty"`
	TimeoutMS  int    `json:"timeout_ms"`
	MaxRetries int    `json:"max_retries"`
	BackoffMS  int    `json:"backoff_ms"`
}

// Plan holds deterministic topological rollout and reverse-topological rollback orders.
type Plan struct {
	RolloutOrder  []string   `json:"rollout_order"`
	RolloutWaves  [][]string `json:"rollout_waves"`
	RollbackOrder []string   `json:"rollback_order"`
	RollbackWaves [][]string `json:"rollback_waves"`
}

// Graph models the polyglot microservice dependency DAG.
type Graph struct {
	nodes     map[string]*Node
	providers map[string][]string // consumer -> sorted list of providers it calls
	consumers map[string][]string // provider -> sorted list of consumers that call it
	edges     []Edge
}

// Build constructs a Graph from a set of parsed .aiops.yaml manifests.
// Optional repoMap maps service name -> "owner/repo".
func Build(manifests map[string]*contracts.Manifest, repoMap map[string]string) (*Graph, error) {
	g := &Graph{
		nodes:     make(map[string]*Node, len(manifests)),
		providers: make(map[string][]string, len(manifests)),
		consumers: make(map[string][]string, len(manifests)),
	}

	names := make([]string, 0, len(manifests))
	for name := range manifests {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		m := manifests[name]
		if m == nil {
			continue
		}
		svc := strings.TrimSpace(m.Service.Name)
		if svc == "" {
			svc = name
		}
		owner, repo := "admin", svc
		if full, ok := repoMap[svc]; ok && full != "" {
			owner, repo = contracts.ParseRepoFullName(full, "admin")
		}
		g.nodes[svc] = &Node{
			Service:  svc,
			Owner:    owner,
			Repo:     repo,
			Language: m.Service.Language,
			Manifest: m,
		}
	}

	for _, name := range names {
		m := manifests[name]
		if m == nil {
			continue
		}
		consumer := m.Service.Name
		for _, dep := range m.Dependencies {
			provider := strings.TrimSpace(dep.Service)
			if provider == "" {
				continue
			}
			// Register external/referenced provider node if not present as its own manifest.
			if _, exists := g.nodes[provider]; !exists {
				owner, repo := contracts.ParseRepoFullName(dep.Repo, "admin")
				if repo == "" {
					repo = provider
				}
				g.nodes[provider] = &Node{
					Service: provider,
					Owner:   owner,
					Repo:    repo,
				}
			} else if dep.Repo != "" {
				owner, repo := contracts.ParseRepoFullName(dep.Repo, g.nodes[provider].Owner)
				if owner != "" {
					g.nodes[provider].Owner = owner
				}
				if repo != "" {
					g.nodes[provider].Repo = repo
				}
			}

			g.providers[consumer] = appendUniqueSorted(g.providers[consumer], provider)
			g.consumers[provider] = appendUniqueSorted(g.consumers[provider], consumer)
			g.edges = append(g.edges, Edge{
				Consumer:   consumer,
				Provider:   provider,
				Repo:       dep.Repo,
				TimeoutMS:  dep.TimeoutMS,
				MaxRetries: dep.MaxRetries,
				BackoffMS:  dep.BackoffMS,
			})
		}
	}

	sort.Slice(g.edges, func(i, j int) bool {
		if g.edges[i].Consumer != g.edges[j].Consumer {
			return g.edges[i].Consumer < g.edges[j].Consumer
		}
		return g.edges[i].Provider < g.edges[j].Provider
	})

	return g, nil
}

// BuildFromGitea discovers all repositories via RepoReader, fetches .aiops.yaml
// at ref (defaulting to each repo's default branch), and builds the polyglot DAG.
// Blank repositories without .aiops.yaml are skipped cleanly.
func BuildFromGitea(ctx context.Context, reader giteaadapter.RepoReader, ref string) (*Graph, error) {
	if reader == nil {
		return nil, errors.New("graph: gitea RepoReader is required")
	}
	repos, err := reader.DiscoverRepos(ctx)
	if err != nil {
		return nil, fmt.Errorf("graph: discover repos: %w", err)
	}

	manifests := make(map[string]*contracts.Manifest, len(repos))
	repoMap := make(map[string]string, len(repos))

	for _, r := range repos {
		if r.Empty || r.Archived {
			continue
		}
		targetRef := ref
		if targetRef == "" {
			targetRef = r.DefaultBranch
		}
		raw, err := reader.GetFileContents(ctx, r.Owner, r.Name, targetRef, ".aiops.yaml")
		if err != nil {
			if errors.Is(err, giteaadapter.ErrNotFound) {
				continue // Blank or non-AIOps repo
			}
			return nil, fmt.Errorf("graph: fetch .aiops.yaml from %s/%s@%s: %w", r.Owner, r.Name, targetRef, err)
		}
		m, err := contracts.ParseManifest(raw)
		if err != nil {
			return nil, fmt.Errorf("graph: parse .aiops.yaml from %s/%s: %w", r.Owner, r.Name, err)
		}
		manifests[m.Service.Name] = m
		repoMap[m.Service.Name] = r.Owner + "/" + r.Name
	}

	return Build(manifests, repoMap)
}

// Nodes returns all graph nodes sorted by service name.
func (g *Graph) Nodes() []Node {
	names := g.sortedServiceNames()
	out := make([]Node, 0, len(names))
	for _, name := range names {
		out = append(out, *g.nodes[name])
	}
	return out
}

// Node returns the Node for a service name, if present.
func (g *Graph) Node(service string) (*Node, bool) {
	n, ok := g.nodes[service]
	if !ok {
		return nil, false
	}
	cp := *n
	return &cp, true
}

// Edges returns a copy of all consumer -> provider edges.
func (g *Graph) Edges() []Edge {
	out := make([]Edge, len(g.edges))
	copy(out, g.edges)
	return out
}

// Manifests returns a map of service name -> *contracts.Manifest for all nodes with manifests.
func (g *Graph) Manifests() map[string]*contracts.Manifest {
	out := make(map[string]*contracts.Manifest, len(g.nodes))
	for name, node := range g.nodes {
		if node.Manifest != nil {
			out[name] = node.Manifest
		}
	}
	return out
}

// DirectConsumers returns immediate consumers calling provider.
func (g *Graph) DirectConsumers(provider string) []string {
	return append([]string(nil), g.consumers[provider]...)
}

// ImpactedConsumers returns all direct and transitive consumers of provider,
// ordered deterministically by service name.
func (g *Graph) ImpactedConsumers(provider string) []string {
	visited := map[string]bool{provider: true}
	queue := append([]string(nil), g.consumers[provider]...)
	var impacted []string

	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		if visited[curr] {
			continue
		}
		visited[curr] = true
		impacted = append(impacted, curr)
		for _, next := range g.consumers[curr] {
			if !visited[next] {
				queue = append(queue, next)
			}
		}
	}
	sort.Strings(impacted)
	return impacted
}

// ComputePlan runs Kahn's topological sort so providers always roll out before
// their consumers (e.g. [java-inventory-svc, python-ml-risk-svc] -> [node-orders-svc] -> [go-gateway-svc])
// and computes the exact reverse-topological rollback order.
func (g *Graph) ComputePlan() (*Plan, error) {
	return g.computePlanForSubset(g.sortedServiceNames())
}

// ImpactedPlan computes Kahn's topological rollout and reverse-topological
// rollback orders scoped strictly to provider and all of its direct and
// transitive consumers (e.g. java-inventory-svc -> node-orders-svc -> go-gateway-svc).
func (g *Graph) ImpactedPlan(provider string) (*Plan, error) {
	if _, ok := g.nodes[provider]; !ok {
		return nil, fmt.Errorf("graph: unknown service %q", provider)
	}
	subset := append([]string{provider}, g.ImpactedConsumers(provider)...)
	sort.Strings(subset)
	return g.computePlanForSubset(subset)
}

func (g *Graph) computePlanForSubset(subset []string) (*Plan, error) {
	inSubset := make(map[string]bool, len(subset))
	for _, s := range subset {
		inSubset[s] = true
	}

	// For rollout order, a consumer depends on its providers:
	// edge direction for Kahn's rollout is provider -> consumer.
	// inDegree[consumer] = number of providers in subset that consumer depends on.
	inDegree := make(map[string]int, len(subset))
	adj := make(map[string][]string, len(subset))
	for _, s := range subset {
		inDegree[s] = 0
	}
	for _, consumer := range subset {
		for _, provider := range g.providers[consumer] {
			if !inSubset[provider] {
				continue
			}
			adj[provider] = append(adj[provider], consumer)
			inDegree[consumer]++
		}
	}
	for p := range adj {
		sort.Strings(adj[p])
	}

	var ready []string
	for _, s := range subset {
		if inDegree[s] == 0 {
			ready = append(ready, s)
		}
	}
	sort.Strings(ready)

	var rolloutOrder []string
	var rolloutWaves [][]string

	for len(ready) > 0 {
		wave := append([]string(nil), ready...)
		sort.Strings(wave)
		rolloutWaves = append(rolloutWaves, wave)
		rolloutOrder = append(rolloutOrder, wave...)

		var nextReady []string
		for _, u := range wave {
			for _, v := range adj[u] {
				inDegree[v]--
				if inDegree[v] == 0 {
					nextReady = append(nextReady, v)
				}
			}
		}
		sort.Strings(nextReady)
		ready = nextReady
	}

	if len(rolloutOrder) != len(subset) {
		var cycleNodes []string
		for _, s := range subset {
			if inDegree[s] > 0 {
				cycleNodes = append(cycleNodes, s)
			}
		}
		sort.Strings(cycleNodes)
		return nil, fmt.Errorf("%w: nodes=%s", ErrCycleDetected, strings.Join(cycleNodes, ","))
	}

	rollbackWaves := make([][]string, len(rolloutWaves))
	var rollbackOrder []string
	for i := range rolloutWaves {
		wave := append([]string(nil), rolloutWaves[len(rolloutWaves)-1-i]...)
		rollbackWaves[i] = wave
		rollbackOrder = append(rollbackOrder, wave...)
	}

	return &Plan{
		RolloutOrder:  rolloutOrder,
		RolloutWaves:  rolloutWaves,
		RollbackOrder: rollbackOrder,
		RollbackWaves: rollbackWaves,
	}, nil
}

func (g *Graph) sortedServiceNames() []string {
	names := make([]string, 0, len(g.nodes))
	for name := range g.nodes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func appendUniqueSorted(slice []string, item string) []string {
	for _, s := range slice {
		if s == item {
			return slice
		}
	}
	slice = append(slice, item)
	sort.Strings(slice)
	return slice
}
