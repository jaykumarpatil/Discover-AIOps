package validator

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/prometheus/client_golang/prometheus"
)

const (
	defaultQueueSize     = 256
	maxCapturedBodyBytes = 64 * 1024
)

type sampleItem struct {
	req        *http.Request
	routeLabel string
	statusCode int
	header     http.Header
	body       []byte
}

// AsyncResponseValidator performs non-blocking asynchronous OpenAPI response validation
// in dev/stage environments and increments aiops_contract_violations_total on drift.
type AsyncResponseValidator struct {
	env        string
	service    string
	router     routers.Router
	violations *prometheus.CounterVec
	ch         chan sampleItem
	wg         sync.WaitGroup
	closeOnce  sync.Once
	closed     bool
	mu         sync.RWMutex
}

// New creates an asynchronous OpenAPI response validator from raw OpenAPI YAML bytes.
func New(specYAML []byte, env, service string, violations *prometheus.CounterVec) (*AsyncResponseValidator, error) {
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromData(specYAML)
	if err != nil {
		return nil, fmt.Errorf("load openapi spec: %w", err)
	}
	// Strip relative servers before routing so kin-openapi matches path prefixes cleanly.
	doc.Servers = nil
	if err := doc.Validate(context.Background()); err != nil {
		return nil, fmt.Errorf("validate openapi spec: %w", err)
	}

	router, err := gorillamux.NewRouter(doc)
	if err != nil {
		return nil, fmt.Errorf("build openapi router: %w", err)
	}

	v := &AsyncResponseValidator{
		env:        env,
		service:    service,
		router:     router,
		violations: violations,
		ch:         make(chan sampleItem, defaultQueueSize),
	}
	v.wg.Add(1)
	go v.worker()
	return v, nil
}

// Close drains queued validation samples and stops the background worker.
func (v *AsyncResponseValidator) Close() {
	if v == nil {
		return
	}
	v.closeOnce.Do(func() {
		v.mu.Lock()
		v.closed = true
		close(v.ch)
		v.mu.Unlock()
		v.wg.Wait()
	})
}

// Middleware wraps an http.Handler to asynchronously validate responses without blocking callers.
func (v *AsyncResponseValidator) Middleware(routeLabel string, next http.Handler) http.Handler {
	if v == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &responseCapture{
			ResponseWriter: w,
			statusCode:     http.StatusOK,
			maxBytes:       maxCapturedBodyBytes,
		}
		next.ServeHTTP(rec, r)

		// Clone minimal request metadata so background worker never races with http.Server.
		clonedReq := r.Clone(context.Background())
		clonedReq.Body = http.NoBody
		if clonedReq.URL.Scheme == "" {
			clonedReq.URL.Scheme = "http"
		}
		if clonedReq.URL.Host == "" {
			clonedReq.URL.Host = "localhost"
		}

		v.enqueue(sampleItem{
			req:        clonedReq,
			routeLabel: routeLabel,
			statusCode: rec.statusCode,
			header:     rec.Header().Clone(),
			body:       rec.body.Bytes(),
		})
	})
}

func (v *AsyncResponseValidator) enqueue(item sampleItem) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.closed {
		return
	}
	// Drop-on-full guarantees bounded memory and <0.5ms overhead on hot paths.
	select {
	case v.ch <- item:
	default:
	}
}

func (v *AsyncResponseValidator) worker() {
	defer v.wg.Done()
	for item := range v.ch {
		v.validateOne(item)
	}
}

func (v *AsyncResponseValidator) validateOne(item sampleItem) {
	route, pathParams, err := v.router.FindRoute(item.req)
	if err != nil {
		// Unmodeled routes (e.g., /metrics, /chaos/*) are intentionally ignored.
		return
	}

	reqInput := &openapi3filter.RequestValidationInput{
		Request:    item.req,
		PathParams: pathParams,
		Route:      route,
	}
	respInput := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: reqInput,
		Status:                 item.statusCode,
		Header:                 item.header,
		Body:                   io.NopCloser(bytes.NewReader(item.body)),
		Options: &openapi3filter.Options{
			IncludeResponseStatus: true,
		},
	}

	if err := openapi3filter.ValidateResponse(context.Background(), respInput); err != nil {
		if v.violations != nil {
			v.violations.WithLabelValues(
				v.env,
				v.service,
				item.req.Method,
				item.routeLabel,
				strconv.Itoa(item.statusCode),
				classifyReason(err),
			).Inc()
		}
	}
}

func classifyReason(err error) string {
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "status is not supported"):
		return "undeclared_status"
	case strings.Contains(msg, "content-type") || strings.Contains(msg, "media type"):
		return "content_type_mismatch"
	default:
		return "schema_mismatch"
	}
}

type responseCapture struct {
	http.ResponseWriter
	statusCode int
	body       bytes.Buffer
	maxBytes   int
}

func (rc *responseCapture) WriteHeader(code int) {
	rc.statusCode = code
	rc.ResponseWriter.WriteHeader(code)
}

func (rc *responseCapture) Write(b []byte) (int, error) {
	if rc.body.Len() < rc.maxBytes {
		remaining := rc.maxBytes - rc.body.Len()
		if len(b) <= remaining {
			_, _ = rc.body.Write(b)
		} else {
			_, _ = rc.body.Write(b[:remaining])
		}
	}
	return rc.ResponseWriter.Write(b)
}
