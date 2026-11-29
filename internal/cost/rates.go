package cost

import (
	"fmt"
	"math/big"
	"strings"
)

// Rate is one row's price per token in pico-dollars, so every published rate is an exact integer
// and a sum of any size is exact.
type Rate struct {
	Input        int64
	Output       int64
	CacheRead    int64
	CacheWrite5m int64
	CacheWrite1h int64
}

// RateRow prices one model under the modifier values it lists. An empty string in a value list is
// "absent", and is listed only where the published prices say the default applies: a
// modifier the row does not list has no rate rather than a default one. Bands nil prices every
// prompt-size band. From is inclusive and Until exclusive, both UTC days; empty is unbounded.
type RateRow struct {
	Model         string
	Aliases       []string
	Speeds        []string
	ServiceTiers  []string
	InferenceGeos []string
	Bands         []string
	From          string
	Until         string
	Rate          Rate
}

type RateTable struct {
	AsOf string
	Rows []RateRow
}

// Rates is the compiled table. Every figure below is copied from the
// provider's published pages, read on 2026-11-21 through the claude-api skill's live Pricing source
// (the Mythos 5.x, Opus 4.7/4.6/4.5/4.1/4, Sonnet 4.6/4.5/4 rows were added from the same "Model
// pricing" table read on 2026-11-22, which printed every earlier row unchanged; AsOf stays the older
// read, the conservative day):
//
//   - platform.claude.com/docs/en/about-claude/pricing.md, "Model pricing" (base input, 5m and 1h
//     cache writes, cache hits, output per model; Haiku 5.5 "for prompts up to / over 100,000
//     tokens"), "Data residency pricing" (inference_geo "us" is 1.1x on every category for Claude
//     4.6 and later; "global (the default) uses standard pricing"; models earlier than 4.6 "always
//     use standard pricing") and "Fast mode pricing" (fast input and output; "prompt caching
//     multipliers apply on top of fast mode pricing", and so do data residency multipliers).
//   - platform.claude.com/docs/en/build-with-claude/fast-mode.md: fast mode on Claude Opus 4.8 has
//     "Removal date: November 30, 2026", hence that row's Until.
//
// No page gives a start date or an earlier price for any listed model, so no row has a From: each
// is in effect since the model's availability. service_tier lists only "standard": no
// published sentence says what a missing tier means, and batch and priority have no rate in this
// release. Fast cache rates are the published multipliers (5m 1.25x, 1h 2x, the
// model's own cache-hit multiplier) applied to the published fast input rate.
var Rates = RateTable{AsOf: "2026-11-21", Rows: compiledRows()}

const (
	speedStandard = "standard"
	speedFast     = "fast"
	absent        = ""
)

