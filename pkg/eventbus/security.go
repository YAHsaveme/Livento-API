package eventbus

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/livento/livento/pkg/config"
	"github.com/segmentio/kafka-go"
	"github.com/segmentio/kafka-go/sasl"
	"github.com/segmentio/kafka-go/sasl/plain"
	"github.com/segmentio/kafka-go/sasl/scram"
)

var ErrInvalidKafkaSecurityConfig = errors.New("invalid Kafka security configuration")

func NewKafkaTransport(cfg config.KafkaConfig) (*kafka.Transport, error) {
	tlsConfig, mechanism, err := kafkaSecurity(cfg)
	if err != nil {
		return nil, err
	}
	return &kafka.Transport{TLS: tlsConfig, SASL: mechanism}, nil
}

func NewKafkaDialer(cfg config.KafkaConfig) (*kafka.Dialer, error) {
	tlsConfig, mechanism, err := kafkaSecurity(cfg)
	if err != nil {
		return nil, err
	}
	return &kafka.Dialer{
		Timeout:       10 * time.Second,
		DualStack:     true,
		TLS:           tlsConfig,
		SASLMechanism: mechanism,
	}, nil
}

func kafkaSecurity(cfg config.KafkaConfig) (*tls.Config, sasl.Mechanism, error) {
	protocol := strings.ToUpper(strings.TrimSpace(cfg.SecurityProtocol))
	if protocol == "" {
		protocol = "PLAINTEXT"
	}

	switch protocol {
	case "PLAINTEXT":
		if strings.TrimSpace(cfg.SASLUsername) != "" || strings.TrimSpace(cfg.SASLPassword) != "" {
			return nil, nil, fmt.Errorf("%w: credentials cannot be sent over PLAINTEXT", ErrInvalidKafkaSecurityConfig)
		}
		return nil, nil, nil
	case "SSL", "SASL_SSL":
	default:
		return nil, nil, fmt.Errorf("%w: unsupported KAFKA_SECURITY_PROTOCOL %q", ErrInvalidKafkaSecurityConfig, protocol)
	}

	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	if caPEM := strings.TrimSpace(cfg.TLSCACertPEM); caPEM != "" && !roots.AppendCertsFromPEM([]byte(caPEM)) {
		return nil, nil, fmt.Errorf("%w: KAFKA_TLS_CA_PEM contains no valid certificate", ErrInvalidKafkaSecurityConfig)
	}
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    roots,
		ServerName: strings.TrimSpace(cfg.TLSServerName),
	}
	if protocol == "SSL" {
		return tlsConfig, nil, nil
	}

	username := strings.TrimSpace(cfg.SASLUsername)
	password := strings.TrimSpace(cfg.SASLPassword)
	if username == "" || password == "" {
		return nil, nil, fmt.Errorf("%w: SASL_SSL requires username and password", ErrInvalidKafkaSecurityConfig)
	}

	switch strings.ToUpper(strings.TrimSpace(cfg.SASLMechanism)) {
	case "PLAIN":
		return tlsConfig, plain.Mechanism{Username: username, Password: password}, nil
	case "SCRAM-SHA-256":
		mechanism, err := scram.Mechanism(scram.SHA256, username, password)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: create SCRAM-SHA-256 mechanism: %v", ErrInvalidKafkaSecurityConfig, err)
		}
		return tlsConfig, mechanism, nil
	case "", "SCRAM-SHA-512":
		mechanism, err := scram.Mechanism(scram.SHA512, username, password)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: create SCRAM-SHA-512 mechanism: %v", ErrInvalidKafkaSecurityConfig, err)
		}
		return tlsConfig, mechanism, nil
	default:
		return nil, nil, fmt.Errorf("%w: unsupported KAFKA_SASL_MECHANISM %q", ErrInvalidKafkaSecurityConfig, cfg.SASLMechanism)
	}
}
