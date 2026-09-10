package consumer

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/livento/livento/pkg/eventbus"
)

const (
	topicStateIdle       = "idle"
	topicStateRunning    = "running"
	topicStateRestarting = "restarting"
	topicStateStopped    = "stopped"
	topicStateFailed     = "failed"
)

type TopicConsumer interface {
	Start(ctx context.Context) error
	Close() error
}

type ConsumerFactory func(topic string, handler eventbus.MessageHandler) TopicConsumer

type SubscriberOptions struct {
	Enabled        bool
	Topics         []string
	Factory        ConsumerFactory
	Relay          *Relay
	RestartBackoff time.Duration
	Logger         *slog.Logger
}

type Subscriber struct {
	enabled        bool
	topics         []string
	factory        ConsumerFactory
	relay          *Relay
	restartBackoff time.Duration
	logger         *slog.Logger

	mu        sync.RWMutex
	consumers map[string]TopicConsumer
	stats     SubscriberStats
}

type SubscriberStats struct {
	Enabled    bool                  `json:"enabled"`
	Topics     map[string]TopicStats `json:"topics"`
	Received   uint64                `json:"received"`
	Relayed    uint64                `json:"relayed"`
	Invalid    uint64                `json:"invalid"`
	Duplicates uint64                `json:"duplicates"`
	Failed     uint64                `json:"failed"`
	Dropped    uint64                `json:"dropped"`
}

type TopicStats struct {
	Topic           string    `json:"topic"`
	State           string    `json:"state"`
	Received        uint64    `json:"received"`
	Relayed         uint64    `json:"relayed"`
	Invalid         uint64    `json:"invalid"`
	Duplicates      uint64    `json:"duplicates"`
	Failed          uint64    `json:"failed"`
	Dropped         uint64    `json:"dropped"`
	RestartCount    uint64    `json:"restart_count"`
	LastEventID     string    `json:"last_event_id,omitempty"`
	LastEventType   string    `json:"last_event_type,omitempty"`
	LastError       string    `json:"last_error,omitempty"`
	LastReceivedAt  time.Time `json:"last_received_at,omitempty"`
	LastRelayedAt   time.Time `json:"last_relayed_at,omitempty"`
	LastStateChange time.Time `json:"last_state_change,omitempty"`
}

func NewSubscriber(opts SubscriberOptions) *Subscriber {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	if opts.RestartBackoff <= 0 {
		opts.RestartBackoff = 2 * time.Second
	}

	stats := SubscriberStats{
		Enabled: opts.Enabled,
		Topics:  make(map[string]TopicStats, len(opts.Topics)),
	}
	for _, topic := range opts.Topics {
		stats.Topics[topic] = TopicStats{
			Topic:           topic,
			State:           topicStateIdle,
			LastStateChange: time.Now().UTC(),
		}
	}

	return &Subscriber{
		enabled:        opts.Enabled,
		topics:         append([]string(nil), opts.Topics...),
		factory:        opts.Factory,
		relay:          opts.Relay,
		restartBackoff: opts.RestartBackoff,
		logger:         logger,
		consumers:      make(map[string]TopicConsumer),
		stats:          stats,
	}
}

func (s *Subscriber) Start(ctx context.Context) error {
	if !s.enabled {
		s.logger.Info("realtime event subscriber disabled")
		return nil
	}
	if s.factory == nil {
		return ErrSubscriberMisconfigured
	}
	if s.relay == nil {
		return ErrSubscriberMisconfigured
	}

	for _, topic := range s.topics {
		topic := topic
		go s.runTopic(ctx, topic)
	}
	return nil
}

func (s *Subscriber) Handle(ctx context.Context, topic string, event eventbus.Event) error {
	s.recordReceived(topic, event)

	result, err := s.relay.HandleTopic(ctx, topic, event)
	s.recordResult(topic, result, err)
	return err
}

func (s *Subscriber) Close() {
	s.mu.RLock()
	consumers := make([]TopicConsumer, 0, len(s.consumers))
	for _, consumer := range s.consumers {
		consumers = append(consumers, consumer)
	}
	s.mu.RUnlock()

	for _, consumer := range consumers {
		if err := consumer.Close(); err != nil {
			s.logger.Warn("failed to close realtime topic consumer", "error", err)
		}
	}
}

