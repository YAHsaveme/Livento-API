package main

import (
	"os"
	"strings"
	"testing"
)

func TestPaymentOperationalConfigurationPreservesPayOSLegacyDefault(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	forbidden := []string{
		`config.GetEnv("MOMO_ENDPOINT", "https://`,
		`config.GetEnv("MOMO_PARTNER_NAME", "LIVENTO")`,
		`config.GetEnv("MOMO_STORE_ID", "LIVENTO")`,
		`config.GetEnv("MOMO_REQUEST_TYPE", "captureWallet")`,
	}
	for _, literal := range forbidden {
		if strings.Contains(text, literal) {
			t.Errorf("operational payment fallback must not exist: %s", literal)
		}
	}
	required := []string{
		`config.GetEnv("MOMO_ENDPOINT", "")`,
		`config.GetEnv("MOMO_PARTNER_NAME", "")`,
		`config.GetEnv("MOMO_STORE_ID", "")`,
		`config.GetEnv("MOMO_REQUEST_TYPE", "")`,
		`config.GetEnv("PAYOS_ENDPOINT", "https://api-merchant.payos.vn")`,
	}
	for _, literal := range required {
		if !strings.Contains(text, literal) {
			t.Errorf("missing explicit empty default: %s", literal)
		}
	}
}

func TestComposePreservesPayOSLegacyEndpoint(t *testing.T) {
	source, err := os.ReadFile("../../docker-compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(source), "PAYOS_ENDPOINT: ${PAYOS_ENDPOINT:-https://api-merchant.payos.vn}") {
		t.Fatal("missing zero-env PayOS endpoint fallback")
	}
}
