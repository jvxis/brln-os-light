package server

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// R9: recycle capital.
//
// A channel that sells empties, and the sats it sold pile up as local balance
// in the channels the payments came in through. The rebalance moves them back
// one route at a time, and for an expensive seller that route often costs
// almost the sale price or does not exist. There is another way back that
// does not need a route to the seller: pay the full source channels out to an
// on-chain exit (Loop Out BRLN) and open the channel again with those funds.
// The exit also gives the sources room to receive again.
//
// The rule only builds the plan. The operator checks and runs each step.
const (
	insightKindRecycleCapital = "reciclar_capital"
	insightToolLoopOutBRLN    = "loopout_brln"
	// Funding transaction of a plain channel open: one input, two outputs.
	// The same size the Insights page uses when it prices an open.
	insightOpenChannelVbytes = 154
)

// insightRecycleSource is a channel that holds more local balance than the
// node treats as normal and is not itself a seller: a place the sold sats
// came to rest.
type insightRecycleSource struct {
	ChannelID  uint64
	PeerPubkey string
	ExcessSat  int64
}

// insightRecycleSources lists the channels the plan may drain, largest excess
// first. The reserve kept in each one is the node's own "idle" level
// (scale.IdleLocalPct), which is also what the Loop Out job is told to leave.
func insightRecycleSources(channels []insightChannel, sellerFloor int64, scale insightScale) []insightRecycleSource {
	out := make([]insightRecycleSource, 0, len(channels))
	for i := range channels {
		ch := &channels[i]
		rank := ch.rank
		if ch.private || ch.parked || !rank.Active || ch.magma != nil || rank.CapacitySat <= 0 || rank.ChannelID == 0 {
			continue
		}
		if sellerFloor > 0 && rank.ForwardFee7dSat >= sellerFloor {
			continue
		}
		if ch.hasReb && ch.reb.ExcludedAsSource {
			continue
		}
		if rank.LocalBalancePct < scale.IdleLocalPct {
			continue
		}
		reserve := int64(math.Ceil(float64(rank.CapacitySat) * scale.IdleLocalPct / 100))
		excess := rank.LocalBalanceSat - reserve
		if excess <= 0 {
			continue
		}
		out = append(out, insightRecycleSource{ChannelID: uint64(rank.ChannelID), PeerPubkey: strings.ToLower(strings.TrimSpace(rank.PeerPubkey)), ExcessSat: excess})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ExcessSat != out[j].ExcessSat {
			return out[i].ExcessSat > out[j].ExcessSat
		}
		return out[i].ChannelID < out[j].ChannelID
	})
	return out
}

// insightRebalanceStuck is R1's reading of "the rebalance is not the tool
// for this channel": every recent job stuck, or the autopilot says the route
// is structurally gone.
func insightRebalanceStuck(ch *insightChannel) bool {
	if insightTallyJobs(ch.jobs).allStuck() {
		return true
	}
	switch strings.TrimSpace(ch.reb.AutopilotReason) {
	case "target_structural_cooldown", "route_dead_opportunity_below_floor", "low_success_opportunity_below_floor":
		return true
	}
	return false
}

