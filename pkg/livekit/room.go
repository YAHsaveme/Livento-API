package livekit

import (
	"context"
	"fmt"
	"strings"

	lkproto "github.com/livekit/protocol/livekit"
)

type RoomOptions struct {
	Name             string
	RoomPreset       string
	EmptyTimeout     uint32
	DepartureTimeout uint32
	MaxParticipants  uint32
	Metadata         string
	Tags             map[string]string
	MinPlayoutDelay  uint32
	MaxPlayoutDelay  uint32
	SyncStreams      bool
	ReplayEnabled    bool
}

// CreateRoom preserves the previous simple API and creates a room.
func (c *Client) CreateRoom(ctx context.Context, name string, emptyTimeout uint32, maxParticipants uint32) (*lkproto.Room, error) {
	return c.CreateRoomWithOptions(ctx, RoomOptions{
		Name:            name,
		EmptyTimeout:    emptyTimeout,
		MaxParticipants: maxParticipants,
	})
}

func (c *Client) CreateRoomWithOptions(ctx context.Context, opts RoomOptions) (*lkproto.Room, error) {
	if c.RoomService == nil {
		return nil, ErrClientNotInit
	}
	req, err := buildCreateRoomRequest(opts)
	if err != nil {
		return nil, err
	}
	return c.RoomService.CreateRoom(ctx, req)
}

// EnsureRoom returns an existing room when present, otherwise creates it.
func (c *Client) EnsureRoom(ctx context.Context, opts RoomOptions) (*lkproto.Room, error) {
	if c.RoomService == nil {
		return nil, ErrClientNotInit
	}
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		return nil, fmt.Errorf("%w: room name is required", ErrInvalidRoomRequest)
	}

	if room, err := c.GetRoom(ctx, name); err == nil {
		return room, nil
	}

	room, err := c.CreateRoomWithOptions(ctx, opts)
	if err == nil {
		return room, nil
	}

	// A concurrent scheduler or API call may have created the room after our first lookup.
	if existing, lookupErr := c.GetRoom(ctx, name); lookupErr == nil {
		return existing, nil
	}
	return nil, err
}

func (c *Client) GetRoom(ctx context.Context, name string) (*lkproto.Room, error) {
	rooms, err := c.ListRooms(ctx, strings.TrimSpace(name))
	if err != nil {
		return nil, err
	}
	if len(rooms) == 0 {
		return nil, ErrRoomNotFound
	}
	return rooms[0], nil
}

// DeleteRoom closes a room and disconnects participants.
func (c *Client) DeleteRoom(ctx context.Context, name string) error {
	if c.RoomService == nil {
		return ErrClientNotInit
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("%w: room name is required", ErrInvalidRoomRequest)
	}

	_, err := c.RoomService.DeleteRoom(ctx, &lkproto.DeleteRoomRequest{
		Room: name,
	})
	return err
}

// ListRooms returns all rooms, or only the rooms matching names when provided.
func (c *Client) ListRooms(ctx context.Context, names ...string) ([]*lkproto.Room, error) {
	if c.RoomService == nil {
		return nil, ErrClientNotInit
	}

	filteredNames := make([]string, 0, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name != "" {
			filteredNames = append(filteredNames, name)
		}
	}

	res, err := c.RoomService.ListRooms(ctx, &lkproto.ListRoomsRequest{Names: filteredNames})
	if err != nil {
		return nil, err
	}
	return res.Rooms, nil
}

func buildCreateRoomRequest(opts RoomOptions) (*lkproto.CreateRoomRequest, error) {
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		return nil, fmt.Errorf("%w: room name is required", ErrInvalidRoomRequest)
	}
	if opts.MaxPlayoutDelay > 0 && opts.MinPlayoutDelay > opts.MaxPlayoutDelay {
		return nil, fmt.Errorf("%w: min playout delay cannot exceed max playout delay", ErrInvalidRoomRequest)
	}

	return &lkproto.CreateRoomRequest{
		Name:             name,
		RoomPreset:       strings.TrimSpace(opts.RoomPreset),
		EmptyTimeout:     opts.EmptyTimeout,
		DepartureTimeout: opts.DepartureTimeout,
		MaxParticipants:  opts.MaxParticipants,
		Metadata:         strings.TrimSpace(opts.Metadata),
		Tags:             cloneStringMap(opts.Tags),
		MinPlayoutDelay:  opts.MinPlayoutDelay,
		MaxPlayoutDelay:  opts.MaxPlayoutDelay,
		SyncStreams:      opts.SyncStreams,
		ReplayEnabled:    opts.ReplayEnabled,
	}, nil
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		out[key] = value
	}
	return out
}

// ListParticipants returns the participants currently in a room, including the
// tracks each one publishes. The media join uses it to prove exactly which
// participant supplies the egress composite.
func (c *Client) ListParticipants(ctx context.Context, room string) ([]*lkproto.ParticipantInfo, error) {
	if c.RoomService == nil {
		return nil, ErrClientNotInit
	}
	room = strings.TrimSpace(room)
	if room == "" {
		return nil, fmt.Errorf("%w: room name is required", ErrInvalidRoomRequest)
	}
	res, err := c.RoomService.ListParticipants(ctx, &lkproto.ListParticipantsRequest{Room: room})
	if err != nil {
		return nil, err
	}
	return res.Participants, nil
}
