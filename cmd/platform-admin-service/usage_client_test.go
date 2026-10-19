package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestUsageClientTreatsAnUnreadableOKAsAmbiguousNotGranted(t *testing.T) {
	for name, body := range map[string]string{"html page": "<html>ok</html>", "truncated": `{"data":{"repl`, "empty json": `{}`, "error json": `{"error":{"code":"X"}}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		status, replayed, err := newUsageClient(srv.URL, "0123456789abcdef").Grant(context.Background(), grantRequest{})
		srv.Close()
		if err == nil || replayed {
			t.Fatalf("%s: want an error, got status=%d replayed=%v err=%v", name, status, replayed, err)
		}
		if got, _ := classifyGrant(status, replayed, err, false); got == cmdGranted {
			t.Fatalf("%s: classified as granted", name)
		}
	}
}

func TestUsageClientIgnoresTheEnvironmentProxy(t *testing.T) {
	if tr, ok := newUsageClient("http://usage:8080", "0123456789abcdef").client.Transport.(*http.Transport); !ok || tr.Proxy != nil {
		t.Fatal("the usage client must not use an environment proxy")
	}
}

func TestCLITokenIsRefusedWhileAdministrationIsDisabled(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := issueCLIToken(ctx, adminConfig{Enabled: false}, "00000000-0000-0000-0000-000000000001", time.Minute, time.Now()); err == nil {
		t.Fatal("a token was issued with platform administration disabled")
	}
}

func TestUsageClientAcceptsTheRealGrantAnswer(t *testing.T) {
	for name, body := range map[string]string{"flat": `{"balance_ms":60000,"replayed":false}`, "enveloped": `{"success":true,"data":{"balance_ms":60000,"replayed":true}}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		status, replayed, err := newUsageClient(srv.URL, "0123456789abcdef").Grant(context.Background(), grantRequest{})
		srv.Close()
		if err != nil || status != 200 || replayed != (name == "enveloped") {
			t.Fatalf("%s: status=%d replayed=%v err=%v", name, status, replayed, err)
		}
	}
}
