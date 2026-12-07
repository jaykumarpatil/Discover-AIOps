package telemetry

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
)

// Metrics holds Prometheus metrics for go-gateway-svc on an isolated registry.
type Metrics struct {
	Registry           *prometheus.Registry
	ContractViolations *prometheus.CounterVec
	HTTPRequestsTotal  *prometheus.CounterVec
	HTTPRequestLatency *prometheus.HistogramVec
	ChaosInjectedTotal *prometheus.CounterVec
}

// NewMetrics creates and registers all go-gateway-svc Prometheus collectors.
func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)

	m := &Metrics{
		Registry: reg,
		ContractViolations: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "aiops_contract_violations_total",
				Help: "Total number of runtime OpenAPI response contract violations detected in dev/stage.",
			},
			[]string{"env", "service", "method", "route", "status", "reason"},
		),
		HTTPRequestsTotal: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "http_server_requests_total",
				Help: "Total HTTP requests handled by go-gateway-svc.",
			},
			[]string{"method", "route", "status"},
		),
		HTTPRequestLatency: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "http_server_request_duration_seconds",
				Help:    "HTTP request latency in seconds.",
				Buckets: prometheus.DefBuckets,
			},
			[]string{"method", "route"},
		),
		ChaosInjectedTotal: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "aiops_chaos_injected_total",
				Help: "Total number of non-prod chaos fault injections triggered.",
			},
			[]string{"env", "fault"},
		),
	}

	reg.MustRegister(
		m.ContractViolations,
		m.HTTPRequestsTotal,
		m.HTTPRequestLatency,
		m.ChaosInjectedTotal,
	)
	return m
}

// Handler returns the Prometheus HTTP handler bound to this Metrics registry.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{})
}

// InitTracer configures OpenTelemetry with W3C TraceContext + Baggage propagation.
// When otlpEndpoint is empty, it initializes a local SDK TracerProvider without remote export.
func InitTracer(ctx context.Context, serviceName, appEnv, otlpEndpoint string) (func(context.Context) error, error) {
	res, err := resource.New(
		ctx,
		resource.WithAttributes(
			semconv.ServiceName(serviceName),
			attribute.String("deployment.environment.name", appEnv),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("create otel resource: %w", err)
	}

	opts := []sdktrace.TracerProviderOption{
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	}

	if endpoint := strings.TrimSpace(otlpEndpoint); endpoint != "" {
		clean := strings.TrimPrefix(strings.TrimPrefix(endpoint, "http://"), "https://")
		exp, err := otlptracegrpc.New(
			ctx,
			otlptracegrpc.WithEndpoint(clean),
			otlptracegrpc.WithInsecure(),
			otlptracegrpc.WithTimeout(3*time.Second),
		)
		if err != nil {
			return nil, fmt.Errorf("create otlp trace exporter: %w", err)
		}
		opts = append(opts, sdktrace.WithBatcher(exp))
	}

	tp := sdktrace.NewTracerProvider(opts...)
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	return tp.Shutdown, nil
}
