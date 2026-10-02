package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/livekit"
)

type LiveKitStreamEngine struct {
	client       *livekit.Client
	roomResolver domain.LiveKitRoomResolver
}

func NewLiveKitStreamEngine(client *livekit.Client, roomResolver domain.LiveKitRoomResolver) *LiveKitStreamEngine {
	return &LiveKitStreamEngine{client: client, roomResolver: roomResolver}
}

// StopEgressInRoom stops the active egress of one explicit room (the room stored in the ledger when
// the egress was started) and returns how many it found.
func (e *LiveKitStreamEngine) StopEgressInRoom(ctx context.Context, roomName string) (int, error) {
	if e == nil || e.client == nil {
		return 0, nil
	}
	n, errs := e.stopActiveEgress(ctx, strings.TrimSpace(roomName))
	return n, errors.Join(errs...)
}

// StopActiveEgress stops the session room's active egress without deleting the room and returns how
// many egress it found (an empty listing is not proof that none exists).
func (e *LiveKitStreamEngine) StopActiveEgress(ctx context.Context, tenantID, sessionID string) (int, error) {
	if e == nil || e.client == nil {
		return 0, nil
	}
	roomName, err := e.roomName(ctx, tenantID, sessionID)
	if err != nil {
		return 0, err
	}
	n, errs := e.stopActiveEgress(ctx, roomName)
	return n, errors.Join(errs...)
}

func (e *LiveKitStreamEngine) roomName(ctx context.Context, tenantID, sessionID string) (string, error) {
	roomName := livekit.RoomNameForSession(strings.TrimSpace(sessionID))
	if e.roomResolver != nil {
		resolved, err := e.roomResolver.ResolveRoomName(ctx, tenantID, sessionID)
		if err == nil {
			roomName = resolved
		} else if !errors.Is(err, domain.ErrAIRuntimeRoomNotFound) {
			return "", fmt.Errorf("resolve LiveKit room: %w", err)
		}
	}
	return roomName, nil
}

func (e *LiveKitStreamEngine) stopActiveEgress(ctx context.Context, roomName string) (int, []error) {
	var errs []error
	found := 0
	activeEgress, err := e.client.ListEgress(ctx, livekit.EgressListOptions{RoomName: roomName, Active: true})
	if err != nil {
		errs = append(errs, fmt.Errorf("list active egress: %w", err))
	}
	for _, egress := range activeEgress {
		egressID := strings.TrimSpace(egress.GetEgressId())
		if egressID == "" {
			continue
		}
		found++
		if _, err := e.client.StopEgress(ctx, egressID); err != nil {
			errs = append(errs, fmt.Errorf("stop egress %s: %w", egressID, err))
		}
	}
	return found, errs
}

// TerminateSession force-closes the LiveKit room used by a stream session.
func (e *LiveKitStreamEngine) TerminateSession(ctx context.Context, tenantID, sessionID string) error {
	if e == nil || e.client == nil {
		return nil
	}
	roomName := livekit.RoomNameForSession(strings.TrimSpace(sessionID))
	if e.roomResolver != nil {
		resolved, err := e.roomResolver.ResolveRoomName(ctx, tenantID, sessionID)
		if err == nil {
			roomName = resolved
		} else if !errors.Is(err, domain.ErrAIRuntimeRoomNotFound) {
			return fmt.Errorf("resolve LiveKit room before termination: %w", err)
		}
	}

	var errs []error
	activeEgress, err := e.client.ListEgress(ctx, livekit.EgressListOptions{
		RoomName: roomName,
		Active:   true,
	})
	if err != nil {
		errs = append(errs, fmt.Errorf("list active egress: %w", err))
	}

	for _, egress := range activeEgress {
		egressID := strings.TrimSpace(egress.GetEgressId())
		if egressID == "" {
			continue
		}
		if _, err := e.client.StopEgress(ctx, egressID); err != nil {
			errs = append(errs, fmt.Errorf("stop egress %s: %w", egressID, err))
		}
	}

	if err := e.client.DeleteRoom(ctx, roomName); err != nil {
		errs = append(errs, fmt.Errorf("delete room %s: %w", roomName, err))
	}

	return errors.Join(errs...)
}
