package config

import (
	"reflect"
	"testing"
	"time"
)

func TestGetEnvHelpers(t *testing.T) {
	t.Setenv("STRING_VALUE", "configured")
	t.Setenv("INT_VALUE", "42")
	t.Setenv("BAD_INT_VALUE", "not-an-int")
	t.Setenv("FLOAT_VALUE", "1.15")
	t.Setenv("BAD_FLOAT_VALUE", "not-a-float")
	t.Setenv("DURATION_VALUE", "2h30m")
	t.Setenv("BAD_DURATION_VALUE", "forever")
	t.Setenv("BOOL_VALUE", "true")
	t.Setenv("BAD_BOOL_VALUE", "sometimes")
	t.Setenv("SLICE_VALUE", "a,b,c")

	if got := GetEnv("STRING_VALUE", "fallback"); got != "configured" {
		t.Fatalf("GetEnv() = %q, want configured", got)
	}
	if got := GetEnv("MISSING_VALUE", "fallback"); got != "fallback" {
		t.Fatalf("GetEnv() missing = %q, want fallback", got)
	}
	if got := GetEnvInt("INT_VALUE", 7); got != 42 {
		t.Fatalf("GetEnvInt() = %d, want 42", got)
	}
	if got := GetEnvInt("BAD_INT_VALUE", 7); got != 7 {
		t.Fatalf("GetEnvInt() invalid = %d, want fallback", got)
	}
	if got := GetEnvFloat("FLOAT_VALUE", 1); got != 1.15 {
		t.Fatalf("GetEnvFloat() = %v, want 1.15", got)
	}
	if got := GetEnvFloat("BAD_FLOAT_VALUE", 1); got != 1 {
		t.Fatalf("GetEnvFloat() invalid = %v, want fallback", got)
	}
	if got := GetEnvDuration("DURATION_VALUE", time.Minute); got != 150*time.Minute {
		t.Fatalf("GetEnvDuration() = %s, want 2h30m", got)
	}
	if got := GetEnvDuration("BAD_DURATION_VALUE", time.Minute); got != time.Minute {
		t.Fatalf("GetEnvDuration() invalid = %s, want fallback", got)
	}
	if got := GetEnvBool("BOOL_VALUE", false); !got {
		t.Fatal("GetEnvBool() = false, want true")
	}
	if got := GetEnvBool("BAD_BOOL_VALUE", true); !got {
		t.Fatal("GetEnvBool() invalid should use fallback")
	}
	if got := GetEnvSlice("SLICE_VALUE", nil, ","); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Fatalf("GetEnvSlice() = %#v, want three values", got)
	}
}

func TestLoadConfigUsesEnvironmentOverrides(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://example")
	t.Setenv("DB_MAX_OPEN_CONNS", "55")
	t.Setenv("DB_MIN_CONNS", "11")
	t.Setenv("DB_CONN_MAX_LIFETIME", "45m")
	t.Setenv("REDIS_URL", "redis:6379")
	t.Setenv("REDIS_PASSWORD", "secret")
	t.Setenv("REDIS_DB", "3")
	t.Setenv("KAFKA_BROKERS", "kafka-1:9092,kafka-2:9092")
	t.Setenv("KAFKA_GROUP_ID", "workers")
	t.Setenv("KAFKA_CONSUMER_MAX_ATTEMPTS", "5")
	t.Setenv("KAFKA_CONSUMER_INITIAL_BACKOFF", "250ms")
	t.Setenv("KAFKA_CONSUMER_MAX_BACKOFF", "12s")
	t.Setenv("KAFKA_DLQ_ENABLED", "true")
	t.Setenv("KAFKA_DLQ_TOPIC_SUFFIX", ".dead-letter")
	t.Setenv("JWT_SECRET", "jwt-secret")
	t.Setenv("JWT_ACCESS_TTL", "5m")
	t.Setenv("JWT_REFRESH_TTL", "24h")
	t.Setenv("JWT_ISSUER", "issuer.example")
	t.Setenv("JWT_AUDIENCE", "audience.example")
	t.Setenv("JWT_REQUIRE_TOKEN_TYPE", "true")
	t.Setenv("PORT", "9090")
	t.Setenv("LOG_LEVEL", "debug")

	db := LoadDatabaseConfig()
	if db.URL != "postgres://example" || db.MaxOpenConns != 55 || db.MinConns != 11 || db.ConnMaxLifetime != 45*time.Minute {
		t.Fatalf("LoadDatabaseConfig() = %#v", db)
	}

	redis := LoadRedisConfig()
	if redis.URL != "redis:6379" || redis.Password != "secret" || redis.DB != 3 {
		t.Fatalf("LoadRedisConfig() = %#v", redis)
	}

	kafka := LoadKafkaConfig()
	if !reflect.DeepEqual(kafka.Brokers, []string{"kafka-1:9092", "kafka-2:9092"}) ||
		kafka.GroupID != "workers" || kafka.ConsumerMaxAttempts != 5 ||
		kafka.ConsumerInitialBackoff != 250*time.Millisecond || kafka.ConsumerMaxBackoff != 12*time.Second ||
		!kafka.DeadLetterEnabled || kafka.DeadLetterTopicSuffix != ".dead-letter" {
		t.Fatalf("LoadKafkaConfig() = %#v", kafka)
	}

	jwt := LoadJWTConfig()
	if jwt.Secret != "jwt-secret" || jwt.Issuer != "issuer.example" || jwt.Audience != "audience.example" || !jwt.RequireTokenType || jwt.AccessTTL != 5*time.Minute || jwt.RefreshTTL != 24*time.Hour {
		t.Fatalf("LoadJWTConfig() = %#v", jwt)
	}

	server := LoadServerConfig()
	if server.Port != "9090" || server.LogLevel != "debug" {
		t.Fatalf("LoadServerConfig() = %#v", server)
	}
}

