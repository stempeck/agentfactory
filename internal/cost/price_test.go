package cost

import (
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/telemetry"
)

// The rates in these tests are invented. No test asserts a published price (RL-7): the compiled
// table is exercised only for behaviour every row must have.
func syntheticRow(model string) RateRow {
	return RateRow{
		Model:         model,
		Speeds:        []string{"standard", ""},
		ServiceTiers:  []string{"standard"},
		InferenceGeos: []string{"global", ""},
		Rate:          Rate{Input: 3_000_000, Output: 15_000_000, CacheRead: 300_000, CacheWrite5m: 3_750_000, CacheWrite1h: 6_000_000},
	}
}

func syntheticKey(model, day string) RateKey {
	return RateKey{Model: model, Speed: "standard", ServiceTier: "standard", InferenceGeo: "global",
		CtxBand: ctxBand(1000, ctxBandBoundaries), RateDay: day, Endpoint: telemetry.EndpointProvider}
}

func expectNoRate(t *testing.T, what string, p Priced, reason string) {
	t.Helper()
	if p.State != telemetry.RateStateNoRate {
		t.Errorf("%s: state %q, want %q", what, p.State, telemetry.RateStateNoRate)
	}
	if p.Pico != nil {
		t.Errorf("%s: no-rate result carries an amount %v; no rate must never read as a number", what, p.Pico)
	}
	if reason != "" && p.Reason != reason {
		t.Errorf("%s: reason %q, want %q", what, p.Reason, reason)
	}
	if got := FormatUSD(p, 2); got != "no rate" {
		t.Errorf("%s: displays %q, want \"no rate\"", what, got)
	}
}

func expectPriced(t *testing.T, what string, p Priced) {
	t.Helper()
	if p.State != telemetry.RateStatePriced || p.Pico == nil {
		t.Errorf("%s: state %q pico %v reason %q, want priced", what, p.State, p.Pico, p.Reason)
	}
}

func first(vs []string) string {
	if len(vs) == 0 {
		return ""
	}
	return vs[0]
}

// dayIn returns a UTC day the row covers.
func dayIn(t *testing.T, tbl RateTable, row RateRow) string {
	t.Helper()
	day := tbl.AsOf
	if row.Until != "" && day >= row.Until {
		u, err := time.Parse("2006-01-02", row.Until)
		if err != nil {
			t.Fatalf("row %s has an unparseable Until %q", row.Model, row.Until)
		}
		day = u.AddDate(0, 0, -1).Format("2006-01-02")
	}
	if row.From != "" && day < row.From {
		day = row.From
	}
	return day
}

func keyFor(t *testing.T, tbl RateTable, row RateRow, model string) RateKey {
	t.Helper()
	band := first(row.Bands)
	if row.Bands == nil {
		band = ctxBand(1000, ctxBandBoundaries)
	}
	return RateKey{Model: model, Speed: first(row.Speeds), ServiceTier: first(row.ServiceTiers),
		InferenceGeo: first(row.InferenceGeos), CtxBand: band, RateDay: dayIn(t, tbl, row),
		Endpoint: telemetry.EndpointProvider}
}

func independentPico(r Rate, u Usage) *big.Int {
	sum := new(big.Int)
	for _, leg := range []struct{ tokens, rate int64 }{
		{u.Input, r.Input}, {u.Output, r.Output}, {u.CacheRead, r.CacheRead},
		{u.CacheWrite5m, r.CacheWrite5m}, {u.CacheWrite1h, r.CacheWrite1h},
	} {
		sum.Add(sum, new(big.Int).Mul(big.NewInt(leg.tokens), big.NewInt(leg.rate)))
	}
	return sum
}

func addUsage(us ...Usage) Usage {
	var s Usage
	for _, u := range us {
		s.Input += u.Input
		s.Output += u.Output
		s.CacheRead += u.CacheRead
		s.CacheWrite5m += u.CacheWrite5m
		s.CacheWrite1h += u.CacheWrite1h
		s.Thinking += u.Thinking
	}
	return s
}

