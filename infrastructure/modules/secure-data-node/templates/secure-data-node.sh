#!/bin/bash
set -euo pipefail
umask 077

REGION="$1"
VOLUME_ID="$2"
PARAMETER_PREFIX="$3"
LOG_GROUP="$4"
REDIS_IMAGE="$5"
KAFKA_IMAGE="$6"
CLICKHOUSE_IMAGE="$7"
MOUNT_ROOT="/srv/livento-data"

exec > >(logger -t livento-data-bootstrap) 2>&1

get_parameter() {
  aws ssm get-parameter \
    --region "$REGION" \
    --name "$PARAMETER_PREFIX/$1" \
    --with-decryption \
    --query 'Parameter.Value' \
    --output text
}

find_data_device() {
  local normalized_volume_id="${VOLUME_ID//-/}"
  local candidate
  for _ in $(seq 1 120); do
    if [[ -b /dev/sdf ]]; then
      echo /dev/sdf
      return 0
    fi
    for candidate in /dev/nvme*n1; do
      [[ -b "$candidate" ]] || continue
      if command -v ebsnvme-id >/dev/null 2>&1 && ebsnvme-id -v "$candidate" 2>/dev/null | grep -q "$normalized_volume_id"; then
        echo "$candidate"
        return 0
      fi
    done
    sleep 5
  done
  return 1
}

dnf install -y docker openssl xfsprogs
systemctl enable --now docker

DATA_DEVICE="$(find_data_device)"
if ! blkid "$DATA_DEVICE" >/dev/null 2>&1; then
  mkfs.xfs -f "$DATA_DEVICE"
fi
install -d -m 0750 "$MOUNT_ROOT"
DATA_UUID="$(blkid -s UUID -o value "$DATA_DEVICE")"
grep -q "UUID=$DATA_UUID" /etc/fstab || echo "UUID=$DATA_UUID $MOUNT_ROOT xfs defaults,nofail,nodev,nosuid 0 2" >> /etc/fstab
mountpoint -q "$MOUNT_ROOT" || mount "$MOUNT_ROOT"

for path in redis/data redis/config kafka/data kafka/secrets clickhouse/data clickhouse/log clickhouse/config clickhouse/init; do
  install -d -m 0750 "$MOUNT_ROOT/$path"
done

TLS_CA_PEM="$(get_parameter TLS_CA_PEM)"
TLS_CERT_PEM="$(get_parameter TLS_CERT_PEM)"
TLS_KEY_PEM="$(get_parameter TLS_KEY_PEM)"
REDIS_PASSWORD="$(get_parameter REDIS_PASSWORD)"
KAFKA_SASL_USERNAME="$(get_parameter KAFKA_SASL_USERNAME)"
KAFKA_SASL_PASSWORD="$(get_parameter KAFKA_SASL_PASSWORD)"
KAFKA_CLUSTER_ID="$(get_parameter KAFKA_CLUSTER_ID)"
KAFKA_KEYSTORE_PASSWORD="$(get_parameter KAFKA_KEYSTORE_PASSWORD)"
CLICKHOUSE_USER="$(get_parameter CLICKHOUSE_USER)"
CLICKHOUSE_PASSWORD="$(get_parameter CLICKHOUSE_PASSWORD)"

[[ "$KAFKA_SASL_USERNAME" =~ ^[A-Za-z0-9._-]+$ ]] || { echo "Invalid Kafka username"; exit 1; }
[[ "$CLICKHOUSE_USER" =~ ^[A-Za-z0-9_]+$ ]] || { echo "Invalid ClickHouse username"; exit 1; }

printf '%s\n' "$TLS_CA_PEM" > "$MOUNT_ROOT/kafka/secrets/ca.crt"
printf '%s\n' "$TLS_CERT_PEM" > "$MOUNT_ROOT/kafka/secrets/server.crt"
printf '%s\n' "$TLS_KEY_PEM" > "$MOUNT_ROOT/kafka/secrets/server.key"
cp "$MOUNT_ROOT/kafka/secrets/ca.crt" "$MOUNT_ROOT/redis/config/ca.crt"
cp "$MOUNT_ROOT/kafka/secrets/server.crt" "$MOUNT_ROOT/redis/config/server.crt"
cp "$MOUNT_ROOT/kafka/secrets/server.key" "$MOUNT_ROOT/redis/config/server.key"
cp "$MOUNT_ROOT/kafka/secrets/ca.crt" "$MOUNT_ROOT/clickhouse/config/ca.crt"
cp "$MOUNT_ROOT/kafka/secrets/server.crt" "$MOUNT_ROOT/clickhouse/config/server.crt"
cp "$MOUNT_ROOT/kafka/secrets/server.key" "$MOUNT_ROOT/clickhouse/config/server.key"

