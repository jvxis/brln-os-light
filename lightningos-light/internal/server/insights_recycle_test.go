package server

import (
	"math"
	"strconv"
	"strings"
	"testing"
)

// The case that motivated R9: an expensive seller that empties within hours,
// a rebalance that costs almost the sale price to refill it, and the sold
// sats resting in source channels that are full on our side.
func insightRecycleFixture() (insightsInput, ChannelRankingItem) {
	sink := insightTestRank("sink:1", "sink", 22_000, 9_000_000, 10_000_000, 1)
	sink.ChannelID = 42
	sink.OutPpm7d = 2500
	sinkReb := RebalanceChannel{ChannelID: 42, ChannelPoint: "sink:1", RemotePubkey: "02sink", LocalPct: 1, TargetOutboundPct: 50,
		TargetAmountSat: 4_900_000, FeeBudgetPpm: 2400, SalePricePpm: 2500, RebalanceCost7dPpm: 2300, AutoEnabled: true, AutopilotReason: "selected"}

	full := func(point, alias string, id int64) ChannelRankingItem {
		r := insightTestRank(point, alias, 10, 100_000, 10_000_000, 99)
		r.ChannelID = id
		return r
	}
	srcA, srcB := full("srca:0", "srca", 101), full("srcb:0", "srcb", 102)
	// Full, but the operator keeps it out of the source pool.
	excluded := full("excl:0", "excl", 103)
	// Full, but a second channel with the destination peer itself.
	samePeer := full("sink:2", "sink", 104)

	in := insightsInput{
		Ranking: append(insightTestBackground(), sink, srcA, srcB, excluded, samePeer),
		Rebalance: []RebalanceChannel{sinkReb,
			{ChannelID: 103, ChannelPoint: "excl:0", RemotePubkey: "02excl", LocalPct: 99, ExcludedAsSource: true}},
		RefillIntents:               map[uint64][]AutomationIntent{},
		LoopOutBRLNKnown:            true,
		LoopOutBRLNInstalled:        true,
		LoopOutBRLNStrikeKnown:      true,
		LoopOutBRLNStrikeConfigured: true,
		LoopOutBRLNRealizedPpm:      784,
		LoopOutBRLNRealizedSat:      27_200_000,
		OpenFeeKnown:                true,
		OpenFeeSat:                  1932,
	}
	return in, sink
}

func TestInsightRecycleCapitalWhenCycleBeatsRebalance(t *testing.T) {
	in, sink := insightRecycleFixture()
	_, scale := insightCalibrate(in.Ranking)
	got := insightsByRule(buildInsights(in, insightTestNow()))["R9"]
	if len(got) != 1 {
		t.Fatalf("R9 cards = %d, want 1 (%+v)", len(got), got)
	}
	ins := got[0]
	if ins.Kind != insightKindRecycleCapital || ins.ChannelPoint != "sink:1" {
		t.Fatalf("card = %s %s", ins.Kind, ins.ChannelPoint)
	}

	// Two sources qualify; each gives what it holds above the node's idle level.
	perSource := int64(9_900_000) - int64(math.Ceil(10_000_000*scale.IdleLocalPct/100))
	available := 2 * perSource
	amount := minInt64(available, sink.ForwardAmt7dSat)
	openPpm := int64(math.Ceil(1932 * 1e6 / float64(amount)))
	cyclePpm := 784 + openPpm
	wantValue := int64(math.Round(float64(sink.ForwardAmt7dSat) / 7 * float64(2500-cyclePpm) / 1e6))
	if ins.ValueSatDay != wantValue {
		t.Fatalf("value = %d, want %d", ins.ValueSatDay, wantValue)
	}
	if len(ins.Actions) != 2 || ins.Actions[0].Tool != insightToolLoopOutBRLN || ins.Actions[1].Tool != insightToolOpenChannel {
		t.Fatalf("actions = %+v", ins.Actions)
	}
	exit := ins.Actions[0].Params
	if exit["amount_sat"] != itoa64(amount) || exit["cap_ppm"] != itoa64(2400-openPpm) {
		t.Fatalf("exit params = %+v, want amount %d cap %d", exit, amount, 2400-openPpm)
	}
	if exit["channel_ids"] != "101,102" || exit["sources"] != "2" || exit["strike_return"] != "1" {
		t.Fatalf("exit sources = %+v: the excluded channel and the destination peer's own channel must stay out", exit)
	}
	if exit["min_local_percent"] != itoa64(int64(scale.IdleLocalPct)) {
		t.Fatalf("reserve = %s, want the node's idle level %.0f", exit["min_local_percent"], scale.IdleLocalPct)
	}
	if ins.Actions[1].Params["amount_sat"] != itoa64(amount) || ins.Actions[1].Params["peer_pubkey"] != "02sink" {
		t.Fatalf("open params = %+v", ins.Actions[1].Params)
	}
	ev := map[string]InsightEvidence{}
	for _, e := range ins.Evidence {
		ev[e.Key] = e
	}
	if ev["cycle_cost_ppm"].Value != float64(cyclePpm) || ev["cycle_cost_ppm"].Compare != 2300 {
		t.Fatalf("cycle evidence = %+v", ev["cycle_cost_ppm"])
	}
	if ev["sources_count"].Value != 2 || ev["loopout_sample_sat"].Value != 27_200_000 {
		t.Fatalf("evidence = %+v / %+v", ev["sources_count"], ev["loopout_sample_sat"])
	}
	if ev["sources_excess_sat"].Value != float64(available) || ev["loopout_realized_ppm"].Value != 784 {
		t.Fatalf("evidence = %+v / %+v", ev["sources_excess_sat"], ev["loopout_realized_ppm"])
	}
	// The peer has two channels (sink:1 sells, sink:2 is full): the share
	// counts both.
	var nodeFee, peerFee int64
	for _, r := range in.Ranking {
		nodeFee += r.ForwardFee30dSat
		if r.PeerPubkey == "02sink" {
			peerFee += r.ForwardFee30dSat
		}
	}
	if got, want := ev["peer_fee_share_30d"].Value, round1(float64(peerFee)*100/float64(nodeFee)); got != want {
		t.Fatalf("peer share = %v, want %v", got, want)
	}
	if !insightGuardsPass(ins.Guards) {
		t.Fatalf("guards = %+v", ins.Guards)
	}
}

