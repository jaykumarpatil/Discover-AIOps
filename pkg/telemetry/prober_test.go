package telemetry

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func newSelfSignedTLSServer(t *testing.T, validFor time.Duration, handler http.Handler) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ecdsa key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(validFor),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)

	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{{
			Certificate: [][]byte{der},
			PrivateKey:  priv,
		}},
	}
	srv.StartTLS()
	return srv, pool
}

func TestSyntheticProberMetricsAndTLSExpiry(t *testing.T) {
	var hits atomic.Int32
	srv, pool := newSelfSignedTLSServer(t, 45*24*time.Hour, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/fail" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer srv.Close()

	reg := prometheus.NewRegistry()
	prober := NewSyntheticProber(
		WithProbeInterval(30*time.Second),
		WithProbeRegistry(reg),
		WithProbeTLSConfig(&tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}),
	)

	if prober.Interval() != 30*time.Second {
		t.Fatalf("Interval() = %v, want 30s", prober.Interval())
	}

	okTarget := ProbeTarget{
		ID:    "prod/admin/go-gateway-svc",
		Env:   "prod",
		Owner: "admin",
		Repo:  "go-gateway-svc",
		URL:   srv.URL + "/livez",
		State: TargetStateActive,
	}
	failTarget := ProbeTarget{
		ID:    "stage/admin/node-orders-svc",
		Env:   "stage",
		Owner: "admin",
		Repo:  "node-orders-svc",
		URL:   srv.URL + "/fail",
		State: TargetStateActive,
	}
	blankTarget := ProbeTarget{
		ID:    "dev/admin/blank-repo",
		Env:   "dev",
		Owner: "admin",
		Repo:  "blank-repo",
		URL:   srv.URL + "/should-not-hit",
		State: TargetStateBlank,
	}
	detachedTarget := ProbeTarget{
		ID:    "dev/admin/detached-repo",
		Env:   "dev",
		Owner: "admin",
		Repo:  "detached-repo",
		URL:   srv.URL + "/should-not-hit",
		State: TargetStateDetached,
	}

	prober.AddOrUpdateTarget(okTarget)
	prober.AddOrUpdateTarget(failTarget)
	prober.AddOrUpdateTarget(blankTarget)
	prober.AddOrUpdateTarget(detachedTarget)

	results := prober.RunOnce(context.Background())
	if len(results) != 2 {
		t.Fatalf("expected 2 active probe results (blank/detached skipped), got %d", len(results))
	}
	if hits.Load() != 2 {
		t.Fatalf("expected exactly 2 HTTP hits, got %d", hits.Load())
	}

	okRes, found := prober.LastResult(okTarget.ID)
	if !found || !okRes.Up || !okRes.HasTLS {
		t.Fatalf("unexpected healthy probe result: found=%v res=%+v", found, okRes)
	}
	if math.Abs(okRes.TLSCertExpiryDays-45.0) > 0.2 {
		t.Errorf("TLSCertExpiryDays = %v, want ~45.0", okRes.TLSCertExpiryDays)
	}
	if okRes.TotalLatency <= 0 || okRes.TLSLatency <= 0 {
		t.Errorf("expected positive TLS and Total latencies, got tls=%v total=%v", okRes.TLSLatency, okRes.TotalLatency)
	}

	// Verify exported Prometheus gauges.
	if up := testutil.ToFloat64(prober.upGauge.WithLabelValues("prod", "admin", "go-gateway-svc", okTarget.URL)); up != 1 {
		t.Errorf("aiops_synthetic_up for healthy target = %v, want 1", up)
	}
	if up := testutil.ToFloat64(prober.upGauge.WithLabelValues("stage", "admin", "node-orders-svc", failTarget.URL)); up != 0 {
		t.Errorf("aiops_synthetic_up for failing target = %v, want 0", up)
	}
	if expDays := testutil.ToFloat64(prober.tlsExpGauge.WithLabelValues("prod", "admin", "go-gateway-svc", okTarget.URL)); math.Abs(expDays-45.0) > 0.2 {
		t.Errorf("aiops_tls_cert_expiry_days = %v, want ~45.0", expDays)
	}
	if ttfb := testutil.ToFloat64(prober.latencyGauge.WithLabelValues("prod", "admin", "go-gateway-svc", okTarget.URL, "ttfb")); ttfb < 0 {
		t.Errorf("aiops_synthetic_latency_seconds(ttfb) = %v, want >= 0", ttfb)
	}

	// Pause and verify blank/detached transition removes stale series and skips further probes.
	prober.PauseTarget(failTarget.ID)
	prober.SetTargetState(okTarget.ID, TargetStateDetached)
	resAfterPause := prober.RunOnce(context.Background())
	if len(resAfterPause) != 0 {
		t.Fatalf("expected 0 active probes after pausing/detaching all targets, got %d", len(resAfterPause))
	}

	// Resume and test Run(ctx) loop shutdown.
	prober.ResumeTarget(okTarget.ID)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		prober.Run(ctx)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	<-done
}
