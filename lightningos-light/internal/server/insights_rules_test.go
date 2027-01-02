package server

import (
	"testing"
	"time"
)

// The fixtures replay the real cases that motivated each rule (see
// docs/insights-recommendations-plan.md). A rule must catch its case and
// stay quiet on the others.

func insightTestNow() time.Time {
	return time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
}

func insightTestRank(point, alias string, fee7d, amt7d, capacity int64, localPct float64) ChannelRankingItem {
	return ChannelRankingItem{
		ChannelPoint:       point,
		ChannelID:          1,
		PeerPubkey:         "02" + alias,
		PeerAlias:          alias,
		Active:             true,
		CapacitySat:        capacity,
		LocalBalanceSat:    int64(float64(capacity) * localPct / 100),
		LocalBalancePct:    localPct,
		ForwardFee7dSat:    fee7d,
		ForwardAmt7dSat:    amt7d,
		ForwardOutCount7d:  12,
		ForwardFee30dSat:   fee7d * 4,
		ForwardAmt30dSat:   amt7d * 4,
		PeerSampleCount30d: 30 * 24,
		State:              "maintain",
	}
}

// Four background sellers so the percentile has a sample to work with.
func insightTestBackground() []ChannelRankingItem {
	return []ChannelRankingItem{
		insightTestRank("bg1:0", "bg1", 300, 1_000_000, 10_000_000, 50),
		insightTestRank("bg2:0", "bg2", 400, 1_000_000, 10_000_000, 50),
		insightTestRank("bg3:0", "bg3", 500, 1_000_000, 10_000_000, 50),
		insightTestRank("bg4:0", "bg4", 600, 1_000_000, 10_000_000, 50),
	}
}

func insightsByRule(items []Insight) map[string][]Insight {
	out := map[string][]Insight{}
	for _, item := range items {
		out[item.Rule] = append(out[item.Rule], item)
	}
	return out
}

func TestInsightRefillSellerStuckAtCap(t *testing.T) {
	now := insightTestNow()
	rank := insightTestRank("e960:1", "e960", 16342, 6_500_000, 5_000_000, 1.4)
	rank.ChannelID = 42
	rank.OutPpm7d = 2500
	rank.ClassLabel = "router"
	reb := RebalanceChannel{ChannelID: 42, ChannelPoint: "e960:1", RemotePubkey: "02e960", LocalPct: 1.4, TargetOutboundPct: 30,
		TargetAmountSat: 1_428_248, FeeBudgetPpm: 2000, EffectiveEconRatio: 0.8, SalePricePpm: 2500, SalePriceSource: "7d",
		RebalanceCost7dPpm: 1950, AutoEnabled: true, AutopilotReason: "target_structural_cooldown", OutgoingFeePpm: 2500}
	intentSince := now.Add(-20 * time.Hour)
	jobs := make([]RebalanceJob, 0, 6)
	for i := 0; i < 5; i++ {
		jobs = append(jobs, RebalanceJob{TargetChannelID: 42, Status: "failed", Reason: "all sources failed"})
	}
	jobs = append(jobs, RebalanceJob{TargetChannelID: 42, Status: "partial", Reason: "remaining 450000 sats"})
	in := insightsInput{
		Ranking:        append(insightTestBackground(), rank),
		Rebalance:      []RebalanceChannel{reb},
		Jobs24h:        jobs,
		RefillIntents:  map[uint64][]AutomationIntent{42: {{ChannelID: 42, Kind: automationIntentKindRefillTarget, Active: true, FirstSeenAt: intentSince, Consumer: automationIntentProducerRebalance}}},
		LoopKnown:      true,
		LoopInstalled:  true,
		AutofeeProfile: autofeeProfiles[autofeeProfileDefault],
	}
	byRule := insightsByRule(buildInsights(in, now))
	r1 := byRule["R1"]
	if len(r1) != 1 {
		t.Fatalf("expected one R1 insight, got %d (%v)", len(r1), byRule)
	}
	ins := r1[0]
	if ins.Kind != insightKindRefillSeller || ins.ChannelID != 42 {
		t.Fatalf("unexpected insight %+v", ins)
	}
	if ins.ValueSatDay <= 0 {
		t.Fatalf("expected positive value, got %d", ins.ValueSatDay)
	}
	tools := map[string]InsightAction{}
	for _, a := range ins.Actions {
		tools[a.Tool] = a
	}
	if _, ok := tools[insightToolRebalance]; !ok {
		t.Fatalf("expected rebalance step, got %+v", ins.Actions)
	}
	loop, ok := tools[insightToolLoopIn]
	if !ok || loop.Params["last_hop_pubkey"] != "02e960" || loop.Params["amount_sat"] != "1428248" {
		t.Fatalf("expected loop in with last hop, got %+v", ins.Actions)
	}
	econ, ok := tools[insightToolEconOverride]
	if !ok || econ.Params["cap_ppm"] != "2250" {
		t.Fatalf("expected econ override at 2250 ppm (paid 1950 of cap 2000, sale 2500), got %+v", ins.Actions)
	}
	if len(byRule["R7"]) != 0 {
		t.Fatalf("R1 and R7 must not fire together: %+v", byRule["R7"])
	}
	if ins.Priority < insightKindFloor(insightKindRefillSeller) {
		t.Fatalf("priority below kind floor: %v", ins.Priority)
	}

	// As a sink the AutoFee floor is cost × 1.14: 2250 × 1.14 = 2565 > 2500,
	// so the tighter cap would not be covered and only Loop In remains.
	sink := rank
	sink.ClassLabel = "sink"
	in.Ranking = append(insightTestBackground(), sink)
	for _, a := range insightsByRule(buildInsights(in, now))["R1"][0].Actions {
		if a.Tool == insightToolEconOverride {
			t.Fatalf("sink must not get an econ override that the floor does not cover: %+v", a)
		}
	}
}

