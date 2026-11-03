package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type fakeOrderCodes struct {
	view domain.OrderSettingsView
	err  error
}

func (f fakeOrderCodes) GetOrderSettings(context.Context, string, string, time.Time) (domain.OrderSettingsView, error) {
	return f.view, f.err
}

func orderCodeProducts() []domain.AIProductContext {
	return []domain.AIProductContext{{ID: "zeta", Name: "Z"}, {ID: "alpha", Name: "A"}}
}

// createFacts runs Create with the given order settings and returns the brief that Runtime receives.
func createFacts(t *testing.T, source OrderCodeSource) map[string]any {
	t.Helper()
	m, auth, _ := newGenerationManager(t, orderCodeProducts())
	m.opts.OrderCodes = source
	if _, err := m.Create(context.Background(), "t1", "s1"); err != nil {
		t.Fatal(err)
	}
	return auth.created["brief"].(map[string]any)
}

func factOf(brief map[string]any, productID string) map[string]any {
	return brief["product_facts"].(map[string]map[string]any)[productID]
}

func enabledWith(codes ...domain.OrderSettingsCode) fakeOrderCodes {
	return fakeOrderCodes{view: domain.OrderSettingsView{Enabled: true, Codes: codes}}
}

func TestOrderCodeIsSentWhenEnabledAndAccepting(t *testing.T) {
	brief := createFacts(t, enabledWith(domain.OrderSettingsCode{ProductID: "zeta", Code: "G30", Accepting: true}))
	if got := factOf(brief, "zeta")["order_code"]; got != "G30" {
		t.Fatalf("order_code = %v, want G30", got)
	}
}

func TestOrderCodeIsAbsentWhenTrackingIsDisabled(t *testing.T) {
	src := enabledWith(domain.OrderSettingsCode{ProductID: "zeta", Code: "G30", Accepting: true})
	src.view.Enabled = false
	if _, ok := factOf(createFacts(t, src), "zeta")["order_code"]; ok {
		t.Fatal("order_code must not be sent while tracking is off")
	}
}

func TestOrderCodeIsAbsentWhenNotAccepting(t *testing.T) {
	brief := createFacts(t, enabledWith(domain.OrderSettingsCode{ProductID: "zeta", Code: "G30", Accepting: false}))
	if _, ok := factOf(brief, "zeta")["order_code"]; ok {
		t.Fatal("order_code must not be sent for a code that no longer accepts orders")
	}
}

func TestProductWithoutCodeHasNoOrderCode(t *testing.T) {
	brief := createFacts(t, enabledWith(domain.OrderSettingsCode{ProductID: "zeta", Code: "G30", Accepting: true}))
	if _, ok := factOf(brief, "alpha")["order_code"]; ok {
		t.Fatal("a product without a code must stay unchanged")
	}
}

func TestCodeOfAnotherProductDoesNotCreateFacts(t *testing.T) {
	brief := createFacts(t, enabledWith(domain.OrderSettingsCode{ProductID: "ghost", Code: "X1", Accepting: true}))
	if len(brief["product_facts"].(map[string]map[string]any)) != 2 {
		t.Fatal("a code for a product outside the script must not add a facts entry")
	}
}

func TestLoaderErrorDoesNotBlockScriptCreation(t *testing.T) {
	m, _, _ := newGenerationManager(t, orderCodeProducts())
	m.opts.OrderCodes = fakeOrderCodes{err: errors.New("db down")}
	if _, err := m.Create(context.Background(), "t1", "s1"); err != nil {
		t.Fatalf("Create failed because order codes could not be read: %v", err)
	}
}

func TestLoaderErrorSendsNoOrderCode(t *testing.T) {
	brief := createFacts(t, fakeOrderCodes{err: errors.New("db down")})
	if _, ok := factOf(brief, "zeta")["order_code"]; ok {
		t.Fatal("no order_code expected when the settings could not be read")
	}
}

func TestOrderCodeDoesNotChangeFactsVersion(t *testing.T) {
	without := createFacts(t, nil)["product_facts_version"]
	with := createFacts(t, enabledWith(domain.OrderSettingsCode{ProductID: "zeta", Code: "G30", Accepting: true}))["product_facts_version"]
	if with != without {
		t.Fatalf("product_facts_version changed with the order code: %v vs %v", with, without)
	}
}