func TestLoadSMTPConfigReadsOptionalReplyTo(t *testing.T) {
	t.Setenv("SMTP_HOST", "smtp.example.test")
	t.Setenv("SMTP_PORT", "2525")
	t.Setenv("SMTP_USER", "mailer")
	t.Setenv("SMTP_PASS", "password")
	t.Setenv("SMTP_SENDER", "noreply@example.test")
	t.Setenv("SMTP_REPLY_TO", "support@example.test")

	cfg := LoadSMTPConfig()
	if cfg.Host != "smtp.example.test" || cfg.Port != 2525 || cfg.Username != "mailer" || cfg.Password != "password" || cfg.Sender != "noreply@example.test" || cfg.ReplyTo != "support@example.test" {
		t.Fatalf("LoadSMTPConfig() = %#v", cfg)
	}
}

func TestLoadDatabaseConfigBoundsPoolSize(t *testing.T) {
	t.Setenv("DB_MAX_OPEN_CONNS", "4")
	t.Setenv("DB_MIN_CONNS", "9")

	db := LoadDatabaseConfig()
	if db.MaxOpenConns != 4 || db.MinConns != 4 {
		t.Fatalf("LoadDatabaseConfig() = %#v, want bounded pool", db)
	}
}

func TestLoadDatabaseConfigSupportsLegacyIdleSetting(t *testing.T) {
	t.Setenv("DB_MAX_OPEN_CONNS", "12")
	t.Setenv("DB_MAX_IDLE_CONNS", "3")

	db := LoadDatabaseConfig()
	if db.MinConns != 3 {
		t.Fatalf("MinConns = %d, want legacy value 3", db.MinConns)
	}
}

func TestLoadDatabaseConfigRequiresTLSInProduction(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("DATABASE_TLS_REQUIRED", "false")
	t.Setenv("DATABASE_TLS_CA_PEM", "rds-ca-bundle")

	cfg := LoadDatabaseConfig()
	if !cfg.RequireTLS {
		t.Fatal("production PostgreSQL must require verified TLS")
	}
	if cfg.TLSCACertPEM != "rds-ca-bundle" {
		t.Fatalf("TLS CA = %q", cfg.TLSCACertPEM)
	}
}

func TestLoadKafkaConfigFailsClosedInProduction(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("KAFKA_SECURITY_PROTOCOL", "")

	cfg := LoadKafkaConfig()
	if cfg.SecurityProtocol != "SASL_SSL" {
		t.Fatalf("SecurityProtocol = %q, want SASL_SSL", cfg.SecurityProtocol)
	}
	if cfg.AllowAutoTopicCreation {
		t.Fatal("production must not auto-create Kafka topics")
	}
}

func TestLoadRedisConfigRequiresTLSInProduction(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("REDIS_TLS_REQUIRED", "false")
	t.Setenv("REDIS_TLS_CA_PEM", "private-ca")
	t.Setenv("REDIS_TLS_SERVER_NAME", "data.livento.internal")

	cfg := LoadRedisConfig()
	if !cfg.RequireTLS {
		t.Fatal("production Redis must require TLS even when REDIS_TLS_REQUIRED=false")
	}
	if cfg.TLSCACertPEM != "private-ca" || cfg.TLSServerName != "data.livento.internal" {
		t.Fatalf("LoadRedisConfig() = %#v", cfg)
	}
}

func TestLoadHTTPServerConfigFailsClosedForSharedRateLimitInProduction(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("RATE_LIMIT_FAIL_CLOSED", "false")
	t.Setenv("RATE_LIMIT_REDIS_PREFIX", "  livento:production:ratelimit:  ")

	cfg := LoadHTTPServerConfig()
	if !cfg.RateLimitFailClosed {
		t.Fatal("production shared rate limit must fail closed even when RATE_LIMIT_FAIL_CLOSED=false")
	}
	if cfg.RateLimitRedisPrefix != "livento:production:ratelimit" {
		t.Fatalf("RateLimitRedisPrefix = %q", cfg.RateLimitRedisPrefix)
	}
}

func TestLoadHTTPServerConfigAllowsExplicitDevRateLimitFailClosed(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("RATE_LIMIT_FAIL_CLOSED", "true")

	cfg := LoadHTTPServerConfig()
	if !cfg.RateLimitFailClosed {
		t.Fatal("development must honor an explicit fail-closed rate limit setting")
	}
}