func insightRecycleCapital(ch *insightChannel, in insightsInput, pool []insightRecycleSource, peerFee30d map[string]int64, nodeFee30d int64, now time.Time) (Insight, bool) {
	if !ch.seller || !ch.hasReb || ch.parked {
		return Insight{}, false
	}
	reb := ch.reb
	if reb.TargetAmountSat <= 0 || reb.LocalPct > reb.TargetOutboundPct || reb.FeeBudgetPpm <= 0 {
		return Insight{}, false
	}
	// Without the app there is no step 1 to offer.
	if in.LoopOutBRLNKnown && !in.LoopOutBRLNInstalled {
		return Insight{}, false
	}

	destPeer := strings.ToLower(strings.TrimSpace(ch.rank.PeerPubkey))
	var available int64
	ids := make([]string, 0, len(pool))
	for _, src := range pool {
		if src.PeerPubkey == destPeer {
			continue
		}
		available += src.ExcessSat
		ids = append(ids, strconv.FormatUint(src.ChannelID, 10))
	}
	// Size the cycle on what the channel proved it sells in a week, never on
	// more than the sources can give.
	amount := minInt64(available, ch.rank.ForwardAmt7dSat)
	if amount < insightLoopInMinSat {
		return Insight{}, false
	}

	sellPpm := int64(ch.rank.OutPpm7d)
	if reb.SalePricePpm > 0 {
		sellPpm = reb.SalePricePpm
	}
	rebalPpm := reb.RebalanceCost7dPpm
	if rebalPpm <= 0 {
		rebalPpm = reb.FeeBudgetPpm
	}
	openPpm := int64(0)
	if in.OpenFeeKnown && in.OpenFeeSat > 0 {
		openPpm = int64(math.Ceil(float64(in.OpenFeeSat) * 1e6 / float64(amount)))
	}
	// The exit may pay what the rebalance may pay for this channel, less what
	// the open costs on top.
	capPpm := reb.FeeBudgetPpm - openPpm
	if capPpm <= 0 {
		return Insight{}, false
	}
	// What the exit costs is what this node's own jobs paid. With no job yet
	// the estimate is the worst case, the cap itself.
	exitPpm := in.LoopOutBRLNRealizedPpm
	if exitPpm <= 0 {
		exitPpm = capPpm
	}
	cyclePpm := exitPpm + openPpm
	if cyclePpm >= sellPpm {
		return Insight{}, false
	}
	if !insightRebalanceStuck(ch) && cyclePpm >= rebalPpm {
		return Insight{}, false
	}

	ins := insightBase("R9", insightKindRecycleCapital, ch)
	ins.Confidence, ins.ConfidenceReason = insightConfidenceFromSales(ch.rank)
	// A plan priced on the cap instead of on measured jobs is a guess.
	if in.LoopOutBRLNRealizedPpm <= 0 && ins.Confidence == insightConfidenceHigh {
		ins.Confidence = insightConfidenceMedium
	}
	ins.ValueSatDay = int64(math.Round(float64(ch.rank.ForwardAmt7dSat) / 7 * float64(sellPpm-cyclePpm) / 1e6))
	ins.CostSat = int64(math.Round(float64(amount) * float64(cyclePpm) / 1e6))
	ins.Evidence = append(ins.Evidence,
		InsightEvidence{Key: "local_pct", Value: round1(reb.LocalPct), Unit: "pct", Compare: reb.TargetOutboundPct, Source: "rebalance"},
		InsightEvidence{Key: "sell_ppm_7d", Value: float64(sellPpm), Unit: "ppm", Source: "ranking"},
		InsightEvidence{Key: "rebal_cost_ppm_7d", Value: float64(reb.RebalanceCost7dPpm), Unit: "ppm", Compare: float64(reb.FeeBudgetPpm), Source: "rebalance"},
		InsightEvidence{Key: "cycle_cost_ppm", Value: float64(cyclePpm), Unit: "ppm", Compare: float64(rebalPpm), Source: "loopout_brln"},
		InsightEvidence{Key: "sold_7d_sat", Value: float64(ch.rank.ForwardAmt7dSat), Unit: "sat", Source: "ranking"},
		InsightEvidence{Key: "sources_excess_sat", Value: float64(available), Unit: "sat", Source: "ranking"},
		InsightEvidence{Key: "sources_count", Value: float64(len(ids)), Source: "ranking"},
	)
	if in.LoopOutBRLNRealizedPpm > 0 {
		ins.Evidence = append(ins.Evidence,
			InsightEvidence{Key: "loopout_realized_ppm", Value: float64(in.LoopOutBRLNRealizedPpm), Unit: "ppm", Source: "loopout_brln"},
			InsightEvidence{Key: "loopout_sample_sat", Value: float64(in.LoopOutBRLNRealizedSat), Unit: "sat", Source: "loopout_brln"},
		)
	}
	if in.OpenFeeKnown && in.OpenFeeSat > 0 {
		ins.Evidence = append(ins.Evidence, InsightEvidence{Key: "open_fee_sat", Value: float64(in.OpenFeeSat), Unit: "sat", Source: "mempool"})
	}
	// How much of the node already depends on this peer, over all its
	// channels. Shown, not judged: the operator decides how much more to put
	// behind one peer.
	if nodeFee30d > 0 {
		ins.Evidence = append(ins.Evidence, InsightEvidence{Key: "peer_fee_share_30d", Value: round1(float64(peerFee30d[destPeer]) * 100 / float64(nodeFee30d)), Unit: "pct", Source: "ranking"})
	}
	if insightRebalanceStuck(ch) && reb.AutopilotReason != "" {
		ins.Evidence = append(ins.Evidence, InsightEvidence{Key: "autopilot_reason", Extra: reb.AutopilotReason, Source: "rebalance"})
	}

	exit := InsightAction{Step: 1, Tool: insightToolLoopOutBRLN, Params: map[string]string{
		"amount_sat":        fmt.Sprintf("%d", amount),
		"cap_ppm":           fmt.Sprintf("%d", capPpm),
		"min_local_percent": fmt.Sprintf("%.0f", in.scale.IdleLocalPct),
		"channel_ids":       strings.Join(ids, ","),
		"sources":           strconv.Itoa(len(ids)),
	}}
	if in.LoopOutBRLNStrikeKnown && in.LoopOutBRLNStrikeConfigured {
		exit.Params["strike_return"] = "1"
	}
	ins.Actions = append(ins.Actions,
		exit,
		InsightAction{Step: 2, Tool: insightToolOpenChannel, Params: map[string]string{"peer_pubkey": ch.rank.PeerPubkey, "channel_point": ch.rank.ChannelPoint, "amount_sat": fmt.Sprintf("%d", amount)}},
	)
	if in.LoopOutBRLNStrikeKnown {
		ins.Guards = append(ins.Guards, InsightGuard{Code: "strike_connected", Passed: in.LoopOutBRLNStrikeConfigured, Advisory: true})
	}
	if !in.OpenFeeKnown {
		ins.Guards = append(ins.Guards, InsightGuard{Code: "open_fee_known", Passed: false, Advisory: true})
	}
	ins.Guards = append(ins.Guards, InsightGuard{Code: "parallel_channel_leaves_fast_path", Passed: false, Advisory: true})
	ins.Guards = append(ins.Guards, insightCommonGuards(ch, in)...)
	ins.InvalidateWhen = "local_at_target_24h"
	return ins, true
}

// insightRecycleOnePerPeer keeps, for a peer with several channels, only the
// first card of an already sorted list: the cycle ends in a new channel with
// the peer, so one plan per peer is the whole decision.
func insightRecycleOnePerPeer(sorted []Insight) []Insight {
	seen := map[string]bool{}
	out := sorted[:0]
	for _, ins := range sorted {
		key := strings.ToLower(strings.TrimSpace(ins.PeerPubkey))
		if key != "" && seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, ins)
	}
	return out
}

// insightLoopOutRealized is the cost this node's finished Loop Out BRLN jobs
// actually paid, weighted by amount: total fee over total sent.
func insightLoopOutRealized(jobs []LoopOutBRLNJob) (ppm int64, sentSat int64) {
	var fee int64
	for _, job := range jobs {
		if job.Status != loopOutBRLNStatusCompleted || job.SentSat <= 0 {
			continue
		}
		sentSat += job.SentSat
		fee += job.FeeSat
	}
	if sentSat <= 0 {
		return 0, 0
	}
	return int64(math.Round(float64(fee) * 1e6 / float64(sentSat))), sentSat
}