func TestInsightRefillSellerNeedsAgedIntent(t *testing.T) {
	now := insightTestNow()
	rank := insightTestRank("x:1", "x", 9000, 3_000_000, 5_000_000, 2)
	rank.ChannelID = 7
	reb := RebalanceChannel{ChannelID: 7, ChannelPoint: "x:1", LocalPct: 2, TargetOutboundPct: 30, TargetAmountSat: 1_000_000, FeeBudgetPpm: 800, AutopilotReason: "target_structural_cooldown", AutoEnabled: true}
	in := insightsInput{
		Ranking:       append(insightTestBackground(), rank),
		Rebalance:     []RebalanceChannel{reb},
		RefillIntents: map[uint64][]AutomationIntent{7: {{ChannelID: 7, Kind: automationIntentKindRefillTarget, Active: true, FirstSeenAt: now.Add(-2 * time.Hour)}}},
	}
	if got := insightsByRule(buildInsights(in, now))["R1"]; len(got) != 0 {
		t.Fatalf("intent younger than 12h must not trigger R1: %+v", got)
	}
}

func TestInsightExpectedBlockForGuardedSeller(t *testing.T) {
	now := insightTestNow()
	rank := insightTestRank("k:1", "kappa", 6500, 2_000_000, 8_000_000, 5)
	rank.ChannelID = 9
	reb := RebalanceChannel{ChannelID: 9, ChannelPoint: "k:1", LocalPct: 5, TargetOutboundPct: 30, TargetAmountSat: 2_000_000, FeeBudgetPpm: 500, AutopilotReason: "paid_stock_gate", AutoEnabled: true}
	in := insightsInput{Ranking: append(insightTestBackground(), rank), Rebalance: []RebalanceChannel{reb}}
	byRule := insightsByRule(buildInsights(in, now))
	if len(byRule["R7"]) != 1 || byRule["R7"][0].Actions[0].Tool != insightToolNone {
		t.Fatalf("expected informational R7, got %+v", byRule)
	}
	if len(byRule["R1"]) != 0 {
		t.Fatalf("paid_stock_gate is a guard, not a stuck route: %+v", byRule["R1"])
	}
}

func TestInsightStopBuyingUnsoldStock(t *testing.T) {
	now := insightTestNow()
	// BitGo on 03/11: 2.25M bought for 612 sats, nothing sold in 7 days.
	rank := insightTestRank("bitgo:0", "BitGo", 0, 0, 10_000_000, 22)
	rank.ForwardOutCount7d = 0
	rank.RebalFee7dSat = 612
	rank.RebalAmt7dSat = 2_250_000
	reb := RebalanceChannel{ChannelID: 1, ChannelPoint: "bitgo:0", AutoEnabled: true, LocalPct: 22, TargetOutboundPct: 20}
	in := insightsInput{Ranking: append(insightTestBackground(), rank), Rebalance: []RebalanceChannel{reb}}
	byRule := insightsByRule(buildInsights(in, now))
	r3 := byRule["R3"]
	if len(r3) != 1 {
		t.Fatalf("expected R3 for unsold paid stock, got %+v", byRule)
	}
	if r3[0].ValueSatDay != 87 {
		t.Fatalf("avoided cost should be 612/7 = 87 sat/day, got %d", r3[0].ValueSatDay)
	}

	// Same channel but the lot sold: no R3.
	rank.ForwardAmt7dSat = 1_500_000
	rank.ForwardFee7dSat = 900
	in.Ranking = append(insightTestBackground(), rank)
	if got := insightsByRule(buildInsights(in, now))["R3"]; len(got) != 0 {
		t.Fatalf("sold lot must not trigger R3: %+v", got)
	}
}

