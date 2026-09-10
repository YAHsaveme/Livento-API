package database

import (
	"context"
	"crypto/tls"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/livento/livento/pkg/config"
)

func TestNewRedisClientAcceptsRedisURL(t *testing.T) {
	server := miniredis.RunT(t)

	client, err := NewRedisClient(context.Background(), config.RedisConfig{
		URL: "redis://" + server.Addr() + "/0",
	})
	if err != nil {
		t.Fatalf("NewRedisClient() error = %v", err)
	}
	defer client.Close()

	if got := client.Options().Addr; got != server.Addr() {
		t.Fatalf("redis addr = %q, want %q", got, server.Addr())
	}
}

func TestNewRedisClientAcceptsHostPort(t *testing.T) {
	server := miniredis.RunT(t)

	client, err := NewRedisClient(context.Background(), config.RedisConfig{
		URL: server.Addr(),
	})
	if err != nil {
		t.Fatalf("NewRedisClient() error = %v", err)
	}
	defer client.Close()

	if got := client.Options().Addr; got != server.Addr() {
		t.Fatalf("redis addr = %q, want %q", got, server.Addr())
	}
}

func TestRedisOptionsReturnsMalformedURLError(t *testing.T) {
	_, err := redisOptions(config.RedisConfig{URL: "redis://[invalid-host"})
	if err == nil {
		t.Fatal("redisOptions() error = nil, want malformed URL error")
	}
	if !strings.Contains(err.Error(), "invalid redis url") {
		t.Fatalf("error = %q, want invalid redis url", err.Error())
	}
}

func TestRedisOptionsRequiresTLSInProduction(t *testing.T) {
	_, err := redisOptions(config.RedisConfig{URL: "redis://data.livento.internal:6379/0", RequireTLS: true})
	if err == nil || !strings.Contains(err.Error(), "does not use rediss://") {
		t.Fatalf("redisOptions() error = %v, want TLS-required failure", err)
	}
}

func TestRedisOptionsConfiguresTLS12AndServerName(t *testing.T) {
	options, err := redisOptions(config.RedisConfig{
		URL:           "rediss://data.livento.internal:6379/0",
		RequireTLS:    true,
		TLSServerName: "data.livento.internal",
	})
	if err != nil {
		t.Fatalf("redisOptions() error = %v", err)
	}
	if options.TLSConfig == nil || options.TLSConfig.MinVersion != tls.VersionTLS12 {
		t.Fatal("redisOptions() must enforce TLS 1.2 or newer")
	}
	if options.TLSConfig.ServerName != "data.livento.internal" {
		t.Fatalf("TLS server name = %q", options.TLSConfig.ServerName)
	}
}

func TestRedisOptionsRejectsInvalidPrivateCA(t *testing.T) {
	_, err := redisOptions(config.RedisConfig{
		URL:          "rediss://data.livento.internal:6379/0",
		TLSCACertPEM: "not-a-certificate",
	})
	if err == nil || !strings.Contains(err.Error(), "contains no valid certificate") {
		t.Fatalf("redisOptions() error = %v, want invalid CA failure", err)
	}
}
