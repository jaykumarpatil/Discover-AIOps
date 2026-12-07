package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/discover-aiops/aiops/pkg/events"
	"github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/contracts"
	"github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/train"
)

// Default durable pull consumer configuration for contract/PR webhook events.
const (
	DefaultDurableName   = "a2a-sync-agent-contracts"
	DefaultFilterSubject = "aiops.events.contracts.>"
)

// ContractPREvent is the event envelope consumed from AIOPS_EVENTS when a Gitea
// pull request touches openapi.yaml, asyncapi.yaml, or .aiops.yaml.
type ContractPREvent struct {
	EventType        string `json:"event_type"` // "contract.pr_opened" | "contract.pr_updated"
	Service          string `json:"service"`
	Owner            string `json:"owner"`
	Repo             string `json:"repo"`
	PRNumber         int64  `json:"pr_number"`
	BaseRef          string `json:"base_ref"`
	HeadRef          string `json:"head_ref"`
	HeadSHA          string `json:"head_sha"`
	OpenAPIPath      string `json:"openapi_path,omitempty"`
	BaseSpecYAML     string `json:"base_spec_yaml,omitempty"`
	RevisionSpecYAML string `json:"revision_spec_yaml,omitempty"`
	AutoSync         bool   `json:"auto_sync,omitempty"`
}

// ConsumerConfig configures the durable JetStream pull consumer.
type ConsumerConfig struct {
	Bus           events.Bus
	Coordinator   *train.Coordinator
	Durable       string
	FilterSubject string
	OnProcessed   func(ev ContractPREvent, res *train.CheckBreakingResult, err error)
}

// EventConsumer consumes PR/contract events via a durable JetStream pull consumer
// (AckExplicitPolicy, AckWait=30s, MaxDeliver=5, MaxAckPending=64).
type EventConsumer struct {
	cfg ConsumerConfig
}

// NewEventConsumer constructs an EventConsumer.
func NewEventConsumer(cfg ConsumerConfig) *EventConsumer {
	if cfg.Durable == "" {
		cfg.Durable = DefaultDurableName
	}
	if cfg.FilterSubject == "" {
		cfg.FilterSubject = DefaultFilterSubject
	}
	return &EventConsumer{cfg: cfg}
}

// Start registers the durable pull consumer on AIOPS_EVENTS and returns its Subscription.
func (c *EventConsumer) Start(ctx context.Context) (events.Subscription, error) {
	if c.cfg.Bus == nil {
		return nil, errors.New("worker: events.Bus is required")
	}
	if c.cfg.Coordinator == nil {
		return nil, errors.New("worker: train.Coordinator is required")
	}

	return c.cfg.Bus.Consume(ctx, events.ConsumerOptions{
		Stream:        events.StreamEvents,
		Durable:       c.cfg.Durable,
		FilterSubject: c.cfg.FilterSubject,
		AckWait:       events.DefaultAckWait,
		MaxDeliver:    events.DefaultMaxDeliver,
		MaxAckPending: events.DefaultMaxAckPending,
	}, c.handleMessage)
}

func (c *EventConsumer) handleMessage(ctx context.Context, msg events.ConsumerMessage) error {
	var ev ContractPREvent
	if err := json.Unmarshal(msg.Data(), &ev); err != nil {
		// Malformed payload is non-retryable: term and stop redelivery loop.
		_ = msg.Term()
		if c.cfg.OnProcessed != nil {
			c.cfg.OnProcessed(ev, nil, fmt.Errorf("worker: decode contract event: %w", err))
		}
		return nil
	}

	res, err := c.cfg.Coordinator.CheckContractBreakingChange(ctx, train.CheckBreakingRequest{
		Service:          ev.Service,
		Owner:            ev.Owner,
		Repo:             ev.Repo,
		PRNumber:         ev.PRNumber,
		BaseRef:          ev.BaseRef,
		HeadRef:          ev.HeadRef,
		HeadSHA:          ev.HeadSHA,
		OpenAPIPath:      ev.OpenAPIPath,
		BaseSpecYAML:     ev.BaseSpecYAML,
		RevisionSpecYAML: ev.RevisionSpecYAML,
	})
	if err != nil {
		// Deterministic policy rejections (TIMEOUT_BUDGET_VIOLATION) should be acked, not redelivered forever.
		var budgetErr *contracts.BudgetError
		if errors.As(err, &budgetErr) {
			if c.cfg.OnProcessed != nil {
				c.cfg.OnProcessed(ev, res, err)
			}
			return nil
		}
		if c.cfg.OnProcessed != nil {
			c.cfg.OnProcessed(ev, res, err)
		}
		return err
	}

	if ev.AutoSync && res != nil && res.HasBreaking && res.Train != nil {
		if _, syncErr := c.cfg.Coordinator.SyncDependentRepos(ctx, train.SyncDependentReposRequest{
			TrainID: res.Train.TrainID,
		}); syncErr != nil {
			if c.cfg.OnProcessed != nil {
				c.cfg.OnProcessed(ev, res, syncErr)
			}
			return syncErr
		}
	}

	if c.cfg.OnProcessed != nil {
		c.cfg.OnProcessed(ev, res, nil)
	}
	return nil
}
