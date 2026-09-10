package main

import (
	"reflect"
	"testing"
)

func TestLoadPublisherTopicsRemovesWildcardsDuplicatesAndEmptyValues(t *testing.T) {
	t.Setenv("AI_PUBLISHER_TOPICS", "stream.session.ready,stream.session.ready,stream.session.*, ,stream.session.ended")

	got := loadPublisherTopics()
	want := []string{"stream.session.ready", "stream.session.ended"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
}

func TestLoadPublisherTopicsFallsBackWhenConfigurationIsInvalid(t *testing.T) {
	t.Setenv("AI_PUBLISHER_TOPICS", "stream.session.*")

	got := loadPublisherTopics()
	if !reflect.DeepEqual(got, defaultPublisherTopics) {
		t.Fatalf("expected default topics %v, got %v", defaultPublisherTopics, got)
	}
}

func TestPublisherGroupIDIsTopicSpecific(t *testing.T) {
	if got := publisherGroupID("stream.session.started"); got != "ai-publisher-agent-stream-session-started" {
		t.Fatalf("unexpected group id %q", got)
	}
}