func (s *Subscriber) Stats() SubscriberStats {
	s.mu.RLock()
	defer s.mu.RUnlock()

	stats := s.stats
	stats.Topics = make(map[string]TopicStats, len(s.stats.Topics))
	for topic, topicStats := range s.stats.Topics {
		stats.Topics[topic] = topicStats
	}
	return stats
}

func (s *Subscriber) runTopic(ctx context.Context, topic string) {
	for {
		if ctx.Err() != nil {
			s.setTopicState(topic, topicStateStopped, "")
			return
		}

		consumer := s.factory(topic, func(ctx context.Context, event eventbus.Event) error {
			return s.Handle(ctx, topic, event)
		})
		s.setConsumer(topic, consumer)
		s.setTopicState(topic, topicStateRunning, "")

		err := consumer.Start(ctx)
		_ = consumer.Close()
		s.clearConsumer(topic, consumer)

		if ctx.Err() != nil {
			s.setTopicState(topic, topicStateStopped, "")
			return
		}
		s.recordTopicFailure(topic, err)
		s.logger.Error("realtime topic consumer stopped unexpectedly",
			"topic", topic,
			"error", err,
			"restart_backoff", s.restartBackoff.String(),
		)

		s.setTopicState(topic, topicStateRestarting, errString(err))
		select {
		case <-ctx.Done():
			s.setTopicState(topic, topicStateStopped, "")
			return
		case <-time.After(s.restartBackoff):
		}
	}
}

func (s *Subscriber) setConsumer(topic string, consumer TopicConsumer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.consumers[topic] = consumer
}

func (s *Subscriber) clearConsumer(topic string, consumer TopicConsumer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.consumers, topic)
}

func (s *Subscriber) recordReceived(topic string, event eventbus.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()

	stats := s.ensureTopicStatsLocked(topic)
	stats.Received++
	stats.LastEventID = event.EventID
	stats.LastEventType = event.EventType
	stats.LastReceivedAt = time.Now().UTC()
	s.stats.Topics[topic] = stats
	s.stats.Received++
}

func (s *Subscriber) recordResult(topic string, result RelayResult, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	stats := s.ensureTopicStatsLocked(topic)
	if result.Event.EventID != "" {
		stats.LastEventID = result.Event.EventID
	}
	if result.Event.EventType != "" {
		stats.LastEventType = result.Event.EventType
	}
	switch result.Status {
	case RelayStatusRelayed:
		stats.Relayed++
		stats.Dropped += uint64(result.PublishResult.Dropped)
		stats.LastRelayedAt = time.Now().UTC()
		s.stats.Relayed++
		s.stats.Dropped += uint64(result.PublishResult.Dropped)
	case RelayStatusInvalid:
		stats.Invalid++
		stats.LastError = result.Error
		s.stats.Invalid++
	case RelayStatusDuplicate:
		stats.Duplicates++
		s.stats.Duplicates++
	case RelayStatusFailed:
		stats.Failed++
		stats.LastError = firstNonEmpty(result.Error, errString(err))
		s.stats.Failed++
	default:
		if err != nil {
			stats.Failed++
			stats.LastError = errString(err)
			s.stats.Failed++
		}
	}
	s.stats.Topics[topic] = stats
}

func (s *Subscriber) recordTopicFailure(topic string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	stats := s.ensureTopicStatsLocked(topic)
	stats.State = topicStateFailed
	stats.RestartCount++
	stats.LastError = errString(err)
	stats.LastStateChange = time.Now().UTC()
	s.stats.Topics[topic] = stats
}

func (s *Subscriber) setTopicState(topic, state, errMessage string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	stats := s.ensureTopicStatsLocked(topic)
	stats.State = state
	stats.LastStateChange = time.Now().UTC()
	if errMessage != "" {
		stats.LastError = errMessage
	}
	s.stats.Topics[topic] = stats
}

func (s *Subscriber) ensureTopicStatsLocked(topic string) TopicStats {
	stats, ok := s.stats.Topics[topic]
	if !ok {
		stats = TopicStats{Topic: topic, State: topicStateIdle}
	}
	return stats
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
