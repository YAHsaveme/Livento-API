package main

import "math"

// Avatar (LemonSlice) cost per tenant and plan for costs/tenants: measured avatar minutes, the USD estimate from the rate
// card, the VND estimate through the card's optional usd_vnd, the net VND revenue paid in the window and the margin.
// Nothing is defaulted: a missing price, FX rate, minute or revenue makes the field unknown with the reason.
// Margin covers the AVATAR cost only (LLM, TTS and LiveKit are not subtracted), so it is an upper bound.

type CostFX struct {
	UsdVnd *float64 `json:"usd_vnd"`
	Status string   `json:"status"` // configured | not_configured
}

func costFX(c *rateCard) CostFX {
	if c == nil || c.UsdVnd == nil {
		return CostFX{Status: "not_configured"}
	}
	v := *c.UsdVnd
	return CostFX{UsdVnd: &v, Status: "configured"}
}

type AvatarCost struct {
	Minutes    *float64           `json:"minutes"` // plan level: sum over tenants that have measured minutes
	USD        adminMeasuredValue `json:"usd"`
	KnownUSD   *float64           `json:"known_usd"`
	VND        adminMeasuredValue `json:"vnd"`
	RevenueVND float64            `json:"revenue_vnd"`
	MarginPct  adminMeasuredValue `json:"margin_pct"`
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

func avatarFinish(a AvatarCost, fx *float64) AvatarCost {
	switch {
	case a.USD.Availability != "available" || a.USD.Value == nil:
		a.VND = unknownValue("avatar_usd_" + a.USD.Availability)
	case fx == nil:
		a.VND = unknownValue("fx_rate_not_configured")
	default:
		a.VND = measured(math.Round(*a.USD.Value * *fx))
	}
	switch {
	case a.VND.Availability != "available" || a.VND.Value == nil:
		a.MarginPct = unknownValue("avatar_vnd_" + a.VND.Availability)
	case a.RevenueVND <= 0:
		a.MarginPct = unknownValue("no_paid_revenue_in_window")
	default:
		a.MarginPct = measured(round2((a.RevenueVND - *a.VND.Value) / a.RevenueVND * 100))
	}
	return a
}

func avatarCost(fx *float64, kv CostKindValue, revenue float64) AvatarCost {
	a := AvatarCost{USD: kv.adminMeasuredValue, RevenueVND: math.Round(revenue)}
	if kv.Quantities.Seconds != nil {
		m := round2(*kv.Quantities.Seconds / 60)
		a.Minutes = &m
	}
	a.KnownUSD = kv.Value
	return avatarFinish(a, fx)
}

// avatarAcc folds the tenants of one plan.
type avatarAcc struct {
	vals    []adminMeasuredValue
	minutes float64
	haveMin bool
	revenue float64
}

func (a *avatarAcc) add(kv CostKindValue, revenue float64) {
	a.vals = append(a.vals, kv.adminMeasuredValue)
	if kv.Quantities.Seconds != nil {
		a.minutes += *kv.Quantities.Seconds / 60
		a.haveMin = true
	}
	a.revenue += revenue
}

func (a *avatarAcc) result(fx *float64) AvatarCost {
	out := AvatarCost{RevenueVND: math.Round(a.revenue)}
	out.USD, out.KnownUSD = combine(a.vals, "tenants_incomplete")
	if a.haveMin {
		m := round2(a.minutes)
		out.Minutes = &m
	}
	return avatarFinish(out, fx)
}
