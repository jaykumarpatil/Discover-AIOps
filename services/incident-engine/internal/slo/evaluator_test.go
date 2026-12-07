package slo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	"github.com/discover-aiops/aiops/pkg/telemetry"
)

func TestSLOEvaluator_PausesBlankAndDetachedRepos_AlertsActive(t *testing.T) {
	ctx := context.Background()
	bus := events.NewMemoryMock()
	if err := bus.EnsureTopology(ctx); err != nil {
		t.Fatalf("EnsureTopology: %v", err)
	}

	// Seed repo lifecycle states in aiops_repos KV.
	seedRepo := func(owner, repo, state string) {
		raw, _ := json.Marshal(RepoKVRecord{Owner: owner, Repo: repo, State: state})
		if _, err := bus.Put(ctx, events.BucketRepos, events.RepoKey(owner, repo), raw); err != nil {
			t.Fatalf("seed repo %s/%s: %v", owner, repo, err)
		}
	}
	seedRepo("admin", "new-blank-svc", RepoStateBlank)
	seedRepo("admin", "old-detached-svc", RepoStateDetached)
	seedRepo("admin", "python-ml-risk-svc", RepoStateActive)

	// VictoriaMetrics mock always reporting severe 5% error rate (50x burn rate on 99.9% SLO).
	vmCalls := 0
	vmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vmCalls++
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data": map[string]any{
				"resultType": "vector",
				"result": []map[string]any{
					{
						"metric": map[string]string{"service_name": "any"},
						"value":  []any{float64(time.Now().Unix()), "0.05"},
					},
				},
			},
		})
	}))
	defer vmSrv.Close()

	prom := telemetry.NewPromClient(vmSrv.URL, vmSrv.Client())
	eval := NewEvaluator(telemetry.NewSLOEvaluator(prom, nil), bus)

	// 1. Blank repo MUST be paused with ZERO alerts and ZERO PromQL queries!
	blankOut, err := eval.EvaluateTarget(ctx, Target{Owner: "admin", Repo: "new-blank-svc", Service: "new-blank-svc", Env: "dev"})
	if err != nil {
		t.Fatalf("EvaluateTarget blank: %v", err)
	}
	if !blankOut.Paused || blankOut.Alert != nil {
		t.Fatalf("blank repo must be paused with nil alert, got %+v", blankOut)
	}

	// 2. Detached repo MUST be paused with ZERO alerts!
	detOut, err := eval.EvaluateTarget(ctx, Target{Owner: "admin", Repo: "old-detached-svc", Service: "old-detached-svc", Env: "dev"})
	if err != nil {
		t.Fatalf("EvaluateTarget detached: %v", err)
	}
	if !detOut.Paused || detOut.Alert != nil {
		t.Fatalf("detached repo must be paused with nil alert, got %+v", detOut)
	}
	if vmCalls != 0 {
		t.Fatalf("expected 0 VictoriaMetrics queries for paused repos, got %d", vmCalls)
	}

	// 3. Synthetic prober MUST also pause blank and detached repos!
	for _, repo := range []string{"new-blank-svc", "old-detached-svc"} {
		alert, paused, pErr := eval.EvaluateProbeResult(ctx, telemetry.ProbeResult{
			Env:        "dev",
			Owner:      "admin",
			Repo:       repo,
			URL:        "https://dev.demo.test/" + repo + "/livez",
			Up:         false,
			StatusCode: 503,
			Error:      "connection refused",
		})
		if pErr != nil {
			t.Fatalf("EvaluateProbeResult(%s): %v", repo, pErr)
		}
		if !paused || alert != nil {
			t.Fatalf("expected paused=true & alert=nil for %s, got paused=%v alert=%+v", repo, paused, alert)
		}
	}

	// 4. Active repo triggers fast-burn SLO alert & synthetic alert!
	actOut, err := eval.EvaluateTarget(ctx, Target{
		Owner:              "admin",
		Repo:               "python-ml-risk-svc",
		Service:            "python-ml-risk-svc",
		Env:                "dev",
		AvailabilityTarget: 0.999,
	})
	if err != nil {
		t.Fatalf("EvaluateTarget active: %v", err)
	}
	if actOut.Paused || actOut.Alert == nil {
		t.Fatalf("expected active repo to trigger SLO alert, got %+v", actOut)
	}
	if actOut.Alert.SignalType != "slo_fast_burn" || actOut.Alert.Severity != "critical" {
		t.Fatalf("unexpected active alert: %+v", actOut.Alert)
	}

	probeAlert, paused, err := eval.EvaluateProbeResult(ctx, telemetry.ProbeResult{
		Env:        "dev",
		Owner:      "admin",
		Repo:       "python-ml-risk-svc",
		URL:        "https://dev.demo.test/python-ml-risk-svc/livez",
		Up:         false,
		StatusCode: 500,
	})
	if err != nil || paused || probeAlert == nil || probeAlert.SignalType != "synthetic_down" {
		t.Fatalf("expected synthetic_down alert for active repo, got paused=%v alert=%+v err=%v", paused, probeAlert, err)
	}
}