// The channel was empty until this week's purchases: the lot has been on sale
// for less than the window, whatever the channel's age.
func TestInsightStopBuyingYoungStockIsLowConfidence(t *testing.T) {
	now := insightTestNow()
	build := func(localPct float64, received int64) Insight {
		rank := insightTestRank("young:0", "young", 117, 50_000, 5_000_000, localPct)
		rank.ForwardOutCount7d = 1
		rank.RebalFee7dSat = 2_552
		rank.RebalAmt7dSat = 1_200_000
		rank.ForwardInAmountSat7d = received
		reb := RebalanceChannel{ChannelID: 1, ChannelPoint: "young:0", AutoEnabled: true, LocalPct: localPct, TargetOutboundPct: 30}
		in := insightsInput{Ranking: append(insightTestBackground(), rank), Rebalance: []RebalanceChannel{reb}}
		r3 := insightsByRule(buildInsights(in, now))["R3"]
		if len(r3) != 1 {
			t.Fatalf("expected one R3, got %+v", r3)
		}
		return r3[0]
	}

	// 24% local, 1.2M bought and 50k sold in the window: about 1% before it.
	young := build(24, 0)
	if young.Confidence != insightConfidenceLow || young.ConfidenceReason["stock_before_pct"] != 1 {
		t.Fatalf("stock younger than the window must be low confidence: %s %+v", young.Confidence, young.ConfidenceReason)
	}
	// Same purchases on top of stock that was already there and did not sell.
	old := build(45, 0)
	if old.Confidence != insightConfidenceHigh {
		t.Fatalf("stock older than the window keeps high confidence: %s %+v", old.Confidence, old.ConfidenceReason)
	}
	if _, ok := old.ConfidenceReason["stock_before_pct"]; ok {
		t.Fatalf("the reason only appears when it lowers the confidence: %+v", old.ConfidenceReason)
	}
	// Balance that arrived through forwards in the window is young too.
	arrived := build(45, 1_100_000)
	if arrived.Confidence != insightConfidenceLow {
		t.Fatalf("balance received in the window is not old stock: %s %+v", arrived.Confidence, arrived.ConfidenceReason)
	}
	if young.Priority >= old.Priority {
		t.Fatalf("the low-confidence card must rank below: %v vs %v", young.Priority, old.Priority)
	}
}

func TestInsightIdleCapitalRespectsGuards(t *testing.T) {
	now := insightTestNow()
	rank := insightTestRank("bfx:0", "bfx-lnd0", 0, 0, 20_000_000, 75)
	rank.ForwardOutCount7d = 0
	rank.ForwardFee30dSat = 0
	rank.ForwardAmt30dSat = 0
	reb := RebalanceChannel{ChannelID: 1, ChannelPoint: "bfx:0", Initiator: true}
	base := insightsInput{Ranking: append(insightTestBackground(), rank), Rebalance: []RebalanceChannel{reb}, MagmaStateKnown: true}

	byRule := insightsByRule(buildInsights(base, now))
	r4 := byRule["R4"]
	if len(r4) != 1 {
		t.Fatalf("expected R4 for idle capital, got %+v", byRule)
	}
	if r4[0].Confidence != insightConfidenceHigh {
		t.Fatalf("30 days observed should be high confidence, got %s", r4[0].Confidence)
	}
	if !insightGuardsPass(r4[0].Guards) {
		t.Fatalf("guards should pass without magma or parked: %+v", r4[0].Guards)
	}
	// We funded it: the close fee is ours. That is a warning on the card, never a block.
	var funder *InsightGuard
	for i := range r4[0].Guards {
		if r4[0].Guards[i].Code == "peer_funded_close_free" {
			funder = &r4[0].Guards[i]
		}
	}
	if funder == nil || funder.Passed || !funder.Advisory {
		t.Fatalf("funder guard should be present, failed and advisory: %+v", r4[0].Guards)
	}

	// With a Magma commitment the guard fails but the card still explains it.
	withMagma := base
	withMagma.Commitments = []MagmaChannelCommitment{{ChannelPoint: "bfx:0", OrderID: "m1"}}
	r4 = insightsByRule(buildInsights(withMagma, now))["R4"]
	if len(r4) != 1 || insightGuardsPass(r4[0].Guards) {
		t.Fatalf("magma commitment must fail the guard: %+v", r4)
	}

	// A second channel to a peer we already have inherits that peer's thirty
	// days of samples. Opened a day ago, it is new, not idle: no card. The
	// same channel past the age floor is idle capital again.
	const height = 930_000
	scidAt := func(openHeight int64) int64 { return openHeight << 40 }
	fresh := base
	fresh.BlockHeight = height
	fresh.Ranking = append(insightTestBackground(), rank)
	fresh.Ranking[len(fresh.Ranking)-1].ChannelID = scidAt(height - 144)
	if r4 := insightsByRule(buildInsights(fresh, now))["R4"]; len(r4) != 0 {
		t.Fatalf("a channel opened a day ago is not idle capital: %+v", r4)
	}
	fresh.Ranking[len(fresh.Ranking)-1].ChannelID = scidAt(height - 8*144)
	if r4 := insightsByRule(buildInsights(fresh, now))["R4"]; len(r4) != 1 {
		t.Fatalf("past the age floor the idle channel is a card again: %+v", r4)
	}
	// Height unknown: the age cannot be read, the peer observation decides.
	fresh.BlockHeight = 0
	fresh.Ranking[len(fresh.Ranking)-1].ChannelID = scidAt(height - 144)
	if r4 := insightsByRule(buildInsights(fresh, now))["R4"]; len(r4) != 1 {
		t.Fatalf("without a block height the rule keeps its previous behaviour: %+v", r4)
	}

	// Parked channels are the operator's business; no insight at all.
	parked := rank
	parked.AutomationMode = channelAutomationModeParked
	in := base
	in.Ranking = append(insightTestBackground(), parked)
	if got := insightsByRule(buildInsights(in, now))["R4"]; len(got) != 0 {
		t.Fatalf("parked channel must not produce R4: %+v", got)
	}

	// Assisted revenue above 10% of the node's average direct keeps it.
	assisted := rank
	assisted.AssistedForwardFee30dSat = 5000
	in.Ranking = append(insightTestBackground(), assisted)
	if got := insightsByRule(buildInsights(in, now))["R4"]; len(got) != 0 {
		t.Fatalf("assisted revenue must protect the channel: %+v", got)
	}
}

