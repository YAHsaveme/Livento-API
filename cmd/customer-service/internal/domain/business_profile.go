package domain

import (
	"bytes"
	"encoding/json"
	"time"
)

// BusinessProfile describes a workspace's declared product segmentation, never
// the legal identity of its members. Missing evidence is represented explicitly.
type BusinessProfile struct {
	AccountKind      string     `json:"account_kind"`
	OrganizationKind string     `json:"organization_kind"`
	OperatingScale   string     `json:"operating_scale"`
	Provenance       string     `json:"provenance"`
	Version          int64      `json:"version"`
	UpdatedAt        *time.Time `json:"updated_at"`
}

type BusinessProfileChange struct {
	BusinessProfile
	ExpectedVersion *int64 `json:"expected_version"`
	Purpose         string `json:"purpose"`
}

// Read-only fields on the stored profile are deliberately absent from commands.
func (p *BusinessProfileChange) UnmarshalJSON(raw []byte) error {
	var in struct {
		AccountKind      string `json:"account_kind"`
		OrganizationKind string `json:"organization_kind"`
		OperatingScale   string `json:"operating_scale"`
		Provenance       string `json:"provenance"`
		ExpectedVersion  *int64 `json:"expected_version"`
		Purpose          string `json:"purpose"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return ErrInvalidInput
	}
	*p = BusinessProfileChange{BusinessProfile: BusinessProfile{AccountKind: in.AccountKind, OrganizationKind: in.OrganizationKind, OperatingScale: in.OperatingScale, Provenance: in.Provenance}, ExpectedVersion: in.ExpectedVersion, Purpose: in.Purpose}
	return nil
}

func UnknownBusinessProfile() BusinessProfile {
	return BusinessProfile{AccountKind: "unknown", OrganizationKind: "unknown", OperatingScale: "unknown", Provenance: "unknown"}
}
func oneOf(v string, allowed ...string) bool {
	for _, a := range allowed {
		if v == a {
			return true
		}
	}
	return false
}
func (p BusinessProfile) Validate() error {
	if !oneOf(p.AccountKind, "individual", "organization", "unknown") || !oneOf(p.OrganizationKind, "retail_shop", "business", "other", "unknown") || !oneOf(p.OperatingScale, "solo", "micro", "small", "medium", "large", "enterprise", "unknown") || !oneOf(p.Provenance, "self_declared", "operator_verified", "imported_verified", "unknown") {
		return ErrInvalidInput
	}
	if p.AccountKind != "organization" && p.OrganizationKind != "unknown" {
		return ErrInvalidInput
	}
	if (p.AccountKind == "unknown" && p.OperatingScale != "unknown") || (p.Provenance == "unknown" && (p.AccountKind != "unknown" || p.OrganizationKind != "unknown" || p.OperatingScale != "unknown")) {
		return ErrInvalidInput
	}
	return nil
}
func (p BusinessProfileChange) Validate() error {
	if p.ExpectedVersion == nil || *p.ExpectedVersion < 0 || p.Purpose != "classification_review" || p.Version != 0 || p.UpdatedAt != nil {
		return ErrInvalidInput
	}
	return p.BusinessProfile.Validate()
}
