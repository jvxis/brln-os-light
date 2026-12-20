package server

import (
	"testing"
	"time"
)

func TestMinFlowEvidenceSatScalesWithCapacityAndWindow(t *testing.T) {
	cases := []struct {
		capacity int64
		days     int
		want     int64
	}{
		{10_000_000, 7, 350_000},
		{1_000_000, 7, 35_000},
		{500_000, 7, 17_500},
		{10_000_000, 1, 50_000},
		{10_000_000, 0, 50_000},
		{0, 7, 0},
	}
	for _, c := range cases {
		if got := minFlowEvidenceSat(c.capacity, c.days); got != c.want {
			t.Errorf("minFlowEvidenceSat(%d, %d) = %d, want %d", c.capacity, c.days, got, c.want)
		}
	}
	if !hasFlowEvidence(350_000, 10_000_000, 7) {
		t.Error("volume at the minimum must count as evidence")
	}
	if hasFlowEvidence(349_999, 10_000_000, 7) {
		t.Error("volume below the minimum must not count as evidence")
	}
	if !hasFlowEvidence(0, 0, 7) {
		t.Error("unknown capacity must not block the existing behaviour")
	}
}

func TestClassificationFlowCountsHoldsLabelOnThinVolume(t *testing.T) {
	// Many small forwards on a large channel: counts are zeroed so the
	// classifier returns the previous label.
	in, out, held := classificationFlowCounts(3, 41, 86_000, 70_000, 10_000_000, 7)
	if !held || in != 0 || out != 0 {
		t.Fatalf("thin volume: got in=%d out=%d held=%v, want 0 0 true", in, out, held)
	}
	if label, _ := classifyChannel(-0.10, 0.17, in, out, "sink", 0.7); label != "sink" {
		t.Fatalf("thin volume must keep the previous label, got %q", label)
	}

	// The same forwards carrying real volume classify as before.
	in, out, held = classificationFlowCounts(3, 41, 900_000, 800_000, 10_000_000, 7)
	if held || in != 3 || out != 41 {
		t.Fatalf("real volume: got in=%d out=%d held=%v, want 3 41 false", in, out, held)
	}
	if label, _ := classifyChannel(-0.10, 0.17, in, out, "", 0); label != "router" {
		t.Fatalf("real balanced volume must classify as router, got %q", label)
	}

	// Below the forward-count minimum nothing changes: the classifier already
	// keeps the previous label and no hold is reported.
	in, out, held = classificationFlowCounts(1, 2, 10, 10, 10_000_000, 7)
	if held || in != 1 || out != 2 {
		t.Fatalf("few forwards: got in=%d out=%d held=%v, want 1 2 false", in, out, held)
	}

	// The same absolute volume is real evidence on a small channel.
	if _, _, held = classificationFlowCounts(3, 41, 86_000, 70_000, 1_000_000, 7); held {
		t.Fatal("volume above the share of a small channel must not be held")
	}
}

func TestHasStallRelaxStock(t *testing.T) {
	cases := []struct {
		name      string
		outRatio  float64
		local     int64
		median    int64
		wantOK    bool
		wantByAbs bool
	}{
		{"own share is enough", 0.25, 500_000, 6_000_000, true, false},
		{"large channel, low share, absolute stock", 0.17, 1_700_000, 6_000_000, true, true},
		{"large channel, stock below the median share", 0.10, 1_000_000, 6_000_000, false, false},
		{"median channel behaves as before", 0.17, 1_020_000, 6_000_000, false, false},
		{"no calibration keeps the share rule", 0.17, 1_700_000, 0, false, false},
		{"small node scales the cut down", 0.10, 200_000, 1_000_000, true, true},
	}
	for _, c := range cases {
		ok, byAbs := hasStallRelaxStock(c.outRatio, c.local, c.median)
		if ok != c.wantOK || byAbs != c.wantByAbs {
			t.Errorf("%s: got (%v, %v), want (%v, %v)", c.name, ok, byAbs, c.wantOK, c.wantByAbs)
		}
	}
}