func compiledRows() []RateRow {
	var rows []RateRow
	current := func(model string, base Rate, bands []string) {
		rows = append(rows,
			RateRow{Model: model, Speeds: []string{speedStandard, absent}, ServiceTiers: []string{"standard"},
				InferenceGeos: []string{"global", absent}, Bands: bands, Rate: base},
			RateRow{Model: model, Speeds: []string{speedStandard, absent}, ServiceTiers: []string{"standard"},
				InferenceGeos: []string{"us"}, Bands: bands, Rate: residencyUS(base)})
	}
	fast := func(model string, fastIn, fastOut string, hitNum, hitDen int64, until string) {
		in := mustPico(fastIn)
		r := Rate{Input: in, Output: mustPico(fastOut), CacheWrite5m: exactly(in, 5, 4),
			CacheWrite1h: exactly(in, 2, 1), CacheRead: exactly(in, hitNum, hitDen)}
		rows = append(rows,
			RateRow{Model: model, Speeds: []string{speedFast}, ServiceTiers: []string{"standard"},
				InferenceGeos: []string{"global", absent}, Until: until, Rate: r},
			RateRow{Model: model, Speeds: []string{speedFast}, ServiceTiers: []string{"standard"},
				InferenceGeos: []string{"us"}, Until: until, Rate: residencyUS(r)})
	}

	current("claude-fable-5-2", published("8", "10", "16", "0.20", "40"), nil)
	fast("claude-fable-5-2", "16", "80", 25, 1000, "")
	current("claude-fable-5-1", published("10", "12.50", "20", "0.25", "50"), nil)
	current("claude-fable-5", published("10", "12.50", "20", "1", "50"), nil)
	// Mythos 5.x ("limited availability") is printed at its Fable namesake's prices, fast mode included.
	current("claude-mythos-5-2", published("8", "10", "16", "0.20", "40"), nil)
	fast("claude-mythos-5-2", "16", "80", 25, 1000, "")
	current("claude-mythos-5-1", published("10", "12.50", "20", "0.25", "50"), nil)
	current("claude-mythos-5", published("10", "12.50", "20", "1", "50"), nil)
	current("claude-opus-5-5", published("4", "5", "8", "0.20", "20"), nil)
	fast("claude-opus-5-5", "8", "40", 5, 100, "")
	current("claude-opus-5", published("5", "6.25", "10", "0.50", "25"), nil)
	fast("claude-opus-5", "10", "50", 1, 10, "")
	current("claude-opus-4-8", published("5", "6.25", "10", "0.50", "25"), nil)
	fast("claude-opus-4-8", "10", "50", 1, 10, "2026-11-30")
	current("claude-opus-4-7", published("5", "6.25", "10", "0.50", "25"), nil)
	current("claude-opus-4-6", published("5", "6.25", "10", "0.50", "25"), nil)
	current("claude-sonnet-5-5", published("2", "2.50", "4", "0.10", "10"), nil)
	current("claude-sonnet-5", published("2", "2.50", "4", "0.20", "10"), nil)
	current("claude-sonnet-4-6", published("3", "3.75", "6", "0.30", "15"), nil)
	current("claude-haiku-5-5", published("0.10", "0.125", "0.20", "0.01", "0.50"), []string{"0_100000"})
	current("claude-haiku-5-5", published("0.50", "0.625", "1", "0.05", "2.50"), []string{"100000_inf"})

	// Models earlier than Claude 4.6 predate inference_geo: the host reports "not_available" for
	// them, and the published rule is that they "always use standard pricing". Each is keyed as the
	// deprecations page names it; a dateless id is listed only where the provider names it too.
	// Opus 4.1, Opus 4 and Sonnet 4 are retired on the Claude API but still printed, so history
	// recorded while they were served keeps its dollars (AC-KR-3 (vii)).
	earlier := func(model string, aliases []string, base Rate) {
		rows = append(rows, RateRow{Model: model, Aliases: aliases,
			Speeds: []string{speedStandard, absent}, ServiceTiers: []string{"standard"},
			InferenceGeos: []string{"not_available", absent}, Rate: base})
	}
	earlier("claude-opus-4-5", []string{"claude-opus-4-5-20251101"}, published("5", "6.25", "10", "0.50", "25"))
	earlier("claude-opus-4-1-20250805", nil, published("15", "18.75", "30", "1.50", "75"))
	earlier("claude-opus-4-20250514", nil, published("15", "18.75", "30", "1.50", "75"))
	earlier("claude-sonnet-4-5", []string{"claude-sonnet-4-5-20250929"}, published("3", "3.75", "6", "0.30", "15"))
	earlier("claude-sonnet-4-20250514", nil, published("3", "3.75", "6", "0.30", "15"))
	earlier("claude-haiku-4-5", []string{"claude-haiku-4-5-20251001"}, published("1", "1.25", "2", "0.10", "5"))
	return rows
}

// published takes the columns in the order the pricing page prints them.
func published(input, write5m, write1h, hit, output string) Rate {
	return Rate{Input: mustPico(input), CacheWrite5m: mustPico(write5m), CacheWrite1h: mustPico(write1h),
		CacheRead: mustPico(hit), Output: mustPico(output)}
}

func residencyUS(r Rate) Rate {
	return Rate{Input: exactly(r.Input, 11, 10), Output: exactly(r.Output, 11, 10),
		CacheRead: exactly(r.CacheRead, 11, 10), CacheWrite5m: exactly(r.CacheWrite5m, 11, 10),
		CacheWrite1h: exactly(r.CacheWrite1h, 11, 10)}
}

// exactly refuses a derived rate that is not a whole pico-dollar, because rounding one here would
// put an unpublished price in the table. The table is built at package init, so any test run of
// this package fails on such a row.
func exactly(pico, num, den int64) int64 {
	if (pico*num)%den != 0 {
		panic(fmt.Sprintf("cost: %d × %d/%d pico-dollars is not exact", pico, num, den))
	}
	return pico * num / den
}

func mustPico(perMTok string) int64 {
	p, err := picoPerToken(perMTok)
	if err != nil {
		panic(err)
	}
	return p
}

// picoPerToken turns a published dollars-per-million-tokens decimal into integer pico-dollars per
// token without passing through a float, so "0.125" is exactly 125,000 and never 124,999.
func picoPerToken(perMTok string) (int64, error) {
	whole, frac, _ := strings.Cut(perMTok, ".")
	frac = strings.TrimRight(frac, "0")
	if whole == "" || len(frac) > 6 || !digits(whole) || !digits(frac) {
		return 0, fmt.Errorf("cost: %q is not a rate in whole pico-dollars per token", perMTok)
	}
	n, ok := new(big.Int).SetString(whole+frac+strings.Repeat("0", 6-len(frac)), 10)
	if !ok || !n.IsInt64() {
		return 0, fmt.Errorf("cost: %q is out of range", perMTok)
	}
	return n.Int64(), nil
}

func digits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