cat > "$MOUNT_ROOT/redis/config/redis.conf" <<EOF
bind 0.0.0.0
protected-mode yes
port 0
tls-port 6379
tls-cert-file /etc/redis/tls/server.crt
tls-key-file /etc/redis/tls/server.key
tls-ca-cert-file /etc/redis/tls/ca.crt
tls-auth-clients no
requirepass $REDIS_PASSWORD
appendonly yes
appendfsync everysec
maxmemory 768mb
maxmemory-policy allkeys-lru
save 60 1000
EOF

printf '%s\n' "$KAFKA_KEYSTORE_PASSWORD" > "$MOUNT_ROOT/kafka/secrets/kafka_keystore_creds"
printf '%s\n' "$KAFKA_KEYSTORE_PASSWORD" > "$MOUNT_ROOT/kafka/secrets/kafka_ssl_key_creds"
printf '%s\n' "$KAFKA_KEYSTORE_PASSWORD" > "$MOUNT_ROOT/kafka/secrets/kafka_truststore_creds"
cat > "$MOUNT_ROOT/kafka/secrets/broker_jaas.conf" <<EOF
KafkaServer {
  org.apache.kafka.common.security.plain.PlainLoginModule required
  username="$KAFKA_SASL_USERNAME"
  password="$KAFKA_SASL_PASSWORD"
  user_$KAFKA_SASL_USERNAME="$KAFKA_SASL_PASSWORD";
};
EOF
cat > "$MOUNT_ROOT/kafka/secrets/client.properties" <<EOF
security.protocol=SASL_SSL
sasl.mechanism=PLAIN
sasl.jaas.config=org.apache.kafka.common.security.plain.PlainLoginModule required username="$KAFKA_SASL_USERNAME" password="$KAFKA_SASL_PASSWORD";
ssl.truststore.location=/etc/kafka/secrets/kafka.truststore.jks
ssl.truststore.password=$KAFKA_KEYSTORE_PASSWORD
ssl.endpoint.identification.algorithm=https
EOF

docker pull "$REDIS_IMAGE"
docker pull "$KAFKA_IMAGE"
docker pull "$CLICKHOUSE_IMAGE"

openssl pkcs12 -export \
  -in "$MOUNT_ROOT/kafka/secrets/server.crt" \
  -inkey "$MOUNT_ROOT/kafka/secrets/server.key" \
  -certfile "$MOUNT_ROOT/kafka/secrets/ca.crt" \
  -name kafka \
  -out "$MOUNT_ROOT/kafka/secrets/kafka.keystore.p12" \
  -passout "pass:$KAFKA_KEYSTORE_PASSWORD"

docker run --rm --user 0:0 \
  -v "$MOUNT_ROOT/kafka/secrets:/work" \
  --entrypoint /bin/bash "$KAFKA_IMAGE" -ceu '
    password="$(cat /work/kafka_keystore_creds)"
    keytool -importcert -noprompt -alias livento-ca -file /work/ca.crt \
      -keystore /work/kafka.truststore.jks -storepass "$password"
  '

CLICKHOUSE_PASSWORD_SHA256="$(printf '%s' "$CLICKHOUSE_PASSWORD" | sha256sum | awk '{print $1}')"
cat > "$MOUNT_ROOT/clickhouse/config/tls.xml" <<EOF
<clickhouse>
  <listen_host>0.0.0.0</listen_host>
  <tcp_port_secure>9440</tcp_port_secure>
  <openSSL>
    <server>
      <certificateFile>/etc/clickhouse-server/tls/server.crt</certificateFile>
      <privateKeyFile>/etc/clickhouse-server/tls/server.key</privateKeyFile>
      <caConfig>/etc/clickhouse-server/tls/ca.crt</caConfig>
      <verificationMode>none</verificationMode>
      <cacheSessions>true</cacheSessions>
      <disableProtocols>sslv2,sslv3,tlsv1,tlsv1_1</disableProtocols>
      <preferServerCiphers>true</preferServerCiphers>
    </server>
  </openSSL>
