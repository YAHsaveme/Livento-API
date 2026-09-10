package observability

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/livento/livento/cmd/realtime-gateway/internal/broker"
	"github.com/livento/livento/cmd/realtime-gateway/internal/delivery/consumer"
)

const metricNamespace = "livento"

type RealtimeCollector struct {
	hub        *broker.Hub
	subscriber *consumer.Subscriber

	sseSubscribers *prometheus.Desc
	replayKeys     *prometheus.Desc
	published      *prometheus.Desc
	delivered      *prometheus.Desc
	dropped        *prometheus.Desc
	kafkaReceived  *prometheus.Desc
	kafkaRelayed   *prometheus.Desc
	kafkaFailed    *prometheus.Desc
	kafkaDropped   *prometheus.Desc
	topicState     *prometheus.Desc
	topicRestarts  *prometheus.Desc
}

func NewRealtimeCollector(hub *broker.Hub, subscriber *consumer.Subscriber) *RealtimeCollector {
	return &RealtimeCollector{
		hub:        hub,
		subscriber: subscriber,
		sseSubscribers: prometheus.NewDesc(
			metricNamespace+"_realtime_sse_subscribers",
			"Current SSE subscriber count on this realtime gateway.",
			nil,
			nil,
		),
		replayKeys: prometheus.NewDesc(
			metricNamespace+"_realtime_replay_keys",
			"Current in-memory replay key count on this realtime gateway.",
			nil,
			nil,
		),
		published: prometheus.NewDesc(
			metricNamespace+"_realtime_events_published_total",
			"Total realtime events published to the local gateway hub.",
			nil,
			nil,
		),
		delivered: prometheus.NewDesc(
			metricNamespace+"_realtime_events_delivered_total",
			"Total realtime event deliveries to local SSE subscribers.",
			nil,
			nil,
		),
		dropped: prometheus.NewDesc(
			metricNamespace+"_realtime_events_dropped_total",
			"Total realtime event deliveries dropped for slow subscribers.",
			nil,
			nil,
		),
		kafkaReceived: prometheus.NewDesc(
			metricNamespace+"_realtime_kafka_events_received_total",
			"Total Kafka events received by this realtime gateway.",
			nil,
			nil,
		),
		kafkaRelayed: prometheus.NewDesc(
			metricNamespace+"_realtime_kafka_events_relayed_total",
			"Total Kafka events relayed to the local realtime hub.",
			nil,
			nil,
		),
		kafkaFailed: prometheus.NewDesc(
			metricNamespace+"_realtime_kafka_events_failed_total",
			"Total Kafka events that failed realtime processing.",
			nil,
			nil,
		),
		kafkaDropped: prometheus.NewDesc(
			metricNamespace+"_realtime_kafka_events_dropped_total",
			"Total Kafka event deliveries dropped for slow SSE subscribers.",
			nil,
			nil,
		),
		topicState: prometheus.NewDesc(
			metricNamespace+"_realtime_kafka_topic_state",
			"Current Kafka topic consumer state; the active state has value 1.",
			[]string{"topic", "state"},
			nil,
		),
		topicRestarts: prometheus.NewDesc(
			metricNamespace+"_realtime_kafka_topic_restarts_total",
			"Total Kafka topic consumer restarts on this realtime gateway.",
			[]string{"topic"},
			nil,
		),
	}
}

func (c *RealtimeCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.sseSubscribers
	ch <- c.replayKeys
	ch <- c.published
	ch <- c.delivered
	ch <- c.dropped
	ch <- c.kafkaReceived
	ch <- c.kafkaRelayed
	ch <- c.kafkaFailed
	ch <- c.kafkaDropped
	ch <- c.topicState
	ch <- c.topicRestarts
}

func (c *RealtimeCollector) Collect(ch chan<- prometheus.Metric) {
	if c.hub != nil {
		stats := c.hub.Stats()
		ch <- prometheus.MustNewConstMetric(c.sseSubscribers, prometheus.GaugeValue, float64(stats.Subscribers))
		ch <- prometheus.MustNewConstMetric(c.replayKeys, prometheus.GaugeValue, float64(stats.ReplayKeys))
		ch <- prometheus.MustNewConstMetric(c.published, prometheus.CounterValue, float64(stats.Published))
		ch <- prometheus.MustNewConstMetric(c.delivered, prometheus.CounterValue, float64(stats.Delivered))
		ch <- prometheus.MustNewConstMetric(c.dropped, prometheus.CounterValue, float64(stats.Dropped))
	}

	if c.subscriber == nil {
		return
	}
	stats := c.subscriber.Stats()
	ch <- prometheus.MustNewConstMetric(c.kafkaReceived, prometheus.CounterValue, float64(stats.Received))
	ch <- prometheus.MustNewConstMetric(c.kafkaRelayed, prometheus.CounterValue, float64(stats.Relayed))
	ch <- prometheus.MustNewConstMetric(c.kafkaFailed, prometheus.CounterValue, float64(stats.Failed))
	ch <- prometheus.MustNewConstMetric(c.kafkaDropped, prometheus.CounterValue, float64(stats.Dropped))
	for topic, topicStats := range stats.Topics {
		ch <- prometheus.MustNewConstMetric(c.topicState, prometheus.GaugeValue, 1, topic, topicStats.State)
		ch <- prometheus.MustNewConstMetric(c.topicRestarts, prometheus.CounterValue, float64(topicStats.RestartCount), topic)
	}
}
