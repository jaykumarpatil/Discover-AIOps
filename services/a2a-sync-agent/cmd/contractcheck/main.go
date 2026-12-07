// Command contractcheck validates services/a2a-sync-agent/.aiops.yaml schema,
// timeout/retry budgets, and (when present) OpenAPI subset compatibility.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/contracts"
)

func main() {
	manifestPath := ".aiops.yaml"
	if len(os.Args) > 1 {
		manifestPath = os.Args[1]
	}

	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "contract-check: read %s: %v\n", manifestPath, err)
		os.Exit(1)
	}

	m, err := contracts.ParseManifest(raw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "contract-check: invalid %s: %v\n", manifestPath, err)
		os.Exit(1)
	}

	rep, err := contracts.EvaluateManifestBudgets(m)
	if err != nil {
		fmt.Fprintf(os.Stderr, "contract-check: budget violation in %s: %v\n", manifestPath, err)
		os.Exit(1)
	}

	if m.Contracts.OpenAPI != "" {
		specBytes, err := os.ReadFile(m.Contracts.OpenAPI)
		if err != nil {
			fmt.Fprintf(os.Stderr, "contract-check: read %s: %v\n", m.Contracts.OpenAPI, err)
			os.Exit(1)
		}
		if err := contracts.ValidateOpenAPISubset(context.Background(), specBytes); err != nil {
			fmt.Fprintf(os.Stderr, "contract-check: invalid OpenAPI %s: %v\n", m.Contracts.OpenAPI, err)
			os.Exit(1)
		}
	}

	fmt.Printf("contract-check OK: service=%s apiVersion=%s inbound_timeout_ms=%d max_amplification=%d\n",
		m.Service.Name, m.APIVersion, m.EffectiveInboundTimeoutMS(), rep.MaxAmplification)
}
