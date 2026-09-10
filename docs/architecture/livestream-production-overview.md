# Kien truc production LIVENTO

## 1. Muc tieu va ranh gioi

Kien truc nay phuc vu hai luong khac nhau:

- Kenh ben ngoai: TikTok, Shopee Live, Lazada, YouTube, Facebook, Instagram va cac nen tang duoc adapter ho tro. Video va viewer o lai tren CDN cua nen tang; LIVENTO xu ly dieu phoi, chat, commerce event, AI va analytics.
- Kenh so huu boi LIVENTO: truyen video qua Amazon IVS Low-Latency, chat qua IVS Chat hoac mot dich vu managed tuong duong. Khong fan-out video den nguoi xem bang Go service, ALB hay Kafka.

Khong co he thong nao an toan tuyet doi. Muc tieu la giam blast radius, chan mac dinh, phat hien som, khoi phuc duoc va chung minh bang test.

## 2. So do tham chieu

```mermaid
flowchart LR
    U["Nguoi dung va nha van hanh"] --> CF["Cloudflare DNS, CDN, WAF, rate limit"]
    CF --> FE["Frontend static tai edge"]
    CF --> ALB["AWS ALB 443"]
    ALB --> API["ECS control APIs ARM64"]
    ALB --> RT["Realtime gateway"]

    ST["Studio KOL AI"] --> LK["LiveKit SFU cho studio va dieu khien"]
    LK --> PUB["Egress RTMPS/SRT"]
    PUB --> SOCIAL["TikTok, Shopee, Lazada, YouTube, Meta"]
    PUB --> IVS["Amazon IVS Low-Latency"]
    IVS --> VIEW["Nguoi xem LIVENTO qua CDN toan cau"]

    SOCIAL --> ADAPTER["Platform adapter va webhook ingress"]
    ADAPTER --> BUS["Kafka/MSK theo tenant va session"]
    API --> BUS
    BUS --> AI["AI orchestrator, moderation, budget guard"]
    BUS --> COM["Commerce core va outbox"]
    BUS --> ANA["ClickHouse analytics"]
    RT --> BUS

    API --> PG["Aurora PostgreSQL Multi-AZ qua RDS Proxy"]
    COM --> PG
    API --> REDIS["Redis cluster cho cache, presence, lock ngan han"]
    AI --> OBJ["S3 cho artifact, recording va replay"]
```

## 3. Phan tach compute

| Nhom | Capacity provider | Chinh sach |
|---|---|---|
| Auth, webhook, order command, stream coordinator | EC2 On-Demand ARM64 base + EC2 Spot ARM64 burst | Toi thieu hai task o hai AZ; khong de toan bo tren Spot |
| API stateless, analytics query, adapter worker | EC2 Spot ARM64, co On-Demand fallback | Retry co jitter, idempotent, drain khi Spot interruption |
| Render, transcode, replay, backfill | Fargate Spot | Scale ve 0; checkpoint, DLQ va retry tren On-Demand neu qua han |
| GPU inference | EC2 GPU Spot + mot warm pool nho neu co SLO | Queue theo tenant/session; checkpoint va downgrade model |
| Frontend | Cloudflare Pages hoac Vercel | Khong can EC2 frontend |

MVP co the dung hai public subnet va khong NAT Gateway. Instance co public IP chi duoc phep egress; Security Group khong mo inbound truc tiep. ALB 443 chi nhan Cloudflare CIDR va Authenticated Origin Pulls. ALB route thang ECS, khong chen them Nginx trong duong AWS MVP.

## 4. Luong chat

