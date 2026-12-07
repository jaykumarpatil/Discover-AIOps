package chaos

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

const (
	maxLeakGoroutines = 128
	maxLeakMB         = 64
	maxLatencyMS      = 5000
)

// Controller manages non-prod chaos fault injection state.
// Per 3-Layer prod Chaos Exclusion (Layer 2), RegisterRoutes MUST NEVER be called when APP_ENV == "prod".
type Controller struct {
	env     string
	counter *prometheus.CounterVec
	exitFn  func(int)

	mu              sync.Mutex
	injectError     bool
	injectedLatency time.Duration
	leakedBuffers   [][]byte
	leakStopChs     []chan struct{}
}

// NewController constructs a chaos controller for dev/stage environments.
func NewController(env string, counter *prometheus.CounterVec, exitFn func(int)) *Controller {
	return &Controller{
		env:     env,
		counter: counter,
		exitFn:  exitFn,
	}
}

// RegisterRoutes mounts /chaos/* handlers on mux. Call ONLY when !cfg.IsProd().
func (c *Controller) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/chaos/error", c.handleError)
	mux.HandleFunc("/chaos/500", c.handleError)
	mux.HandleFunc("/chaos/latency", c.handleLatency)
	mux.HandleFunc("/chaos/leak", c.handleLeak)
	mux.HandleFunc("/chaos/oom", c.handleLeak)
	mux.HandleFunc("/chaos/crash", c.handleCrash)
	mux.HandleFunc("/chaos/reset", c.handleReset)
}

// ApplyFaults checks active persistent chaos state (latency / error) for business endpoints.
func (c *Controller) ApplyFaults(w http.ResponseWriter) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	delay := c.injectedLatency
	errMode := c.injectError
	c.mu.Unlock()

	if delay > 0 {
		time.Sleep(delay)
	}
	if errMode {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": "injected chaos HTTP 500 failure",
			"code":  "CHAOS_INJECTED_500",
		})
		return true
	}
	return false
}

// Reset stops all leaked goroutines, frees allocated leak buffers, and clears active fault flags.
func (c *Controller) Reset() (releasedGoroutines, releasedMB int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.injectError = false
	c.injectedLatency = 0
	releasedGoroutines = len(c.leakStopChs)
	for _, ch := range c.leakStopChs {
		close(ch)
	}
	c.leakStopChs = nil
	releasedMB = len(c.leakedBuffers)
	c.leakedBuffers = nil
	return releasedGoroutines, releasedMB
}

// Stats returns current active leak counts for tests and observability.
func (c *Controller) Stats() (goroutines, mb int, errEnabled bool, latency time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.leakStopChs), len(c.leakedBuffers), c.injectError, c.injectedLatency
}

func (c *Controller) handleError(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Persistent bool `json:"persistent"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	c.record("error")
	if req.Persistent {
		c.mu.Lock()
		c.injectError = true
		c.mu.Unlock()
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusInternalServerError)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":     "injected",
		"fault":      "http_500",
		"persistent": req.Persistent,
		"env":        c.env,
	})
}

func (c *Controller) handleLatency(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		MS         int  `json:"ms"`
		Persistent bool `json:"persistent"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.MS <= 0 {
		req.MS = 100
	}
	if req.MS > maxLatencyMS {
		req.MS = maxLatencyMS
	}

	delay := time.Duration(req.MS) * time.Millisecond
	c.record("latency")
	if req.Persistent {
		c.mu.Lock()
		c.injectedLatency = delay
		c.mu.Unlock()
	} else {
		time.Sleep(delay)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":     "injected",
		"fault":      "latency",
		"delay_ms":   req.MS,
		"persistent": req.Persistent,
		"env":        c.env,
	})
}

func (c *Controller) handleLeak(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Goroutines int `json:"goroutines"`
		MB         int `json:"mb"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.Goroutines <= 0 && req.MB <= 0 {
		req.Goroutines = 8
		req.MB = 2
	}

	c.record("leak")

	c.mu.Lock()
	addedGoroutines := 0
	for i := 0; i < req.Goroutines && len(c.leakStopChs) < maxLeakGoroutines; i++ {
		stop := make(chan struct{})
		c.leakStopChs = append(c.leakStopChs, stop)
		addedGoroutines++
		go func(done <-chan struct{}) {
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-done:
					return
				case <-ticker.C:
				}
			}
		}(stop)
	}

	addedMB := 0
	for i := 0; i < req.MB && len(c.leakedBuffers) < maxLeakMB; i++ {
		buf := make([]byte, 1024*1024)
		// Touch pages sparsely so RSS registers for pprof heap profiling.
		for j := 0; j < len(buf); j += 4096 {
			buf[j] = 1
		}
		c.leakedBuffers = append(c.leakedBuffers, buf)
		addedMB++
	}
	totalG := len(c.leakStopChs)
	totalMB := len(c.leakedBuffers)
	c.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":            "injected",
		"fault":             "leak",
		"added_goroutines":  addedGoroutines,
		"added_mb":          addedMB,
		"active_goroutines": totalG,
		"active_mb":         totalMB,
		"env":               c.env,
	})
}

func (c *Controller) handleCrash(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	c.record("crash")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": "crashing",
		"fault":  "crash",
		"env":    c.env,
	})
	if c.exitFn != nil {
		go func() {
			time.Sleep(10 * time.Millisecond)
			c.exitFn(1)
		}()
	}
}

func (c *Controller) handleReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	g, mb := c.Reset()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":              "reset",
		"released_goroutines": g,
		"released_mb":         mb,
		"env":                 c.env,
	})
}

func (c *Controller) record(fault string) {
	if c.counter != nil {
		c.counter.WithLabelValues(c.env, fault).Inc()
	}
}
