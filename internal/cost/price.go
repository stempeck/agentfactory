package cost

import (
	"math/big"
	"slices"
	"strings"

	"github.com/stempeck/agentfactory/internal/telemetry"
)

// Why a key has no rate. They live here and not in event.go because they are derived on read and
// never written to a record.
const (
	NoRateViaGateway      = "via_gateway"
	NoRateUnknownEndpoint = "unknown_endpoint"
	NoRateCredited        = "credited"
	NoRateUnknownModel    = "unknown_model"
	NoRateUnknownModifier = "unknown_modifier"
	NoRateBand            = "band"
	NoRateDate            = "date"
)

// RateKey is everything a rate depends on. A cell's key holds all of it, which is why pricing a
// cell whole equals pricing its requests one by one.
type RateKey struct {
	Model        string
	Speed        string
	ServiceTier  string
	InferenceGeo string
	CtxBand      string
	Credited     int
	RateDay      string
	Endpoint     string
}

func (r Request) RateKey() RateKey {
	return RateKey{Model: r.Model, Speed: r.Speed, ServiceTier: r.ServiceTier, InferenceGeo: r.InferenceGeo,
		CtxBand: r.CtxBand, Credited: credited(r.Credited), RateDay: r.RateDay(), Endpoint: r.Endpoint}
}

func (c Cell) RateKey() RateKey {
	k := c.Key
	return RateKey{Model: k.Model, Speed: k.Speed, ServiceTier: k.ServiceTier, InferenceGeo: k.InferenceGeo,
		CtxBand: k.CtxBand, Credited: k.Credited, RateDay: k.RateDay, Endpoint: k.Endpoint}
}

// Priced is a dollar figure with its state. Pico is nil whenever State is not priced, so "no rate"
// can never be read, summed or displayed as zero.
type Priced struct {
	State     string
	Reason    string
	AfterAsOf bool
	Pico      *big.Int
}

func noRate(reason string) Priced { return Priced{State: telemetry.RateStateNoRate, Reason: reason} }

// Price applies the guards in a fixed order so the reason a surface shows is the most fundamental
// one: a gateway cell says "gateway" even when its model is unlisted too.
func (t RateTable) Price(k RateKey, u Usage) Priced {
	switch k.Endpoint {
	case telemetry.EndpointGateway:
		return noRate(NoRateViaGateway)
	case telemetry.EndpointProvider, "":
	default:
		return noRate(NoRateUnknownEndpoint)
	}
	if k.Credited != 0 {
		return noRate(NoRateCredited)
	}

	var rows []RateRow
	for _, row := range t.Rows {
		if row.Model == k.Model || slices.Contains(row.Aliases, k.Model) {
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		return noRate(NoRateUnknownModel)
	}
	rows = slices.DeleteFunc(rows, func(row RateRow) bool {
		return !slices.Contains(row.Speeds, k.Speed) || !slices.Contains(row.ServiceTiers, k.ServiceTier) ||
			!slices.Contains(row.InferenceGeos, k.InferenceGeo)
	})
	if len(rows) == 0 {
		return noRate(NoRateUnknownModifier)
	}
	rows = slices.DeleteFunc(rows, func(row RateRow) bool {
		return row.Bands != nil && !slices.Contains(row.Bands, k.CtxBand)
	})
	if len(rows) == 0 {
		return noRate(NoRateBand)
	}
	// Dates are YYYY-MM-DD, so string order is day order. A day after the as-of date is still
	// priced by the row that covers it — the last known rate — and flagged; a row that has ended
	// covers nothing after its end, as-of or not.
	i := slices.IndexFunc(rows, func(row RateRow) bool {
		return k.RateDay != "" && (row.From == "" || k.RateDay >= row.From) && (row.Until == "" || k.RateDay < row.Until)
	})
	if i < 0 {
		return noRate(NoRateDate)
	}
	return Priced{State: telemetry.RateStatePriced, AfterAsOf: k.RateDay > t.AsOf, Pico: pico(rows[i].Rate, u)}
}

// pico prices the five billed classes. Thinking is part of output, so it is never a sixth leg.
func pico(r Rate, u Usage) *big.Int {
	sum := new(big.Int)
	for _, leg := range [...]struct{ tokens, rate int64 }{
		{u.Input, r.Input}, {u.Output, r.Output}, {u.CacheRead, r.CacheRead},
		{u.CacheWrite5m, r.CacheWrite5m}, {u.CacheWrite1h, r.CacheWrite1h},
	} {
		sum.Add(sum, new(big.Int).Mul(big.NewInt(leg.tokens), big.NewInt(leg.rate)))
	}
	return sum
}

// Total sums priced figures. A total with any unpriced part is partial and carries no amount,
// because a partial sum shown as the total would read as the whole spend.
func Total(ps ...Priced) Priced {
	sum := new(big.Int)
	priced, unpriced, after := 0, 0, false
	for _, p := range ps {
		after = after || p.AfterAsOf
		if p.State == telemetry.RateStatePriced && p.Pico != nil {
			priced++
			sum.Add(sum, p.Pico)
		} else {
			unpriced++
		}
	}
	switch {
	case unpriced == 0:
		return Priced{State: telemetry.RateStatePriced, AfterAsOf: after, Pico: sum}
	case priced == 0:
		return Priced{State: telemetry.RateStateNoRate, AfterAsOf: after}
	default:
		return Priced{State: telemetry.RateStatePartial, AfterAsOf: after}
	}
}

var picoPerDollar = big.NewInt(1_000_000_000_000)

// FormatUSD is the one display rounding: half up, at the given number of decimal places, applied
// once to an exact sum.
func FormatUSD(p Priced, places int) string {
	if p.State != telemetry.RateStatePriced || p.Pico == nil {
		return "no rate"
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(places)), nil)
	scaled := new(big.Int).Mul(p.Pico, scale)
	scaled.Add(scaled, new(big.Int).Rsh(picoPerDollar, 1))
	scaled.Quo(scaled, picoPerDollar)
	s := scaled.String()
	if places == 0 {
		return "$" + s
	}
	if len(s) <= places {
		s = strings.Repeat("0", places-len(s)+1) + s
	}
	return "$" + s[:len(s)-places] + "." + s[len(s)-places:]
}

func credited(b bool) int {
	if b {
		return 1
	}
	return 0
}
