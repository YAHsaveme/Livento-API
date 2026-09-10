package main

import "strings"

func resolvePublisherLiveKitURL(values ...string) string {
	for _, value := range values {
		value = strings.TrimRight(strings.TrimSpace(value), "/")
		switch {
		case strings.HasPrefix(value, "https://"):
			return "wss://" + strings.TrimPrefix(value, "https://")
		case strings.HasPrefix(value, "http://"):
			return "ws://" + strings.TrimPrefix(value, "http://")
		case strings.HasPrefix(value, "ws://"), strings.HasPrefix(value, "wss://"):
			return value
		}
	}
	return ""
}
