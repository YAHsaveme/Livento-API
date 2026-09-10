package database

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/pkg/config"
)

func NewPostgresPool(ctx context.Context, cfg config.DatabaseConfig) (*pgxpool.Pool, error) {
	if strings.TrimSpace(cfg.URL) == "" {
		return nil, fmt.Errorf("database url is not configured")
	}

	poolConfig, err := pgxpool.ParseConfig(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse config: %w", err)
	}
	if err := configurePostgresTLS(poolConfig, cfg); err != nil {
		return nil, err
	}

	poolConfig.MaxConns = int32(cfg.MaxOpenConns)
	poolConfig.MinConns = int32(cfg.MinConns)
	poolConfig.MaxConnLifetime = cfg.ConnMaxLifetime

	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create pool: %w", err)
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("failed to ping db: %w", err)
	}

	return pool, nil
}

func configurePostgresTLS(poolConfig *pgxpool.Config, cfg config.DatabaseConfig) error {
	if poolConfig == nil || poolConfig.ConnConfig == nil {
		return fmt.Errorf("database config is not initialized")
	}

	tlsConfigs := []*tls.Config{poolConfig.ConnConfig.TLSConfig}
	for _, fallback := range poolConfig.ConnConfig.Fallbacks {
		tlsConfigs = append(tlsConfigs, fallback.TLSConfig)
	}
	caPEM := strings.TrimSpace(cfg.TLSCACertPEM)
	if cfg.RequireTLS || caPEM != "" {
		for _, tlsConfig := range tlsConfigs {
			if tlsConfig == nil {
				return fmt.Errorf("PostgreSQL TLS is required; DATABASE_URL must set sslmode=verify-full")
			}
			if tlsConfig.InsecureSkipVerify || strings.TrimSpace(tlsConfig.ServerName) == "" {
				return fmt.Errorf("PostgreSQL certificate and hostname verification are required; use sslmode=verify-full")
			}
		}
	}
	if len(tlsConfigs) == 0 || tlsConfigs[0] == nil {
		return nil
	}

	var roots *x509.CertPool
	if caPEM != "" {
		var err error
		roots, err = x509.SystemCertPool()
		if err != nil || roots == nil {
			roots = x509.NewCertPool()
		}
		if !roots.AppendCertsFromPEM([]byte(caPEM)) {
			return fmt.Errorf("DATABASE_TLS_CA_PEM contains no valid certificate")
		}
	}
	for _, tlsConfig := range tlsConfigs {
		if tlsConfig == nil {
			continue
		}
		tlsConfig.MinVersion = tls.VersionTLS12
		if roots != nil {
			tlsConfig.RootCAs = roots
		}
	}
	return nil
}

func Close(pool *pgxpool.Pool) {
	if pool != nil {
		pool.Close()
	}
}
