package livekit

import "errors"

var (
	ErrInvalidConfig        = errors.New("livekit: invalid configuration")
	ErrClientNotInit        = errors.New("livekit: client not initialized")
	ErrInvalidRoomRequest   = errors.New("livekit: invalid room request")
	ErrInvalidTokenRequest  = errors.New("livekit: invalid token request")
	ErrInvalidEgressRequest = errors.New("livekit: invalid egress request")
	ErrRoomCreationFailed   = errors.New("livekit: failed to create room")
	ErrRoomNotFound         = errors.New("livekit: room not found")
	ErrEgressStartFailed    = errors.New("livekit: failed to start egress")
	ErrTokenGeneration      = errors.New("livekit: failed to generate token")
)