func TestInsightOpenChannelThinSampleStaysLow(t *testing.T) {
	now := insightTestNow()
	in := insightsInput{
		Ranking: insightTestBackground(),
		OpenCandidates: []ChannelOpenCandidateItem{
			{PeerPubkey: "02new", PeerAlias: "new", Score: 71, Confidence: 30, RouteHitCount30d: 3, RouteVolumeSat30d: 2_000_000},
			{PeerPubkey: "02bg1", PeerAlias: "bg1", Score: 90, Confidence: 90, RouteHitCount30d: 20},
			{PeerPubkey: "02weak", PeerAlias: "weak", Score: 40, Confidence: 90, RouteHitCount30d: 20},
		},
	}
	r5 := insightsByRule(buildInsights(in, now))["R5"]
	if len(r5) != 1 || r5[0].PeerPubkey != "02new" {
		t.Fatalf("expected only the new strong candidate, got %+v", r5)
	}
	if r5[0].Confidence != insightConfidenceLow {
		t.Fatalf("n=3 routes with candidate confidence 30 must stay low, got %s", r5[0].Confidence)
	}
}

func TestInsightPriceOffBothDirections(t *testing.T) {
	now := insightTestNow()
	fixed := int64(1300)
	over := insightTestRank("over:0", "over", 100, 200_000, 5_000_000, 40)
	over.FixedFeePPM = &fixed
	autofeeManaged := insightTestRank("auto:0", "auto", 100, 200_000, 5_000_000, 40)
	under := insightTestRank("under:0", "under", 100, 200_000, 5_000_000, 40)
	under.ClassLabel = "sink"
	nearFloor := insightTestRank("near:0", "near", 100, 200_000, 5_000_000, 40)
	rebs := []RebalanceChannel{
		{ChannelID: 1, ChannelPoint: "over:0", OutgoingFeePpm: 1300, SalePricePpm: 900, SalePriceSource: "7d", LocalPct: 40},
		{ChannelID: 2, ChannelPoint: "auto:0", OutgoingFeePpm: 1300, SalePricePpm: 900, SalePriceSource: "7d", LocalPct: 40},
		{ChannelID: 3, ChannelPoint: "under:0", OutgoingFeePpm: 500, RebalanceCost7dPpm: 600, RebalanceAmount7dSat: 700_000, LocalPct: 40, EffectiveEconRatio: 0.99},
		{ChannelID: 4, ChannelPoint: "near:0", OutgoingFeePpm: 372, RebalanceCost7dPpm: 329, RebalanceAmount7dSat: 700_000, LocalPct: 40},
	}
	in := insightsInput{Ranking: append(insightTestBackground(), over, autofeeManaged, under, nearFloor), Rebalance: rebs, AutofeeProfile: autofeeProfiles[autofeeProfileDefault]}
	r6 := insightsByRule(buildInsights(in, now))["R6"]
	if len(r6) != 2 {
		t.Fatalf("expected exactly the fixed-fee over and the clear under, got %+v", r6)
	}
	dirs := map[string]string{}
	for _, ins := range r6 {
		dirs[ins.Actions[0].Params["direction"]] = ins.ChannelPoint
	}
	if dirs["over"] != "over:0" || dirs["under"] != "under:0" {
		t.Fatalf("AutoFee-managed over-price and a 1%% floor gap must stay silent, got %v", dirs)
	}
	for _, ins := range r6 {
		switch ins.ChannelPoint {
		case "over:0":
			if len(ins.Actions) != 2 {
				t.Fatalf("over-price keeps the two fee actions, got %+v", ins.Actions)
			}
		case "under:0":
			// Sink floor = cost x (1.10 + sink margin); the suggested ratio
			// is 1 / that multiplier rounded down to 0.05, below the 0.99
			// the channel runs at.
			if len(ins.Actions) != 3 || ins.Actions[2].Tool != insightToolEconOverride || ins.Actions[2].Params["suggest"] != "lower" {
				t.Fatalf("under-floor adds the rebalance cap lever, got %+v", ins.Actions)
			}
			if ins.Actions[2].Params["ratio"] == "" || ins.Actions[2].Params["ratio"] >= "0.99" || ins.Actions[2].Params["current_ratio"] != "0.99" {
				t.Fatalf("suggested ratio must sit below the current one, got %+v", ins.Actions[2].Params)
			}
		}
	}
}

