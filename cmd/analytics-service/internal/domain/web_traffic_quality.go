package domain

import "time"

type WebTrafficQuality struct {
	LatestReceived *time.Time
	LatestOccurred *time.Time
}