func TestPriceCellEqualsPerRequestPricing(t *testing.T) {
	if len(Rates.Rows) == 0 || Rates.AsOf == "" {
		t.Fatalf("the compiled rate table is empty (as-of %q, %d rows); every row must be checked", Rates.AsOf, len(Rates.Rows))
	}
	requests := []Usage{
		{Input: 7, Output: 1013, CacheRead: 104729, CacheWrite5m: 1999, CacheWrite1h: 311},
		{Input: 3, Output: 2017, CacheRead: 7919, CacheWrite5m: 0, CacheWrite1h: 4111},
		{Input: 11, Output: 59, CacheRead: 13, CacheWrite5m: 17, CacheWrite1h: 19},
	}
	cell := addUsage(requests...)
	for _, row := range Rates.Rows {
		key := keyFor(t, Rates, row, row.Model)
		whole := Rates.Price(key, cell)
		expectPriced(t, "cell of "+row.Model, whole)
		var parts []Priced
		for _, u := range requests {
			parts = append(parts, Rates.Price(key, u))
		}
		sum := Total(parts...)
		if whole.Pico == nil || sum.Pico == nil || whole.Pico.Cmp(sum.Pico) != 0 {
			t.Errorf("%s %+v: cell priced %v, its requests one by one %v", row.Model, key, whole.Pico, sum.Pico)
		}
		if want := independentPico(row.Rate, cell); whole.Pico == nil || whole.Pico.Cmp(want) != 0 {
			t.Errorf("%s: cell priced %v, tokens times the row's rates give %v", row.Model, whole.Pico, want)
		}
	}

	t.Run("sums are exact beyond int64", func(t *testing.T) {
		row := syntheticRow("claude-test")
		row.Rate.Input = 125_000
		tbl := RateTable{AsOf: "2026-11-03", Rows: []RateRow{row}}
		got := tbl.Price(syntheticKey("claude-test", "2026-11-03"), Usage{Input: 200_000_000_000_000})
		want, _ := new(big.Int).SetString("25000000000000000000", 10)
		if got.Pico == nil || got.Pico.Cmp(want) != 0 {
			t.Errorf("2e14 tokens at 125,000 pico priced %v, want %v", got.Pico, want)
		}
	})

	t.Run("display rounds once, after summing", func(t *testing.T) {
		row := syntheticRow("claude-test")
		row.Rate.Input = 1_000_000
		tbl := RateTable{AsOf: "2026-11-03", Rows: []RateRow{row}}
		key := syntheticKey("claude-test", "2026-11-03")
		each := tbl.Price(key, Usage{Input: 4000})
		if got := FormatUSD(each, 2); got != "$0.00" {
			t.Errorf("0.4 cents displays %q, want $0.00", got)
		}
		if got := FormatUSD(Total(each, each, each), 2); got != "$0.01" {
			t.Errorf("three 0.4-cent requests display %q, want $0.01 (rounded once, not per request)", got)
		}
		if got := FormatUSD(tbl.Price(key, Usage{Input: 5000}), 2); got != "$0.01" {
			t.Errorf("half a cent displays %q, want $0.01 (round half up)", got)
		}
	})

	t.Run("a published decimal becomes an exact integer rate", func(t *testing.T) {
		for in, want := range map[string]int64{"0.125": 125_000, "0.01": 10_000, "18.75": 18_750_000, "5": 5_000_000} {
			got, err := picoPerToken(in)
			if err != nil || got != want {
				t.Errorf("picoPerToken(%q) = %d, %v; want %d", in, got, err, want)
			}
		}
		if _, err := picoPerToken("0.0000001"); err == nil {
			t.Error("a rate finer than one pico-dollar per token was accepted; it cannot be exact")
		}
	})
}