func TestInsightEconRatioUnderFloor(t *testing.T) {
	// Router floor multiplier 1.10 -> 1/1.10 = 0.909 -> 0.90.
	if ratio, capPpm, ok := insightEconRatioUnderFloor(0.99, 1000, 1000, 1100); !ok || ratio != 0.90 || capPpm != 900 {
		t.Fatalf("router: got %.2f %d %v", ratio, capPpm, ok)
	}
	// Sink multiplier 1.16 -> 0.862 -> 0.85.
	if ratio, _, ok := insightEconRatioUnderFloor(0.99, 1000, 1000, 1160); !ok || ratio != 0.85 {
		t.Fatalf("sink: got %.2f %v", ratio, ok)
	}
	// Already at or under the suggested ratio: nothing to say.
	if _, _, ok := insightEconRatioUnderFloor(0.90, 1000, 1000, 1100); ok {
		t.Fatalf("ratio already under the floor multiplier must not suggest")
	}
	if _, _, ok := insightEconRatioUnderFloor(0.80, 1000, 1000, 1100); ok {
		t.Fatalf("lower ratio must not suggest")
	}
	// Missing inputs.
	if _, _, ok := insightEconRatioUnderFloor(0, 1000, 1000, 1100); ok {
		t.Fatalf("unknown current ratio must not suggest")
	}
	if _, _, ok := insightEconRatioUnderFloor(0.99, 1000, 0, 0); ok {
		t.Fatalf("no cost must not suggest")
	}
}

func TestInsightOpenChannelKeepsOnlyTheStrongFew(t *testing.T) {
	now := insightTestNow()
	cands := make([]ChannelOpenCandidateItem, 0, 12)
	for i := 0; i < 10; i++ {
		cands = append(cands, ChannelOpenCandidateItem{PeerPubkey: "02c" + string(rune('a'+i)), Score: 90, Confidence: 90, RouteHitCount30d: 20, RouteVolumeSat30d: int64(2_000_000 + i*100_000)})
	}
	cands = append(cands, ChannelOpenCandidateItem{PeerPubkey: "02tiny", Score: 99, Confidence: 99, RouteHitCount30d: 50, RouteVolumeSat30d: 400})
	in := insightsInput{Ranking: insightTestBackground(), OpenCandidates: cands}
	r5 := insightsByRule(buildInsights(in, now))["R5"]
	if len(r5) != insightOpenMaxItems {
		t.Fatalf("expected the top %d candidates, got %d", insightOpenMaxItems, len(r5))
	}
	for _, ins := range r5 {
		if ins.PeerPubkey == "02tiny" {
			t.Fatalf("a candidate with 400 sat of volume must not be suggested")
		}
	}
	if r5[0].PeerPubkey != "02cj" {
		t.Fatalf("expected the highest volume first, got %s", r5[0].PeerPubkey)
	}
}

func TestInsightSellerThreshold(t *testing.T) {
	mk := func(fees ...int64) []insightChannel {
		out := make([]insightChannel, 0, len(fees))
		for _, f := range fees {
			out = append(out, insightChannel{rank: ChannelRankingItem{Active: true, ForwardFee7dSat: f}})
		}
		return out
	}
	if got := insightSellerThreshold(mk(100, 200, 300, 400, 500, 600, 700, 800, 900, 1000)); got != 800 {
		t.Fatalf("p80 of 10 values should be 800, got %d", got)
	}
	if got := insightSellerThreshold(mk(100, 900, 50)); got != 50 {
		t.Fatalf("with fewer than 5 sellers the third best is the floor, got %d", got)
	}
	if got := insightSellerThreshold(mk()); got != 0 {
		t.Fatalf("no sellers means no threshold, got %d", got)
	}
}