1. Adapter xac minh chu ky webhook, timestamp, replay nonce va map payload ve schema chung.
2. Event duoc gan `event_id`, `tenant_id`, `session_id`, `platform`, `occurred_at` va partition theo `tenant_id/session_id`.
3. Moderation deterministic chay truoc. Tin can AI duoc dua vao queue uu tien; khong block toan bo chat khi model cham.
4. AI chi doc cua so chat co gioi han, dedupe, gom cac tin lap va uu tien cau hoi san pham/purchase intent.
5. Fan-out den dashboard qua realtime gateway. Fan-out den hang chuc nghin viewer dung IVS Chat/provider chat, khong dung mot SSE pod noi truc tiep voi tat ca viewer.
6. Slow consumer bi ngat co ma ly do va resume bang `Last-Event-ID`; metric drop va replay gap phai bao dong.

IVS Chat co quota mac dinh 50.000 ket noi dong thoi moi region, 1.000 `SendMessage`/giay tren toan bo room va 100/giay moi room. LIVENTO phai xin quota truoc campaign, gioi han chat token, coalesce counter/reaction va shard room neu nghiep vu cho phep.

## 5. Luong mua hang

Click "Mua ngay" khong duoc goi thang connector. Commerce core can co contract rieng:

1. Client gui `Idempotency-Key`, `tenant_id`, `session_id`, SKU, quantity va gia version.
2. Order command xac thuc user, tenant, gia va chu ky playback/session.
3. PostgreSQL transaction tao order `pending`, giu ton kho co TTL va ghi outbox cung transaction.
4. Outbox publisher phat `order.reserved`; connector tao checkout/order ben nen tang.
5. Webhook thanh toan duoc verify, dedupe theo provider event ID va chuyen state machine mot chieu.
6. Timeout/that bai chay saga bo giu ton kho. Refund va fulfillment la event rieng, khong cap nhat de dang bang PATCH tong quat.

Moi retry phai tra cung mot order cho cung idempotency key. Redis chi giu hot counter va lock ngan han; PostgreSQL la source of truth. SKU flash-sale can serialize theo SKU partition hoac atomic conditional update de khong ban am.

## 6. Luong AI an toan

- Budget rule engine chay truoc enqueue va truoc inference; `lock` fail closed, `downgrade` chon model/reolution thap hon.
- Queue co quota theo tenant de mot campaign khong chiem het GPU.
- Output phai qua moderation, policy va schema validation truoc khi publish.
- Khi backlog vuot nguong: bo frame analysis, giam tan suat, chuyen TTS nhe, dung avatar video va cuoi cung phat canned response da duyet.
- AI khong duoc tu tao giao dich, sua gia, xac nhan thanh toan hay tiet lo prompt/secret.

## 7. Data plane

- Aurora PostgreSQL Multi-AZ + RDS Proxy cho transaction, tenant/RBAC, order va metadata. Read replica phuc vu read model; khong chay analytics nang tren writer.
- MSK toi thieu ba broker/ba AZ, TLS/SASL, replication factor 3, `min.insync.replicas=2`, tat auto-create topic trong production.
- Redis Multi-AZ/cluster mode cho cache, presence va rate state; khong luu order lam source of truth.
- ClickHouse replicated/sharded hoac managed cho analytics. Raw event bat bien, materialized view tach viewer/latency/cost.
- S3 versioning, encryption, lifecycle va Object Lock cho audit can luu giu; upload bang presigned URL ngan han.

## 8. Nguon chinh thuc

- [Amazon IVS Low-Latency](https://docs.aws.amazon.com/ivs/latest/LowLatencyUserGuide/what-is.html)
- [Amazon IVS quotas](https://docs.aws.amazon.com/general/latest/gr/ivs.html)
- [Amazon IVS Chat quotas](https://docs.aws.amazon.com/ivs/latest/ChatUserGuide/service-quotas.html)
- [Amazon IVS private channels](https://docs.aws.amazon.com/ivs/latest/LowLatencyUserGuide/private-channels.html)
- [Amazon RDS Proxy](https://docs.aws.amazon.com/AmazonRDS/latest/AuroraUserGuide/rds-proxy.html)
- [Cloudflare Authenticated Origin Pulls cho ALB](https://developers.cloudflare.com/ssl/origin-configuration/authenticated-origin-pull/aws-alb-integration/)
