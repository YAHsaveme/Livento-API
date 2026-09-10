package eventbus

import (
	"errors"
	"testing"

	"github.com/livento/livento/pkg/config"
)

func TestKafkaSecurityRejectsCredentialsOverPlaintext(t *testing.T) {
	_, err := NewKafkaTransport(config.KafkaConfig{
		SecurityProtocol: "PLAINTEXT",
		SASLUsername:     "livento",
		SASLPassword:     "secret",
	})
	if !errors.Is(err, ErrInvalidKafkaSecurityConfig) {
		t.Fatalf("NewKafkaTransport() error = %v, want ErrInvalidKafkaSecurityConfig", err)
	}
}

func TestKafkaSecurityRequiresCompleteSASLCredentials(t *testing.T) {
	_, err := NewKafkaDialer(config.KafkaConfig{
		SecurityProtocol: "SASL_SSL",
		SASLUsername:     "livento",
	})
	if !errors.Is(err, ErrInvalidKafkaSecurityConfig) {
		t.Fatalf("NewKafkaDialer() error = %v, want ErrInvalidKafkaSecurityConfig", err)
	}
}

func TestKafkaSecurityBuildsTLS12SCRAMTransport(t *testing.T) {
	transport, err := NewKafkaTransport(config.KafkaConfig{
		SecurityProtocol: "SASL_SSL",
		SASLMechanism:    "SCRAM-SHA-512",
		SASLUsername:     "livento",
		SASLPassword:     "secret",
		TLSServerName:    "data.livento.internal",
	})
	if err != nil {
		t.Fatalf("NewKafkaTransport() error = %v", err)
	}
	if transport.TLS == nil || transport.TLS.MinVersion == 0 {
		t.Fatal("Kafka transport must enforce a TLS minimum version")
	}
	if transport.TLS.ServerName != "data.livento.internal" {
		t.Fatalf("TLS server name = %q", transport.TLS.ServerName)
	}
	if transport.SASL == nil {
		t.Fatal("Kafka transport must configure SASL")
	}
}

func TestKafkaSecurityRejectsInvalidCAPEM(t *testing.T) {
	_, err := NewKafkaTransport(config.KafkaConfig{
		SecurityProtocol: "SSL",
		TLSCACertPEM:     "not-a-certificate",
	})
	if !errors.Is(err, ErrInvalidKafkaSecurityConfig) {
		t.Fatalf("NewKafkaTransport() error = %v, want ErrInvalidKafkaSecurityConfig", err)
	}
}
