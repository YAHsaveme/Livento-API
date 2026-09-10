package main

import (
	"strings"

	"github.com/livento/livento/pkg/config"
)

var defaultPublisherTopics = []string{
	"stream.session.ready",
	"stream.session.started",
	"stream.session.ended",
	"stream.session.canceled",
	"stream.session.failed",
	"stream.session.emergency_stopped",
}

func loadPublisherTopics() []string {
	configured := config.GetEnvSlice("AI_PUBLISHER_TOPICS", defaultPublisherTopics, ",")
	seen := make(map[string]struct{}, len(configured))
	topics := make([]string, 0, len(configured))
	for _, topic := range configured {
		topic = strings.TrimSpace(topic)
		if topic == "" || strings.ContainsAny(topic, "*?") {
			continue
		}
		if _, exists := seen[topic]; exists {
			continue
		}
		seen[topic] = struct{}{}
		topics = append(topics, topic)
	}
	if len(topics) == 0 {
		return append([]string(nil), defaultPublisherTopics...)
	}
	return topics
}

func publisherGroupID(topic string) string {
	return "ai-publisher-agent-" + strings.NewReplacer(".", "-", "_", "-").Replace(topic)
}
