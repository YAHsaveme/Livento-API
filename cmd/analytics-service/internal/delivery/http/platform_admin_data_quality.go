package httpdelivery

import (
	"net/http"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

type qualityTimestamp struct {
	Availability string     `json:"availability"`
	Value        *time.Time `json:"value"`
}

type qualitySurface struct {
	Surface           string            `json:"surface"`
	From              time.Time         `json:"from"`
	To                time.Time         `json:"to"`
	CoverageScope     string            `json:"coverage_scope"`
	LatestIngested    qualityTimestamp  `json:"latest_ingested_event_at"`
	LatestOccurred    qualityTimestamp  `json:"latest_occurred_event_at"`
	Freshness         platformWebMetric `json:"source_freshness_seconds"`
	IngestionLag      platformWebMetric `json:"average_ingestion_lag_seconds"`
	HeartbeatProducer platformWebMetric `json:"heartbeat_producer_available"`
	GeoCoverage       platformWebMetric `json:"region_coverage_percent"`
	ConsentedCoverage platformWebMetric `json:"consented_event_coverage"`
	DuplicateEvents   platformWebMetric `json:"duplicate_events"`
	RejectedEvents    platformWebMetric `json:"rejected_events"`
}

func unmeasuredQuality(name string, period domain.TimeRange, reason string) qualitySurface {
	missingTime := qualityTimestamp{Availability: "unknown"}
	missing := platformWebMetric{Availability: "unknown", Reason: reason}
	return qualitySurface{
		Surface: name, From: period.From, To: period.To, CoverageScope: "observed_events",
		LatestIngested: missingTime, LatestOccurred: missingTime, Freshness: missing,
		IngestionLag: missing, HeartbeatProducer: missing, GeoCoverage: missing,
		ConsentedCoverage: platformWebMetric{Availability: "unsupported", Reason: "no_complete_consent_denominator"},
		DuplicateEvents:   platformWebMetric{Availability: "unsupported", Reason: "no_durable_duplicate_counter"},
		RejectedEvents:    platformWebMetric{Availability: "unsupported", Reason: "no_durable_rejection_counter"},
	}
}

func (h *Handler) platformAdminDataQuality(w http.ResponseWriter, r *http.Request) {
	period, err := h.platformWebsitePeriod(r)
	if err != nil {
		h.writeResult(w, nil, err)
		return
	}
	if h.webTraffic == nil {
		writeError(w, http.StatusServiceUnavailable, "WEBSITE_PRODUCER_UNAVAILABLE", "Website analytics is not configured")
		return
	}
	evidence, err := h.webTraffic.PlatformWebsiteQuality(r.Context(), period)
	if err != nil {
		h.writeResult(w, nil, err)
		return
	}
	website := unmeasuredQuality("website", period, "no_observed_website_events")
	website.GeoCoverage.Reason = "website_event_regions_not_recorded"
	website.IngestionLag.Reason = "website_ingestion_lag_not_measured"
	website.HeartbeatProducer.Reason = "website_heartbeat_source_missing"
	if evidence.LatestOccurred != nil {
		website.LatestOccurred = qualityTimestamp{"available", evidence.LatestOccurred}
	}
	if evidence.LatestReceived != nil {
		// Receipt is recorded by the consented collection service before writing
		// the event. Freshness is the age of that source timestamp on stored rows.
		website.LatestIngested = qualityTimestamp{"available", evidence.LatestReceived}
		if now := h.now(); now.Before(*evidence.LatestReceived) {
			website.Freshness.Reason = "website_receipt_after_observation"
		} else {
			age := now.Sub(*evidence.LatestReceived).Seconds()
			website.Freshness = platformWebMetric{
				Availability: "available", Value: &age, Source: "first_party_consent",
				Population: "observed_website_events", Reason: "latest_server_receipt_in_selected_window",
			}
		}
	}
	h.writeResult(w, struct {
		Website qualitySurface `json:"website"`
		Studio  qualitySurface `json:"studio"`
	}{website, unmeasuredQuality("studio", period, "studio_quality_not_measured")}, nil)
}