func TestInsightRecycleCapitalStaysQuiet(t *testing.T) {
	now := insightTestNow()
	r9 := func(in insightsInput) []Insight { return insightsByRule(buildInsights(in, now))["R9"] }

	// The rebalance refills it for less than the cycle would cost.
	in, _ := insightRecycleFixture()
	in.Rebalance[0].RebalanceCost7dPpm = 600
	if got := r9(in); len(got) != 0 {
		t.Fatalf("cheap rebalance: got %+v", got)
	}

	// No job has run on this node yet, so the cycle is priced at the cap,
	// which is never below what the rebalance pays.
	in, _ = insightRecycleFixture()
	in.LoopOutBRLNRealizedPpm, in.LoopOutBRLNRealizedSat = 0, 0
	if got := r9(in); len(got) != 0 {
		t.Fatalf("no history, rebalance working: got %+v", got)
	}
	// ...unless the rebalance cannot reach the channel at all.
	in.Rebalance[0].AutopilotReason = "target_structural_cooldown"
	got := r9(in)
	if len(got) != 1 || got[0].Confidence == insightConfidenceHigh {
		t.Fatalf("no history, rebalance stuck: got %+v, want one card below high confidence", got)
	}
	for _, e := range got[0].Evidence {
		if e.Key == "loopout_realized_ppm" {
			t.Fatalf("there is no measured cost to show")
		}
	}

	// The app is not installed: there is no first step to offer.
	in, _ = insightRecycleFixture()
	in.LoopOutBRLNInstalled = false
	if got := r9(in); len(got) != 0 {
		t.Fatalf("app missing: got %+v", got)
	}

	// The cycle would cost more than the channel sells for.
	in, _ = insightRecycleFixture()
	in.LoopOutBRLNRealizedPpm = 2600
	if got := r9(in); len(got) != 0 {
		t.Fatalf("cycle above the sale price: got %+v", got)
	}

	// Nothing to drain: the sources are not above the idle level.
	in, _ = insightRecycleFixture()
	for i := range in.Ranking {
		if strings.HasPrefix(in.Ranking[i].ChannelPoint, "src") {
			in.Ranking[i].LocalBalancePct, in.Ranking[i].LocalBalanceSat = 30, 3_000_000
		}
	}
	if got := r9(in); len(got) != 0 {
		t.Fatalf("no full source: got %+v", got)
	}

	// Strike not connected and the chain fee unknown are warnings, not stops.
	in, _ = insightRecycleFixture()
	in.LoopOutBRLNStrikeConfigured, in.OpenFeeKnown, in.OpenFeeSat = false, false, 0
	got = r9(in)
	if len(got) != 1 || !insightGuardsPass(got[0].Guards) || got[0].Actions[0].Params["strike_return"] != "" {
		t.Fatalf("warnings only: got %+v", got)
	}
}

func TestInsightRecycleCapitalOneCardPerPeer(t *testing.T) {
	in, _ := insightRecycleFixture()
	// A second selling channel with the same peer, selling less.
	twin := insightTestRank("sink:3", "sink", 15_000, 6_000_000, 10_000_000, 1)
	twin.ChannelID = 43
	twin.OutPpm7d = 2500
	in.Ranking = append(in.Ranking, twin)
	in.Rebalance = append(in.Rebalance, RebalanceChannel{ChannelID: 43, ChannelPoint: "sink:3", RemotePubkey: "02sink", LocalPct: 1, TargetOutboundPct: 50,
		TargetAmountSat: 4_900_000, FeeBudgetPpm: 2400, SalePricePpm: 2500, RebalanceCost7dPpm: 2300, AutoEnabled: true})
	got := insightsByRule(buildInsights(in, insightTestNow()))["R9"]
	if len(got) != 1 || got[0].ChannelPoint != "sink:1" {
		t.Fatalf("cards = %+v, want only the channel that sells most", got)
	}
}

func TestInsightLoopOutRealizedWeightsByAmount(t *testing.T) {
	ppm, sent := insightLoopOutRealized([]LoopOutBRLNJob{
		{Status: loopOutBRLNStatusCompleted, SentSat: 5_000_000, FeeSat: 5_000},
		{Status: loopOutBRLNStatusCompleted, SentSat: 1_000_000, FeeSat: 400},
		{Status: loopOutBRLNStatusCancelled, SentSat: 2_000_000, FeeSat: 9_000},
		{Status: loopOutBRLNStatusRunning, SentSat: 500_000, FeeSat: 900},
	})
	if ppm != 900 || sent != 6_000_000 {
		t.Fatalf("realized = %d ppm over %d sat, want 900 over 6000000", ppm, sent)
	}
	if ppm, sent := insightLoopOutRealized(nil); ppm != 0 || sent != 0 {
		t.Fatalf("no jobs = %d / %d", ppm, sent)
	}
}

func itoa64(v int64) string { return strconv.FormatInt(v, 10) }
