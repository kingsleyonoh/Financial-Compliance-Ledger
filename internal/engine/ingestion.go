// Package engine contains the business logic processors for the
// Financial Compliance Ledger: event ingestion, escalation evaluation,
// and RAG feed synchronization.
package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/rs/zerolog"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/config"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/store"
)

// maxDeliveryAttempts is the threshold after which a message is dead-lettered.
const maxDeliveryAttempts = 3

// Ingestion consumes discrepancy events from NATS JetStream, validates
// them, creates discrepancy records, and appends ledger events.
type Ingestion struct {
	nc               *nats.Conn
	js               nats.JetStreamContext
	sub              *nats.Subscription
	discrepancyStore *store.DiscrepancyStore
	eventStore       *store.EventStore
	pool             *pgxpool.Pool
	logger           zerolog.Logger
	subject          string
	consumerName     string

	mu     sync.RWMutex
	ctx    context.Context
	cancel context.CancelFunc
}

// NewIngestion creates a new Ingestion consumer. It fails closed if NATSURL
// is unset so standalone mode never attempts an implicit localhost connection.
func NewIngestion(
	cfg *config.Config,
	discrepancyStore *store.DiscrepancyStore,
	eventStore *store.EventStore,
	pool *pgxpool.Pool,
	logger zerolog.Logger,
) (*Ingestion, error) {
	natsURL := strings.TrimSpace(cfg.NATSURL)
	if natsURL == "" {
		return nil, fmt.Errorf("ingestion.New: NATS_URL is not configured (disabled)")
	}

	opts := []nats.Option{
		nats.Name("compliance-ledger-ingestion"),
		nats.Timeout(5 * time.Second),
	}
	if cfg.NATSToken != "" {
		opts = append(opts, nats.Token(cfg.NATSToken))
	}

	nc, err := nats.Connect(natsURL, opts...)
	if err != nil {
		return nil, fmt.Errorf("ingestion.New: connect to NATS: %s",
			config.SanitizeError(err, cfg.NATSToken))
	}

	js, err := nc.JetStream()
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("ingestion.New: get JetStream context: %s",
			config.SanitizeError(err, cfg.NATSToken))
	}

	// Ensure a JetStream stream exists covering our subject. If any stream
	// already covers cfg.NATSSubject, reuse it; otherwise create RECON.
	if _, streamErr := js.StreamNameBySubject(cfg.NATSSubject); streamErr != nil {
		if _, addErr := js.AddStream(&nats.StreamConfig{
			Name:     "RECON",
			Subjects: []string{cfg.NATSSubject},
		}); addErr != nil {
			if _, infoErr := js.StreamInfo("RECON"); infoErr != nil {
				nc.Close()
				return nil, fmt.Errorf("ingestion.New: ensure stream: %s",
					config.SanitizeError(addErr, cfg.NATSToken))
			}
		}
	}

	return &Ingestion{
		nc:               nc,
		js:               js,
		discrepancyStore: discrepancyStore,
		eventStore:       eventStore,
		pool:             pool,
		logger:           logger.With().Str("component", "ingestion").Logger(),
		subject:          cfg.NATSSubject,
		consumerName:     cfg.NATSConsumerName,
		ctx:              context.Background(),
	}, nil
}

// Start begins consuming messages from the configured NATS subject.
// Propagates ctx cancellation into all message handler DB operations.
func (ing *Ingestion) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	ing.mu.Lock()
	ing.ctx = runCtx
	ing.cancel = cancel
	ing.mu.Unlock()

	sub, err := ing.js.Subscribe(
		ing.subject,
		ing.handleMessage,
		nats.Durable(ing.consumerName),
		nats.ManualAck(),
		nats.AckWait(nats.DefaultTimeout),
	)
	if err != nil {
		cancel()
		return fmt.Errorf("ingestion.Start: subscribe: %w", err)
	}

	ing.mu.Lock()
	ing.sub = sub
	ing.mu.Unlock()

	ing.logger.Info().
		Str("subject", ing.subject).
		Str("consumer", ing.consumerName).
		Msg("ingestion started")
	return nil
}

// Stop cancels in-flight handler contexts, drains the subscription,
// and closes the NATS connection.
func (ing *Ingestion) Stop() error {
	ing.mu.Lock()
	cancel := ing.cancel
	sub := ing.sub
	ing.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if sub != nil {
		if err := sub.Drain(); err != nil {
			ing.logger.Warn().Err(err).Msg("failed to drain subscription")
		}
	}
	if ing.nc != nil {
		if err := ing.nc.Drain(); err != nil {
			return fmt.Errorf("ingestion.Stop: drain: %w", err)
		}
	}
	ing.logger.Info().Msg("ingestion stopped")
	return nil
}

// baseContext returns the active lifecycle context for message handlers.
func (ing *Ingestion) baseContext() context.Context {
	ing.mu.RLock()
	ctx := ing.ctx
	ing.mu.RUnlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// handleMessage processes a single NATS message through the ingestion
// pipeline: parse, validate, deduplicate, persist.
func (ing *Ingestion) handleMessage(msg *nats.Msg) {
	// Check delivery count for dead-letter handling
	if ing.shouldDeadLetter(msg) {
		return
	}

	// Parse envelope
	var env ingestEnvelope
	if err := json.Unmarshal(msg.Data, &env); err != nil {
		ing.logger.Warn().Err(err).Msg("malformed JSON, rejecting message")
		_ = msg.Nak()
		return
	}

	// Validate envelope required fields
	if err := env.validate(); err != nil {
		ing.logger.Warn().Err(err).Msg("invalid envelope, rejecting message")
		_ = msg.Nak()
		return
	}

	// Validate payload required fields
	if err := env.Payload.validate(); err != nil {
		ing.logger.Warn().
			Err(err).
			Str("tenant_id", env.TenantID).
			Msg("invalid payload, rejecting message")
		_ = msg.Nak()
		return
	}

	// Validate tenant exists and is active
	if err := ing.validateTenant(msg, env.TenantID); err != nil {
		return // validateTenant already handled NAK
	}

	// Check for duplicate external_id (idempotent skip)
	if ing.isDuplicate(msg, env.TenantID, env.Payload.ExternalID) {
		return // isDuplicate already ACK'd or NAK'd on DB error
	}

	// Create discrepancy and append ledger event
	ing.persistDiscrepancy(msg, &env)
}