func TestRateTableExactIDMatch(t *testing.T) {
	if len(Rates.Rows) == 0 {
		t.Fatal("the compiled rate table is empty")
	}
	sawHaikuAlias := false
	for _, row := range Rates.Rows {
		for _, id := range append([]string{row.Model}, row.Aliases...) {
			expectPriced(t, id, Rates.Price(keyFor(t, Rates, row, id), Usage{Input: 1}))
			if row.Model == "claude-haiku-4-5" && id == "claude-haiku-4-5-20251001" {
				sawHaikuAlias = true
			}
			for _, variant := range []string{strings.ToUpper(id), " " + id, id + " ", id + "[1m]", strings.ToUpper(id[:1]) + id[1:]} {
				if variant == id {
					continue
				}
				expectNoRate(t, "variant "+variant, Rates.Price(keyFor(t, Rates, row, variant), Usage{Input: 1}), NoRateUnknownModel)
			}
		}
	}
	if !sawHaikuAlias {
		t.Error("claude-haiku-4-5-20251001 is not listed beside the claude-haiku-4-5 row (DD:257)")
	}
	tbl := RateTable{AsOf: "2026-11-03", Rows: []RateRow{syntheticRow("claude-haiku-4-5")}}
	expectNoRate(t, "a dated id the table does not list", tbl.Price(syntheticKey("claude-haiku-4-5-20251001", "2026-11-03"), Usage{Input: 1}), NoRateUnknownModel)
}

func TestRateTableNoPrefixCollision(t *testing.T) {
	if len(Rates.Rows) == 0 {
		t.Fatal("the compiled rate table is empty")
	}
	known := map[string]int{}
	for i, row := range Rates.Rows {
		for _, id := range append([]string{row.Model}, row.Aliases...) {
			if j, dup := known[id]; dup && Rates.Rows[j].Model != row.Model {
				t.Errorf("%q names rows of two different models (%s and %s)", id, Rates.Rows[j].Model, row.Model)
			}
			known[id] = i
		}
		for _, alias := range row.Aliases {
			for _, other := range Rates.Rows {
				if other.Model == alias {
					t.Errorf("alias %q of %s is also the key of another row", alias, row.Model)
				}
			}
		}
	}
	for _, row := range Rates.Rows {
		for _, id := range append([]string{row.Model}, row.Aliases...) {
			var probes []string
			for n := 1; n < len(id); n++ {
				probes = append(probes, id[:n])
			}
			probes = append(probes, id+"-x", id+"-20990101")
			for _, p := range probes {
				if _, isKey := known[p]; isKey {
					continue
				}
				got := Rates.Price(keyFor(t, Rates, row, p), Usage{Input: 1})
				if got.State != telemetry.RateStateNoRate {
					t.Errorf("%q (derived from %q) is not a key or alias but was priced; lookup must be exact", p, id)
				}
			}
		}
	}
}

// Price takes the first row that matches a key, so two rows that both match one key would resolve by
// their order in the table and never say so.
func TestRateTableRowsDisjoint(t *testing.T) {
	a := syntheticRow("claude-test")
	b := syntheticRow("claude-test")
	b.Speeds, b.InferenceGeos = []string{"standard"}, []string{"global"}
	if !rowsOverlap(a, b) {
		t.Fatal("two rows that both match (claude-test, standard, standard, global) are not reported; the check is broken")
	}
	b.From = "2026-01-01"
	a.Until = "2026-01-01"
	if rowsOverlap(a, b) {
		t.Fatal("rows that meet at a date edge are reported as overlapping; Until is exclusive")
	}

	for i, x := range Rates.Rows {
		for _, y := range Rates.Rows[i+1:] {
			if rowsOverlap(x, y) {
				t.Errorf("two compiled %s rows match one key (speeds %v / %v, tiers %v / %v, geos %v / %v, bands %v / %v)",
					x.Model, x.Speeds, y.Speeds, x.ServiceTiers, y.ServiceTiers, x.InferenceGeos, y.InferenceGeos, x.Bands, y.Bands)
			}
		}
	}
}

func rowsOverlap(x, y RateRow) bool {
	share := func(a, b []string) bool {
		for _, v := range a {
			if slices.Contains(b, v) {
				return true
			}
		}
		return false
	}
	bands := x.Bands == nil || y.Bands == nil || share(x.Bands, y.Bands)
	dates := (x.Until == "" || y.From == "" || y.From < x.Until) && (y.Until == "" || x.From == "" || x.From < y.Until)
	return share(append([]string{x.Model}, x.Aliases...), append([]string{y.Model}, y.Aliases...)) &&
		share(x.Speeds, y.Speeds) && share(x.ServiceTiers, y.ServiceTiers) && share(x.InferenceGeos, y.InferenceGeos) &&
		bands && dates
}

