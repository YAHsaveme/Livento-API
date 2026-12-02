package payment

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// The settlement evidence (OC3 ADR-001) is read ONLY from signed webhook data: the same fields outside `data`, or a
// tampered value inside it, never reach the movement. All values are synthetic.
func TestPayOSWebhookEvidenceComesFromSignedData(t *testing.T) {
	data := `{"orderCode":100000123,"amount":499000,"description":"LIVENTO","accountNumber":"TEST-0000123456","reference":"FT-TEST-1",` +
		`"transactionDateTime":"2026-11-06 10:15:00","currency":"VND","paymentLinkId":"link-1","code":"00","desc":"success",` +
		`"counterAccountBankId":"","counterAccountBankName":"TEST BANK","counterAccountName":"TEST PAYER","counterAccountNumber":"TEST-0000987654",` +
		`"virtualAccountName":"","virtualAccountNumber":""}`
	signature := signPayOS(canonicalPayOSData(mustMap(t, data)), testChecksumKey)
	callback, err := newTestPayOS("https://payos.example").ParseAndVerifyCallback(webhook("00", true, data, signature))
	if err != nil {
		t.Fatal(err)
	}
	ev := callback.Evidence
	want := time.Date(2026, 11, 6, 3, 15, 0, 0, time.UTC) // 10:15 in Vietnam
	if ev.Provenance != domain.ProvenancePayOSWebhook || ev.EffectiveAt == nil || !ev.EffectiveAt.Equal(want) || ev.EffectiveAtRaw != "2026-11-06 10:15:00" {
		t.Fatalf("signed bank time is read as Asia/Ho_Chi_Minh: %+v", ev)
	}
	if ev.BeneficiaryAccount != "TEST-0000123456" || ev.CounterpartyName != "TEST PAYER" || ev.CounterpartyAccount != "TEST-0000987654" || ev.CounterpartyBank != "TEST BANK" {
		t.Fatalf("accounts and payer come from the signed data: %+v", ev)
	}

	tampered := `{"orderCode":100000123,"amount":499000,"description":"LIVENTO","accountNumber":"TEST-0000999999","reference":"FT-TEST-1",` +
		`"transactionDateTime":"2026-11-06 10:15:00","currency":"VND","paymentLinkId":"link-1","code":"00","desc":"success"}`
	if _, err := newTestPayOS("https://payos.example").ParseAndVerifyCallback(webhook("00", true, tampered, signature)); err == nil {
		t.Fatal("a changed receiving account invalidates the signature")
	}
}

func TestPayOSLookupCarriesTheTransactionEvidence(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":"00","data":{"id":"link-1","orderCode":100000123,"amount":499000,"amountPaid":499000,"status":"PAID",` +
			`"transactions":[{"reference":"FT-TEST-1","transactionDateTime":"2026-11-06 10:15:00","accountNumber":"TEST-0000123456",` +
			`"counterAccountName":"TEST PAYER","counterAccountNumber":null,"counterAccountBankName":"TEST BANK"}]}}`))
	}))
	defer server.Close()
	p := newTestPayOS(server.URL)
	p.client = server.Client()
	result, err := p.LookupPayment(t.Context(), "100000123")
	if err != nil {
		t.Fatal(err)
	}
	ev := result.Evidence
	if !result.Paid || result.Reference != "FT-TEST-1" || ev.Provenance != domain.ProvenancePayOSReconcile || ev.EffectiveAt == nil ||
		ev.BeneficiaryAccount != "TEST-0000123456" || ev.CounterpartyName != "TEST PAYER" || ev.CounterpartyAccount != "" {
		t.Fatalf("lookup evidence: %+v %+v", result, ev)
	}
}