// flowEvidenceDecision evaluates a large seller holding a small share of its
// capacity, priced well above its target. outSat is what it forwarded out
// in the window, spread over many forwards at the current fee.
func flowEvidenceDecision(t *testing.T, localPpm int64, outSat int64, medianCapacitySat int64, lastDir string) (*decision, *autofeeChannelState) {
	t.Helper()
	now := time.Date(2026, 4, 30, 12, 0, 0, 0, time.UTC)
	cfg := goldenDefaultCfg()
	cfg.MaxPpm = 3500
	calib := goldenDefaultCalib()
	calib.AvgCapacitySat = 8_000_000
	calib.MedianCapacitySat = medianCapacitySat
	engine := newGoldenEngine(t, cfg, calib, now)

	const id = 301
	ch := goldenChannel(id, 10_000_000, 1_700_000, localPpm, true)
	st := &autofeeChannelState{
		ChannelID:     id,
		LastPpm:       int(localPpm),
		LastSeed:      2500,
		BaselineFwd7d: 30,
		ClassLabel:    "sink",
		ClassConf:     0.7,
		BiasEma:       0.6,
		FirstSeen:     now.Add(-40 * 24 * time.Hour),
		LastTs:        now.Add(-28 * time.Hour),
		LastDir:       lastDir,
		StalledRounds: 6,
	}
	outMsat := outSat * 1000
	forward := map[uint64]forwardStat{id: {FeeMsat: outMsat * 3350 / 1_000_000, AmtMsat: outMsat, Count: 41}}
	inbound := map[uint64]inboundStat{id: {AmtMsat: outMsat * 12 / 10, Count: 3}}
	rebal := rebalStats{ByChannel: map[uint64]rebalStat{id: {FeeMsat: 4_590_000, AmtMsat: 1_700_000_000, Count: 6}}} // 2700 ppm
	d := engine.evaluateChannel(
		ch, st,
		forward, map[uint64]forwardStat{}, forward, forward,
		inbound, inbound, rebal, rebal, rebal, map[uint64]recentRebalanceSignal{},
		map[uint64]htlcFailureSignal{},
		0, 600, false,
	)
	if d == nil {
		t.Fatal("decision is nil")
	}
	return d, st
}

func TestEvaluateChannelThinVolumeDoesNotAnchorFloorOrClass(t *testing.T) {
	// 70k sats out on a 10M channel in 7 days, in 41 small forwards.
	thin, thinState := flowEvidenceDecision(t, 3360, 70_000, 6_000_000, "up")
	for _, want := range []string{"class-thin-volume-hold", "outrate-floor-thin-volume", "peg-paused-thin-volume"} {
		if !containsTag(thin.Tags, want) {
			t.Errorf("thin volume: missing tag %q (tags=%v)", want, thin.Tags)
		}
	}
	for _, forbidden := range []string{"outrate-floor", "peg", "peg-headroom-paused"} {
		if containsTag(thin.Tags, forbidden) {
			t.Errorf("thin volume: tag %q must not be applied (tags=%v)", forbidden, thin.Tags)
		}
	}
	if thinState.ClassLabel != "sink" {
		t.Errorf("thin volume: class changed to %q, want sink", thinState.ClassLabel)
	}
	if thin.FloorSrc == "outrate" || thin.FloorSrc == "peg" {
		t.Errorf("thin volume: floor still anchored to the sale price (src=%q floor=%d)", thin.FloorSrc, thin.Floor)
	}
	if thin.Floor >= thin.OutPpm7d {
		t.Errorf("thin volume: floor %d must fall below the thin sale price %d", thin.Floor, thin.OutPpm7d)
	}

	// The same channel with real volume keeps the sale-price floor.
	withVolume, _ := flowEvidenceDecision(t, 3360, 2_000_000, 6_000_000, "up")
	if !containsTag(withVolume.Tags, "outrate-floor") || withVolume.FloorSrc != "outrate" {
		t.Errorf("real volume: sale-price floor must stay (src=%q tags=%v)", withVolume.FloorSrc, withVolume.Tags)
	}
	for _, forbidden := range []string{"class-thin-volume-hold", "outrate-floor-thin-volume", "peg-paused-thin-volume"} {
		if containsTag(withVolume.Tags, forbidden) {
			t.Errorf("real volume: unexpected tag %q (tags=%v)", forbidden, withVolume.Tags)
		}
	}
}

func TestEvaluateChannelStallRelaxUsesAbsoluteStockOnLargeChannel(t *testing.T) {
	// Fee below the cost floor and target lower still: the floor is what
	// holds the fee. The channel has 17% of 10M.
	relaxed, _ := flowEvidenceDecision(t, 3000, 70_000, 6_000_000, "down")
	if !containsTag(relaxed.Tags, "floor-relax-stall") || !containsTag(relaxed.Tags, "stall-relax-abs-stock") {
		t.Fatalf("stock above the median share must relax the stalled floor (tags=%v)", relaxed.Tags)
	}
	if relaxed.NewPpm >= relaxed.LocalPpm {
		t.Errorf("relaxed floor must let the fee step down: local=%d new=%d", relaxed.LocalPpm, relaxed.NewPpm)
	}
	if step := relaxed.LocalPpm - relaxed.NewPpm; step > stallFloorRelaxMaxStepPpm {
		t.Errorf("relax step %d exceeds the existing cap %d", step, stallFloorRelaxMaxStepPpm)
	}

	// On a node whose median channel is as large as this one, 17% is just a
	// low balance and the rule stays as it was.
	for _, median := range []int64{10_000_000, 0} {
		held, _ := flowEvidenceDecision(t, 3000, 70_000, median, "down")
		if containsTag(held.Tags, "floor-relax-stall") {
			t.Errorf("median=%d: floor must not relax (tags=%v)", median, held.Tags)
		}
		if held.NewPpm != held.LocalPpm {
			t.Errorf("median=%d: fee must hold: local=%d new=%d", median, held.LocalPpm, held.NewPpm)
		}
	}
}