func TestRateEffectiveDates(t *testing.T) {
	a := syntheticRow("claude-test")
	a.From, a.Until = "2026-01-01", "2026-06-01"
	b := syntheticRow("claude-test")
	b.From = "2026-06-01"
	b.Rate.Input = a.Rate.Input * 2
	tbl := RateTable{AsOf: "2026-11-03", Rows: []RateRow{a, b}}
	price := func(day string) Priced { return tbl.Price(syntheticKey("claude-test", day), Usage{Input: 1}) }

	expectNoRate(t, "the day before the first row", price("2025-12-31"), NoRateDate)
	for day, want := range map[string]int64{"2026-01-01": a.Rate.Input, "2026-05-31": a.Rate.Input, "2026-06-01": b.Rate.Input} {
		got := price(day)
		if got.Pico == nil || got.Pico.Int64() != want {
			t.Errorf("%s priced %v, want %d", day, got.Pico, want)
		}
	}

	lone := syntheticRow("claude-test")
	lone.Until = "2026-03-01"
	tbl = RateTable{AsOf: "2026-11-03", Rows: []RateRow{lone}}
	expectNoRate(t, "a row's own Until day", tbl.Price(syntheticKey("claude-test", "2026-03-01"), Usage{Input: 1}), NoRateDate)
	expectPriced(t, "the day before Until", tbl.Price(syntheticKey("claude-test", "2026-02-28"), Usage{Input: 1}))
	expectPriced(t, "a row with no From prices history", tbl.Price(syntheticKey("claude-test", "2020-01-01"), Usage{Input: 1}))

	sawUntil := false
	for _, row := range Rates.Rows {
		if row.Until == "" {
			continue
		}
		sawUntil = true
		key := keyFor(t, Rates, row, row.Model)
		key.RateDay = row.Until
		got := Rates.Price(key, Usage{Input: 1})
		if got.State == telemetry.RateStatePriced && got.Pico != nil && got.Pico.Int64() == row.Rate.Input {
			t.Errorf("%s %v is priced at its own rate on its Until day %s", row.Model, row.Speeds, row.Until)
		}
	}
	if !sawUntil {
		t.Error("no compiled row carries an Until date; Opus 4.8 fast mode ends on 2026-11-30 (RL-29)")
	}
}

