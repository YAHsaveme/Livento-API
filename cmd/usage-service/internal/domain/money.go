package domain

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

const MicrosPerUSD Money = 1_000_000

type Money int64

func ParseUSD(raw string) (Money, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, fmt.Errorf("money amount is required")
	}
	if strings.HasPrefix(raw, "-") {
		return 0, fmt.Errorf("money amount cannot be negative")
	}
	if strings.HasPrefix(raw, "+") {
		raw = strings.TrimPrefix(raw, "+")
	}

	parts := strings.Split(raw, ".")
	if len(parts) > 2 || parts[0] == "" {
		return 0, fmt.Errorf("invalid USD amount %q", raw)
	}
	whole, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || whole > math.MaxInt64/int64(MicrosPerUSD) {
		return 0, fmt.Errorf("invalid USD amount %q", raw)
	}

	fraction := ""
	if len(parts) == 2 {
		fraction = parts[1]
		if fraction == "" || len(fraction) > 6 {
			return 0, fmt.Errorf("USD amount must have at most 6 decimal places")
		}
	}
	for len(fraction) < 6 {
		fraction += "0"
	}
	fractionMicros := int64(0)
	if fraction != "" {
		fractionMicros, err = strconv.ParseInt(fraction, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid USD amount %q", raw)
		}
	}

	base := whole * int64(MicrosPerUSD)
	if base > math.MaxInt64-fractionMicros {
		return 0, fmt.Errorf("USD amount is too large")
	}
	return Money(base + fractionMicros), nil
}

func MoneyFromFloatUSD(value float64) (Money, error) {
	if value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, fmt.Errorf("invalid USD amount")
	}
	micros := math.Round(value * float64(MicrosPerUSD))
	if micros > math.MaxInt64 {
		return 0, fmt.Errorf("USD amount is too large")
	}
	return Money(micros), nil
}

func (m Money) USDString() string {
	negative := m < 0
	value := int64(m)
	if negative {
		value = -value
	}
	formatted := fmt.Sprintf("%d.%06d", value/int64(MicrosPerUSD), value%int64(MicrosPerUSD))
	if negative {
		return "-" + formatted
	}
	return formatted
}

func addMoney(values ...Money) (Money, error) {
	var total Money
	for _, value := range values {
		if value < 0 {
			return 0, fmt.Errorf("money amount cannot be negative")
		}
		if int64(total) > math.MaxInt64-int64(value) {
			return 0, fmt.Errorf("money amount overflow")
		}
		total += value
	}
	return total, nil
}

func moneyAtBasisPoints(amount Money, basisPoints int32) Money {
	const scale Money = 10_000
	return (amount/scale)*Money(basisPoints) + (amount%scale)*Money(basisPoints)/scale
}