</clickhouse>
EOF
cat > "$MOUNT_ROOT/clickhouse/config/users.xml" <<EOF
<clickhouse>
  <users>
    <default remove="remove" />
    <$CLICKHOUSE_USER>
      <password_sha256_hex>$CLICKHOUSE_PASSWORD_SHA256</password_sha256_hex>
      <networks><ip>0.0.0.0/0</ip></networks>
      <profile>default</profile>
      <quota>default</quota>
    </$CLICKHOUSE_USER>
  </users>
</clickhouse>
EOF
cat > "$MOUNT_ROOT/clickhouse/init/001-database.sql" <<'EOF'
CREATE DATABASE IF NOT EXISTS livento_analytics;
EOF

REDIS_UID="$(docker run --rm --entrypoint id "$REDIS_IMAGE" -u)"
KAFKA_UID="$(docker run --rm --entrypoint id "$KAFKA_IMAGE" -u)"
CLICKHOUSE_UID="$(docker run --rm --entrypoint id "$CLICKHOUSE_IMAGE" -u)"
chown -R "$REDIS_UID" "$MOUNT_ROOT/redis"
chown -R "$KAFKA_UID" "$MOUNT_ROOT/kafka"
chown -R "$CLICKHOUSE_UID" "$MOUNT_ROOT/clickhouse"
find "$MOUNT_ROOT" -type f -exec chmod 0600 {} +

docker rm -f livento-redis livento-kafka livento-clickhouse >/dev/null 2>&1 || true

docker run -d --name livento-redis --restart unless-stopped \
  --read-only --tmpfs /tmp:rw,noexec,nosuid,size=64m \
  --security-opt no-new-privileges:true --cap-drop ALL \
  --memory 1g --pids-limit 256 -p 6379:6379 \
  --log-driver awslogs --log-opt awslogs-region="$REGION" --log-opt awslogs-group="$LOG_GROUP" --log-opt awslogs-stream=redis \
  -v "$MOUNT_ROOT/redis/data:/data" \
  -v "$MOUNT_ROOT/redis/config:/etc/redis/tls:ro" \
  "$REDIS_IMAGE" redis-server /etc/redis/tls/redis.conf

docker run -d --name livento-kafka --restart unless-stopped \
  --security-opt no-new-privileges:true --cap-drop ALL \
  --memory 5g --pids-limit 1024 -p 9094:9094 \
  --log-driver awslogs --log-opt awslogs-region="$REGION" --log-opt awslogs-group="$LOG_GROUP" --log-opt awslogs-stream=kafka \
  -v "$MOUNT_ROOT/kafka/data:/var/lib/kafka/data" \
  -v "$MOUNT_ROOT/kafka/secrets:/etc/kafka/secrets:ro" \
  -e CLUSTER_ID="$KAFKA_CLUSTER_ID" \
  -e KAFKA_NODE_ID=1 \
  -e KAFKA_PROCESS_ROLES=broker,controller \
  -e KAFKA_CONTROLLER_QUORUM_VOTERS=1@localhost:9093 \
  -e KAFKA_LISTENERS=SASL_SSL://:9094,CONTROLLER://:9093 \
  -e KAFKA_ADVERTISED_LISTENERS=SASL_SSL://data.livento.internal:9094 \
  -e KAFKA_LISTENER_SECURITY_PROTOCOL_MAP=SASL_SSL:SASL_SSL,CONTROLLER:SSL \
  -e KAFKA_INTER_BROKER_LISTENER_NAME=SASL_SSL \
  -e KAFKA_CONTROLLER_LISTENER_NAMES=CONTROLLER \
  -e KAFKA_SASL_ENABLED_MECHANISMS=PLAIN \
  -e KAFKA_SASL_MECHANISM_INTER_BROKER_PROTOCOL=PLAIN \
  -e KAFKA_OPTS=-Djava.security.auth.login.config=/etc/kafka/secrets/broker_jaas.conf \
  -e KAFKA_SSL_KEYSTORE_FILENAME=kafka.keystore.p12 \
  -e KAFKA_SSL_KEYSTORE_TYPE=PKCS12 \
  -e KAFKA_SSL_KEYSTORE_CREDENTIALS=kafka_keystore_creds \
  -e KAFKA_SSL_KEY_CREDENTIALS=kafka_ssl_key_creds \
  -e KAFKA_SSL_TRUSTSTORE_FILENAME=kafka.truststore.jks \
  -e KAFKA_SSL_TRUSTSTORE_CREDENTIALS=kafka_truststore_creds \
  -e KAFKA_SSL_CLIENT_AUTH=none \
  -e KAFKA_LOG_DIRS=/var/lib/kafka/data \
  -e KAFKA_AUTO_CREATE_TOPICS_ENABLE=false \
  -e KAFKA_DEFAULT_REPLICATION_FACTOR=1 \
  -e KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR=1 \
  -e KAFKA_TRANSACTION_STATE_LOG_REPLICATION_FACTOR=1 \
  -e KAFKA_TRANSACTION_STATE_LOG_MIN_ISR=1 \
  -e KAFKA_GROUP_INITIAL_REBALANCE_DELAY_MS=0 \
  -e KAFKA_HEAP_OPTS=-Xms2g\ -Xmx2g \
  "$KAFKA_IMAGE"

