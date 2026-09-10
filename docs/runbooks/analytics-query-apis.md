# Analytics Query APIs: Viewer Count, Latency, Cost

Tài liệu này mô tả hợp đồng truy vấn và dữ liệu đầu vào cho ba chỉ số vận hành của LIVENTO. Analytics Service là biên đọc duy nhất của frontend; frontend không truy vấn ClickHouse hoặc AI Runtime trực tiếp.

## Endpoint

Tất cả endpoint yêu cầu access token hợp lệ và quyền truy cập đúng `tenantID`.

| Chỉ số | Endpoint | Bộ lọc riêng | Mặc định |
| --- | --- | --- | --- |
| Người xem đồng thời | `GET /api/v1/workspaces/{tenantID}/analytics/viewers` | `session_id`, `platform` | `interval=5m` |
| Độ trễ AI | `GET /api/v1/workspaces/{tenantID}/analytics/latency` | `session_id`, `model_id` | `interval=hour` |
| Chi phí thực tế | `GET /api/v1/workspaces/{tenantID}/analytics/cost` | `session_id`, `group_by` | `interval=day`, `group_by=provider` |

Tham số chung:

- `from`, `to`: RFC3339, khoảng mặc định là 7 ngày gần nhất.
- `interval`: `minute`, `5m`, `15m`, `hour`, `day`, `week`.
- Khoảng truy vấn không được vượt `ANALYTICS_QUERY_MAX_RANGE_DAYS`.
- `group_by`: chỉ nhận `provider` hoặc `model` để ngăn chèn biểu thức SQL động.

Ví dụ:

```http
GET /api/v1/workspaces/tenant-01/analytics/viewers?session_id=session-01&platform=tiktok&interval=5m
Authorization: Bearer <access-token>
```

```http
GET /api/v1/workspaces/tenant-01/analytics/latency?session_id=session-01&model_id=livento-live-v1&interval=minute
Authorization: Bearer <access-token>
```

```http
GET /api/v1/workspaces/tenant-01/analytics/cost?session_id=session-01&group_by=provider&interval=hour
Authorization: Bearer <access-token>
```

Phản hồi luôn dùng envelope chung:

```json
{
  "success": true,
  "data": {}
}
```

## Viewer Count

Nguồn dữ liệu là topic Kafka `platform.viewer.count.updated`. Platform Connector hoặc worker đồng bộ nền tảng phải phát event envelope chuẩn:

```json
{
  "event_id": "evt-viewers-01",
  "event_type": "platform.viewer.count.updated",
  "event_version": 1,
  "tenant_id": "tenant-01",
  "session_id": "session-01",
  "occurred_at": "2026-07-11T11:55:00Z",
  "payload": {
    "platform": "tiktok",
    "viewer_count": 1248,
    "source": "platform_snapshot"
  }
}
```

Mỗi snapshot được lưu vào `viewer_count_events`. Kết quả trả về `latest_viewers`, `peak_viewers`, `average_viewers`, `sample_count`, `latest_at` và chuỗi thời gian theo bucket. Khi chưa có producer phát topic này, API vẫn hoạt động nhưng trả summary bằng 0 và `points` rỗng.

Khuyến nghị MVP: lấy snapshot mỗi 30-60 giây khi phiên đang live; dừng polling khi phiên kết thúc để tránh tốn quota nền tảng.

## Latency

Latency đọc từ `ai_events.latency_ms`, chỉ tính các mẫu AI có latency lớn hơn 0. Có thể lọc theo phiên và model. ClickHouse dùng TDigest để tính percentile gần đúng `p50`, `p90`, `p95`, `p99`; `average_ms` và `max_ms` được tính trực tiếp.

P95 là chỉ số cảnh báo vận hành chính. P99 dùng để phát hiện đuôi trễ và không nên thay P95 làm mục tiêu duy nhất khi số mẫu còn thấp.

## Cost

Chi phí được ingest từ sự kiện usage, ưu tiên `metadata.cost_usd`, cùng `provider` và `model_id`. Giá trị được chuyển thành micro-USD (`1 USD = 1,000,000 micros`) để tránh sai số số thực trong lưu trữ và cộng tiền.

Analytics dedupe theo `source_event_id` trước khi tổng hợp. Vì một usage event có thể tạo nhiều ledger row cho token, GPU hoặc TTS, chi phí của cùng event chỉ được tính một lần. Kết quả gồm:

- `summary.total_cost_usd`, `average_cost_per_event_usd`, `event_count`.
- `points` với chi phí bucket và chi phí lũy kế.
- `breakdown` theo provider hoặc model, kèm tỷ trọng phần trăm.
- `pricing_basis=provider_reported`, `currency=USD`.

Chuỗi tiền luôn có 6 chữ số thập phân. Không dùng số thực JSON để biểu diễn tiền.

## Bảo mật và độ tin cậy

- Mọi truy vấn luôn lọc `tenant_id`; middleware từ chối tenant không thuộc token.
- Query timeout được giới hạn bởi `ANALYTICS_QUERY_TIMEOUT`.
- Khoảng thời gian, interval và dimension được kiểm tra trước khi tạo câu SQL.
- Không ghi access token, secret nền tảng hoặc payload nhạy cảm vào log.
- Event producer phải giữ `event_id` ổn định khi retry để dedupe có hiệu lực.
- Dashboard phải hiển thị trạng thái rỗng khi chưa có snapshot hoặc usage cost, không diễn giải số 0 là dữ liệu hoàn chỉnh.

## Triển khai

1. Chạy migration ClickHouse `000009_viewer_count_events` và `000010_usage_cost_columns` trước khi bật consumer phiên bản mới.
2. Bảo đảm `ANALYTICS_CONSUMER_TOPICS` chứa `platform.viewer.count.updated`.
3. Triển khai Analytics Service, kiểm tra `/healthz` và `/readyz`.
4. Phát một viewer event thử nghiệm có `event_id` duy nhất và xác nhận API viewers trả snapshot.
5. Phát một usage event có `cost_usd`, retry cùng `event_id`, rồi xác nhận API cost chỉ tính một lần.
6. So sánh tổng cost theo ngày với báo cáo provider; cảnh báo khi sai lệch vượt ngưỡng vận hành.
7. Bật frontend sau khi ba endpoint trả envelope đúng OpenAPI.

Rollback ứng dụng có thể thực hiện trước migration down. Chỉ chạy migration down sau khi consumer cũ đã được phục hồi và chắc chắn không còn ghi các cột cost hoặc bảng viewer mới.
