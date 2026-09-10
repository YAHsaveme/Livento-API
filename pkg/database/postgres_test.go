package database

import (
	"context"
	"crypto/tls"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/pkg/config"
)

func TestNewPostgresPoolRejectsMissingURL(t *testing.T) {
	_, err := NewPostgresPool(context.Background(), config.DatabaseConfig{})
	if err == nil {
		t.Fatal("NewPostgresPool() error = nil, want missing URL error")
	}
	if !strings.Contains(err.Error(), "database url is not configured") {
		t.Fatalf("error = %q, want database url is not configured", err.Error())
	}
}

func TestConfigurePostgresTLSRejectsDowngradeAndUnverifiedModes(t *testing.T) {
	for _, dsn := range []string{
		"postgres://livento:secret@db.example.com/livento?sslmode=disable",
		"postgres://livento:secret@db.example.com/livento?sslmode=require",
		"postgres://livento:secret@db.example.com/livento?sslmode=prefer",
	} {
		poolConfig, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("ParseConfig(%q) error = %v", dsn, err)
		}
		err = configurePostgresTLS(poolConfig, config.DatabaseConfig{RequireTLS: true})
		if err == nil {
			t.Fatalf("configurePostgresTLS(%q) error = nil, want verified TLS failure", dsn)
		}
	}
}

func TestConfigurePostgresTLSAcceptsVerifyFullAndSetsMinimumVersion(t *testing.T) {
	poolConfig, err := pgxpool.ParseConfig("postgres://livento:secret@db.example.com/livento?sslmode=verify-full")
	if err != nil {
		t.Fatalf("ParseConfig() error = %v", err)
	}
	if err := configurePostgresTLS(poolConfig, config.DatabaseConfig{RequireTLS: true}); err != nil {
		t.Fatalf("configurePostgresTLS() error = %v", err)
	}
	if poolConfig.ConnConfig.TLSConfig.MinVersion != tls.VersionTLS12 {
		t.Fatal("PostgreSQL client must enforce TLS 1.2 or newer")
	}
	if poolConfig.ConnConfig.TLSConfig.ServerName != "db.example.com" {
		t.Fatalf("TLS server name = %q", poolConfig.ConnConfig.TLSConfig.ServerName)
	}
}

func TestConfigurePostgresTLSRejectsInvalidCA(t *testing.T) {
	poolConfig, err := pgxpool.ParseConfig("postgres://livento:secret@db.example.com/livento?sslmode=verify-full")
	if err != nil {
		t.Fatalf("ParseConfig() error = %v", err)
	}
	err = configurePostgresTLS(poolConfig, config.DatabaseConfig{RequireTLS: true, TLSCACertPEM: "not-a-certificate"})
	if err == nil || !strings.Contains(err.Error(), "contains no valid certificate") {
		t.Fatalf("configurePostgresTLS() error = %v, want invalid CA failure", err)
	}
}