KAFKA_TOPICS=(
  ai.artifact.ready
  ai.frame.ready
  ai.generation.completed
  ai.generation.failed
  ai.media.job.requested
  ai.response.completed
  ai.response.failed
  ai.response.received
  ai.runtime.control.event
  ai.usage.reported
  analytics.dead-letter
  chat.message.received
  livestream.ai.generation.completed
  livestream.ai.response.completed
  livestream.ai.usage.reported
  livestream.billing.usage.recorded
  livestream.chat.message.approved
  livestream.chat.message.received
  livestream.moderation.flagged
  livestream.script.received
  livento.platform.smoke
  platform.comment.moderated
  platform.reply.sent
  platform.viewer.count.updated
  stream.chat.message.received
  stream.session.asset.attached
  stream.session.asset.auto_attach_skipped
  stream.session.asset.detached
  stream.session.asset.updated
  stream.session.canceled
  stream.session.created
  stream.session.emergency_stopped
  stream.session.ended
  stream.session.failed
  stream.session.paused
  stream.session.prepare_requested
  stream.session.ready
  stream.session.resumed
  stream.session.scheduled
  stream.session.started
  stream.session.stop_requested
  stream.timeline.updated
)
for _ in $(seq 1 60); do
  if docker exec livento-kafka /opt/kafka/bin/kafka-topics.sh \
    --bootstrap-server data.livento.internal:9094 \
    --command-config /etc/kafka/secrets/client.properties \
    --list >/dev/null 2>&1; then
    break
  fi
  sleep 5
done
for topic in "${KAFKA_TOPICS[@]}"; do
  docker exec livento-kafka /opt/kafka/bin/kafka-topics.sh \
    --bootstrap-server data.livento.internal:9094 \
    --command-config /etc/kafka/secrets/client.properties \
    --create --if-not-exists --topic "$topic" --partitions 6 --replication-factor 1
  if [[ "$topic" != *.dead-letter ]]; then
    docker exec livento-kafka /opt/kafka/bin/kafka-topics.sh \
      --bootstrap-server data.livento.internal:9094 \
      --command-config /etc/kafka/secrets/client.properties \
      --create --if-not-exists --topic "$topic.dlq" --partitions 3 --replication-factor 1
  fi
done

docker run -d --name livento-clickhouse --restart unless-stopped \
  --read-only --tmpfs /tmp:rw,noexec,nosuid,size=256m \
  --security-opt no-new-privileges:true --cap-drop ALL \
  --memory 6g --pids-limit 1024 -p 9440:9440 \
  --log-driver awslogs --log-opt awslogs-region="$REGION" --log-opt awslogs-group="$LOG_GROUP" --log-opt awslogs-stream=clickhouse \
  -v "$MOUNT_ROOT/clickhouse/data:/var/lib/clickhouse" \
  -v "$MOUNT_ROOT/clickhouse/log:/var/log/clickhouse-server" \
  -v "$MOUNT_ROOT/clickhouse/config/tls.xml:/etc/clickhouse-server/config.d/tls.xml:ro" \
  -v "$MOUNT_ROOT/clickhouse/config/users.xml:/etc/clickhouse-server/users.d/livento.xml:ro" \
  -v "$MOUNT_ROOT/clickhouse/config:/etc/clickhouse-server/tls:ro" \
  -v "$MOUNT_ROOT/clickhouse/init:/docker-entrypoint-initdb.d:ro" \
  "$CLICKHOUSE_IMAGE"

unset TLS_CA_PEM TLS_CERT_PEM TLS_KEY_PEM REDIS_PASSWORD KAFKA_SASL_PASSWORD KAFKA_KEYSTORE_PASSWORD CLICKHOUSE_PASSWORD CLICKHOUSE_PASSWORD_SHA256
echo "Secure Livento data node bootstrap completed"