func TestInsightEffectiveStatus(t *testing.T) {
	now := insightTestNow()
	past := now.Add(-2 * time.Hour)
	future := now.Add(2 * time.Hour)
	old := now.Add(-8 * 24 * time.Hour)
	cases := []struct {
		name string
		row  insightRow
		want string
	}{
		{"snoozed", insightRow{Status: insightStatusDismissed, DismissReason: insightDismissLater, SnoozeUntil: &future}, insightStatusDismissed},
		{"snooze over", insightRow{Status: insightStatusDismissed, DismissReason: insightDismissLater, SnoozeUntil: &past}, insightStatusOpen},
		{"disagree sticks", insightRow{Status: insightStatusDismissed, DismissReason: insightDismissDisagree}, insightStatusDismissed},
		{"done recent", insightRow{Status: insightStatusDone, ResolvedAt: &past}, insightStatusDone},
		{"done old comes back", insightRow{Status: insightStatusDone, ResolvedAt: &old}, insightStatusOpen},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _, _ := insightEffectiveStatus(tc.row, now)
			if got != tc.want {
				t.Fatalf("got %s want %s", got, tc.want)
			}
		})
	}
}

// A fresh install has no 7-day window to judge by: the engine must stay
// silent even when a channel looks like a textbook case.
func TestInsightsWarmingUpNodeStaysSilent(t *testing.T) {
	now := insightTestNow()
	ranking := insightTestBackground()
	idle := insightTestRank("idle:0", "idle", 0, 0, 5_000_000, 90)
	idle.ForwardFee30dSat, idle.ForwardAmt30dSat, idle.ForwardOutCount7d = 0, 0, 0
	ranking = append(ranking, idle)
	for i := range ranking {
		ranking[i].PeerSampleCount30d = 6 * 24 // six days observed
	}
	in := insightsInput{Ranking: ranking, RefillIntents: map[uint64][]AutomationIntent{}, AutofeeProfile: autofeeProfiles[autofeeProfileDefault]}
	if items := buildInsights(in, now); len(items) != 0 {
		t.Fatalf("expected no insights on a node observed for 6 days, got %d", len(items))
	}
	node := insightNodeInfoFor(ranking)
	if node.Ready || node.ObservedDays != 6 || node.RequiredDays != insightRequiredDays {
		t.Fatalf("unexpected readiness: %+v", node.insightReadiness)
	}
	ranking[len(ranking)-1].PeerSampleCount30d = 7 * 24 // the idle channel itself reaches a week
	in.Ranking = ranking
	if by := insightsByRule(buildInsights(in, now)); len(by["R4"]) != 1 {
		t.Fatalf("expected R4 once the node has a full week, got %+v", by)
	}
}

// The sats thresholds follow the node class AutoFee and the Rebalance Center
// already compute, so a small node sees its own idle capital and candidates.
func TestInsightScaleFollowsNodeClass(t *testing.T) {
	small := []ChannelRankingItem{
		insightTestRank("s1:0", "s1", 50, 100_000, 600_000, 50),
		insightTestRank("s2:0", "s2", 60, 100_000, 600_000, 50),
	}
	calib, scale := insightCalibrate(small)
	if calib.NodeClass != "small" || scale.IdleMinCapacitySat != 250_000 || scale.OpenMinVolumeSat != 250_000 || scale.StopBuyingMinFeeSat != 30 {
		t.Fatalf("small node scale: calib=%+v scale=%+v", calib, scale)
	}
	large := make([]ChannelRankingItem, 0, 70)
	for i := 0; i < 70; i++ {
		item := insightTestRank("l:0", "l", 100, 1_000_000, 5_000_000, 85)
		item.ChannelPoint = item.ChannelPoint + string(rune('a'+i%26))
		large = append(large, item)
	}
	calib, scale = insightCalibrate(large)
	if calib.NodeClass != "large" || calib.LiquidityClass != "full" || scale.IdleMinCapacitySat != 1_000_000 || scale.IdleLocalPct != 70 || scale.OpenMinVolumeSat != 1_000_000 || scale.StopBuyingMinFeeSat != 100 {
		t.Fatalf("large/full node scale: calib=%+v scale=%+v", calib, scale)
	}

	// The same 600k idle channel is invisible on a large node and a finding on a small one.
	now := insightTestNow()
	idle := insightTestRank("idle:0", "idle", 0, 0, 600_000, 90)
	idle.ForwardFee30dSat, idle.ForwardAmt30dSat, idle.ForwardOutCount7d = 0, 0, 0
	in := insightsInput{Ranking: append(append([]ChannelRankingItem{}, small...), idle), RefillIntents: map[uint64][]AutomationIntent{}, AutofeeProfile: autofeeProfiles[autofeeProfileDefault]}
	if by := insightsByRule(buildInsights(in, now)); len(by["R4"]) != 1 {
		t.Fatalf("small node should flag a 600k idle channel, got %+v", by)
	}
	in.Ranking = append(append([]ChannelRankingItem{}, large...), idle)
	if by := insightsByRule(buildInsights(in, now)); len(by["R4"]) != 0 {
		t.Fatalf("large node should ignore a 600k idle channel, got %d", len(by["R4"]))
	}
}

