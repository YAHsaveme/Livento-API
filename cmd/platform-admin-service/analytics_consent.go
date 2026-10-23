package main

func validateConsentCoverage(c *AnalyticsConsentCoverage) error {
	if c == nil {
		return nil
	} // Existing website producers have no account denominator.
	if !validAvailability(c.Availability) || c.Scope != "current_active_accounts" || c.AsOf.IsZero() {
		return errAnalyticsUnavailable
	}
	if c.Availability == "available" {
		if c.GrantedUsers == nil || c.TotalUsers == nil || *c.GrantedUsers > *c.TotalUsers {
			return errAnalyticsUnavailable
		}
	} else if c.GrantedUsers != nil || c.TotalUsers != nil {
		return errAnalyticsUnavailable
	}
	return nil
}