func TestNoRateNeverZero(t *testing.T) {
	tbl := RateTable{AsOf: "2026-11-03", Rows: []RateRow{syntheticRow("claude-test")}}
	u := Usage{Input: 10, Output: 10}
	base := syntheticKey("claude-test", "2026-11-03")
	expectPriced(t, "the base key", tbl.Price(base, u))

	for _, tc := range []struct {
		what   string
		mutate func(*RateKey)
		reason string
	}{
		{"an id the table does not list", func(k *RateKey) { k.Model = "claude-unlisted" }, NoRateUnknownModel},
		{"an unrecognised model", func(k *RateKey) { k.Model = telemetry.ModelUnrecognised }, NoRateUnknownModel},
		{"an unknown speed", func(k *RateKey) { k.Speed = "turbo" }, NoRateUnknownModifier},
		{"an unknown service tier", func(k *RateKey) { k.ServiceTier = "priority" }, NoRateUnknownModifier},
		{"a batch request", func(k *RateKey) { k.ServiceTier = "batch" }, NoRateUnknownModifier},
		{"an unknown geography", func(k *RateKey) { k.InferenceGeo = "eu" }, NoRateUnknownModifier},
		{"an unrecognised modifier", func(k *RateKey) { k.Speed = telemetry.ModelUnrecognised }, NoRateUnknownModifier},
		{"a modifier absent where the row does not list absent", func(k *RateKey) { k.ServiceTier = "" }, NoRateUnknownModifier},
		{"a credited cell", func(k *RateKey) { k.Credited = 1 }, NoRateCredited},
	} {
		k := base
		tc.mutate(&k)
		expectNoRate(t, tc.what, tbl.Price(k, u), tc.reason)
	}

	zero := tbl.Price(base, Usage{})
	expectPriced(t, "a priced cell with no tokens", zero)
	if zero.Pico != nil && zero.Pico.Sign() != 0 {
		t.Errorf("no tokens priced %v, want 0", zero.Pico)
	}

	priced, none := tbl.Price(base, u), tbl.Price(syntheticKey("claude-unlisted", "2026-11-03"), u)
	if got := Total(priced, none); got.State != telemetry.RateStatePartial {
		t.Errorf("a priced and an unpriced cell total as %q, want %q", got.State, telemetry.RateStatePartial)
	}
	if got := Total(none, none); got.State != telemetry.RateStateNoRate || got.Pico != nil {
		t.Errorf("two unpriced cells total as %q %v, want no rate", got.State, got.Pico)
	}
	if got := Total(priced, priced); got.State != telemetry.RateStatePriced {
		t.Errorf("two priced cells total as %q", got.State)
	}
	if got := FormatUSD(Total(priced, none), 2); got == FormatUSD(priced, 2) {
		t.Errorf("a partial total displays %q, the same as its priced part; a partial sum must not pass as the total", got)
	}

	t.Run("credited is a non-null fallback_credit, not the key's presence", func(t *testing.T) {
		withNull := usageOf(1, 1, 0, 0, 0)
		withNull["fallback_credit"] = nil
		withValue := usageOf(1, 1, 0, 0, 0)
		withValue["fallback_credit"] = map[string]any{"amount": 1}
		s := ScanTranscripts(oneFile("f.jsonl", jsonl(t,
			assistant("msg_null", "2026-11-03T10:00:00.000Z", "claude-test", "end_turn", withNull),
			assistant("msg_credit", "2026-11-03T10:00:01.000Z", "claude-test", "end_turn", withValue),
		)))
		if len(s.Requests) != 2 {
			t.Fatalf("scanned %d requests, want 2", len(s.Requests))
		}
		if requestByID(t, s, "msg_null").Credited {
			t.Error("a null fallback_credit marked the request credited")
		}
		if !requestByID(t, s, "msg_credit").Credited {
			t.Error("a non-null fallback_credit did not mark the request credited")
		}
	})
}

func TestGatewayCellHasNoRate(t *testing.T) {
	tbl := RateTable{AsOf: "2026-11-03", Rows: []RateRow{syntheticRow("claude-test")}}
	u := Usage{Input: 10}
	k := syntheticKey("claude-test", "2026-11-03")

	k.Endpoint = telemetry.EndpointGateway
	expectNoRate(t, "a gateway cell of a listed model", tbl.Price(k, u), NoRateViaGateway)
	k.Credited = 1
	expectNoRate(t, "a credited gateway cell says gateway first", tbl.Price(k, u), NoRateViaGateway)
	k.Credited = 0

	k.Endpoint = telemetry.EndpointProvider
	expectPriced(t, "a provider cell", tbl.Price(k, u))
	k.Endpoint = ""
	expectPriced(t, "a cell with no recorded endpoint", tbl.Price(k, u))
	k.Endpoint = "proxy"
	expectNoRate(t, "an endpoint outside the vocabulary", tbl.Price(k, u), NoRateUnknownEndpoint)
}

func TestPriceAfterAsOfFlagged(t *testing.T) {
	tbl := RateTable{AsOf: "2026-11-03", Rows: []RateRow{syntheticRow("claude-test")}}
	u := Usage{Input: 10, Output: 3}
	on := tbl.Price(syntheticKey("claude-test", "2026-11-03"), u)
	expectPriced(t, "on the as-of day", on)
	if on.AfterAsOf {
		t.Error("a request on the as-of day is flagged after_as_of")
	}
	after := tbl.Price(syntheticKey("claude-test", "2026-11-04"), u)
	expectPriced(t, "the day after as-of", after)
	if !after.AfterAsOf {
		t.Error("a request after the as-of day is not flagged after_as_of")
	}
	if on.Pico == nil || after.Pico == nil || on.Pico.Cmp(after.Pico) != 0 {
		t.Errorf("after as-of priced %v, want the last known rate's %v", after.Pico, on.Pico)
	}

	ended := syntheticRow("claude-test")
	ended.Until = "2026-11-01"
	tbl = RateTable{AsOf: "2026-11-03", Rows: []RateRow{ended}}
	expectNoRate(t, "after as-of, on a key whose only row has ended", tbl.Price(syntheticKey("claude-test", "2026-12-05"), u), NoRateDate)
}

