package domain

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestTask3BusinessProfileDefaultsAndNoInference(t *testing.T) {
	p := UnknownBusinessProfile()
	if p.AccountKind != "unknown" || p.OrganizationKind != "unknown" || p.OperatingScale != "unknown" || p.Provenance != "unknown" || p.Version != 0 || p.UpdatedAt != nil {
		t.Fatalf("unknown profile fabricated facts: %+v", p)
	}
	// The classification input cannot consume identity, plan or metric heuristics.
	for _, field := range []string{"Name", "Plan", "PlanPrice", "MemberCount", "Revenue", "Usage"} {
		if _, ok := reflect.TypeOf(BusinessProfileChange{}).FieldByName(field); ok {
			t.Fatalf("heuristic input exposed: %s", field)
		}
	}
	for _, noise := range []string{`{"name":"Enterprise Business Shop","plan_price":999999,"member_count":500,"revenue":99999999}`, `{"name":"solo","usage":1}`} {
		p := UnknownBusinessProfile()
		if err := json.Unmarshal([]byte(noise), &p); err != nil {
			t.Fatal(err)
		}
		if p.AccountKind != "unknown" || p.OperatingScale != "unknown" {
			t.Fatal("heuristic inference")
		}
	}
}

func TestTask3BusinessProfileEnumsAndSemantics(t *testing.T) {
	base := BusinessProfile{AccountKind: "organization", OrganizationKind: "unknown", OperatingScale: "unknown", Provenance: "self_declared"}
	for _, k := range []string{"retail_shop", "business", "other", "unknown"} {
		p := base
		p.OrganizationKind = k
		if err := p.Validate(); err != nil {
			t.Errorf("allowed organization %s: %v", k, err)
		}
	}
	for _, k := range []string{"solo", "micro", "small", "medium", "large", "enterprise", "unknown"} {
		p := base
		p.OperatingScale = k
		if err := p.Validate(); err != nil {
			t.Errorf("allowed scale %s: %v", k, err)
		}
	}
	for _, k := range []string{"self_declared", "operator_verified", "imported_verified"} {
		p := base
		p.Provenance = k
		if err := p.Validate(); err != nil {
			t.Errorf("allowed provenance %s: %v", k, err)
		}
	}
	for _, k := range []string{"individual", "organization", "unknown"} {
		p := UnknownBusinessProfile()
		p.AccountKind = k
		if k != "unknown" {
			p.Provenance = "operator_verified"
		}
		if err := p.Validate(); err != nil {
			t.Errorf("allowed account %s: %v", k, err)
		}
	}
	for _, f := range []string{"account", "organization", "scale", "provenance", "individual_org", "unknown_evidence", "unknown_org"} {
		t.Run(f, func(t *testing.T) {
			p := base
			switch f {
			case "account":
				p.AccountKind = "company"
			case "organization":
				p.OrganizationKind = "legal_company"
			case "scale":
				p.OperatingScale = "huge"
			case "provenance":
				p.Provenance = "guessed"
			case "individual_org":
				p.AccountKind = "individual"
				p.OrganizationKind = "business"
			case "unknown_evidence":
				p.Provenance = "unknown"
			case "unknown_org":
				p.AccountKind = "unknown"
				p.OrganizationKind = "retail_shop"
			}
			if p.Validate() == nil {
				t.Fatal("invalid/contradictory profile accepted")
			}
		})
	}
}

func TestTask3ProfileChangeRequiresPreconditionAndPurpose(t *testing.T) {
	zero := int64(0)
	good := BusinessProfileChange{BusinessProfile: UnknownBusinessProfile(), ExpectedVersion: &zero, Purpose: "classification_review"}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"precondition", "negative", "purpose", "credential"} {
		p := good
		switch f {
		case "precondition":
			p.ExpectedVersion = nil
		case "negative":
			n := int64(-1)
			p.ExpectedVersion = &n
		case "purpose":
			p.Purpose = ""
		case "credential":
			p.Purpose = strings.Repeat("secret", 10)
		}
		if p.Validate() == nil {
			t.Errorf("invalid change accepted: %s", f)
		}
	}
}

func TestTask3ProfileWireRejectsReadOnlyAndCredentialFields(t *testing.T) {
	for _, field := range []string{`"version":0`, `"updated_at":null`, `"email":"private@example.test"`, `"password_hash":"private"`} {
		var in BusinessProfileChange
		body := `{"account_kind":"unknown","organization_kind":"unknown","operating_scale":"unknown","provenance":"unknown","expected_version":0,"purpose":"classification_review",` + field + `}`
		if json.Unmarshal([]byte(body), &in) == nil {
			t.Errorf("wire accepted forbidden field %s", field)
		}
	}
}
