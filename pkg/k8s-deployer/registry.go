package k8sdeployer

import (
	"context"
	"fmt"
	"strings"
	"sync"
)

// ClusterInfo describes target cluster metadata for an environment.
type ClusterInfo struct {
	Name         string            `json:"name"`
	Environment  string            `json:"environment"`
	Namespace    string            `json:"namespace"`
	Endpoint     string            `json:"endpoint,omitempty"`
	Region       string            `json:"region,omitempty"`
	MultiCluster bool              `json:"multi_cluster"`
	Labels       map[string]string `json:"labels,omitempty"`
}

// ClusterRegistry is the locked Phase 6 Tier B multi-cluster federation seam (01 §5.2).
// Phase 1-5 uses SingleClusterRegistry mapping dev/stage/prod/aiops namespaces onto one cluster;
// Phase 6 swaps in a multi-cluster adapter with zero caller refactors.
type ClusterRegistry interface {
	ReaderForEnv(ctx context.Context, env string) (ClusterReader, error)
	MutatorForEnv(ctx context.Context, env string) (ClusterMutator, error)
	ClusterMetadata(env string) (ClusterInfo, error)
}

// SingleClusterRegistry implements ClusterRegistry for Phase 1-5 single-cluster
// multi-namespace topologies (dev, stage, prod, aiops).
type SingleClusterRegistry struct {
	mu          sync.RWMutex
	clusterName string
	endpoint    string
	region      string
	client      *Client
	readOnly    ClusterReader
	envToNS     map[string]string
}

// NewSingleClusterRegistry builds a Phase 1-5 ClusterRegistry backed by a single cluster Client.
func NewSingleClusterRegistry(clusterName, endpoint string, client *Client) *SingleClusterRegistry {
	if strings.TrimSpace(clusterName) == "" {
		clusterName = "local-aiops-cluster"
	}
	return &SingleClusterRegistry{
		clusterName: clusterName,
		endpoint:    endpoint,
		region:      "local",
		client:      client,
		readOnly:    AsReadOnly(client),
		envToNS: map[string]string{
			NamespaceDev:   NamespaceDev,
			NamespaceStage: NamespaceStage,
			NamespaceProd:  NamespaceProd,
			NamespaceAIOps: NamespaceAIOps,
		},
	}
}

// RegisterEnvironment maps an environment alias to a namespace in this single-cluster registry.
func (r *SingleClusterRegistry) RegisterEnvironment(env, namespace string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.envToNS[strings.ToLower(strings.TrimSpace(env))] = strings.TrimSpace(namespace)
}

// ReaderForEnv returns a strictly read-only ClusterReader for the requested environment
// (cannot be type-asserted to ClusterMutator).
func (r *SingleClusterRegistry) ReaderForEnv(_ context.Context, env string) (ClusterReader, error) {
	if _, err := r.resolveNamespace(env); err != nil {
		return nil, err
	}
	if r.readOnly == nil {
		return nil, fmt.Errorf("%w: registry client is nil", ErrInvalidSpec)
	}
	return r.readOnly, nil
}

// MutatorForEnv returns a ClusterMutator for the requested environment.
func (r *SingleClusterRegistry) MutatorForEnv(_ context.Context, env string) (ClusterMutator, error) {
	if _, err := r.resolveNamespace(env); err != nil {
		return nil, err
	}
	if r.client == nil {
		return nil, fmt.Errorf("%w: registry client is nil", ErrInvalidSpec)
	}
	return r.client, nil
}

// ClusterMetadata returns static metadata describing the cluster and namespace backing env.
func (r *SingleClusterRegistry) ClusterMetadata(env string) (ClusterInfo, error) {
	ns, err := r.resolveNamespace(env)
	if err != nil {
		return ClusterInfo{}, err
	}
	return ClusterInfo{
		Name:         r.clusterName,
		Environment:  strings.ToLower(strings.TrimSpace(env)),
		Namespace:    ns,
		Endpoint:     r.endpoint,
		Region:       r.region,
		MultiCluster: false,
		Labels: map[string]string{
			LabelEnv:       strings.ToLower(strings.TrimSpace(env)),
			LabelManagedBy: ManagedByValue,
		},
	}, nil
}

func (r *SingleClusterRegistry) resolveNamespace(env string) (string, error) {
	key := strings.ToLower(strings.TrimSpace(env))
	r.mu.RLock()
	ns, ok := r.envToNS[key]
	r.mu.RUnlock()
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrUnknownEnvironment, env)
	}
	return ns, nil
}

// Compile-time assertion that *SingleClusterRegistry implements ClusterRegistry.
var _ ClusterRegistry = (*SingleClusterRegistry)(nil)
