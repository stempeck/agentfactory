package cost

import "testing"

// The prompt length that picks a price band counts cache reads as input, so 2K input plus 120K cache
// reads is a 122K prompt, priced above the 100K boundary.
func TestPromptBandCountsCacheReads(t *testing.T) {
	s := ScanTranscripts(oneFile("f.jsonl", jsonl(t,
		assistant("msg_h", "2026-11-23T10:00:00.000Z", "claude-haiku-5-5", "end_turn", usageOf(2000, 10, 120000, 0, 0)))))
	r := requestByID(t, s, "msg_h")
	if r.CtxBand != "100000_inf" {
		t.Fatalf("band %q, want %q", r.CtxBand, "100000_inf")
	}
	k := r.RateKey()
	priced := Rates.Price(k, r.Usage)
	k.CtxBand = "0_100000"
	if lo := Rates.Price(k, r.Usage); priced == lo {
		t.Errorf("the >100K price %+v equals the <=100K price; the band does not reach the price", priced)
	}
}