func TestCtxBandFromEarlierSchemaHasNoRate(t *testing.T) {
	for _, tc := range []struct {
		prompt int64
		bounds []int64
		want   string
	}{
		{5, nil, "0_inf"},
		{5, []int64{200000}, "0_200000"},
		{200000, []int64{200000}, "0_200000"},
		{200001, []int64{200000}, "200000_inf"},
		{0, []int64{100000}, "0_100000"},
		{100000, []int64{100000}, "0_100000"},
		{100001, []int64{100000}, "100000_inf"},
		{150000, []int64{100000, 200000}, "100000_200000"},
	} {
		if got := ctxBand(tc.prompt, tc.bounds); got != tc.want {
			t.Errorf("ctxBand(%d, %v) = %q, want %q", tc.prompt, tc.bounds, got, tc.want)
		}
	}
	if len(ctxBandBoundaries) == 0 {
		t.Error("ctxBandBoundaries is empty, but a published price changes with prompt size")
	}

	stale := "0_inf"
	if ctxBand(1, ctxBandBoundaries) == stale {
		t.Fatalf("the current boundaries still produce %q; the test needs a band they do not produce", stale)
	}
	banded := syntheticRow("claude-banded")
	banded.Bands = []string{ctxBand(1, ctxBandBoundaries)}
	tbl := RateTable{AsOf: "2026-11-03", Rows: []RateRow{banded, syntheticRow("claude-test")}}
	k := syntheticKey("claude-banded", "2026-11-03")
	k.CtxBand = stale
	expectNoRate(t, "a band from an earlier list on a row that names bands", tbl.Price(k, Usage{Input: 1}), NoRateBand)
	k.Model = "claude-test"
	expectPriced(t, "a band from an earlier list on a row that prices every band", tbl.Price(k, Usage{Input: 1}))

	t.Run("the band is each request's own prompt size, never the cell's sum", func(t *testing.T) {
		bound := int64(100000)
		half := bound/2 + 1
		s := ScanTranscripts(oneFile("f.jsonl", jsonl(t,
			assistant("msg_a", "2026-11-03T10:00:00.000Z", "claude-test", "end_turn", usageOf(half, 1, 0, 0, 0)),
			assistant("msg_b", "2026-11-03T10:00:01.000Z", "claude-test", "end_turn", usageOf(half, 1, 0, 0, 0)),
		)))
		w := []Window{{Key: "w", Start: mustTime(t, "2026-11-03T00:00:00.000Z"), End: mustTime(t, "2026-11-04T00:00:00.000Z")}}
		p, err := Place(s, w)
		if err != nil {
			t.Fatalf("Place: %v", err)
		}
		if len(p.Cells) != 1 {
			t.Fatalf("two requests of one key folded into %d cells, want 1", len(p.Cells))
		}
		if want := ctxBand(half, ctxBandBoundaries); p.Cells[0].Key.CtxBand != want || p.Cells[0].Requests != 2 {
			t.Errorf("cell band %q with %d requests, want %q with 2", p.Cells[0].Key.CtxBand, p.Cells[0].Requests, want)
		}
	})
}

