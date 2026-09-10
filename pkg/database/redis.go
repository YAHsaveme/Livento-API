package database

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"strings"

	"github.com/redis/go-redis/v9"

	"github.com/livento/livento/pkg/config"
)

// NewRedisClient creates and validates a connection to Redis.
func NewRedisClient(ctx context.Context, cfg config.RedisConfig) (*redis.Client, error) {
	options, err := redisOptions(cfg)
	if err != nil {
		return nil, err
	}
	client := redis.NewClient(options)

	// Ping to verify connection
	if err := client.Ping(ctx).Err(); err != nil {
		client.Close()
		return nil, err
	}

	return client, nil
}

func redisOptions(cfg config.RedisConfig) (*redis.Options, error) {
	if options, err := redis.ParseURL(cfg.URL); err == nil {
		if err := configureRedisTLS(options, cfg); err != nil {
			return nil, err
		}
		if cfg.Password != "" {
			options.Password = cfg.Password
		}
		if cfg.DB != 0 {
			options.DB = cfg.DB
		}
		return options, nil
	} else if strings.Contains(cfg.URL, "://") {
		return nil, fmt.Errorf("invalid redis url %q: %w", cfg.URL, err)
	}
	if cfg.RequireTLS || strings.TrimSpace(cfg.TLSCACertPEM) != "" || strings.TrimSpace(cfg.TLSServerName) != "" {
		return nil, fmt.Errorf("redis TLS is required but REDIS_URL does not use rediss://")
	}

	return &redis.Options{
		Addr:     cfg.URL,
		Password: cfg.Password,
		DB:       cfg.DB,
	}, nil
}

func configureRedisTLS(options *redis.Options, cfg config.RedisConfig) error {
	caPEM := strings.TrimSpace(cfg.TLSCACertPEM)
	serverName := strings.TrimSpace(cfg.TLSServerName)
	if options.TLSConfig == nil {
		if cfg.RequireTLS || caPEM != "" || serverName != "" {
			return fmt.Errorf("redis TLS is required but REDIS_URL does not use rediss://")
		}
		return nil
	}

	tlsConfig := options.TLSConfig.Clone()
	tlsConfig.MinVersion = tls.VersionTLS12
	if serverName != "" {
		tlsConfig.ServerName = serverName
	}
	if caPEM != "" {
		roots, err := x509.SystemCertPool()
		if err != nil || roots == nil {
			roots = x509.NewCertPool()
		}
		if !roots.AppendCertsFromPEM([]byte(caPEM)) {
			return fmt.Errorf("REDIS_TLS_CA_PEM contains no valid certificate")
		}
		tlsConfig.RootCAs = roots
	}
	options.TLSConfig = tlsConfig
	return nil
}
