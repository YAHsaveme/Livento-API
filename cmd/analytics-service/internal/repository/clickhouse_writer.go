package repository

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

type ClickHouseRepository struct{ db *sql.DB }

func NewClickHouseRepository(db *sql.DB) *ClickHouseRepository { return &ClickHouseRepository{db: db} }

func (r *ClickHouseRepository) WriteEvent(ctx context.Context, event domain.AnalyticsEvent) error {
	if r.db == nil {
		return fmt.Errorf("ClickHouse connection is nil")
	}
	if err := r.writeRaw(ctx, event.Raw); err != nil {
		return err
	}
	var err error
	switch {
	case event.Stream != nil:
		err = r.writeStream(ctx, *event.Stream)
	case event.Engagement != nil:
		err = r.writeEngagement(ctx, *event.Engagement)
	case event.AI != nil:
		err = r.writeAI(ctx, *event.AI)
	case event.Usage != nil:
		err = r.writeUsage(ctx, *event.Usage)
	case event.Moderation != nil:
		err = r.writeModeration(ctx, *event.Moderation)
	case event.Viewers != nil:
		err = r.writeViewerCount(ctx, *event.Viewers)
	}
	if err != nil {
		return fmt.Errorf("write typed analytics fact for event %s: %w", event.Raw.EventID, err)
	}
	return nil
}

func (r *ClickHouseRepository) writeRaw(ctx context.Context, e domain.RawEvent) error {
	const query = `INSERT INTO raw_events (
event_id,event_type,event_version,tenant_id,session_id,request_id,correlation_id,source,
occurred_at,ingested_at,ingestion_version,payload,payload_hash,kafka_topic,kafka_partition,kafka_offset
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	_, err := r.db.ExecContext(ctx, query, e.EventID, e.EventType, e.EventVersion, e.TenantID, e.SessionID, e.RequestID,
		e.CorrelationID, e.Source, e.OccurredAt, e.IngestedAt, e.IngestionVersion, e.Payload, e.PayloadHash,
		e.Kafka.Topic, int32(e.Kafka.Partition), e.Kafka.Offset)
	if err != nil {
		return fmt.Errorf("write raw analytics event: %w", err)
	}
	return nil
}

func (r *ClickHouseRepository) writeStream(ctx context.Context, e domain.StreamEvent) error {
	const query = `INSERT INTO stream_events (
tenant_id,session_id,event_id,event_type,status,ai_host_id,ai_host_config_id,platform,platform_account_id,
external_session_id,actor_id,reason,scheduled_start_at,actual_start_at,actual_end_at,occurred_at,ingested_at,ingestion_version
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	_, err := r.db.ExecContext(ctx, query, e.TenantID, e.SessionID, e.EventID, e.EventType, e.Status, e.AIHostID,
		e.AIHostConfigID, e.Platform, e.PlatformAccountID, e.ExternalSessionID, e.ActorID, e.Reason,
		e.ScheduledStartAt, e.ActualStartAt, e.ActualEndAt, e.OccurredAt, e.IngestedAt, e.IngestionVersion)
	return err
}

func (r *ClickHouseRepository) writeEngagement(ctx context.Context, e domain.EngagementEvent) error {
	const query = `INSERT INTO engagement_events (
tenant_id,session_id,event_id,engagement_type,platform,source,message_id,platform_message_id,viewer_id_hash,language,
product_ids,like_count,share_count,follow_count,gift_value,occurred_at,ingested_at,ingestion_version
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	_, err := r.db.ExecContext(ctx, query, e.TenantID, e.SessionID, e.EventID, e.EngagementType, e.Platform, e.Source,
		e.MessageID, e.PlatformMessageID, e.ViewerIDHash, e.Language, e.ProductIDs, e.LikeCount, e.ShareCount,
		e.FollowCount, e.GiftValue, e.OccurredAt, e.IngestedAt, e.IngestionVersion)
	return err
}

func (r *ClickHouseRepository) writeAI(ctx context.Context, e domain.AIEvent) error {
	const query = `INSERT INTO ai_events (
tenant_id,session_id,event_id,event_type,request_id,ai_job_id,ai_session_id,model_id,status,error_code,latency_ms,
input_tokens,output_tokens,gpu_seconds,storage_bytes,artifact_count,occurred_at,ingested_at,ingestion_version
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	_, err := r.db.ExecContext(ctx, query, e.TenantID, e.SessionID, e.EventID, e.EventType, e.RequestID, e.AIJobID,
		e.AISessionID, e.ModelID, e.Status, e.ErrorCode, e.LatencyMS, e.InputTokens, e.OutputTokens,
		e.GPUSeconds, e.StorageBytes, e.ArtifactCount, e.OccurredAt, e.IngestedAt, e.IngestionVersion)
	return err
}

func (r *ClickHouseRepository) writeUsage(ctx context.Context, e domain.UsageEvent) error {
	const query = `INSERT INTO usage_events (
tenant_id,session_id,event_id,ledger_entry_id,source_event_id,usage_type,unit,quantity,billable_quantity,
cost_micros,currency,provider,model_id,ai_job_id,ai_session_id,occurred_at,ingested_at,ingestion_version
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	_, err := r.db.ExecContext(ctx, query, e.TenantID, e.SessionID, e.EventID, e.LedgerEntryID, e.SourceEventID,
		e.UsageType, e.Unit, e.Quantity, e.BillableQuantity, e.CostMicros, e.Currency, e.Provider, e.ModelID,
		e.AIJobID, e.AISessionID, e.OccurredAt, e.IngestedAt, e.IngestionVersion)
	return err
}

func (r *ClickHouseRepository) writeModeration(ctx context.Context, e domain.ModerationEvent) error {
	const query = `INSERT INTO moderation_events (
tenant_id,session_id,event_id,moderation_event_id,policy_id,category,severity,action,risk_score,
occurred_at,ingested_at,ingestion_version
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`
	_, err := r.db.ExecContext(ctx, query, e.TenantID, e.SessionID, e.EventID, e.ModerationEventID, e.PolicyID,
		e.Category, e.Severity, e.Action, e.RiskScore, e.OccurredAt, e.IngestedAt, e.IngestionVersion)
	return err
}

func (r *ClickHouseRepository) writeViewerCount(ctx context.Context, e domain.ViewerCountEvent) error {
	const query = `INSERT INTO viewer_count_events (
tenant_id,session_id,event_id,platform,source,viewer_count,occurred_at,ingested_at,ingestion_version
) VALUES (?,?,?,?,?,?,?,?,?)`
	_, err := r.db.ExecContext(ctx, query, e.TenantID, e.SessionID, e.EventID, e.Platform, e.Source,
		e.ViewerCount, e.OccurredAt, e.IngestedAt, e.IngestionVersion)
	return err
}