func TestPriceDoesNotChargeThinkingTwice(t *testing.T) {
	row := syntheticRow("claude-test")
	tbl := RateTable{AsOf: "2026-11-03", Rows: []RateRow{row}}
	k := syntheticKey("claude-test", "2026-11-03")
	with := tbl.Price(k, Usage{Output: 1000, Thinking: 400, ThinkingMeasured: true})
	without := tbl.Price(k, Usage{Output: 1000})
	want := big.NewInt(1000 * row.Rate.Output)
	if with.Pico == nil || with.Pico.Cmp(want) != 0 {
		t.Errorf("1000 output tokens of which 400 thinking priced %v, want %v", with.Pico, want)
	}
	if with.Pico == nil || without.Pico == nil || with.Pico.Cmp(without.Pico) != 0 {
		t.Errorf("thinking moved the price: %v with, %v without", with.Pico, without.Pico)
	}
}

// publishedModelIDs lists every row of the provider's "Model pricing" table by the ids a transcript
// reports for it (read 2026-11-22: platform.claude.com/docs/en/about-claude/pricing.md; ids from
// about-claude/model-deprecations.md). geo marks Claude 4.6 and later, which accept inference_geo;
// earlier models "always use standard pricing". Only coverage is pinned, never a price (RL-7).
var publishedModelIDs = []struct {
	ids []string
	geo bool
}{
	{[]string{"claude-fable-5-2"}, true}, {[]string{"claude-mythos-5-2"}, true},
	{[]string{"claude-fable-5-1"}, true}, {[]string{"claude-mythos-5-1"}, true},
	{[]string{"claude-fable-5"}, true}, {[]string{"claude-mythos-5"}, true},
	{[]string{"claude-opus-5-5"}, true}, {[]string{"claude-opus-5"}, true},
	{[]string{"claude-opus-4-8"}, true}, {[]string{"claude-opus-4-7"}, true}, {[]string{"claude-opus-4-6"}, true},
	{[]string{"claude-opus-4-5", "claude-opus-4-5-20251101"}, false},
	{[]string{"claude-opus-4-1-20250805"}, false}, {[]string{"claude-opus-4-20250514"}, false},
	{[]string{"claude-sonnet-5-5"}, true}, {[]string{"claude-sonnet-5"}, true}, {[]string{"claude-sonnet-4-6"}, true},
	{[]string{"claude-sonnet-4-5", "claude-sonnet-4-5-20250929"}, false}, {[]string{"claude-sonnet-4-20250514"}, false},
	{[]string{"claude-haiku-5-5"}, true},
	{[]string{"claude-haiku-4-5", "claude-haiku-4-5-20251001"}, false},
}

// TestRateTableCoversThePublishedTable: every model the provider publishes a price for is priced
// under every id a transcript reports for it, so no figure of a published model reads "no rate"
// (AC-KR-3 (i), (iii); RL-35). Each standard-speed class, every prompt-size band, the geographies
// the model accepts, and the published fast-mode models are covered. It asserts no rate value (RL-7).
func TestRateTableCoversThePublishedTable(t *testing.T) {
	classes := []Usage{{Input: 1}, {CacheWrite5m: 1}, {CacheWrite1h: 1}, {CacheRead: 1}, {Output: 1}}
	check := func(what string, k RateKey) {
		t.Helper()
		for _, u := range classes {
			if got := Rates.Price(k, u); got.State != telemetry.RateStatePriced || got.Pico == nil || got.Pico.Sign() <= 0 {
				t.Errorf("%s %+v: %s (%s), want priced", what, u, got.State, got.Reason)
			}
		}
	}
	for _, p := range publishedModelIDs {
		geos := []string{"", "global", "us"}
		if !p.geo {
			geos = []string{"", "not_available"}
		}
		for _, id := range p.ids {
			for _, geo := range geos {
				for _, prompt := range []int64{1000, 200000} {
					k := syntheticKey(id, "2026-11-03")
					k.InferenceGeo, k.CtxBand = geo, ctxBand(prompt, ctxBandBoundaries)
					check(id+" geo "+geo+" band "+k.CtxBand, k)
				}
			}
		}
	}
	// pricing.md "Fast mode pricing" lists these models.
	for _, id := range []string{"claude-fable-5-2", "claude-mythos-5-2", "claude-opus-5-5", "claude-opus-5", "claude-opus-4-8"} {
		k := syntheticKey(id, "2026-11-03")
		k.Speed = "fast"
		check(id+" fast", k)
	}
}
