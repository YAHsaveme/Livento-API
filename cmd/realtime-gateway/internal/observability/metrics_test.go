package observability

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/livento/livento/cmd/realtime-gateway/internal/broker"
	"github.com/livento/livento/cmd/realtime-gateway/internal/delivery/consumer"
)

func TestRealtimeCollectorExportsOperationalMetrics(t *testing.T) {
	hub := broker.NewHub(broker.Options{})
	subscriber := consumer.NewSubscriber(consumer.SubscriberOptions{
		Enabled: false,
		Topics:  []string{"stream.events"},
	})
	registry := prometheus.NewRegistry()
	registry.MustRegister(NewRealtimeCollector(hub, subscriber))

	families, err := registry.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}

	names := make(map[string]struct{}, len(families))
	for _, family := range families {
		names[family.GetName()] = struct{}{}
		for _, metric := range family.Metric {
			for _, label := range metric.Label {
				if label.GetName() == "tenant_id" {
					t.Fatal("realtime metrics must not expose tenant_id labels")
				}
			}
		}
	}

	for _, name := range []string{
		"livento_realtime_sse_subscribers",
		"livento_realtime_events_dropped_total",
		"livento_realtime_kafka_events_received_total",
		"livento_realtime_kafka_topic_state",
	} {
		if _, ok := names[name]; !ok {
			t.Fatalf("metric %s was not exported", name)
		}
	}
}
