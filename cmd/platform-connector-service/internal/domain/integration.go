package domain

import "time"

const (
	PlatformAccessPublicAPI       = "public_api"
	PlatformAccessLimitedAPI      = "public_api_limited"
	PlatformAccessAppReview       = "app_review"
	PlatformAccessPartnerApproval = "partner_approval"
	PlatformAccessManualRTMP      = "manual_rtmp"
	PlatformAccessCustom          = "custom"
)

const (
	IntegrationStateConnected               = "connected"
	IntegrationStateReadyToConnect          = "ready_to_connect"
	IntegrationStateMissingCredentials      = "missing_credentials"
	IntegrationStateRequiresPartnerApproval = "requires_partner_approval"
	IntegrationStateManualSetup             = "manual_setup"
	IntegrationStateImplementationPending   = "implementation_pending"
)

type PlatformCapabilities struct {
	OAuth             bool `json:"oauth"`
	CreateLive        bool `json:"create_live"`
	RTMPPublish       bool `json:"rtmp_publish"`
	LiveChatRead      bool `json:"live_chat_read"`
	LiveChatWrite     bool `json:"live_chat_write"`
	Webhooks          bool `json:"webhooks"`
	ViewerMetrics     bool `json:"viewer_metrics"`
	Commerce          bool `json:"commerce"`
	ContentPublishing bool `json:"content_publishing"`
}

type PlatformDefinition struct {
	ID               string               `json:"id"`
	Name             string               `json:"name"`
	Category         string               `json:"category"`
	AccessLevel      string               `json:"access_level"`
	ConnectionModes  []string             `json:"connection_modes"`
	Capabilities     PlatformCapabilities `json:"capabilities"`
	DocumentationURL string               `json:"documentation_url,omitempty"`
	Notes            []string             `json:"notes,omitempty"`
}

type PlatformIntegrationStatus struct {
	Platform              PlatformDefinition `json:"platform"`
	State                 string             `json:"state"`
	Configured            bool               `json:"configured"`
	PartnerApproved       bool               `json:"partner_approved"`
	RTMPEnabled           bool               `json:"rtmp_enabled"`
	WebhookConfigured     bool               `json:"webhook_configured"`
	ConnectionCount       int                `json:"connection_count"`
	ActiveConnectionCount int                `json:"active_connection_count"`
	MissingConfiguration  []string           `json:"missing_configuration,omitempty"`
	RequiredActions       []string           `json:"required_actions,omitempty"`
	OAuthAdapterAvailable bool               `json:"oauth_adapter_available"`
	LiveControlAvailable  bool               `json:"live_control_available"`
}

type PlatformIntegrationCatalog struct {
	TenantID    string                      `json:"tenant_id"`
	GeneratedAt time.Time                   `json:"generated_at"`
	Items       []PlatformIntegrationStatus `json:"items"`
}
