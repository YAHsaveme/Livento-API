# Livestream incident playbook

## 1. Thu tu uu tien

1. Bao toan thanh toan, order, inventory va audit.
2. Giu video dang phat neu khong lam tang rui ro.
3. Giu webhook ingress va reconciliation.
4. Giu auth/control toi thieu.
5. Giam chat/AI/analytics theo degradation ladder.

## 2. Tin hieu kich hoat

- Order p95 > 1 giay trong 5 phut, error > 1% hoac inventory conflict tang dot bien.
- Webhook oldest age > 30 giay, DLQ tang hoac signature failure bat thuong.
- Kafka oldest event > 15 giay cho realtime, > 60 giay cho analytics.
- AI queue p95 > 3 giay hoac GPU saturation > 90% trong 5 phut.
- Realtime slow-consumer drop > 0,5%/phut hoac reconnect storm.
- IVS/provider health, quota hoac ingest starvation alarm.

## 3. Hanh dong 5 phut dau

1. Xac dinh tenant/session/platform va correlation ID; khong restart hang loat.
2. Bat D1/D2; tam dung export, backfill va AI video neu can.
3. Neu order sai lech, bat D5: khoa mua moi cho SKU/session bi anh huong, video van tiep tuc.
4. Scale consumer/API theo queue age va concurrency, khong chi CPU.
5. Kiem tra provider status, quota, Kafka ISR, RDS Proxy borrow latency va Redis failover.
6. Bao ve evidence: log, audit event, deployment digest va metric snapshot.

## 4. Khoi phuc theo loai

| Su co | Hanh dong |
|---|---|
| Provider 429/5xx | Circuit breaker, exponential backoff+jitter, DLQ; reconciliation sau khi provider hoi phuc |
| Duplicate webhook | Dedupe provider event ID; tra 2xx cho event da xu ly |
| Out-of-order payment | State machine chi tien; event cu ghi audit nhung khong lui state |
| Kafka lag | Tang consumer den so partition; neu het partition, khong tang pod vo ich |
| Aurora failover | Giu retry bounded; kiem tra RDS Proxy; cam retry vo han |
| Redis outage | Chuyen cache-miss mode; tat feature presence/rate phu; order van dung PostgreSQL |
| AI outage | D2, canned response da duyet, operator takeover |
| Spot interruption | Drain, checkpoint, requeue; critical service co On-Demand base |
| Stream starvation | Bao operator, giam bitrate/ABR, chuyen ingest du phong neu da rehearsal |

## 5. Sau su co

- Reconcile order/payment/inventory theo provider ledger.
- Replay event theo event ID, khong replay mu.
- Xac nhan khong cross-tenant va khong mat audit trail.
- Viet timeline, impact, root cause, contributing factors va owner/action co han.
- Cap nhat load/chaos test de su co khong lap lai.