func TestInsightLoopInAmountBounds(t *testing.T) {
	cases := []struct {
		name                     string
		deficit, maxLot, onchain int64
		known                    bool
		wantAmount               int64
		wantLimit                string
	}{
		{"deficit only", 4_733_535, 0, 0, false, 4_733_535, insightLoopLimitTarget},
		{"rebalance lot caps", 4_733_535, 1_000_000, 0, false, 1_000_000, insightLoopLimitRebalanceLot},
		{"wallet caps below the lot", 4_733_535, 1_000_000, 620_000, true, 600_000, insightLoopLimitOnchain},
		{"wallet covers the lot", 4_733_535, 1_000_000, 5_000_000, true, 1_000_000, insightLoopLimitRebalanceLot},
		{"wallet short", 4_733_535, 1_000_000, 90_000, true, 100_000, insightLoopLimitOnchainShort},
		{"small deficit", 60_000, 1_000_000, 5_000_000, true, 60_000, insightLoopLimitTarget},
	}
	for _, tc := range cases {
		amount, limit := insightLoopInAmount(tc.deficit, tc.maxLot, tc.onchain, tc.known)
		if amount != tc.wantAmount || limit != tc.wantLimit {
			t.Errorf("%s: got %d/%s want %d/%s", tc.name, amount, limit, tc.wantAmount, tc.wantLimit)
		}
	}
}

func TestInsightRefillSellerLoopInSizedByLotAndWallet(t *testing.T) {
	now := insightTestNow()
	rank := insightTestRank("e960:1", "e960", 16342, 6_500_000, 5_000_000, 1.4)
	rank.ChannelID = 42
	rank.OutPpm7d = 2500
	reb := RebalanceChannel{ChannelID: 42, ChannelPoint: "e960:1", RemotePubkey: "02e960", LocalPct: 1.4, TargetOutboundPct: 50,
		TargetAmountSat: 4_733_535, FeeBudgetPpm: 1926, EffectiveEconRatio: 0.8, SalePricePpm: 2408, SalePriceSource: "7d",
		RebalanceCost7dPpm: 0, AutoEnabled: true, AutopilotReason: "low_success_opportunity_below_floor", OutgoingFeePpm: 2408}
	in := insightsInput{
		Ranking:               append(insightTestBackground(), rank),
		Rebalance:             []RebalanceChannel{reb},
		RefillIntents:         map[uint64][]AutomationIntent{42: {{ChannelID: 42, Kind: automationIntentKindRefillTarget, Active: true, FirstSeenAt: now.Add(-135 * time.Hour), Consumer: automationIntentProducerRebalance}}},
		LoopKnown:             true,
		LoopInstalled:         true,
		RebalanceMaxAmountSat: 1_000_000,
		OnchainKnown:          true,
		OnchainSpendableSat:   640_000,
		AutofeeProfile:        autofeeProfiles[autofeeProfileDefault],
	}
	r1 := insightsByRule(buildInsights(in, now))["R1"]
	if len(r1) != 1 {
		t.Fatalf("expected one R1 insight, got %d", len(r1))
	}
	var loop *InsightAction
	for i := range r1[0].Actions {
		if r1[0].Actions[i].Tool == insightToolLoopIn {
			loop = &r1[0].Actions[i]
		}
	}
	if loop == nil {
		t.Fatalf("expected loop in action: %+v", r1[0].Actions)
	}
	if loop.Params["amount_sat"] != "620000" || loop.Params["amount_limit"] != insightLoopLimitOnchain || loop.Params["cap_ppm"] != "1926" || loop.Params["onchain_sat"] != "640000" {
		t.Fatalf("loop in must be sized by the wallet and carry the cap: %+v", loop.Params)
	}
	var funds *InsightGuard
	for i := range r1[0].Guards {
		if r1[0].Guards[i].Code == "onchain_funds" {
			funds = &r1[0].Guards[i]
		}
	}
	if funds == nil || !funds.Passed || !funds.Advisory {
		t.Fatalf("expected a passing advisory onchain_funds guard: %+v", r1[0].Guards)
	}

	in.OnchainSpendableSat = 50_000
	r1 = insightsByRule(buildInsights(in, now))["R1"]
	if len(r1) != 1 {
		t.Fatalf("a short wallet must not hide the insight, got %d", len(r1))
	}
	for _, g := range r1[0].Guards {
		if g.Code == "onchain_funds" && g.Passed {
			t.Fatalf("short wallet must fail the advisory guard: %+v", g)
		}
	}
}

