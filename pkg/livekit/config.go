package livekit

import (
	"strings"
	"time"
)

const defaultClientTimeout = 10 * time.Second

// Config contains connection details for the LiveKit server.
type Config struct {
	Host      string        `json:"host" yaml:"host" mapstructure:"host"`
	APIKey    string        `json:"api_key" yaml:"api_key" mapstructure:"api_key"`
	APISecret string        `json:"api_secret" yaml:"api_secret" mapstructure:"api_secret"`
	Timeout   time.Duration `json:"timeout" yaml:"timeout" mapstructure:"timeout"`
}

func (c Config) normalized() Config {
	c.Host = strings.TrimSpace(c.Host)
	c.APIKey = strings.TrimSpace(c.APIKey)
	c.APISecret = strings.TrimSpace(c.APISecret)
	if c.Timeout <= 0 {
		c.Timeout = defaultClientTimeout
	}
	return c
}

func (c Config) Validate() error {
	c = c.normalized()
	if c.Host == "" || c.APIKey == "" || c.APISecret == "" {
		return ErrInvalidConfig
	}
	return nil
}
