package config

import (
	"testing"
	"time"
)

func TestLoadFromEnvDefaultsAndOverrides(t *testing.T) {
	t.Setenv("AIOPS_BASE_DOMAIN", "")
	t.Setenv("AIOPS_PROFILE", "")
	t.Setenv("AIOPS_UI_PORT", "")
	t.Setenv("PORT", "")
	t.Setenv("AIOPS_COOKIE_INSECURE", "")

	def := LoadFromEnv()
	if def.BaseDomain != DefaultBaseDomain {
		t.Fatalf("expected default base domain %q, got %q", DefaultBaseDomain, def.BaseDomain)
	}
	if def.Port != DefaultPort {
		t.Fatalf("expected default port %d, got %d", DefaultPort, def.Port)
	}
	if def.NATSURL != "nats://nats.messaging.svc.cluster.local:4222" {
		t.Fatalf("expected canonical NATS URL nats://nats.messaging.svc.cluster.local:4222, got %q", def.NATSURL)
	}
	if def.AllowInsecureCookie {
		t.Fatal("expected AllowInsecureCookie to default false")
	}
	if def.DeadManCheckInterval != 5*time.Second || def.DeadManStaleThreshold != 30*time.Second {
		t.Fatalf("unexpected deadman timings: %v / %v", def.DeadManCheckInterval, def.DeadManStaleThreshold)
	}
	if def.SSEKeepaliveInterval != 15*time.Second {
		t.Fatalf("unexpected SSE keepalive: %v", def.SSEKeepaliveInterval)
	}

	t.Setenv("AIOPS_BASE_DOMAIN", "https://Ops.Internal/")
	t.Setenv("AIOPS_PROFILE", "lite")
	t.Setenv("AIOPS_UI_PORT", "9084")
	t.Setenv("AIOPS_COOKIE_INSECURE", "true")

	ovr := LoadFromEnv()
	if ovr.BaseDomain != "ops.internal" {
		t.Fatalf("expected sanitized base domain ops.internal, got %q", ovr.BaseDomain)
	}
	if ovr.Profile != "lite" || ovr.Port != 9084 || !ovr.AllowInsecureCookie {
		t.Fatalf("unexpected overrides: %+v", ovr)
	}

	ui := ovr.BuildUIConfig(AuthStatus{Authenticated: true, OperatorID: "jay"})
	if ui.GiteaURL != "https://gitea.ops.internal" ||
		ui.CodeURL != "https://code.ops.internal" ||
		ui.GrafanaURL != "https://grafana.ops.internal" ||
		ui.EnvURLs.Prod != "https://prod.ops.internal" ||
		ui.GrafanaDashboards.RolloutProgress != DashboardRolloutProgress ||
		ui.GrafanaDashboards.LokiLogs != DashboardLokiLogs ||
		ui.GrafanaDashboards.NetworkTraffic != DashboardNetworkTraffic ||
		ui.GrafanaDashboards.ContractHealth != DashboardContractHealth ||
		!ui.AuthStatus.Authenticated || ui.AuthStatus.OperatorID != "jay" {
		t.Fatalf("unexpected UIConfig: %+v", ui)
	}
}