func TestInsightInboundDiscountOnlySpeaksWhenAutofeeWillNot(t *testing.T) {
	now := insightTestNow()
	fixed := int64(2961)
	profile := autofeeProfiles[autofeeProfileDefault]
	mk := func(point string) ChannelRankingItem {
		r := insightTestRank(point, point, 28_000, 10_000_000, 10_000_000, 1)
		r.ClassLabel = "sink"
		return r
	}
	drained := mk("drained:0")
	pinned := mk("pinned:0")
	pinned.FixedFeePPM = &fixed
	discounted := mk("discounted:0")
	stocked := mk("stocked:0")
	stocked.LocalBalancePct = 40
	fewSales := mk("few:0")
	fewSales.ForwardOutCount7d = 3
	router := mk("router:0")
	router.ClassLabel = "router"
	rebs := []RebalanceChannel{
		{ChannelID: 1, ChannelPoint: "drained:0", OutgoingFeePpm: 2961, SalePricePpm: 2867, SalePriceSource: "7d", LocalPct: 1, FeeBudgetPpm: 1900},
		{ChannelID: 2, ChannelPoint: "pinned:0", OutgoingFeePpm: 2961, SalePricePpm: 2867, SalePriceSource: "7d", LocalPct: 1, RebalanceCost7dPpm: 1800},
		{ChannelID: 3, ChannelPoint: "discounted:0", OutgoingFeePpm: 3500, SalePricePpm: 2571, LocalPct: 2, InboundFeePpm: -1869},
		{ChannelID: 4, ChannelPoint: "stocked:0", OutgoingFeePpm: 1300, SalePricePpm: 1200, LocalPct: 40},
		{ChannelID: 5, ChannelPoint: "few:0", OutgoingFeePpm: 1300, SalePricePpm: 1200, LocalPct: 1},
		{ChannelID: 6, ChannelPoint: "router:0", OutgoingFeePpm: 1300, SalePricePpm: 1200, LocalPct: 1},
	}
	ranking := append(insightTestBackground(), drained, pinned, discounted, stocked, fewSales, router)

	// Inbound passive off: both the AutoFee-managed and the pinned channel qualify.
	in := insightsInput{Ranking: ranking, Rebalance: rebs, AutofeeProfile: profile, AutofeeConfigKnown: true}
	r8 := insightsByRule(buildInsights(in, now))["R8"]
	if len(r8) != 2 {
		t.Fatalf("expected drained + pinned with inbound passive off, got %+v", r8)
	}
	byPoint := map[string]Insight{}
	for _, ins := range r8 {
		byPoint[ins.ChannelPoint] = ins
	}
	managed := byPoint["drained:0"]
	if managed.Actions[0].Tool != insightToolAutofeeReview || managed.Actions[0].Params["reason"] != "inbound_passive_off" {
		t.Fatalf("an AutoFee-managed channel must point at the Fee Center switch: %+v", managed.Actions)
	}
	if managed.ValueSatDay != 4000 || managed.InvalidateWhen != "inbound_discount_set_or_refilled" {
		t.Fatalf("unexpected value/invalidate: %+v", managed)
	}
	var suggested float64
	for _, ev := range managed.Evidence {
		if ev.Key == "inbound_discount_suggested_ppm" {
			suggested = ev.Value
		}
	}
	// 2961 applied, anchor ceil(1900×1.002)=1904: gap 1057, retained spread 12% = 356 → 701.
	if suggested != 701 {
		t.Fatalf("suggested discount must follow the engine budget, got %v", suggested)
	}
	if got := byPoint["pinned:0"].Actions[0]; got.Tool != insightToolSetFee || got.Params["direction"] != "inbound_discount" {
		t.Fatalf("a pinned fee must be set by hand: %+v", got)
	}

	// Inbound passive on: AutoFee owns the managed channel; only the pinned one remains.
	in.AutofeeInboundPassive = true
	r8 = insightsByRule(buildInsights(in, now))["R8"]
	if len(r8) != 1 || r8[0].ChannelPoint != "pinned:0" || r8[0].Actions[0].Params["reason"] != "fixed_fee" {
		t.Fatalf("with inbound passive on only the pinned channel qualifies, got %+v", r8)
	}

	// Unknown AutoFee config: stay silent rather than guess the switch.
	in.AutofeeConfigKnown = false
	if r8 = insightsByRule(buildInsights(in, now))["R8"]; len(r8) != 0 {
		t.Fatalf("unknown config must be silent, got %+v", r8)
	}
}
