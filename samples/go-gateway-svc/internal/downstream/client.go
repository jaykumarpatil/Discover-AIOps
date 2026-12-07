package downstream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/discover-aiops/go-gateway-svc/internal/config"
)

// Order represents an order payload exchanged with node-orders-svc.
type Order struct {
	OrderID      string            `json:"order_id"`
	CustomerID   string            `json:"customer_id"`
	SKU          string            `json:"sku"`
	Quantity     int               `json:"quantity"`
	AmountCents  int               `json:"amount_cents"`
	Currency     string            `json:"currency,omitempty"`
	Status       string            `json:"status"`
	RiskScore    float64           `json:"risk_score,omitempty"`
	RiskDecision string            `json:"risk_decision,omitempty"`
	Links        map[string]string `json:"links,omitempty"`
}

// OrdersResponse mirrors node-orders-svc GET /orders.
type OrdersResponse struct {
	Orders []Order `json:"orders"`
	Count  int     `json:"count"`
}

// CreateOrderRequest is sent to node-orders-svc POST /orders.
type CreateOrderRequest struct {
	CustomerID  string `json:"customer_id"`
	SKU         string `json:"sku"`
	Quantity    int    `json:"quantity"`
	AmountCents int    `json:"amount_cents"`
	Currency    string `json:"currency"`
}

// InventoryItem mirrors java-inventory-svc GET /inventory/{sku}.
type InventoryItem struct {
	SKU            string `json:"sku"`
	AvailableStock int    `json:"available_stock"`
	Reserved       int    `json:"reserved,omitempty"`
	Status         string `json:"status,omitempty"`
}

// Client calls node-orders-svc and java-inventory-svc with OTel traceparent + baggage propagation.
type Client struct {
	cfg        config.Config
	httpClient *http.Client
}

// NewClient constructs a downstream HTTP client instrumented with otelhttp.
func NewClient(cfg config.Config, baseTransport http.RoundTripper) *Client {
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	return &Client{
		cfg: cfg,
		httpClient: &http.Client{
			Transport: otelhttp.NewTransport(baseTransport),
		},
	}
}

// CheckHealth probes a downstream service's /livez endpoint.
func (c *Client) CheckHealth(ctx context.Context, baseURL string, timeout time.Duration) error {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, baseURL+"/livez", nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 400 {
		return fmt.Errorf("downstream health status %d", resp.StatusCode)
	}
	return nil
}

// ListOrders calls node-orders-svc GET /orders with bounded retries.
func (c *Client) ListOrders(ctx context.Context) (*OrdersResponse, error) {
	body, status, err := c.doWithRetry(
		ctx,
		http.MethodGet,
		c.cfg.OrdersServiceURL+"/orders",
		nil,
		c.cfg.OrdersTimeout,
		c.cfg.OrdersMaxRetries,
		c.cfg.OrdersBackoff,
	)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("node-orders-svc returned HTTP %d: %s", status, string(body))
	}
	var out OrdersResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode node-orders-svc response: %w", err)
	}
	if out.Orders == nil {
		out.Orders = []Order{}
	}
	return &out, nil
}

// CreateOrder calls node-orders-svc POST /orders with bounded retries.
func (c *Client) CreateOrder(ctx context.Context, req CreateOrderRequest) (*Order, int, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, 0, err
	}
	body, status, err := c.doWithRetry(
		ctx,
		http.MethodPost,
		c.cfg.OrdersServiceURL+"/orders",
		payload,
		c.cfg.OrdersTimeout,
		c.cfg.OrdersMaxRetries,
		c.cfg.OrdersBackoff,
	)
	if err != nil {
		return nil, status, err
	}
	if status == http.StatusConflict {
		return nil, status, fmt.Errorf("order rejected by downstream: %s", string(body))
	}
	if status >= 400 {
		return nil, status, fmt.Errorf("node-orders-svc returned HTTP %d: %s", status, string(body))
	}
	var out Order
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, status, fmt.Errorf("decode created order: %w", err)
	}
	return &out, status, nil
}

// GetInventory calls java-inventory-svc GET /inventory/{sku} with bounded retries.
func (c *Client) GetInventory(ctx context.Context, sku string) (*InventoryItem, int, error) {
	endpoint := c.cfg.InventoryServiceURL + "/inventory/" + url.PathEscape(sku)
	body, status, err := c.doWithRetry(
		ctx,
		http.MethodGet,
		endpoint,
		nil,
		c.cfg.InventoryTimeout,
		c.cfg.InventoryMaxRetries,
		c.cfg.InventoryBackoff,
	)
	if err != nil {
		return nil, status, err
	}
	if status == http.StatusNotFound {
		return &InventoryItem{SKU: sku, AvailableStock: 0, Status: "not_found"}, status, nil
	}
	if status >= 400 {
		return nil, status, fmt.Errorf("java-inventory-svc returned HTTP %d: %s", status, string(body))
	}
	// Support both `available_stock` and `available`/`quantity` fields for polyglot tolerance.
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, status, fmt.Errorf("decode inventory response: %w", err)
	}
	item := &InventoryItem{SKU: sku, Status: "ok"}
	if s, ok := raw["sku"].(string); ok && s != "" {
		item.SKU = s
	}
	for _, k := range []string{"available_stock", "available", "quantity", "stock"} {
		if v, ok := raw[k].(float64); ok {
			item.AvailableStock = int(v)
			break
		}
	}
	return item, status, nil
}

func (c *Client) doWithRetry(
	ctx context.Context,
	method, targetURL string,
	payload []byte,
	timeout time.Duration,
	maxRetries int,
	backoff time.Duration,
) ([]byte, int, error) {
	if maxRetries < 0 {
		maxRetries = 0
	}
	var lastErr error
	var lastStatus int

	attempts := 1 + maxRetries
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 && backoff > 0 {
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, 0, ctx.Err()
			case <-timer.C:
			}
		}

		reqCtx, cancel := context.WithTimeout(ctx, timeout)
		var bodyReader io.Reader
		if payload != nil {
			bodyReader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(reqCtx, method, targetURL, bodyReader)
		if err != nil {
			cancel()
			return nil, 0, err
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Accept", "application/json")

		resp, err := c.httpClient.Do(req)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}

		respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		cancel()
		if readErr != nil {
			lastErr = readErr
			continue
		}

		lastStatus = resp.StatusCode
		// Only retry transient 5xx responses; never retry 4xx client/business rejections.
		if resp.StatusCode >= 500 && attempt < attempts-1 {
			lastErr = fmt.Errorf("transient downstream HTTP %d", resp.StatusCode)
			continue
		}
		return respBody, resp.StatusCode, nil
	}

	return nil, lastStatus, lastErr
}
