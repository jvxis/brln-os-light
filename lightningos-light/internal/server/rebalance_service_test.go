package server

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"lightningos-light/internal/lndclient"
	"lightningos-light/lnrpc"
)

func ptrInt64(v int64) *int64 { return &v }
func ptrInt(v int) *int       { return &v }
func ptrBool(v bool) *bool    { return &v }
func ptrFloat64(v float64) *float64 {
	return &v
}

func TestRefillIntentPrioritySurvivesAutofeeSettling(t *testing.T) {
	now := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	candidates := []rebalanceTarget{{Channel: RebalanceChannel{ChannelID: 42}, Score: 100}}
	baseline := captureRebalanceTargetScores(candidates)
	if got := applyAutofeeSettlingPenalty(candidates, map[uint64]time.Time{42: now}, RebalanceConfig{
		AutofeeSettlingWindowSec: 3600, AutofeeSettlingMultiplier: .75,
	}, now); got != 1 || candidates[0].Score != 75 {
		t.Fatalf("expected settling score 75, got count=%d score=%d", got, candidates[0].Score)
	}
	intent := AutomationIntent{ChannelID: 42, Kind: automationIntentKindRefillTarget, Confidence: 1}
	applyRefillTargetIntents(candidates, map[uint64][]AutomationIntent{42: {intent}}, AutomationIntentConfig{
		Mode: automationIntentModeEnforce, RefillScoreMultiplier: 1.2, MinConfidence: .8,
	}, rebalanceProfileBalanced)
	if got := preserveRefillIntentPriority(candidates, baseline); got != 1 || candidates[0].Score != 100 || candidates[0].IntentScoreAfter != 100 {
		t.Fatalf("refill intent was inverted by settling: restored=%d candidate=%+v", got, candidates[0])
	}
}

func TestSortRebalanceTargetsGivesEnforcedIntentOperationalPriority(t *testing.T) {
	candidates := []rebalanceTarget{
		{Channel: RebalanceChannel{ChannelID: 1}, Score: 100},
		{Channel: RebalanceChannel{ChannelID: 2}, Score: 80, IntentApplied: true},
	}
	sortRebalanceTargets(candidates, 100, true, 30)
	if candidates[0].Channel.ChannelID != 2 {
		t.Fatalf("expected intent-bearing target first, got order=%d,%d", candidates[0].Channel.ChannelID, candidates[1].Channel.ChannelID)
	}
}

func TestApplyRefillTargetIntentsKeepsPriorityWhenRoundedScoreDoesNotChange(t *testing.T) {
	candidates := []rebalanceTarget{
		{Channel: RebalanceChannel{ChannelID: 1}, Score: 1},
		{Channel: RebalanceChannel{ChannelID: 2}, Score: 0},
		{Channel: RebalanceChannel{ChannelID: 3}, Score: -3},
	}
	intents := map[uint64][]AutomationIntent{}
	for _, candidate := range candidates {
		intents[candidate.Channel.ChannelID] = []AutomationIntent{{
			ChannelID:  candidate.Channel.ChannelID,
			Kind:       automationIntentKindRefillTarget,
			Confidence: 1,
		}}
	}

	applied := applyRefillTargetIntents(candidates, intents, AutomationIntentConfig{
		Mode:                  automationIntentModeEnforce,
		RefillScoreMultiplier: 1.2,
		MinConfidence:         .8,
	}, rebalanceProfileBalanced)

	if applied != len(candidates) {
		t.Fatalf("expected all low-score intents to be admitted, got %d", applied)
	}
	wantScores := []int64{1, 0, -3}
	for i, candidate := range candidates {
		if candidate.Score != wantScores[i] || candidate.IntentScoreAfter != wantScores[i] {
			t.Fatalf("candidate %d score changed after rounded no-op: %+v", i, candidate)
		}
		if !candidate.IntentApplied || candidate.AutomationIntent == nil {
			t.Fatalf("candidate %d lost operational intent priority: %+v", i, candidate)
		}
	}
}

func TestBroadSourceFailureQuarantineRequiresMultipleTargetsAndRecovers(t *testing.T) {
	now := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	stat := recentCooldownStat{
		Attempts: 12, Failures: 12, DistinctTargets: 4,
		LastAttemptAt: now.Add(-time.Hour), LastFailureAt: now.Add(-time.Hour),
	}
	if !shouldQuarantineBroadSourceFailures(stat, now) {
		t.Fatal("expected broadly failing source to enter routeability quarantine")
	}
	stat.DistinctTargets = 1
	if shouldQuarantineBroadSourceFailures(stat, now) {
		t.Fatal("single-target failures belong to pair learning, not global source quarantine")
	}
	stat.DistinctTargets = 4
	stat.LastFailureAt = now.Add(-sourceRouteabilityTTL - time.Minute)
	if shouldQuarantineBroadSourceFailures(stat, now) {
		t.Fatal("source must receive a recovery probe after quarantine expires")
	}
}
func ptrString(v string) *string { return &v }

func TestBuildOperatorRebalancePreviewDefaultsAndOverrides(t *testing.T) {
	feeRate := int64(1000)
	baseFee := int64(1000)
	target := lndclient.ChannelInfo{
		ChannelID:       42,
		ChannelPoint:    "txid:0",
		PeerAlias:       "probe-peer",
		CapacitySat:     1_000_000,
		LocalBalanceSat: 0,
		FeeRatePpm:      &feeRate,
		BaseFeeMsat:     &baseFee,
	}
	cfg := RebalanceConfig{
		EconRatio:       0.8,
		MaxAmountSat:    50_000,
		MinSplitEnabled: true,
		MinExecuteSat:   10_000,
	}
	setting := channelSetting{TargetOutboundPct: 10, UseDefaultEconRatio: true}

	got, err := buildOperatorRebalancePreview(target, 10, cfg, setting, nil, nil)
	if err != nil {
		t.Fatalf("default preview: %v", err)
	}
	if got.DeficitSat != 100_000 || got.DefaultAmountSat != 50_000 || got.EffectiveAmountSat != 50_000 {
		t.Fatalf("unexpected default amounts: %+v", got)
	}
	if got.DefaultFeeLimitPpm != 800 || got.EffectiveFeeLimitPpm != 800 {
		t.Fatalf("unexpected default fee: %+v", got)
	}
	if !got.UsesDefaultAmount || !got.UsesDefaultFee || got.AmountOverridesConfig {
		t.Fatalf("unexpected default flags: %+v", got)
	}

	amount := int64(75_000)
	fee := int64(1_500)
	got, err = buildOperatorRebalancePreview(target, 10, cfg, setting, &amount, &fee)
	if err != nil {
		t.Fatalf("custom preview: %v", err)
	}
	if got.EffectiveAmountSat != 75_000 || got.EffectiveFeeLimitPpm != 1_500 || got.MaxFeeSat != 113 {
		t.Fatalf("unexpected custom preview: %+v", got)
	}
	if got.UsesDefaultAmount || got.UsesDefaultFee || !got.AmountOverridesConfig || !got.FeeExceedsOutgoing {
		t.Fatalf("unexpected custom flags: %+v", got)
	}

	amount = 200_000
	got, err = buildOperatorRebalancePreview(target, 10, cfg, setting, &amount, nil)
	if err != nil {
		t.Fatalf("extended target preview: %v", err)
	}
	if got.EffectiveAmountSat != 200_000 || got.TargetOutboundPct != 20 || got.AmountClamped {
		t.Fatalf("expected explicit amount to extend the temporary target: %+v", got)
	}
}

func TestBuildOperatorRebalancePreviewAllowsExplicitAmountAboveTarget(t *testing.T) {
	feeRate := int64(500)
	target := lndclient.ChannelInfo{
		ChannelID:        44,
		CapacitySat:      1_000_000,
		LocalBalanceSat:  200_000,
		RemoteBalanceSat: 800_000,
		FeeRatePpm:       &feeRate,
	}
	cfg := RebalanceConfig{
		EconRatio:       0.8,
		MaxAmountSat:    50_000,
		MinSplitEnabled: true,
		MinExecuteSat:   5_000,
	}
	setting := channelSetting{TargetOutboundPct: 10, UseDefaultEconRatio: true}
	amount := int64(25_000)

	got, err := buildOperatorRebalancePreview(target, 10, cfg, setting, &amount, nil)
	if err != nil {
		t.Fatalf("preview above persisted target: %v", err)
	}
	if got.DeficitSat != 25_000 || got.EffectiveAmountSat != 25_000 || got.TargetOutboundPct != 22.5 {
		t.Fatalf("unexpected temporary target preview: %+v", got)
	}
	if got.DefaultAmountSat != 0 || got.DefaultFeeLimitPpm != 400 {
		t.Fatalf("unexpected defaults above persisted target: %+v", got)
	}

	_, err = buildOperatorRebalancePreview(target, 10, cfg, setting, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "target already within range") {
		t.Fatalf("expected default action to remain target-bound, got %v", err)
	}
}

func TestBuildOperatorRebalancePreviewRejectsBelowExecuteMinimum(t *testing.T) {
	feeRate := int64(500)
	target := lndclient.ChannelInfo{
		ChannelID:       43,
		CapacitySat:     1_000_000,
		LocalBalanceSat: 0,
		FeeRatePpm:      &feeRate,
	}
	cfg := RebalanceConfig{
		EconRatio:       0.8,
		MinSplitEnabled: true,
		MinExecuteSat:   10_000,
	}
	amount := int64(5_000)
	_, err := buildOperatorRebalancePreview(target, 10, cfg, channelSetting{UseDefaultEconRatio: true}, &amount, nil)
	if err == nil || !strings.Contains(err.Error(), "at least 10000") {
		t.Fatalf("expected minimum amount error, got %v", err)
	}
}

func TestRebalanceTargetEligibleForOperatorBypassesEconomicGatesOnly(t *testing.T) {
	cfg := RebalanceConfig{DeadbandPct: 3}
	target := RebalanceChannel{
		Active:            true,
		LocalPct:          7.1,
		TargetOutboundPct: 10,
		OutgoingFeePpm:    100,
		PeerFeeRatePpm:    200,
	}
	if rebalanceTargetEligibleForJob(target, cfg, 10_000, false) {
		t.Fatal("automatic target must still obey deadband and spread gates")
	}
	if !rebalanceTargetEligibleForJob(target, cfg, 10_000, true) {
		t.Fatal("operator target should bypass automatic economic gates")
	}
	target.Active = false
	if rebalanceTargetEligibleForJob(target, cfg, 10_000, true) {
		t.Fatal("operator target must still be active")
	}
	target.Active = true
	if rebalanceTargetEligibleForJob(target, cfg, 0, true) {
		t.Fatal("operator target must still have a positive deficit")
	}
}

func TestClassifyRebalanceNode(t *testing.T) {
	mk := func(n int, capSat, localSat int64, active bool) []lndclient.ChannelInfo {
		out := make([]lndclient.ChannelInfo, n)
		for i := range out {
			out[i] = lndclient.ChannelInfo{
				Active:           active,
				CapacitySat:      capSat,
				LocalBalanceSat:  localSat,
				RemoteBalanceSat: capSat - localSat,
			}
		}
		return out
	}

	// small: 10 chans × 2M = 20M cap (<50M), balanced (ratio 0.5).
	c := classifyRebalanceNode(mk(10, 2_000_000, 1_000_000, true))
	if c.NodeClass != "small" {
		t.Fatalf("expected small, got %s (cap=%d chans=%d)", c.NodeClass, c.TotalCapacitySat, c.ChannelCount)
	}
	if c.LiquidityClass != "balanced" {
		t.Fatalf("expected balanced, got %s (ratio=%f)", c.LiquidityClass, c.LocalRatio)
	}
	if c.ChannelCount != 10 || c.AvgCapacitySat != 2_000_000 || c.InboundCapacitySat != 10_000_000 {
		t.Fatalf("unexpected totals: chans=%d avg=%d inbound=%d", c.ChannelCount, c.AvgCapacitySat, c.InboundCapacitySat)
	}

	// medium: 30 chans × 5M = 150M cap (<200M).
	if c := classifyRebalanceNode(mk(30, 5_000_000, 2_500_000, true)); c.NodeClass != "medium" {
		t.Fatalf("expected medium, got %s (cap=%d chans=%d)", c.NodeClass, c.TotalCapacitySat, c.ChannelCount)
	}
	// large: 100 chans × 5M = 500M cap (≥200M, ≥60 chans, <1.5B).
	if c := classifyRebalanceNode(mk(100, 5_000_000, 2_500_000, true)); c.NodeClass != "large" {
		t.Fatalf("expected large, got %s", c.NodeClass)
	}
	// xl: 200 chans × 10M = 2B cap (≥1.5B and ≥150 chans).
	if c := classifyRebalanceNode(mk(200, 10_000_000, 5_000_000, true)); c.NodeClass != "xl" {
		t.Fatalf("expected xl, got %s", c.NodeClass)
	}

	// drained: ratio 0.1 (<0.25).
	if c := classifyRebalanceNode(mk(30, 5_000_000, 500_000, true)); c.LiquidityClass != "drained" {
		t.Fatalf("expected drained, got %s (ratio=%f)", c.LiquidityClass, c.LocalRatio)
	}
	// full: ratio 0.9 (>0.75).
	if c := classifyRebalanceNode(mk(30, 5_000_000, 4_500_000, true)); c.LiquidityClass != "full" {
		t.Fatalf("expected full, got %s (ratio=%f)", c.LiquidityClass, c.LocalRatio)
	}

	// inactive channels excluded from classification but counted in total.
	all := append(mk(5, 2_000_000, 1_000_000, true), mk(5, 2_000_000, 1_000_000, false)...)
	c = classifyRebalanceNode(all)
	if c.ChannelCount != 5 || c.TotalChannelCount != 10 || c.TotalCapacitySat != 10_000_000 {
		t.Fatalf("inactive handling: active=%d total=%d cap=%d", c.ChannelCount, c.TotalChannelCount, c.TotalCapacitySat)
	}

	// empty node → unknown / balanced, no divide-by-zero.
	if c := classifyRebalanceNode(nil); c.NodeClass != "unknown" || c.LiquidityClass != "balanced" || c.LocalRatio != 0 {
		t.Fatalf("empty node: class=%s liq=%s ratio=%f", c.NodeClass, c.LiquidityClass, c.LocalRatio)
	}
}

func TestRebalancePeerHasParallelChannels(t *testing.T) {
	target := RebalanceChannel{ChannelID: 50, RemotePubkey: "03abcdef"}
	channels := []RebalanceChannel{
		target,
		{ChannelID: 7, RemotePubkey: "03ABCDEF"},
		{ChannelID: 20, RemotePubkey: "02different"},
	}
	if !rebalancePeerHasParallelChannels(target, channels) {
		t.Fatalf("expected sibling channel with the same peer pubkey to require an exact-channel delegated path")
	}

	if rebalancePeerHasParallelChannels(target, []RebalanceChannel{target, {ChannelID: 20, RemotePubkey: "02different"}}) {
		t.Fatalf("did not expect unrelated peer channel to count as parallel")
	}
}

func TestFilterRebalanceRoutesForExactTargetChannel(t *testing.T) {
	correct := &lnrpc.Route{Hops: []*lnrpc.Hop{
		{ChanId: 100, PubKey: "source-peer"},
		{ChanId: 50, PubKey: "target-peer"},
	}}
	sibling := &lnrpc.Route{Hops: []*lnrpc.Hop{
		{ChanId: 100, PubKey: "source-peer"},
		{ChanId: 7, PubKey: "target-peer"},
	}}
	targetOnlyEarlier := &lnrpc.Route{Hops: []*lnrpc.Hop{
		{ChanId: 50, PubKey: "middle-peer"},
		{ChanId: 7, PubKey: "target-peer"},
	}}

	filtered := filterRebalanceRoutesForTarget([]*lnrpc.Route{nil, sibling, correct, targetOnlyEarlier}, 50)
	if len(filtered) != 1 || filtered[0] != correct {
		t.Fatalf("expected only the route whose final ChanId is the requested target, got %#v", filtered)
	}
	if rebalanceRouteTargetsChannel(sibling, 50) {
		t.Fatalf("expected sibling BFX channel route to be rejected")
	}
}

func TestEquivalentParallelIncomingPolicies(t *testing.T) {
	base := lndclient.ChannelPolicies{
		ChannelID:    7,
		LocalPubkey:  "02LOCAL",
		RemotePubkey: "03PEER",
		Local: lndclient.ChannelPolicySnapshot{
			InboundFeeRatePpm: -100,
			InboundBaseMsat:   -10,
		},
		Remote: lndclient.ChannelPolicySnapshot{
			FeeRatePpm:    31,
			BaseFeeMsat:   1000,
			TimeLockDelta: 40,
		},
	}
	target := base
	target.ChannelID = 50
	target.LocalPubkey = "02local"
	target.RemotePubkey = "03peer"
	if !equivalentParallelIncomingPolicies(base, target) {
		t.Fatal("same peer and incoming policy should be safe to retarget")
	}

	target.Remote.FeeRatePpm++
	if equivalentParallelIncomingPolicies(base, target) {
		t.Fatal("different remote fee must not be retargeted")
	}
	target = base
	target.ChannelID = 50
	target.Local.InboundFeeRatePpm--
	if equivalentParallelIncomingPolicies(base, target) {
		t.Fatal("different local inbound fee must not be retargeted")
	}
	target = base
	target.ChannelID = 50
	target.RemotePubkey = "03other"
	if equivalentParallelIncomingPolicies(base, target) {
		t.Fatal("different peer must not be retargeted")
	}
}

func TestRebalanceRoutesTargetMismatchErrorListsRejectedChannels(t *testing.T) {
	routes := []*lnrpc.Route{
		{Hops: []*lnrpc.Hop{{ChanId: 100}, {ChanId: 20}}},
		{Hops: []*lnrpc.Hop{{ChanId: 101}, {ChanId: 7}}},
		{Hops: []*lnrpc.Hop{{ChanId: 102}, {ChanId: 20}}},
		nil,
	}
	want := "route target channel mismatch: candidate routes ended in channels [7 20], want 50"
	if got := rebalanceRoutesTargetMismatchError(routes, 50).Error(); got != want {
		t.Fatalf("unexpected mismatch detail: got %q, want %q", got, want)
	}
}

func TestRebalanceRoutesTargetMismatchErrorExplainsMissingCandidate(t *testing.T) {
	want := "route target channel mismatch: no candidate route ended in requested channel 50"
	if got := rebalanceRoutesTargetMismatchError([]*lnrpc.Route{nil, {}}, 50).Error(); got != want {
		t.Fatalf("unexpected empty-candidate detail: got %q, want %q", got, want)
	}
}

func TestApplyRebalanceProfile(t *testing.T) {
	base := defaultRebalanceConfig()
	medBalanced := RebalanceNodeCalibration{NodeClass: "medium", LiquidityClass: "balanced"}
	smallDrained := RebalanceNodeCalibration{NodeClass: "small", LiquidityClass: "drained"}
	largeFull := RebalanceNodeCalibration{NodeClass: "large", LiquidityClass: "full"}

	// balanced @ medium/balanced == current defaults (fresh node reads as balanced).
	b := applyRebalanceProfile(base, rebalanceProfileBalanced, medBalanced)
	if b.ROIMin != 1.0 || b.EconRatio != 0.7 || b.SovereignGainV3ColdStartPct != 0.85 || b.SovereignMinExpectedProfitSat != 10 {
		t.Fatalf("balanced@medium posture mismatch: roi=%v econ=%v cold=%v profit=%d", b.ROIMin, b.EconRatio, b.SovereignGainV3ColdStartPct, b.SovereignMinExpectedProfitSat)
	}
	if b.SovereignMaxJobsPerCycle != 4 || b.MaxConcurrent != 4 || b.DailyBudgetPct != 50 || b.SovereignExplorationSlotPct != 15 {
		t.Fatalf("balanced@medium modulated mismatch: jobs=%d conc=%d budget=%v expl=%d", b.SovereignMaxJobsPerCycle, b.MaxConcurrent, b.DailyBudgetPct, b.SovereignExplorationSlotPct)
	}
	if b.MinAmountSat != 50000 || b.MinExecuteSat != 10000 || b.MinProbeSat != 5000 || b.MppMinShardSat != 10000 {
		t.Fatalf("balanced@medium floors mismatch: amt=%d exec=%d probe=%d shard=%d", b.MinAmountSat, b.MinExecuteSat, b.MinProbeSat, b.MppMinShardSat)
	}

	// small node → probe/execute/shard floors collapse to 1000; jobs halve.
	s := applyRebalanceProfile(base, rebalanceProfileAggressive, smallDrained)
	if s.MinProbeSat != 1000 || s.MinExecuteSat != 1000 || s.MppMinShardSat != 1000 {
		t.Fatalf("small floors should be 1000: probe=%d exec=%d shard=%d", s.MinProbeSat, s.MinExecuteSat, s.MppMinShardSat)
	}
	if s.SovereignMaxJobsPerCycle != 3 { // round(6 * 0.5)
		t.Fatalf("aggressive@small jobs expected 3, got %d", s.SovereignMaxJobsPerCycle)
	}
	if s.DailyBudgetPct != 90 { // 75 * 1.2 (drained)
		t.Fatalf("aggressive@drained budget expected 90, got %v", s.DailyBudgetPct)
	}
	if s.SovereignExplorationSlotPct != 39 { // round(30 * 1.3)
		t.Fatalf("aggressive@small exploration expected 39, got %d", s.SovereignExplorationSlotPct)
	}

	// large/full conservative.
	l := applyRebalanceProfile(base, rebalanceProfileConservative, largeFull)
	if l.DailyBudgetPct != 24 { // 30 * 0.8 (full)
		t.Fatalf("conservative@full budget expected 24, got %v", l.DailyBudgetPct)
	}
	if l.MinExecuteSat != 25000 {
		t.Fatalf("large execute floor expected 25000, got %d", l.MinExecuteSat)
	}

	// custom/unknown → cfg untouched (frozen).
	u := applyRebalanceProfile(base, rebalanceProfileCustom, medBalanced)
	if u.ROIMin != base.ROIMin || u.SovereignMaxJobsPerCycle != base.SovereignMaxJobsPerCycle || u.DailyBudgetPct != base.DailyBudgetPct {
		t.Fatalf("custom must leave cfg unchanged")
	}

	// detect round-trips, and a manual tweak reads as custom.
	for _, name := range []string{rebalanceProfileConservative, rebalanceProfileBalanced, rebalanceProfileAggressive} {
		applied := applyRebalanceProfile(base, name, medBalanced)
		if got := detectRebalanceProfile(applied, medBalanced); got != name {
			t.Fatalf("detect round-trip %s -> %s", name, got)
		}
	}
	tweaked := applyRebalanceProfile(base, rebalanceProfileBalanced, medBalanced)
	tweaked.ROIMin = 1.05
	if got := detectRebalanceProfile(tweaked, medBalanced); got != rebalanceProfileCustom {
		t.Fatalf("tweaked config should be custom, got %s", got)
	}
}

func TestReconcileRebalanceProfileState(t *testing.T) {
	calib := RebalanceNodeCalibration{NodeClass: "medium", LiquidityClass: "balanced"}
	base := defaultRebalanceConfig()

	// Autopilot OFF forces custom regardless of the stored profile name.
	off := base
	off.AutoEnabled = false
	off.Profile = rebalanceProfileBalanced
	if got := reconcileRebalanceProfileState(off, calib); got.Profile != rebalanceProfileCustom {
		t.Fatalf("autopilot off should force custom, got %s", got.Profile)
	}

	// A named profile with matching managed knobs (autopilot on) is left intact.
	on := applyRebalanceProfile(base, rebalanceProfileBalanced, calib)
	on.AutoEnabled = true
	on.Profile = rebalanceProfileBalanced
	if got := reconcileRebalanceProfileState(on, calib); got.Profile != rebalanceProfileBalanced {
		t.Fatalf("matching balanced should stay, got %s", got.Profile)
	}

	// Editing a managed knob while on a named profile drops to custom.
	edited := on
	edited.ROIMin = 1.07
	if got := reconcileRebalanceProfileState(edited, calib); got.Profile != rebalanceProfileCustom {
		t.Fatalf("edited managed knob should become custom, got %s", got.Profile)
	}
}

func TestDefaultRebalanceConfigStarterProfile(t *testing.T) {
	// Phase-0 defaults revision (2026-06): new nodes now start on the evolved
	// sovereign autopilot with the balanced posture discovered in production
	// (gain_v3, exploration on, cold-start 0.85, roi_min/econ/budget tuned).
	// AutoEnabled stays false — the operator still has to turn it on.
	cfg := defaultRebalanceConfig()
	if cfg.AutoEnabled {
		t.Fatalf("expected auto mode disabled by default")
	}
	if cfg.Profile != rebalanceProfileBalanced {
		t.Fatalf("expected profile default=balanced, got %s", cfg.Profile)
	}
	if cfg.SchedulerMode != rebalanceSchedulerModeSovereignLive {
		t.Fatalf("expected scheduler_mode default=%s, got %s", rebalanceSchedulerModeSovereignLive, cfg.SchedulerMode)
	}
	if cfg.SovereignCandidateScope != rebalanceSovereignScopeAutoAndManualRestart {
		t.Fatalf("expected sovereign_candidate_scope default=%s, got %s", rebalanceSovereignScopeAutoAndManualRestart, cfg.SovereignCandidateScope)
	}
	if cfg.SovereignMaxJobsPerCycle != 4 {
		t.Fatalf("expected sovereign_max_jobs_per_cycle default=4, got %d", cfg.SovereignMaxJobsPerCycle)
	}
	if cfg.SovereignMinExpectedProfitSat != 10 {
		t.Fatalf("expected sovereign_min_expected_profit_sat default=10, got %d", cfg.SovereignMinExpectedProfitSat)
	}
	if cfg.SovereignLowSuccessMinRate != 0.01 {
		t.Fatalf("expected sovereign_low_success_min_rate default=0.01, got %f", cfg.SovereignLowSuccessMinRate)
	}
	if cfg.SovereignLowSuccessMinProfitCostRatio != 1.1 {
		t.Fatalf("expected sovereign_low_success_min_profit_cost_ratio default=1.1, got %f", cfg.SovereignLowSuccessMinProfitCostRatio)
	}
	if cfg.SovereignBudgetEfficiencyMinRatio != 0.2 {
		t.Fatalf("expected sovereign_budget_efficiency_min_ratio default=0.2, got %f", cfg.SovereignBudgetEfficiencyMinRatio)
	}
	if cfg.SovereignRouteDeadSourceShare != 0.1 {
		t.Fatalf("expected sovereign_route_dead_source_share default=0.1, got %f", cfg.SovereignRouteDeadSourceShare)
	}
	if cfg.SovereignRiskScoreFloor != 0.03 {
		t.Fatalf("expected sovereign_risk_score_floor default=0.03, got %f", cfg.SovereignRiskScoreFloor)
	}
	if cfg.SovereignGainV3ColdStartPct != 0.85 {
		t.Fatalf("expected sovereign_gain_v3_cold_start_pct default=0.85, got %f", cfg.SovereignGainV3ColdStartPct)
	}
	if cfg.FastPathMaxTimeoutSec != 90 {
		t.Fatalf("expected fast_path_max_timeout_sec default=90, got %d", cfg.FastPathMaxTimeoutSec)
	}
	if cfg.SovereignTopBucketPct != 30 {
		t.Fatalf("expected sovereign_top_bucket_pct default=30, got %d", cfg.SovereignTopBucketPct)
	}
	if cfg.SovereignAttributionWindowHours != 72 {
		t.Fatalf("expected sovereign_attribution_window_hours default=72, got %d", cfg.SovereignAttributionWindowHours)
	}
	if cfg.SovereignSlowSellerWindowHours != 168 {
		t.Fatalf("expected sovereign_slow_seller_window_hours default=168, got %d", cfg.SovereignSlowSellerWindowHours)
	}
	if cfg.SovereignTargetSourceQuarantineHours != 6 {
		t.Fatalf("expected sovereign_target_source_quarantine_hours default=6, got %d", cfg.SovereignTargetSourceQuarantineHours)
	}
	if cfg.SovereignStructuralCooldownRepeatHours != 6 {
		t.Fatalf("expected sovereign_structural_cooldown_repeat_hours default=6, got %d", cfg.SovereignStructuralCooldownRepeatHours)
	}
	if cfg.SovereignExplorationSlotPct != 15 {
		t.Fatalf("expected sovereign_exploration_slot_pct default=15, got %d", cfg.SovereignExplorationSlotPct)
	}
	if !cfg.SovereignSourceOpportunityCostEnabled {
		t.Fatalf("expected sovereign_source_opportunity_cost_enabled default=true")
	}
	if !cfg.SovereignSlowSellerEnabled {
		t.Fatalf("expected sovereign_slow_seller_enabled default=true")
	}
	if cfg.ScanIntervalSec != 900 {
		t.Fatalf("expected scan_interval_sec default=900, got %d", cfg.ScanIntervalSec)
	}
	if cfg.DeadbandPct != 3 {
		t.Fatalf("expected deadband default=3, got %f", cfg.DeadbandPct)
	}
	if cfg.SourceMinLocalPct != 15 {
		t.Fatalf("expected source_min_local_pct default=15, got %f", cfg.SourceMinLocalPct)
	}
	if cfg.DailyBudgetPct != 50 {
		t.Fatalf("expected daily_budget_pct default=50, got %f", cfg.DailyBudgetPct)
	}
	if cfg.BudgetMode != rebalanceBudgetModeHybridRevenue {
		t.Fatalf("expected budget_mode default=%s, got %s", rebalanceBudgetModeHybridRevenue, cfg.BudgetMode)
	}
	if cfg.BudgetUnlimited {
		t.Fatalf("expected budget_unlimited default=false")
	}
	if !cfg.BudgetAutoOnly {
		t.Fatalf("expected budget_auto_only default=true")
	}
	if cfg.MaxConcurrent != 4 {
		t.Fatalf("expected max_concurrent default=4, got %d", cfg.MaxConcurrent)
	}
	if cfg.MinAmountSat != 50000 {
		t.Fatalf("expected min_amount_sat default=50000, got %d", cfg.MinAmountSat)
	}
	if !cfg.MinSplitEnabled {
		t.Fatalf("expected split mode enabled by default")
	}
	if cfg.MinProbeSat != 5000 {
		t.Fatalf("expected default min_probe_sat=5000, got %d", cfg.MinProbeSat)
	}
	if cfg.MinExecuteSat != 10000 {
		t.Fatalf("expected default min_execute_sat=10000, got %d", cfg.MinExecuteSat)
	}
	if effectiveMinExecuteSat(cfg) != cfg.MinExecuteSat {
		t.Fatalf("expected effective execute min to use split execute min")
	}
	if effectiveMinProbeSat(cfg) != cfg.MinProbeSat {
		t.Fatalf("expected effective probe min to use split probe min")
	}
	if !cfg.MppEnabled {
		t.Fatalf("expected MSPR enabled by default")
	}
	if !cfg.MppAutoOnly {
		t.Fatalf("expected MSPR auto-only by default")
	}
	if cfg.MppMaxShards != 6 {
		t.Fatalf("expected mpp_max_shards default=6, got %d", cfg.MppMaxShards)
	}
	if cfg.MppParallelism != 3 {
		t.Fatalf("expected mpp_parallelism default=3, got %d", cfg.MppParallelism)
	}
	if cfg.MppMinShardSat != 10000 {
		t.Fatalf("expected mpp_min_shard_sat default=10000, got %d", cfg.MppMinShardSat)
	}
	if cfg.MppRoundTimeoutSec != 35 {
		t.Fatalf("expected mpp_round_timeout_sec default=35, got %d", cfg.MppRoundTimeoutSec)
	}
	if cfg.FeeLadderSteps != 1 {
		t.Fatalf("expected fee_ladder_steps default=1, got %d", cfg.FeeLadderSteps)
	}
	if cfg.AmountProbeSteps != 8 {
		t.Fatalf("expected amount_probe_steps default=8, got %d", cfg.AmountProbeSteps)
	}
	if cfg.AttemptTimeoutSec != 60 {
		t.Fatalf("expected attempt_timeout_sec default=60, got %d", cfg.AttemptTimeoutSec)
	}
	if cfg.UnlockDays != 7 {
		t.Fatalf("expected unlock_days default=7, got %d", cfg.UnlockDays)
	}
	if cfg.RebalanceCostFloorPpm != 150 {
		t.Fatalf("expected rebalance_cost_floor_ppm default=150, got %d", cfg.RebalanceCostFloorPpm)
	}
	if cfg.SourceMinPaybackProgress != 0.95 {
		t.Fatalf("expected source_min_payback_progress default=0.95, got %f", cfg.SourceMinPaybackProgress)
	}
	if cfg.GainModelVersion != 3 {
		t.Fatalf("expected gain_model_version default=3, got %d", cfg.GainModelVersion)
	}
	if cfg.VelocityWeight != 0.7 {
		t.Fatalf("expected velocity_weight default=0.7, got %f", cfg.VelocityWeight)
	}
	if !cfg.FreshPaidLiquidityLockEnabled {
		t.Fatalf("expected fresh_paid_liquidity_lock_enabled default=true")
	}
	if cfg.FreshPaidLiquidityLockHours != 6 {
		t.Fatalf("expected fresh_paid_liquidity_lock_hours default=6, got %d", cfg.FreshPaidLiquidityLockHours)
	}
	if !cfg.DelegatedFastPathStrictPayback {
		t.Fatalf("expected delegated_fast_path_strict_payback default=true")
	}
}

func TestNormalizeRebalanceConfigClampsRebalanceCostFloor(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.RebalanceCostFloorPpm = -100
	got := normalizeRebalanceConfig(cfg)
	if got.RebalanceCostFloorPpm != 0 {
		t.Fatalf("expected RebalanceCostFloorPpm clamped to 0, got %d", got.RebalanceCostFloorPpm)
	}
}

func TestNormalizeRebalanceConfigClampsGainV3ColdStartPct(t *testing.T) {
	def := defaultRebalanceConfig()
	cases := []struct {
		name string
		in   float64
		out  float64
	}{
		{"below_range_falls_back_to_default", 0.10, def.SovereignGainV3ColdStartPct},
		{"above_range_falls_back_to_default", 0.99, def.SovereignGainV3ColdStartPct},
		{"zero_falls_back_to_default", 0.0, def.SovereignGainV3ColdStartPct},
		{"min_kept", 0.50, 0.50},
		{"mid_kept", 0.80, 0.80},
		{"max_kept", 0.95, 0.95},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := defaultRebalanceConfig()
			cfg.SovereignGainV3ColdStartPct = tc.in
			got := normalizeRebalanceConfig(cfg)
			if got.SovereignGainV3ColdStartPct != tc.out {
				t.Fatalf("normalize cold-start %f → expected %f, got %f", tc.in, tc.out, got.SovereignGainV3ColdStartPct)
			}
		})
	}
}

func TestFastPathMaxTimeoutSecForConfig(t *testing.T) {
	def := defaultRebalanceConfig()
	cases := []struct {
		name string
		in   int
		out  int
	}{
		{"below_range_falls_back_to_default", 10, def.FastPathMaxTimeoutSec},
		{"above_range_falls_back_to_default", 600, def.FastPathMaxTimeoutSec},
		{"zero_falls_back_to_default", 0, def.FastPathMaxTimeoutSec},
		{"negative_falls_back_to_default", -5, def.FastPathMaxTimeoutSec},
		{"min_kept", 30, 30},
		{"mid_kept", 120, 120},
		{"max_kept", 300, 300},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := defaultRebalanceConfig()
			cfg.FastPathMaxTimeoutSec = tc.in
			got := fastPathMaxTimeoutSecForConfig(cfg)
			if got != tc.out {
				t.Fatalf("input=%d expected=%d got=%d", tc.in, tc.out, got)
			}
		})
	}
}

func TestEstimateTargetGainV3RespectsColdStartPct(t *testing.T) {
	const amount = int64(1_000_000)
	const outFee = int64(500)
	const peerFee = int64(100)
	// theoretical = 1M * 500/1e6 * (1 - 100/500) = 400 sats

	cases := []struct {
		name     string
		coldPct  float64
		expected int64
	}{
		{"min_50pct", 0.50, 200},
		{"default_75pct", 0.75, 300},
		{"high_90pct", 0.90, 360},
		{"max_95pct", 0.95, 380},
		{"out_of_range_falls_back_to_default", 1.5, 300},
		{"zero_falls_back_to_default", 0.0, 300},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gain := estimateTargetGainV3(amount, outFee, peerFee, 0, amount, amount*2, 0, tc.coldPct)
			if gain != tc.expected {
				t.Fatalf("cold-start %f → expected %d sats, got %d", tc.coldPct, tc.expected, gain)
			}
		})
	}
}

func TestCategorizeFastPathFailReason(t *testing.T) {
	cases := []struct {
		raw      string
		expected string
	}{
		{"", "unknown"},
		{"fast-path broad: rpc error: code = DeadlineExceeded desc = context deadline exceeded", "timeout"},
		{"fast-path broad: rpc error: code = Unknown desc = unable to find a path to destination", "no_route"},
		{"fast-path preferred: no_route", "no_route"},
		{"fast-path broad: insufficient_balance", "insufficient_balance"},
		{"fast-path broad: fee_insufficient", "fee_cap"},
		{"fast-path broad: htlc_max_fee_exceeded", "fee_cap"},
		{"fast-path broad: incorrect_payment_details", "invoice_issue"},
		{"fast-path broad: invoice expired", "invoice_issue"},
		{"fast-path broad: lnd unavailable", "rpc_error"},
		{"some random thing that should not match", "other"},
	}
	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			got := categorizeFastPathFailReason(tc.raw)
			if got != tc.expected {
				t.Fatalf("raw=%q expected category=%s got=%s", tc.raw, tc.expected, got)
			}
		})
	}
}

func TestSovereignSuccessScoreMultiplierContinuousCurve(t *testing.T) {
	cfg := defaultRebalanceConfig()

	// No failures → multiplier mostly drives toward the prior (0.9 cold-start).
	noFails := sovereignSuccessScoreMultiplier(rebalanceTargetPairStats{}, cfg)
	if noFails < 0.85 || noFails > 1.0 {
		t.Fatalf("no-failures expected around 0.9 prior, got %f", noFails)
	}

	// Curve is monotonically non-increasing in RecentStructuralFailures.
	last := noFails
	for _, n := range []int{1, 3, 5, 10, 15, 20, 25, 50, 100} {
		got := sovereignSuccessScoreMultiplier(rebalanceTargetPairStats{RecentStructuralFailures: n}, cfg)
		if got > last+1e-9 {
			t.Fatalf("expected monotonic decay; n=%d got=%f last=%f", n, got, last)
		}
		last = got
	}

	// Floor is enforced — never below SovereignRiskScoreFloor.
	floor := sovereignRiskScoreFloorForConfig(cfg)
	worst := sovereignSuccessScoreMultiplier(rebalanceTargetPairStats{RecentStructuralFailures: 1_000_000}, cfg)
	if worst < floor-1e-9 {
		t.Fatalf("expected multiplier >= floor=%f, got %f", floor, worst)
	}

	// The old cliff dropped to 0.05 at >=25 failures; the new curve must stay
	// above that for moderate counts so penalized channels can keep competing.
	at25 := sovereignSuccessScoreMultiplier(rebalanceTargetPairStats{RecentStructuralFailures: 25}, cfg)
	if at25 <= 0.05 {
		t.Fatalf("expected smoothed curve at 25 failures to stay well above old 0.05 cliff, got %f", at25)
	}
}

func TestNormalizeRebalanceConfigClampsSourceMinPaybackProgress(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.SourceMinPaybackProgress = -0.5
	got := normalizeRebalanceConfig(cfg)
	if got.SourceMinPaybackProgress != 0 {
		t.Fatalf("expected SourceMinPaybackProgress clamped to 0, got %f", got.SourceMinPaybackProgress)
	}
}

func TestNormalizeRebalanceConfigClampsSovereignWindows(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.SovereignAttributionWindowHours = 12
	cfg.SovereignSlowSellerWindowHours = 6
	cfg.SovereignTargetSourceQuarantineHours = 900

	got := normalizeRebalanceConfig(cfg)
	if got.SovereignAttributionWindowHours != 24 {
		t.Fatalf("expected attribution window clamped to 24h, got %d", got.SovereignAttributionWindowHours)
	}
	if got.SovereignSlowSellerWindowHours != 24 {
		t.Fatalf("expected slow seller window raised to attribution window, got %d", got.SovereignSlowSellerWindowHours)
	}
	if got.SovereignTargetSourceQuarantineHours != sovereignWindowMaxHours {
		t.Fatalf("expected source quarantine clamped to %d, got %d", sovereignWindowMaxHours, got.SovereignTargetSourceQuarantineHours)
	}
}

func TestNormalizeRebalanceConfigClampsStructuralCooldownRepeat(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.SovereignStructuralCooldownRepeatHours = 0
	got := normalizeRebalanceConfig(cfg)
	if got.SovereignStructuralCooldownRepeatHours != 6 {
		t.Fatalf("expected zero to fall back to default 6, got %d", got.SovereignStructuralCooldownRepeatHours)
	}
	cfg.SovereignStructuralCooldownRepeatHours = 999
	got = normalizeRebalanceConfig(cfg)
	if got.SovereignStructuralCooldownRepeatHours != sovereignTargetStructuralCooldownRepeatMaxHours {
		t.Fatalf("expected structural cooldown repeat clamped to %d, got %d", sovereignTargetStructuralCooldownRepeatMaxHours, got.SovereignStructuralCooldownRepeatHours)
	}
}

func TestNormalizeRebalanceConfigClampsExplorationSlotPct(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.SovereignExplorationSlotPct = -5
	got := normalizeRebalanceConfig(cfg)
	if got.SovereignExplorationSlotPct != 0 {
		t.Fatalf("expected negative to clamp to 0, got %d", got.SovereignExplorationSlotPct)
	}
	cfg.SovereignExplorationSlotPct = 100
	got = normalizeRebalanceConfig(cfg)
	if got.SovereignExplorationSlotPct != sovereignExplorationSlotPctMax {
		t.Fatalf("expected clamp to %d, got %d", sovereignExplorationSlotPctMax, got.SovereignExplorationSlotPct)
	}
}

func TestInjectSovereignExplorationSlotsDisabled(t *testing.T) {
	candidates := []rebalanceTarget{
		{Score: 100}, {Score: 90}, {Score: 80}, {Score: 70}, {Score: 60},
	}
	out := injectSovereignExplorationSlots(candidates, 4, 0, nil, nil)
	if len(out) != len(candidates) {
		t.Fatalf("length mismatch: %d vs %d", len(out), len(candidates))
	}
	for i := range out {
		if out[i].Score != candidates[i].Score {
			t.Fatalf("order changed at %d: %d vs %d", i, out[i].Score, candidates[i].Score)
		}
	}
}

func TestInjectSovereignExplorationSlotsMovesLowScore(t *testing.T) {
	// Use 15 candidates to exercise the random-tail exploration behavior.
	candidates := make([]rebalanceTarget, 15)
	for i := range candidates {
		candidates[i].Score = int64(150 - i*10) // 150,140,...,10
		candidates[i].Channel.ChannelID = uint64(i + 1)
	}
	// maxJobs=5, pct=20 → 1 exploration slot. keepTop=4.
	// Positions 0..3 = top-4 (score 150..120). Position 4 = exploration from
	// pool [score 110..10]. Positions 5+ = fallback in score order.
	out := injectSovereignExplorationSlots(candidates, 5, 20, nil, nil)
	if len(out) != len(candidates) {
		t.Fatalf("length mismatch: %d vs %d", len(out), len(candidates))
	}
	for i := 0; i < 4; i++ {
		if out[i].Score != candidates[i].Score {
			t.Fatalf("top-4 changed at %d: %d vs %d", i, out[i].Score, candidates[i].Score)
		}
		if out[i].ExplorationSlot {
			t.Fatalf("top entry %d should not be marked exploration", i)
		}
	}
	if !out[4].ExplorationSlot {
		t.Fatalf("position 4 should be exploration slot, got score=%d explore=%v", out[4].Score, out[4].ExplorationSlot)
	}
	if out[4].Score >= 120 {
		t.Fatalf("exploration slot should come from lower-score pool (<120), got %d", out[4].Score)
	}
	// Tail must keep original score order.
	for i := 5; i < len(out)-1; i++ {
		if out[i].Score < out[i+1].Score {
			t.Fatalf("tail not in descending score order at %d: %d -> %d", i, out[i].Score, out[i+1].Score)
		}
	}
}

func TestInjectSovereignExplorationSlotsPreservesProbes(t *testing.T) {
	candidates := []rebalanceTarget{
		{Score: -1, CooldownProbe: true, Channel: RebalanceChannel{ChannelID: 99}},
		{Score: 140}, {Score: 130}, {Score: 120}, {Score: 110},
		{Score: 100}, {Score: 90}, {Score: 80}, {Score: 70},
		{Score: 60}, {Score: 50}, {Score: 40}, {Score: 30}, {Score: 20}, {Score: 10},
	}
	out := injectSovereignExplorationSlots(candidates, 5, 20, nil, nil)
	if !out[0].CooldownProbe || out[0].ExplorationSlot {
		t.Fatalf("probe must stay first and unmarked, got probe=%v explore=%v", out[0].CooldownProbe, out[0].ExplorationSlot)
	}
}

// A scarce pool must still respect the configured slot percentage.
func TestInjectSovereignExplorationSlotsCapsScarcePool(t *testing.T) {
	candidates := make([]rebalanceTarget, 6)
	for i := range candidates {
		candidates[i].Score = int64(100 - i*10)
		candidates[i].Channel.ChannelID = uint64(i + 1)
	}
	// maxJobs=8, len=6, pct=15 => one exploration slot even though every
	// candidate would fit in the cycle.
	out := injectSovereignExplorationSlots(candidates, 8, 15, nil, nil)
	if len(out) != len(candidates) {
		t.Fatalf("length mismatch: %d vs %d", len(out), len(candidates))
	}
	marked := 0
	for _, c := range out {
		if c.ExplorationSlot {
			marked++
		}
	}
	if marked != 1 {
		t.Fatalf("expected exactly 1 exploration mark in scarce pool, got %d", marked)
	}
	if out[0].ExplorationSlot {
		t.Fatalf("highest-ranked candidate must remain an exploitation candidate")
	}
}

// Production-shape regression: 16 candidates, maxJobs=8, pct=30 must reserve
// exactly two exploration positions, not promote the full candidate pool.
func TestInjectSovereignExplorationSlotsCapsFormerScarcityBoundary(t *testing.T) {
	candidates := make([]rebalanceTarget, 16)
	for i := range candidates {
		candidates[i].Score = int64(1000 - i*10)
		candidates[i].Channel.ChannelID = uint64(i + 1)
	}
	out := injectSovereignExplorationSlots(candidates, 8, 30, nil, nil)
	if len(out) != len(candidates) {
		t.Fatalf("length mismatch: %d vs %d", len(out), len(candidates))
	}
	marked := 0
	for _, c := range out {
		if c.ExplorationSlot {
			marked++
		}
	}
	if marked != 2 {
		t.Fatalf("expected configured 2 exploration slots at former scarcity boundary, got %d", marked)
	}
	for i := 0; i < 6; i++ {
		if out[i].ExplorationSlot {
			t.Fatalf("top exploitation candidate at %d was marked as exploration", i)
		}
	}
}

// Cooldown probes are a distinct mechanism and never receive the exploration
// mark or consume the one normal candidate preserved by the exploration cap.
func TestInjectSovereignExplorationSlotsScarcePoolKeepsProbeAndNormalCandidate(t *testing.T) {
	candidates := []rebalanceTarget{
		{Score: -1, CooldownProbe: true, Channel: RebalanceChannel{ChannelID: 99}},
		{Score: 100, Channel: RebalanceChannel{ChannelID: 1}},
		{Score: 80, Channel: RebalanceChannel{ChannelID: 2}},
	}
	// The probe stays first and unmarked; one non-probe stays normal and the
	// other receives the single configured exploration slot.
	out := injectSovereignExplorationSlots(candidates, 5, 20, nil, nil)
	if len(out) != 3 {
		t.Fatalf("length mismatch: %d vs 3", len(out))
	}
	if !out[0].CooldownProbe || out[0].ExplorationSlot {
		t.Fatalf("probe must stay first and unmarked, got probe=%v explore=%v", out[0].CooldownProbe, out[0].ExplorationSlot)
	}
	if out[1].ExplorationSlot || !out[2].ExplorationSlot {
		t.Fatalf("expected one normal and one exploration candidate, got %+v", out)
	}
}

// Larger pools use the same configured cap and deterministic top positions.
func TestInjectSovereignExplorationSlotsUsesConfiguredSlotsInLargePool(t *testing.T) {
	candidates := make([]rebalanceTarget, 12)
	for i := range candidates {
		candidates[i].Score = int64(150 - i*10)
		candidates[i].Channel.ChannelID = uint64(i + 1)
	}
	// maxJobs=4, 2*maxJobs=8, nonProbeCount=12 > 8 → scarcity must not fire.
	// pct=25 → slots=1, keepTop=3. Exactly one entry in the tail gets marked.
	out := injectSovereignExplorationSlots(candidates, 4, 25, nil, nil)
	marked := 0
	for _, c := range out {
		if c.ExplorationSlot {
			marked++
		}
	}
	if marked != 1 {
		t.Fatalf("expected exactly 1 exploration mark above 2*maxJobs, got %d", marked)
	}
	for i := 0; i < 3; i++ {
		if out[i].ExplorationSlot {
			t.Fatalf("top-3 must stay unmarked at %d", i)
		}
	}
}

// R5 — burnoutFn must prevent burned-out channels from receiving the
// ExplorationSlot mark, even in a scarce pool. The channel stays in
// the candidate list (so it can compete on score) but loses the gate bypass.
func TestInjectSovereignExplorationSlotsBurnoutFiltersScarcePool(t *testing.T) {
	candidates := []rebalanceTarget{
		{Score: 100, Channel: RebalanceChannel{ChannelID: 1}}, // healthy
		{Score: 90, Channel: RebalanceChannel{ChannelID: 2}},  // burned
		{Score: 80, Channel: RebalanceChannel{ChannelID: 3}},  // healthy
		{Score: 70, Channel: RebalanceChannel{ChannelID: 4}},  // burned
	}
	burned := map[uint64]bool{2: true, 4: true}
	burnoutFn := func(channelID uint64) bool { return burned[channelID] }
	// The only tail candidate is burned, so the draw produces no exploration
	// mark instead of expanding beyond the configured slot budget.
	out := injectSovereignExplorationSlots(candidates, 5, 20, burnoutFn, nil)
	if len(out) != 4 {
		t.Fatalf("expected 4 candidates returned, got %d", len(out))
	}
	for _, c := range out {
		if c.ExplorationSlot {
			t.Fatalf("burnout-filtered scarce pool must not add a replacement mark, channel=%d", c.Channel.ChannelID)
		}
	}
}

// Structural cooldown must prevent a dead target from receiving the bypass.
func TestInjectSovereignExplorationSlotsStructuralFiltersScarcePool(t *testing.T) {
	candidates := []rebalanceTarget{
		{Score: 100, Channel: RebalanceChannel{ChannelID: 1}}, // healthy
		{Score: 90, Channel: RebalanceChannel{ChannelID: 2}},  // structurally dead
		{Score: 80, Channel: RebalanceChannel{ChannelID: 3}},  // healthy
	}
	structuralDead := map[uint64]bool{2: true}
	structuralFn := func(c rebalanceTarget) bool { return structuralDead[c.Channel.ChannelID] }
	// Channel 2 must stay unmarked so target_structural_cooldown can bite it.
	out := injectSovereignExplorationSlots(candidates, 5, 20, nil, structuralFn)
	if len(out) != 3 {
		t.Fatalf("expected 3 candidates returned, got %d", len(out))
	}
	for _, c := range out {
		if c.Channel.ChannelID == 2 && c.ExplorationSlot {
			t.Fatalf("structurally dead channel received exploration bypass")
		}
	}
	if !out[2].ExplorationSlot {
		t.Fatalf("expected healthy tail candidate to receive exploration slot: %+v", out)
	}
}

// R5 — burned channels in the tail pool are excluded from the random-pick
// exploration draw.
func TestInjectSovereignExplorationSlotsBurnoutFiltersTailDraw(t *testing.T) {
	candidates := make([]rebalanceTarget, 12)
	for i := range candidates {
		candidates[i].Score = int64(200 - i*10)
		candidates[i].Channel.ChannelID = uint64(i + 1)
	}
	// Burn every candidate in the pool (positions 3+). pct=25 with maxJobs=4
	// → slots=1, keepTop=3. The pool would normally draw 1 random; with all
	// burned, the draw should produce 0 marks.
	burnoutFn := func(channelID uint64) bool { return channelID >= 4 }
	out := injectSovereignExplorationSlots(candidates, 4, 25, burnoutFn, nil)
	for _, c := range out {
		if c.ExplorationSlot {
			t.Fatalf("expected no exploration marks when entire pool burned, got channel=%d marked", c.Channel.ChannelID)
		}
	}
	if len(out) != len(candidates) {
		t.Fatalf("length mismatch: %d vs %d", len(out), len(candidates))
	}
}

// R5 — recordExplorationOutcome accumulates failures and activates burnout
// once threshold is reached. Successes clear the failure window and lift
// any active burnout.
func TestExplorationBurnoutThresholdAndReset(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	const channelID uint64 = 42
	now := time.Now()

	// Not burned with no history.
	if svc.isInExplorationBurnout(channelID, now) {
		t.Fatalf("expected not burned at start")
	}

	// 4 failures: still below threshold (5).
	for i := 0; i < 4; i++ {
		svc.recordExplorationOutcome(channelID, false, now.Add(time.Duration(i)*time.Minute))
	}
	if svc.isInExplorationBurnout(channelID, now.Add(10*time.Minute)) {
		t.Fatalf("expected not burned at 4 failures")
	}

	// 5th failure activates burnout.
	svc.recordExplorationOutcome(channelID, false, now.Add(5*time.Minute))
	if !svc.isInExplorationBurnout(channelID, now.Add(10*time.Minute)) {
		t.Fatalf("expected burned at 5 failures")
	}

	// Burnout expires after duration.
	farFuture := now.Add(sovereignExplorationBurnoutDuration + time.Hour)
	if svc.isInExplorationBurnout(channelID, farFuture) {
		t.Fatalf("expected burnout to expire after %v", sovereignExplorationBurnoutDuration)
	}
}

// R5 — A success during an active burnout window clears the burnout
// immediately. The channel demonstrated viability and shouldn't stay locked.
func TestExplorationBurnoutClearedBySuccess(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	const channelID uint64 = 99
	now := time.Now()

	// Push to burnout.
	for i := 0; i < sovereignExplorationBurnoutMinAttempts; i++ {
		svc.recordExplorationOutcome(channelID, false, now.Add(time.Duration(i)*time.Minute))
	}
	if !svc.isInExplorationBurnout(channelID, now.Add(10*time.Minute)) {
		t.Fatalf("expected burnout active after %d failures", sovereignExplorationBurnoutMinAttempts)
	}

	// Success clears burnout.
	svc.recordExplorationOutcome(channelID, true, now.Add(20*time.Minute))
	if svc.isInExplorationBurnout(channelID, now.Add(30*time.Minute)) {
		t.Fatalf("expected burnout cleared after success")
	}
}

// R5 — markExplorationJob + takeExplorationJob round-trip: a job marked as
// exploration is retrievable once and only once.
func TestMarkAndTakeExplorationJob(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	svc.markExplorationJob(123, 456)

	channelID, ok := svc.takeExplorationJob(context.Background(), 123)
	if !ok || channelID != 456 {
		t.Fatalf("expected (456, true), got (%d, %v)", channelID, ok)
	}
	// Second take returns false.
	_, ok = svc.takeExplorationJob(context.Background(), 123)
	if ok {
		t.Fatalf("expected take to be one-shot")
	}
	// Non-existent job returns false.
	_, ok = svc.takeExplorationJob(context.Background(), 999)
	if ok {
		t.Fatalf("expected unmarked job to return false")
	}
}

func TestExplorationBurnoutCanRecurAfterSuccess(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	const channelID uint64 = 77
	base := time.Date(2026, time.August, 22, 12, 0, 0, 0, time.UTC)
	svc.recordExplorationOutcome(channelID, true, base)
	for i := 1; i <= sovereignExplorationBurnoutMinAttempts; i++ {
		svc.recordExplorationOutcome(channelID, false, base.Add(time.Duration(i)*time.Minute))
	}
	if !svc.isInExplorationBurnout(channelID, base.Add(10*time.Minute)) {
		t.Fatal("five failures after a success must start a fresh burnout window")
	}
}

func TestExplorationBurnoutTargetsFromPersistedOutcomes(t *testing.T) {
	const channelID uint64 = 88
	base := time.Date(2026, time.August, 22, 12, 0, 0, 0, time.UTC)
	outcomes := []explorationOutcome{{ChannelID: channelID, Succeeded: true, FinishedAt: base}}
	for i := 1; i <= sovereignExplorationBurnoutMinAttempts; i++ {
		outcomes = append(outcomes, explorationOutcome{
			ChannelID:  channelID,
			Succeeded:  false,
			FinishedAt: base.Add(time.Duration(i) * time.Minute),
		})
	}
	got := explorationBurnoutTargetsFromOutcomes(outcomes, base.Add(10*time.Minute))
	if !got[channelID] {
		t.Fatal("persisted failures after the last success must restore burnout after restart")
	}
	got = explorationBurnoutTargetsFromOutcomes(outcomes, base.Add(sovereignExplorationBurnoutDuration+time.Hour))
	if got[channelID] {
		t.Fatal("persisted burnout must expire after its configured duration")
	}
}

func TestSovereignExplorationEconomicsAreSeparatedFromTotal(t *testing.T) {
	base := time.Date(2026, time.August, 22, 12, 0, 0, 0, time.UTC)
	snapshot := sovereignAttributionSnapshot{
		MetricSince: base.Add(-time.Hour),
		Lots: []rebalanceAttributionLot{
			{JobID: 1, TriggerReason: rebalanceSovereignReason, CompletedAt: base, SentSat: 100_000, FeePaidSat: 100},
			{JobID: 2, TriggerReason: rebalanceSovereignReason, CompletedAt: base, SentSat: 50_000, FeePaidSat: 80, ExplorationSlot: true},
		},
		Fast: map[int64]rebalanceAttributionResult{
			1: {ForwardAmountSat: 80_000, ForwardFeeMsat: 200_000},
			2: {ForwardAmountSat: 10_000, ForwardFeeMsat: 40_000},
		},
		Slow: map[int64]rebalanceAttributionResult{
			1: {ForwardAmountSat: 90_000, ForwardFeeMsat: 240_000},
			2: {ForwardAmountSat: 25_000, ForwardFeeMsat: 100_000},
		},
	}
	total := sovereignAutopilotEconomicsFromSnapshot(snapshot, 72, 168, false)
	exploration := sovereignAutopilotEconomicsFromSnapshot(snapshot, 72, 168, true)
	if total.JobCount != 2 || total.RebalanceAmountSat != 150_000 || total.RealizedNetSat != 60 {
		t.Fatalf("unexpected total economics: %+v", total)
	}
	if exploration.JobCount != 1 || exploration.RebalanceAmountSat != 50_000 || exploration.RebalanceCostSat != 80 {
		t.Fatalf("unexpected exploration economics: %+v", exploration)
	}
	if exploration.ForwardAmountSat != 10_000 || exploration.RealizedNetSat != -40 || exploration.SellThrough != 0.2 {
		t.Fatalf("unexpected exploration realized economics: %+v", exploration)
	}
	if exploration.RealizedNetSlowSat != 20 || exploration.SellThroughSlow != 0.5 {
		t.Fatalf("unexpected exploration slow economics: %+v", exploration)
	}
}

// Sell-through over every 7d lot reads low right after a burst of purchases:
// a lot bought minutes ago cannot have sold yet. The mature figure keeps only
// lots whose attribution window already closed; "to date" keeps a sale that
// landed after the slow window.
func TestSovereignSellThroughMatureAndToDate(t *testing.T) {
	now := time.Date(2026, time.October, 3, 12, 0, 0, 0, time.UTC)
	snapshot := sovereignAttributionSnapshot{
		MetricSince: now.Add(-7 * 24 * time.Hour),
		Now:         now,
		Lots: []rebalanceAttributionLot{
			// Mature (bought 6 days ago): sold 90% inside 72h.
			{JobID: 1, TriggerReason: rebalanceSovereignReason, CompletedAt: now.Add(-6 * 24 * time.Hour), SentSat: 100_000, FeePaidSat: 100},
			// Mature (bought 5 days ago): nothing in 72h, everything after 168h.
			{JobID: 2, TriggerReason: rebalanceSovereignReason, CompletedAt: now.Add(-5 * 24 * time.Hour), SentSat: 100_000, FeePaidSat: 100},
			// Fresh (bought 1h ago): window still open, nothing sold yet.
			{JobID: 3, TriggerReason: rebalanceSovereignReason, CompletedAt: now.Add(-time.Hour), SentSat: 200_000, FeePaidSat: 200},
		},
		Fast:   map[int64]rebalanceAttributionResult{1: {ForwardAmountSat: 90_000, ForwardFeeMsat: 90_000}},
		Slow:   map[int64]rebalanceAttributionResult{1: {ForwardAmountSat: 90_000, ForwardFeeMsat: 90_000}},
		ToDate: map[int64]rebalanceAttributionResult{1: {ForwardAmountSat: 90_000, ForwardFeeMsat: 90_000}, 2: {ForwardAmountSat: 100_000, ForwardFeeMsat: 100_000}},
	}
	got := sovereignAutopilotEconomicsFromSnapshot(snapshot, 72, 168, false)
	if got.SellThrough != 0.225 || got.SellThroughSlow != 0.225 {
		t.Fatalf("plain sell-through must divide by every lot: %+v", got)
	}
	if got.MatureJobCount != 2 || got.MatureRebalanceAmountSat != 200_000 || got.SellThroughMature != 0.45 {
		t.Fatalf("mature sell-through must ignore the fresh lot: %+v", got)
	}
	if got.ForwardAmountToDateSat != 190_000 || got.SellThroughToDate != 0.475 {
		t.Fatalf("to-date must include the sale after the slow window: %+v", got)
	}
}

// ExplorationSlot=true must let the autopilot skip the structural_cooldown
// gate. Without the bypass the only candidate is blocked and nothing runs.
func TestExecuteSovereignAutopilotExplorationBypassesStructuralCooldown(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 0
	scanAt := time.Now()

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{
		{
			Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "exploration:0", PeerAlias: "exploration", TargetAmountSat: 1_000_000},
			ExpectedGainSat:  5_000,
			EstimatedCostSat: 500,
			BudgetCostSat:    1_000,
			Score:            4_500,
			ExplorationSlot:  true, // <-- bypass on
			StructuralCooldown: sovereignTargetStructuralCooldownStat{
				TargetChannelID:     1,
				Failures:            2,
				LastFailureAttempts: 40,
				LastFailureAt:       scanAt.Add(-30 * time.Minute), // still inside cooldown
			},
		},
	}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, scanAt, false)
	if result.Selected != 1 {
		t.Fatalf("expected 1 selected via exploration bypass, got %d (decisions=%+v)", result.Selected, result.Decisions)
	}
	if !result.Decisions[0].Selected || !result.Decisions[0].ExplorationSlot {
		t.Fatalf("expected selected exploration decision, got %+v", result.Decisions[0])
	}
}

// ExplorationSlot=true must also bypass the hard_skip_budget_efficiency
// gate. With v3 cold-start gains the profit/cost ratio is often below 0.20
// even for legitimate exploration candidates, so without the bypass the
// candidate would never reach the default branch. We assert the decision
// reason is NOT sovereignBudgetEfficiencyOpportunityReason — the candidate
// may still be blocked downstream by budget-refit math (which is expected
// when there is no live budget), but it must have crossed the outer gate.
func TestExecuteSovereignAutopilotExplorationBypassesBudgetEfficiency(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = false // hard-skip is gated on budgeted mode
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 0
	scanAt := time.Now()

	// Profit/cost ratio = 50 / 10_000 = 0.005, well below the default 0.20
	// hard-skip threshold; without the bypass the OUTER gate would fire and
	// the reason would be sovereignBudgetEfficiencyOpportunityReason.
	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{
		{
			Channel:          RebalanceChannel{ChannelID: 7, ChannelPoint: "explore-budget:0", PeerAlias: "explore-budget", TargetAmountSat: 1_000_000},
			ExpectedGainSat:  10_050,
			EstimatedCostSat: 10_000,
			BudgetCostSat:    10_000,
			Score:            50,
			ExplorationSlot:  true,
		},
	}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, scanAt, false)
	if got := result.Decisions[0].Reason; got == sovereignBudgetEfficiencyOpportunityReason {
		t.Fatalf("exploration candidate hit budget_efficiency gate (expected bypass), reason=%s", got)
	}
}

// Regression guard: non-exploration candidates with the same poor profit/cost
// ratio MUST still be hard-skipped under budgeted mode. This is the safety
// rail that prevents the bypass from leaking to ordinary decisions.
func TestExecuteSovereignAutopilotBudgetEfficiencyStillBlocksNonExploration(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = false
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 0
	scanAt := time.Now()

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{
		{
			Channel:          RebalanceChannel{ChannelID: 8, ChannelPoint: "blocked-budget:0", PeerAlias: "blocked-budget", TargetAmountSat: 1_000_000},
			ExpectedGainSat:  10_050,
			EstimatedCostSat: 10_000,
			BudgetCostSat:    10_000,
			Score:            50,
			// ExplorationSlot: false (default)
		},
	}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, scanAt, false)
	if result.Selected != 0 {
		t.Fatalf("expected non-exploration to be blocked by budget_efficiency, got %d selected", result.Selected)
	}
	if result.Decisions[0].Reason != sovereignBudgetEfficiencyOpportunityReason {
		t.Fatalf("expected budget_efficiency reason, got %s", result.Decisions[0].Reason)
	}
}

// Regression guard: a candidate whose deficit is larger than max_amount must be
// evaluated/queued at the max_amount chunk (runJob caps the spend), not the full
// deficit. Before the fix the sovereign scan used the full deficit for the
// decision amount, budget check and remaining decrement — inflating cost for
// large-deficit sellers and tripping budget_too_low. Here we assert the decision
// amount is capped at max_amount.
func TestExecuteSovereignAutopilotCapsDecisionAmountAtMaxAmount(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.MaxAmountSat = 300_000
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 0
	scanAt := time.Now()

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{
		{
			Channel:          RebalanceChannel{ChannelID: 42, ChannelPoint: "big-deficit:0", PeerAlias: "big-deficit", TargetAmountSat: 4_000_000},
			ExpectedGainSat:  5_000,
			EstimatedCostSat: 400,
			BudgetCostSat:    400,
			Score:            5_000,
			ExplorationSlot:  true, // bypass empirical-history gates so it reaches selection
		},
	}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, scanAt, false)
	if len(result.Decisions) == 0 {
		t.Fatalf("expected a decision, got none")
	}
	if got := result.Decisions[0].AmountSat; got != cfg.MaxAmountSat {
		t.Fatalf("expected decision amount capped at max_amount %d, got %d", cfg.MaxAmountSat, got)
	}
}

// Non-exploration candidates still respect structural_cooldown — regression
// guard so the bypass cannot leak to ordinary decisions.
func TestExecuteSovereignAutopilotStructuralCooldownStillBlocksNonExploration(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 0
	scanAt := time.Now()

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{
		{
			Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "blocked:0", PeerAlias: "blocked", TargetAmountSat: 1_000_000},
			ExpectedGainSat:  5_000,
			EstimatedCostSat: 500,
			BudgetCostSat:    1_000,
			Score:            4_500,
			// ExplorationSlot: false (default)
			StructuralCooldown: sovereignTargetStructuralCooldownStat{
				TargetChannelID:     1,
				Failures:            2,
				LastFailureAttempts: 40,
				LastFailureAt:       scanAt.Add(-30 * time.Minute),
			},
		},
	}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, scanAt, false)
	if result.Selected != 0 {
		t.Fatalf("expected 0 selected (non-exploration cooldown stays), got %d", result.Selected)
	}
	if result.Decisions[0].Reason != sovereignTargetStructuralCooldownReason {
		t.Fatalf("expected structural cooldown reason, got %s", result.Decisions[0].Reason)
	}
}

// TestComputeEffectiveProtectedFreshChannel: a channel with no significant
// historical paid_cost has zero protection regardless of payback progress.
func TestComputeEffectiveProtectedFreshChannel(t *testing.T) {
	cfg := defaultRebalanceConfig()
	got := computeEffectiveProtected(0, 0, 0, cfg, time.Time{}, false)
	if got != 0 {
		t.Fatalf("expected 0 protection for fresh channel (no liquidity), got %d", got)
	}
	got = computeEffectiveProtected(1_000_000, 100, 0, cfg, time.Time{}, false)
	if got != 0 {
		t.Fatalf("expected 0 protection when paid_cost <= 500 sat, got %d", got)
	}
}

// TestComputeEffectiveProtectedForwardDriven: a channel with small paid_liquidity
// (most of its local came from forwards) has only the rebalanced portion locked.
// Mirrors the Boltz case: 4.94M local but 200k from rebalance, payback=0.
func TestComputeEffectiveProtectedForwardDriven(t *testing.T) {
	cfg := defaultRebalanceConfig()
	got := computeEffectiveProtected(200_000, 1_000, 0, cfg, time.Time{}, false)
	if got != 200_000 {
		t.Fatalf("expected full lock of paid_liquidity (200k) at payback=0, got %d", got)
	}
}

// TestComputeEffectiveProtectedSinkChannel: a pure sink (large paid_liquidity,
// payback=0) has full lock. Mirrors the 1sats.com case that motivated Policy C.
func TestComputeEffectiveProtectedSinkChannel(t *testing.T) {
	cfg := defaultRebalanceConfig()
	got := computeEffectiveProtected(5_000_000, 50_000, 0, cfg, time.Time{}, false)
	if got != 5_000_000 {
		t.Fatalf("expected full lock for sink with payback=0, got %d", got)
	}
}

// TestComputeEffectiveProtectedRouterFullPayback: a router that recouped its
// rebalance cost via forwards has zero protection (free to be source again).
func TestComputeEffectiveProtectedRouterFullPayback(t *testing.T) {
	cfg := defaultRebalanceConfig()
	// payback = 1.25 (revenue exceeds cost) > threshold 0.95
	got := computeEffectiveProtected(2_000_000, 4_000, 1.25, cfg, time.Time{}, false)
	if got != 0 {
		t.Fatalf("expected 0 protection when payback >= threshold, got %d", got)
	}
	// At threshold exactly
	got = computeEffectiveProtected(2_000_000, 4_000, 0.95, cfg, time.Time{}, false)
	if got != 0 {
		t.Fatalf("expected 0 protection at payback == threshold, got %d", got)
	}
}

// TestComputeEffectiveProtectedRouterPartialPayback: with payback halfway to
// threshold, protection is roughly half of paid_liquidity.
func TestComputeEffectiveProtectedRouterPartialPayback(t *testing.T) {
	cfg := defaultRebalanceConfig()
	// payback = 0.5, threshold = 0.95 → unrecouped = 1 - 0.5/0.95 ≈ 0.4737
	got := computeEffectiveProtected(2_000_000, 10_000, 0.5, cfg, time.Time{}, false)
	expected := int64(math.Round(2_000_000 * (1 - 0.5/0.95)))
	if got != expected {
		t.Fatalf("expected proportional protection %d at payback=0.5, got %d", expected, got)
	}
}

// TestComputeEffectiveProtectedTimeUnlock: after UnlockDays without a fresh
// rebalance, time-mode releases all protection regardless of payback.
func TestComputeEffectiveProtectedTimeUnlock(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.UnlockDays = 7
	long := time.Now().Add(-30 * 24 * time.Hour)
	got := computeEffectiveProtected(2_000_000, 10_000, 0, cfg, long, false)
	if got != 0 {
		t.Fatalf("expected 0 protection after time-unlock, got %d", got)
	}
	// Within unlock window: still locked
	recent := time.Now().Add(-2 * 24 * time.Hour)
	got = computeEffectiveProtected(2_000_000, 10_000, 0, cfg, recent, false)
	if got != 2_000_000 {
		t.Fatalf("expected full lock within unlock window, got %d", got)
	}
}

// TestComputeEffectiveProtectedCriticalRelease: critical mode releases
// CriticalReleasePct of the still-protected amount.
func TestComputeEffectiveProtectedCriticalRelease(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.CriticalReleasePct = 20 // release 20% on critical
	got := computeEffectiveProtected(1_000_000, 10_000, 0, cfg, time.Time{}, true)
	expected := int64(1_000_000 - 1_000_000*0.20)
	if got != expected {
		t.Fatalf("expected %d after critical release of 20%%, got %d", expected, got)
	}
}

// TestComputeEffectiveProtectedDisabledPaybackMode: when paybackModePayback is
// off, payback progress is ignored and protection stays full.
func TestComputeEffectiveProtectedDisabledPaybackMode(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.PaybackModeFlags = 0 // all flags off
	got := computeEffectiveProtected(2_000_000, 10_000, 1.0, cfg, time.Time{}, false)
	if got != 2_000_000 {
		t.Fatalf("expected full lock when paybackModePayback off, got %d", got)
	}
}

func TestApplyFreshPaidLiquidityLock(t *testing.T) {
	cfg := defaultRebalanceConfig()
	got := applyFreshPaidLiquidityLock(0, 300_000, 1_000_000, cfg)
	if got != 300_000 {
		t.Fatalf("expected fresh lock to protect 300k, got %d", got)
	}
	got = applyFreshPaidLiquidityLock(600_000, 300_000, 1_000_000, cfg)
	if got != 600_000 {
		t.Fatalf("expected existing stronger payback lock to remain 600k, got %d", got)
	}
	got = applyFreshPaidLiquidityLock(0, 1_200_000, 1_000_000, cfg)
	if got != 1_000_000 {
		t.Fatalf("expected fresh lock capped at paid liquidity, got %d", got)
	}
	cfg.FreshPaidLiquidityLockEnabled = false
	got = applyFreshPaidLiquidityLock(0, 300_000, 1_000_000, cfg)
	if got != 0 {
		t.Fatalf("expected disabled fresh lock to leave protection unchanged, got %d", got)
	}
}

func TestFreshPaidLiquidityTrackerExpiresAndConsumes(t *testing.T) {
	base := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	tracker := newFreshPaidLiquidityTracker(6 * time.Hour)
	tracker.add(1, 1_000_000, base)
	tracker.consume(1, 250_000, base.Add(2*time.Hour))
	if got := tracker.total(1, base.Add(3*time.Hour)); got != 750_000 {
		t.Fatalf("expected 750k fresh liquidity after forward, got %d", got)
	}
	tracker.add(1, 500_000, base.Add(5*time.Hour))
	if got := tracker.total(1, base.Add(6*time.Hour-time.Second)); got != 1_250_000 {
		t.Fatalf("expected both lots inside fresh window, got %d", got)
	}
	if got := tracker.total(1, base.Add(6*time.Hour)); got != 500_000 {
		t.Fatalf("expected first lot to expire exactly at 6h, got %d", got)
	}
}

func TestNormalizeRebalanceConfigClampsGainModelAndVelocityWeight(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.GainModelVersion = 99
	cfg.VelocityWeight = 1.7
	got := normalizeRebalanceConfig(cfg)
	if got.GainModelVersion != 3 {
		t.Fatalf("expected GainModelVersion clamped to 3, got %d", got.GainModelVersion)
	}
	if got.VelocityWeight != 1 {
		t.Fatalf("expected VelocityWeight clamped to 1, got %f", got.VelocityWeight)
	}

	cfg.GainModelVersion = -1
	cfg.VelocityWeight = -0.1
	got = normalizeRebalanceConfig(cfg)
	if got.GainModelVersion != 3 {
		t.Fatalf("expected GainModelVersion fallback to default 3, got %d", got.GainModelVersion)
	}
	if got.VelocityWeight != 0 {
		t.Fatalf("expected VelocityWeight clamped to 0, got %f", got.VelocityWeight)
	}
}

func TestNormalizeRebalanceConfigDefaultsMppMinShardFromExecuteMin(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.MinSplitEnabled = true
	cfg.MinExecuteSat = 25000
	cfg.MppMinShardSat = 0

	got := normalizeRebalanceConfig(cfg)
	if got.MppMinShardSat != cfg.MinExecuteSat {
		t.Fatalf("expected MppMinShardSat fallback=%d, got %d", cfg.MinExecuteSat, got.MppMinShardSat)
	}
}

func TestManualRestartWatchEligibilityHonorsPerChannelCostGateBypass(t *testing.T) {
	cfg := defaultRebalanceConfig()
	snapshot := RebalanceChannel{
		EligibleAsTarget:       false,
		EligibleAsManualTarget: true,
	}
	ok, reason := manualRestartWatchEligibility(snapshot, cfg)
	if ok || reason != "target_not_eligible" {
		t.Fatalf("expected cost gate to block without per-channel bypass, got ok=%v reason=%q", ok, reason)
	}

	snapshot.EligibleAsTarget = true
	ok, reason = manualRestartWatchEligibility(snapshot, cfg)
	if !ok || reason != "" {
		t.Fatalf("expected per-channel cost gate bypass to allow manual restart watch, got ok=%v reason=%q", ok, reason)
	}

	cfg.ROIMin = 1.4
	snapshot.ROIEstimateValid = true
	snapshot.ROIEstimate = 1.1
	ok, reason = manualRestartWatchEligibility(snapshot, cfg)
	if ok || reason != "roi_guardrail" {
		t.Fatalf("expected ROI guardrail to block manual restart watch, got ok=%v reason=%q", ok, reason)
	}
}

// Modo convicção: com manual_restart_ignore_economic_gates ON, o manual
// restart watch ignora cost gate (EligibleAsTarget) e ROI guardrail — usa
// só EligibleAsManualTarget. Mantém os limites operacionais (cooldown,
// budget, fee cap) que estão fora desta função.
func TestManualRestartWatchEligibilityConvictionMode(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.ManualRestartIgnoreEconomicGates = true
	cfg.ROIMin = 1.4

	// Cost gate falharia (EligibleAsTarget=false) e ROI abaixo do mínimo —
	// com convicção ON, ambos são ignorados desde que EligibleAsManualTarget.
	snapshot := RebalanceChannel{
		EligibleAsTarget:       false,
		EligibleAsManualTarget: true,
		ROIEstimateValid:       true,
		ROIEstimate:            0.5,
	}
	ok, reason := manualRestartWatchEligibility(snapshot, cfg)
	if !ok || reason != "" {
		t.Fatalf("conviction mode should bypass cost gate + ROI, got ok=%v reason=%q", ok, reason)
	}

	// Mas a elegibilidade base ainda vale: sem EligibleAsManualTarget, bloqueia.
	snapshot.EligibleAsManualTarget = false
	ok, reason = manualRestartWatchEligibility(snapshot, cfg)
	if ok || reason != "target_not_eligible" {
		t.Fatalf("conviction mode still requires base eligibility, got ok=%v reason=%q", ok, reason)
	}

	// Com o flag OFF (default), o comportamento antigo (com guardrails) é
	// preservado: cost gate bloqueia.
	cfg.ManualRestartIgnoreEconomicGates = false
	snapshot = RebalanceChannel{EligibleAsTarget: false, EligibleAsManualTarget: true}
	ok, reason = manualRestartWatchEligibility(snapshot, cfg)
	if ok || reason != "target_not_eligible" {
		t.Fatalf("flag OFF should preserve cost gate, got ok=%v reason=%q", ok, reason)
	}
}

func TestValidateRebalanceConfigPayloadAllowsValidPartialPayload(t *testing.T) {
	payload := rebalanceConfigPayload{
		SchedulerMode:                         ptrString(rebalanceSchedulerModeSovereignShadow),
		SovereignCandidateScope:               ptrString(rebalanceSovereignScopeAutoAndManualRestart),
		SovereignMaxJobsPerCycle:              ptrInt(2),
		SovereignMinExpectedProfitSat:         ptrInt64(0),
		SovereignLowSuccessMinRate:            ptrFloat64(0.02),
		SovereignLowSuccessMinProfitCostRatio: ptrFloat64(1.2),
		SovereignBudgetEfficiencyMinRatio:     ptrFloat64(0.5),
		SovereignRouteDeadSourceShare:         ptrFloat64(0.2),
		SovereignRiskScoreFloor:               ptrFloat64(0.02),
		DeadbandPct:                           ptrFloat64(4),
		BudgetMode:                            ptrString(rebalanceBudgetModeHybridRevenue),
		ManualReserveMode:                     ptrString(rebalanceManualReserveModePct),
		ManualReserveValue:                    ptrFloat64(25),
		MppMaxShards:                          ptrInt(6),
		MppParallelism:                        ptrInt(3),
		GainModelVersion:                      ptrInt(2),
		VelocityWeight:                        ptrFloat64(0.4),
		AutofeeSettlingMultiplier:             ptrFloat64(0.5),
		AutofeeSettlingWindowSec:              ptrInt64(7200),
		CriticalMinAvailableSats:              ptrInt64(0),
		SourceMinPaybackProgress:              ptrFloat64(0.95),
		RebalanceCostFloorPpm:                 ptrInt64(250),
		MissionControlHalfLifeSec:             ptrInt64(3600),
		FreshPaidLiquidityLockHours:           ptrInt(12),
	}

	if err := validateRebalanceConfigPayload(payload); err != nil {
		t.Fatalf("expected valid payload, got %v", err)
	}
}

func TestValidateRebalanceConfigPayloadRejectsInvalidFields(t *testing.T) {
	cases := []struct {
		name    string
		payload rebalanceConfigPayload
	}{
		{name: "deadband below range", payload: rebalanceConfigPayload{DeadbandPct: ptrFloat64(-1)}},
		{name: "mpp shards above range", payload: rebalanceConfigPayload{MppMaxShards: ptrInt(21)}},
		{name: "velocity above range", payload: rebalanceConfigPayload{VelocityWeight: ptrFloat64(1.2)}},
		{name: "fresh lock hours below range", payload: rebalanceConfigPayload{FreshPaidLiquidityLockHours: ptrInt(0)}},
		{name: "invalid scheduler mode", payload: rebalanceConfigPayload{SchedulerMode: ptrString("legacy")}},
		{name: "invalid sovereign scope", payload: rebalanceConfigPayload{SovereignCandidateScope: ptrString("manual_only")}},
		{name: "sovereign jobs below range", payload: rebalanceConfigPayload{SovereignMaxJobsPerCycle: ptrInt(0)}},
		{name: "sovereign min profit below range", payload: rebalanceConfigPayload{SovereignMinExpectedProfitSat: ptrInt64(-1)}},
		{name: "sovereign low success rate above range", payload: rebalanceConfigPayload{SovereignLowSuccessMinRate: ptrFloat64(1.1)}},
		{name: "sovereign low success profit cost below range", payload: rebalanceConfigPayload{SovereignLowSuccessMinProfitCostRatio: ptrFloat64(-0.1)}},
		{name: "sovereign budget efficiency below range", payload: rebalanceConfigPayload{SovereignBudgetEfficiencyMinRatio: ptrFloat64(-0.1)}},
		{name: "sovereign route dead share below range", payload: rebalanceConfigPayload{SovereignRouteDeadSourceShare: ptrFloat64(0)}},
		{name: "sovereign risk floor above range", payload: rebalanceConfigPayload{SovereignRiskScoreFloor: ptrFloat64(0.3)}},
		{name: "sovereign attribution window below range", payload: rebalanceConfigPayload{SovereignAttributionWindowHours: ptrInt(23)}},
		{name: "sovereign slow seller window above range", payload: rebalanceConfigPayload{SovereignSlowSellerWindowHours: ptrInt(721)}},
		{name: "sovereign source quarantine below range", payload: rebalanceConfigPayload{SovereignTargetSourceQuarantineHours: ptrInt(-1)}},
		{name: "sovereign structural cooldown repeat below range", payload: rebalanceConfigPayload{SovereignStructuralCooldownRepeatHours: ptrInt(0)}},
		{name: "sovereign structural cooldown repeat above range", payload: rebalanceConfigPayload{SovereignStructuralCooldownRepeatHours: ptrInt(sovereignTargetStructuralCooldownRepeatMaxHours + 1)}},
		{name: "invalid budget mode", payload: rebalanceConfigPayload{BudgetMode: ptrString("invalid")}},
		{name: "manual reserve pct above range", payload: rebalanceConfigPayload{
			ManualReserveMode:  ptrString(rebalanceManualReserveModePct),
			ManualReserveValue: ptrFloat64(101),
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateRebalanceConfigPayload(tc.payload); err == nil {
				t.Fatalf("expected validation error")
			}
		})
	}
}

func TestEstimateTimeToPaybackHours(t *testing.T) {
	hours, valid := estimateTimeToPaybackHours(800, 1000, 840)
	if !valid {
		t.Fatalf("expected time-to-payback estimate to be valid")
	}
	if hours != 40 {
		t.Fatalf("expected 40 hours to payback, got %.2f", hours)
	}

	hours, valid = estimateTimeToPaybackHours(1000, 1000, 840)
	if !valid || hours != 0 {
		t.Fatalf("expected paid-back channel to return 0 valid hours, got %.2f valid=%v", hours, valid)
	}

	if _, valid = estimateTimeToPaybackHours(100, 1000, 0); valid {
		t.Fatalf("expected invalid estimate without recent revenue")
	}
}

func TestLimitRebalanceSkipDetailsCopiesAndCaps(t *testing.T) {
	details := []RebalanceSkipDetail{
		{ChannelID: 1, Reason: "a"},
		{ChannelID: 2, Reason: "b"},
		{ChannelID: 3, Reason: "c"},
	}
	got := limitRebalanceSkipDetails(details, 2)
	if len(got) != 2 {
		t.Fatalf("expected 2 details, got %d", len(got))
	}
	details[0].Reason = "mutated"
	if got[0].Reason != "a" {
		t.Fatalf("expected capped details to be copied, got %q", got[0].Reason)
	}
}

func TestApplyRebalanceConfigPayloadOnlyTouchesProvidedFields(t *testing.T) {
	cfg := defaultRebalanceConfig()
	deadband := 0.0
	budgetAutoOnly := false
	minExecuteSat := int64(25_000)
	gainModelVersion := 2
	velocityWeight := 0.35
	freshPaidLiquidityLockHours := 12
	schedulerMode := rebalanceSchedulerModeSovereignShadow
	sovereignScope := rebalanceSovereignScopeAutoOnly
	sovereignMaxJobs := 3
	sovereignMinProfit := int64(42)
	sovereignLowSuccessRate := 0.03
	sovereignLowSuccessProfitCost := 1.8
	sovereignBudgetEfficiency := 0.65
	sovereignRouteDeadShare := 0.25
	sovereignRiskFloor := 0.015
	sovereignAttributionWindow := 96
	sovereignSlowSellerWindow := 192
	sovereignSourceQuarantine := 8
	cfg.DelegatedFastPathStrictPayback = true

	got := applyRebalanceConfigPayload(cfg, rebalanceConfigPayload{
		SchedulerMode:                         &schedulerMode,
		SovereignCandidateScope:               &sovereignScope,
		SovereignMaxJobsPerCycle:              &sovereignMaxJobs,
		SovereignMinExpectedProfitSat:         &sovereignMinProfit,
		SovereignLowSuccessMinRate:            &sovereignLowSuccessRate,
		SovereignLowSuccessMinProfitCostRatio: &sovereignLowSuccessProfitCost,
		SovereignBudgetEfficiencyMinRatio:     &sovereignBudgetEfficiency,
		SovereignRouteDeadSourceShare:         &sovereignRouteDeadShare,
		SovereignRiskScoreFloor:               &sovereignRiskFloor,
		SovereignAttributionWindowHours:       &sovereignAttributionWindow,
		SovereignSlowSellerWindowHours:        &sovereignSlowSellerWindow,
		SovereignTargetSourceQuarantineHours:  &sovereignSourceQuarantine,
		SovereignSourceOpportunityCostEnabled: ptrBool(false),
		SovereignSlowSellerEnabled:            ptrBool(false),
		DeadbandPct:                           &deadband,
		BudgetUnlimited:                       ptrBool(true),
		BudgetAutoOnly:                        &budgetAutoOnly,
		MinExecuteSat:                         &minExecuteSat,
		GainModelVersion:                      &gainModelVersion,
		VelocityWeight:                        &velocityWeight,
		FreshPaidLiquidityLockEnabled:         ptrBool(false),
		FreshPaidLiquidityLockHours:           &freshPaidLiquidityLockHours,
		DelegatedFastPathStrictPayback:        ptrBool(false),
	})

	if got.DeadbandPct != 0 {
		t.Fatalf("expected explicit zero deadband to be applied, got %f", got.DeadbandPct)
	}
	if got.BudgetAutoOnly {
		t.Fatalf("expected explicit false budget_auto_only to be applied")
	}
	if !got.BudgetUnlimited {
		t.Fatalf("expected explicit true budget_unlimited to be applied")
	}
	if got.MinExecuteSat != minExecuteSat {
		t.Fatalf("expected min_execute_sat=%d, got %d", minExecuteSat, got.MinExecuteSat)
	}
	if got.GainModelVersion != gainModelVersion {
		t.Fatalf("expected gain_model_version=%d, got %d", gainModelVersion, got.GainModelVersion)
	}
	if got.VelocityWeight != velocityWeight {
		t.Fatalf("expected velocity_weight=%f, got %f", velocityWeight, got.VelocityWeight)
	}
	if got.FreshPaidLiquidityLockEnabled {
		t.Fatalf("expected explicit false fresh_paid_liquidity_lock_enabled to be applied")
	}
	if got.FreshPaidLiquidityLockHours != freshPaidLiquidityLockHours {
		t.Fatalf("expected fresh_paid_liquidity_lock_hours=%d, got %d", freshPaidLiquidityLockHours, got.FreshPaidLiquidityLockHours)
	}
	if got.DelegatedFastPathStrictPayback {
		t.Fatalf("expected explicit false delegated_fast_path_strict_payback to be applied")
	}
	if got.SchedulerMode != schedulerMode {
		t.Fatalf("expected scheduler_mode=%s, got %s", schedulerMode, got.SchedulerMode)
	}
	if got.SovereignCandidateScope != sovereignScope {
		t.Fatalf("expected sovereign_candidate_scope=%s, got %s", sovereignScope, got.SovereignCandidateScope)
	}
	if got.SovereignMaxJobsPerCycle != sovereignMaxJobs {
		t.Fatalf("expected sovereign_max_jobs_per_cycle=%d, got %d", sovereignMaxJobs, got.SovereignMaxJobsPerCycle)
	}
	if got.SovereignMinExpectedProfitSat != sovereignMinProfit {
		t.Fatalf("expected sovereign_min_expected_profit_sat=%d, got %d", sovereignMinProfit, got.SovereignMinExpectedProfitSat)
	}
	if got.SovereignLowSuccessMinRate != sovereignLowSuccessRate {
		t.Fatalf("expected sovereign_low_success_min_rate=%f, got %f", sovereignLowSuccessRate, got.SovereignLowSuccessMinRate)
	}
	if got.SovereignLowSuccessMinProfitCostRatio != sovereignLowSuccessProfitCost {
		t.Fatalf("expected sovereign_low_success_min_profit_cost_ratio=%f, got %f", sovereignLowSuccessProfitCost, got.SovereignLowSuccessMinProfitCostRatio)
	}
	if got.SovereignBudgetEfficiencyMinRatio != sovereignBudgetEfficiency {
		t.Fatalf("expected sovereign_budget_efficiency_min_ratio=%f, got %f", sovereignBudgetEfficiency, got.SovereignBudgetEfficiencyMinRatio)
	}
	if got.SovereignRouteDeadSourceShare != sovereignRouteDeadShare {
		t.Fatalf("expected sovereign_route_dead_source_share=%f, got %f", sovereignRouteDeadShare, got.SovereignRouteDeadSourceShare)
	}
	if got.SovereignRiskScoreFloor != sovereignRiskFloor {
		t.Fatalf("expected sovereign_risk_score_floor=%f, got %f", sovereignRiskFloor, got.SovereignRiskScoreFloor)
	}
	if got.SovereignAttributionWindowHours != sovereignAttributionWindow {
		t.Fatalf("expected sovereign_attribution_window_hours=%d, got %d", sovereignAttributionWindow, got.SovereignAttributionWindowHours)
	}
	if got.SovereignSlowSellerWindowHours != sovereignSlowSellerWindow {
		t.Fatalf("expected sovereign_slow_seller_window_hours=%d, got %d", sovereignSlowSellerWindow, got.SovereignSlowSellerWindowHours)
	}
	if got.SovereignTargetSourceQuarantineHours != sovereignSourceQuarantine {
		t.Fatalf("expected sovereign_target_source_quarantine_hours=%d, got %d", sovereignSourceQuarantine, got.SovereignTargetSourceQuarantineHours)
	}
	if got.SovereignSourceOpportunityCostEnabled {
		t.Fatalf("expected explicit false sovereign_source_opportunity_cost_enabled to be applied")
	}
	if got.SovereignSlowSellerEnabled {
		t.Fatalf("expected explicit false sovereign_slow_seller_enabled to be applied")
	}
	if got.ScanIntervalSec != cfg.ScanIntervalSec {
		t.Fatalf("expected omitted scan_interval_sec to remain %d, got %d", cfg.ScanIntervalSec, got.ScanIntervalSec)
	}
}

func TestAutoTargetCostGateRequiresRouteBudgetAtExpectedCost(t *testing.T) {
	if passesAutoTargetCostGate(channelSetting{}, 131, 88) {
		t.Fatalf("expected cost gate to block when route budget is below expected cost")
	}
	if !passesAutoTargetCostGate(channelSetting{}, 131, 131) {
		t.Fatalf("expected cost gate to pass when route budget covers expected cost")
	}
	if !passesAutoTargetCostGate(channelSetting{}, 0, 0) {
		t.Fatalf("expected zero expected cost to pass")
	}
}

func TestAutoTargetCostGateBypassAllowsBelowCostBudget(t *testing.T) {
	setting := channelSetting{AutoBypassCostGate: true}
	if !passesAutoTargetCostGate(setting, 131, 88) {
		t.Fatalf("expected auto cost gate bypass to allow a below-cost route budget")
	}
}

func TestDeriveRebalanceEconomicEnvelope(t *testing.T) {
	baseCfg := RebalanceConfig{
		DeadbandPct:     3,
		EconRatio:       0.75,
		MinAmountSat:    50_000,
		MinSplitEnabled: true,
		MinExecuteSat:   10_000,
	}
	baseSetting := channelSetting{AutoEnabled: true, UseDefaultEconRatio: true}

	tests := []struct {
		name             string
		cfg              RebalanceConfig
		setting          channelSetting
		initiator        bool
		policyKnown      bool
		outgoingBaseMsat int64
		peerRatePpm      int64
		peerBaseMsat     int64
		costPpm          int64
		wantPeerPpm      int64
		wantRequiredPpm  int64
		wantFloorPpm     int64
		wantBlocked      string
	}{
		{name: "new outbound remains seed driven", cfg: baseCfg, setting: baseSetting, initiator: true, policyKnown: true, peerRatePpm: 500, wantPeerPpm: 500},
		{name: "new inbound peer 500 at ratio 075", cfg: baseCfg, setting: baseSetting, policyKnown: true, peerRatePpm: 500, wantPeerPpm: 500, wantRequiredPpm: 500, wantFloorPpm: 667},
		{name: "peer base fee is amortised over the first lot", cfg: baseCfg, setting: baseSetting, policyKnown: true, peerRatePpm: 725, peerBaseMsat: 1000, wantPeerPpm: 745, wantRequiredPpm: 745, wantFloorPpm: 994},
		{name: "without min_amount the base fee uses the execute minimum", cfg: func() RebalanceConfig { c := baseCfg; c.MinAmountSat = 0; return c }(), setting: baseSetting, policyKnown: true, peerRatePpm: 725, peerBaseMsat: 1000, wantPeerPpm: 825, wantRequiredPpm: 825, wantFloorPpm: 1100},
		{name: "current peer dominates stale lower cost", cfg: baseCfg, setting: baseSetting, policyKnown: true, peerRatePpm: 553, costPpm: 332, wantPeerPpm: 553, wantRequiredPpm: 553, wantFloorPpm: 738},
		{name: "observed total cost dominates peer", cfg: baseCfg, setting: baseSetting, initiator: true, policyKnown: true, peerRatePpm: 100, costPpm: 900, wantPeerPpm: 100, wantRequiredPpm: 900, wantFloorPpm: 1200},
		{name: "our base fee contributes to revenue", cfg: baseCfg, setting: baseSetting, policyKnown: true, outgoingBaseMsat: 1000, peerRatePpm: 500, wantPeerPpm: 500, wantRequiredPpm: 500, wantFloorPpm: 647},
		{name: "missing peer policy blocks cold inbound", cfg: baseCfg, setting: baseSetting, wantBlocked: "peer_policy_unavailable"},
		{name: "fixed route budget cannot be repaired by advertised fee", cfg: func() RebalanceConfig { c := baseCfg; c.FeeLimitPpm = 400; return c }(), setting: baseSetting, policyKnown: true, peerRatePpm: 500, wantPeerPpm: 500, wantRequiredPpm: 500, wantBlocked: "fixed_fee_budget_below_cost"},
		{name: "proportional cap below peer cost is blocked", cfg: func() RebalanceConfig { c := baseCfg; c.EconRatioMaxPpm = 600; return c }(), setting: baseSetting, policyKnown: true, peerRatePpm: 725, wantPeerPpm: 725, wantRequiredPpm: 725, wantBlocked: "econ_ratio_cap_below_cost"},
		{name: "per channel ratio override", cfg: baseCfg, setting: channelSetting{AutoEnabled: true, UseDefaultEconRatio: false, EconRatioOverrideSet: true, EconRatioOverride: 0.5}, policyKnown: true, peerRatePpm: 500, wantPeerPpm: 500, wantRequiredPpm: 500, wantFloorPpm: 1000},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := deriveRebalanceEconomicEnvelope(
				test.cfg, test.setting, test.initiator, true, false, test.policyKnown,
				0, 10, 500, test.outgoingBaseMsat, test.peerRatePpm, test.peerBaseMsat, test.costPpm,
				0, 0,
			)
			if got.PeerCostPpm != test.wantPeerPpm || got.RequiredCostPpm != test.wantRequiredPpm || got.FeeFloorPpm != test.wantFloorPpm || got.BlockedReason != test.wantBlocked {
				t.Fatalf("unexpected envelope: got=%+v want peer=%d required=%d floor=%d blocked=%q", got, test.wantPeerPpm, test.wantRequiredPpm, test.wantFloorPpm, test.wantBlocked)
			}
		})
	}
}

func TestDeriveRebalanceEconomicEnvelopeIgnoresPeerCostWithoutDeficit(t *testing.T) {
	cfg := RebalanceConfig{DeadbandPct: 3, EconRatio: 0.8, MinAmountSat: 100_000, MinSplitEnabled: true, MinExecuteSat: 10_000}
	setting := channelSetting{AutoEnabled: true, UseDefaultEconRatio: true}
	// Strike, 2026-10-07: 40% local against a 35% target, a 225 ppm lot paid
	// in the window and the peer at 1000 ppm. No refill is coming, so the
	// floor protects the paid lot only.
	got := deriveRebalanceEconomicEnvelope(cfg, setting, true, true, false, true, 40, 35, 578, 0, 1000, 0, 225, 0, 0)
	if got.RequiredCostPpm != 225 || got.FeeFloorPpm != 282 || got.FloorReason != "rebalance_cost_budget" {
		t.Fatalf("expected paid-cost floor 282 without deficit, got %+v", got)
	}
	// Below target the next refill is real and the peer price is back.
	got = deriveRebalanceEconomicEnvelope(cfg, setting, true, true, false, true, 20, 35, 578, 0, 1000, 0, 225, 0, 0)
	if got.RequiredCostPpm != 1000 || got.FeeFloorPpm != 1250 || got.FloorReason != "peer_fee_budget" {
		t.Fatalf("expected peer floor 1250 with deficit, got %+v", got)
	}
	// Without a paid lot and without a deficit there is no floor at all.
	got = deriveRebalanceEconomicEnvelope(cfg, setting, true, true, false, true, 40, 35, 578, 0, 1000, 0, 0, 0, 0)
	if got.FeeFloorPpm != 0 || got.RequiredCostPpm != 0 {
		t.Fatalf("expected no floor, got %+v", got)
	}
}

func TestApplyAutofeeSettlingPenaltyDampensRecentTargets(t *testing.T) {
	now := time.Date(2026, 5, 2, 12, 0, 0, 0, time.UTC)
	cfg := defaultRebalanceConfig()
	cfg.AutofeeSettlingWindowSec = 7200
	cfg.AutofeeSettlingMultiplier = 0.5

	candidates := []rebalanceTarget{
		{Channel: RebalanceChannel{ChannelID: 100}, Score: 1000},
		{Channel: RebalanceChannel{ChannelID: 101}, Score: 800},
		{Channel: RebalanceChannel{ChannelID: 102}, Score: 600, CooldownProbe: true},
	}
	adjustments := map[uint64]time.Time{
		100: now.Add(-30 * time.Minute), // inside window → dampen
		101: now.Add(-3 * time.Hour),    // outside window → keep
		102: now.Add(-10 * time.Minute), // probe → never dampened
	}
	dampened := applyAutofeeSettlingPenalty(candidates, adjustments, cfg, now)
	if dampened != 1 {
		t.Fatalf("expected 1 dampened candidate, got %d", dampened)
	}
	if candidates[0].Score != 500 || !candidates[0].AutofeeDampened {
		t.Fatalf("candidate 100: got score=%d dampened=%v, want 500/true", candidates[0].Score, candidates[0].AutofeeDampened)
	}
	if candidates[1].Score != 800 || candidates[1].AutofeeDampened {
		t.Fatalf("candidate 101 (outside window): got score=%d dampened=%v, want 800/false", candidates[1].Score, candidates[1].AutofeeDampened)
	}
	if candidates[2].Score != 600 || candidates[2].AutofeeDampened {
		t.Fatalf("candidate 102 (probe): got score=%d dampened=%v, want 600/false", candidates[2].Score, candidates[2].AutofeeDampened)
	}
}

func TestApplyAutofeeSettlingPenaltyNoOpWhenWindowZero(t *testing.T) {
	now := time.Date(2026, 5, 2, 12, 0, 0, 0, time.UTC)
	cfg := defaultRebalanceConfig()
	cfg.AutofeeSettlingWindowSec = 0
	cfg.AutofeeSettlingMultiplier = 0.5

	candidates := []rebalanceTarget{{Channel: RebalanceChannel{ChannelID: 100}, Score: 1000}}
	adjustments := map[uint64]time.Time{100: now.Add(-1 * time.Minute)}
	if dampened := applyAutofeeSettlingPenalty(candidates, adjustments, cfg, now); dampened != 0 {
		t.Fatalf("expected no dampening when window=0, got %d", dampened)
	}
	if candidates[0].Score != 1000 || candidates[0].AutofeeDampened {
		t.Fatalf("candidate untouched expected, got score=%d dampened=%v", candidates[0].Score, candidates[0].AutofeeDampened)
	}
}

func TestApplyAutofeeSettlingPenaltyNoOpWhenMultiplierIsOne(t *testing.T) {
	now := time.Date(2026, 5, 2, 12, 0, 0, 0, time.UTC)
	cfg := defaultRebalanceConfig()
	cfg.AutofeeSettlingWindowSec = 7200
	cfg.AutofeeSettlingMultiplier = 1.0

	candidates := []rebalanceTarget{{Channel: RebalanceChannel{ChannelID: 100}, Score: 1000}}
	adjustments := map[uint64]time.Time{100: now.Add(-30 * time.Minute)}
	if dampened := applyAutofeeSettlingPenalty(candidates, adjustments, cfg, now); dampened != 0 {
		t.Fatalf("expected no dampening when multiplier=1, got %d", dampened)
	}
}

func TestNormalizeRebalanceConfigClampsAutofeeSettling(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.AutofeeSettlingWindowSec = -10
	cfg.AutofeeSettlingMultiplier = -0.5
	got := normalizeRebalanceConfig(cfg)
	if got.AutofeeSettlingWindowSec != 0 {
		t.Fatalf("expected window clamped to 0, got %d", got.AutofeeSettlingWindowSec)
	}
	if got.AutofeeSettlingMultiplier != 0 {
		t.Fatalf("expected multiplier clamped to 0, got %f", got.AutofeeSettlingMultiplier)
	}

	cfg2 := defaultRebalanceConfig()
	cfg2.AutofeeSettlingMultiplier = 5
	got2 := normalizeRebalanceConfig(cfg2)
	if got2.AutofeeSettlingMultiplier != 1 {
		t.Fatalf("expected multiplier capped to 1, got %f", got2.AutofeeSettlingMultiplier)
	}
}

func TestDefaultRebalanceConfigIncludesAutofeeSettlingDefaults(t *testing.T) {
	cfg := defaultRebalanceConfig()
	if cfg.AutofeeSettlingWindowSec != 7200 {
		t.Fatalf("expected default window 7200, got %d", cfg.AutofeeSettlingWindowSec)
	}
	if cfg.AutofeeSettlingMultiplier != 0.75 {
		t.Fatalf("expected default multiplier 0.75, got %f", cfg.AutofeeSettlingMultiplier)
	}
}

func TestEstimateTargetGainV2UsesSpreadEffectiveness(t *testing.T) {
	got := estimateTargetGainV2(1_000_000, 1_000, 250)
	if got != 750 {
		t.Fatalf("expected v2 gain 750 sats, got %d", got)
	}
	if got := estimateTargetGainV2(1_000_000, 1_000, 1_000); got != 0 {
		t.Fatalf("expected zero gain when peer fee erases spread, got %d", got)
	}
	if got := spreadEffectiveness(1_000, 250); got != 0.75 {
		t.Fatalf("expected spread effectiveness 0.75, got %f", got)
	}
}

func TestNormalizeRebalanceConfigClampsNegativeFields(t *testing.T) {
	cfg := RebalanceConfig{
		MinAmountSat:  -1,
		MaxAmountSat:  -2,
		MinProbeSat:   -3,
		MinExecuteSat: -4,
	}
	got := normalizeRebalanceConfig(cfg)

	if got.MinAmountSat != 0 {
		t.Fatalf("expected MinAmountSat clamped to 0, got %d", got.MinAmountSat)
	}
	if got.MaxAmountSat != 0 {
		t.Fatalf("expected MaxAmountSat clamped to 0, got %d", got.MaxAmountSat)
	}
	if got.MinProbeSat != 0 {
		t.Fatalf("expected MinProbeSat clamped to 0, got %d", got.MinProbeSat)
	}
	if got.MinExecuteSat != 0 {
		t.Fatalf("expected MinExecuteSat clamped to 0, got %d", got.MinExecuteSat)
	}
	if got.MppMaxShards != 6 {
		t.Fatalf("expected MppMaxShards fallback=6, got %d", got.MppMaxShards)
	}
	if got.MppParallelism != 3 {
		t.Fatalf("expected MppParallelism fallback=3, got %d", got.MppParallelism)
	}
	if got.MppMinShardSat != 10000 {
		t.Fatalf("expected MppMinShardSat fallback=10000, got %d", got.MppMinShardSat)
	}
	if got.MppRoundTimeoutSec != 35 {
		t.Fatalf("expected MppRoundTimeoutSec fallback=35, got %d", got.MppRoundTimeoutSec)
	}
}

func TestEffectiveMinsSplitDisabledUseLegacyMin(t *testing.T) {
	cfg := RebalanceConfig{
		MinSplitEnabled: false,
		MinAmountSat:    20000,
		MinProbeSat:     1000,
		MinExecuteSat:   30000,
	}
	if got := effectiveMinExecuteSat(cfg); got != 20000 {
		t.Fatalf("expected execute min=20000 with split disabled, got %d", got)
	}
	if got := effectiveMinProbeSat(cfg); got != 20000 {
		t.Fatalf("expected probe min=20000 with split disabled, got %d", got)
	}
}

func TestEffectiveMinsSplitEnabledUseDedicatedValues(t *testing.T) {
	cfg := RebalanceConfig{
		MinSplitEnabled: true,
		MinAmountSat:    20000,
		MinProbeSat:     1000,
		MinExecuteSat:   15000,
	}
	if got := effectiveMinExecuteSat(cfg); got != 15000 {
		t.Fatalf("expected execute min=15000 with split enabled, got %d", got)
	}
	if got := effectiveMinProbeSat(cfg); got != 1000 {
		t.Fatalf("expected probe min=1000 with split enabled, got %d", got)
	}
}

func TestEffectiveExecuteMinKeepsLegacyMinWhenExecuteUnsetInSplitMode(t *testing.T) {
	cfg := RebalanceConfig{
		MinSplitEnabled: true,
		MinAmountSat:    20000,
		MinProbeSat:     1500,
		MinExecuteSat:   0,
	}
	if got := effectiveMinExecuteSat(cfg); got != 20000 {
		t.Fatalf("expected execute min fallback to legacy min=20000, got %d", got)
	}
	if got := effectiveMinProbeSat(cfg); got != 1500 {
		t.Fatalf("expected probe min=1500, got %d", got)
	}
}

func TestEffectiveMinsSplitEnabledFallbackToLegacyWhenUnset(t *testing.T) {
	cfg := RebalanceConfig{
		MinSplitEnabled: true,
		MinAmountSat:    20000,
		MinProbeSat:     0,
		MinExecuteSat:   0,
	}
	if got := effectiveMinExecuteSat(cfg); got != 20000 {
		t.Fatalf("expected execute min fallback=20000, got %d", got)
	}
	if got := effectiveMinProbeSat(cfg); got != 20000 {
		t.Fatalf("expected probe min fallback=20000, got %d", got)
	}
}

func TestEffectiveStartAmountUsesMinAmountWithSplitEnabled(t *testing.T) {
	cfg := RebalanceConfig{
		MinSplitEnabled: true,
		MinAmountSat:    30000,
		MinProbeSat:     1000,
		MinExecuteSat:   1000,
	}
	if got := effectiveStartAmountSat(cfg); got != 30000 {
		t.Fatalf("expected start amount anchored at min_amount=30000, got %d", got)
	}
}

func TestEffectiveStartAmountFallbackOrder(t *testing.T) {
	cfg := RebalanceConfig{
		MinSplitEnabled: true,
		MinAmountSat:    0,
		MinProbeSat:     1000,
		MinExecuteSat:   5000,
	}
	if got := effectiveStartAmountSat(cfg); got != 5000 {
		t.Fatalf("expected fallback to execute min=5000, got %d", got)
	}

	cfg.MinExecuteSat = 0
	if got := effectiveStartAmountSat(cfg); got != 1000 {
		t.Fatalf("expected fallback to probe min=1000, got %d", got)
	}
}

func TestComputeProbeCapBehavior(t *testing.T) {
	if got := computeProbeCap(0, 20000, 0); got != 0 {
		t.Fatalf("expected cap=0 when remaining=0, got %d", got)
	}
	if got := computeProbeCap(100000, 20000, 50000); got != 50000 {
		t.Fatalf("expected cap constrained by max=50000, got %d", got)
	}
	if got := computeProbeCap(100000, 20000, 200000); got != 100000 {
		t.Fatalf("expected cap=remaining when max > remaining, got %d", got)
	}
	if got := computeProbeCap(100000, 0, 0); got != 100000 {
		t.Fatalf("expected cap=remaining when min<=0 and max=0, got %d", got)
	}
	if got := computeProbeCap(60000, 20000, 0); got != 60000 {
		t.Fatalf("expected cap=remaining when chunks<=4, got %d", got)
	}

	heuristic := computeProbeCap(200000, 20000, 0)
	if heuristic < 80000 {
		t.Fatalf("expected heuristic cap >= 4*min (80000), got %d", heuristic)
	}
	if heuristic > 200000 {
		t.Fatalf("expected heuristic cap <= remaining, got %d", heuristic)
	}
	if heuristic < 20000 {
		t.Fatalf("expected heuristic cap >= min, got %d", heuristic)
	}
}

func TestBuildScanDetailIncludesBelowExecuteMinReason(t *testing.T) {
	reasons := map[string]int{
		"below_execute_min": 3,
	}
	got := buildScanDetail(reasons, 0, 5, 0)
	if got == "" {
		t.Fatalf("expected non-empty scan detail")
	}
	if !strings.Contains(got, "below execute min amount: 3") {
		t.Fatalf("expected below_execute_min reason in detail, got %q", got)
	}
}

func TestBuildScanDetailShowsQueuedWhenJobsQueued(t *testing.T) {
	reasons := map[string]int{
		sovereignLowSuccessOpportunityReason: 2,
	}
	got := buildScanDetail(reasons, 0, 29, 5)
	if !strings.Contains(got, "Queued 5 job(s).") {
		t.Fatalf("expected queued base in detail, got %q", got)
	}
	if strings.Contains(got, "No jobs queued") {
		t.Fatalf("did not expect no_queue wording when jobs were queued, got %q", got)
	}
}

func TestPairFailureTTLAdaptsByReasonAndFailureCount(t *testing.T) {
	if got := pairFailureTTL("unknown failure", 10); got != pairFailTTL {
		t.Fatalf("expected unknown failures to preserve default ttl, got %s", got)
	}
	if got := pairFailureTTL("rpc error: code = Unknown desc = unable to find a path to destination", 1); got != 20*time.Minute {
		t.Fatalf("expected no-path base ttl 20m, got %s", got)
	}
	if got := pairFailureTTL("mpp shard: probe returned no amount", 2); got != 30*time.Minute {
		t.Fatalf("expected probe ttl with one backoff to be 30m, got %s", got)
	}
	if got := pairFailureTTL("no matching outgoing channel available", 8); got != pairFailTTLMax {
		t.Fatalf("expected repeated structural failure to cap at %s, got %s", pairFailTTLMax, got)
	}
	if pairFailTTLMax > rebalanceMaxCooldown {
		t.Fatalf("expected pair failure ttl cap <= max rebalance cooldown, got %s", pairFailTTLMax)
	}
}

func TestPermanentFailScoreDecaysAndWeightsFailureTypes(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	decayed := decayedPermanentFailScore(8, now.Add(-permanentFailScoreHalfLife), now)
	if decayed < 3.99 || decayed > 4.01 {
		t.Fatalf("expected one half-life to halve score to about 4, got %.4f", decayed)
	}
	next := nextPermanentFailScore(8, now.Add(-permanentFailScoreHalfLife), now, 1)
	if next < 4.99 || next > 5.01 {
		t.Fatalf("expected decayed score plus increment to be about 5, got %.4f", next)
	}
	if got := permanentFailScoreIncrement("rpc error: code = Unknown desc = unable to find a path to destination"); got != 1 {
		t.Fatalf("expected structural failure increment 1, got %.2f", got)
	}
	if got := permanentFailScoreIncrement("temporary_channel_failure"); got != 0.25 {
		t.Fatalf("expected temporary channel failure increment 0.25, got %.2f", got)
	}
	if got := permanentFailScoreIncrement("route fee exceeds limit"); got != 0 {
		t.Fatalf("expected fee-limit failure to avoid permanent score, got %.2f", got)
	}
}

func TestShouldSkipPairForRecentFailureHonorsSuccessResetAndAdaptiveTTL(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	stat := pairStat{
		LastFailAt:     now.Add(-10 * time.Minute),
		LastFailReason: "unable to find a path to destination",
		FailCount:      1,
	}
	if !shouldSkipPairForRecentFailure(stat, now) {
		t.Fatalf("expected recent no-path failure to be skipped")
	}

	stat.LastFailAt = now.Add(-25 * time.Minute)
	if shouldSkipPairForRecentFailure(stat, now) {
		t.Fatalf("did not expect expired no-path failure to be skipped")
	}

	stat.LastFailAt = now.Add(-10 * time.Minute)
	stat.LastSuccessAt = now.Add(-5 * time.Minute)
	if shouldSkipPairForRecentFailure(stat, now) {
		t.Fatalf("did not expect pair to be skipped after a newer success")
	}
}

func TestShouldSkipPairForRecentFailureUsesPermanentFailScoreTTL(t *testing.T) {
	// Score >= permanentFailScoreSkipThreshold (5) ativa o TTL extra do
	// permanent fail score (cap em permanentFailScoreTTLMax = 1h).
	// Pair TTL base para "unable to find a path" é 20min (failCount=1) — o
	// permanent score deve estender o skip além desse base.
	now := time.Unix(1_700_000_000, 0).UTC()
	stat := pairStat{
		LastFailAt:           now.Add(-30 * time.Minute),
		LastFailReason:       "unable to find a path to destination",
		FailCount:            1,
		PermanentFailScore:   5,
		PermanentFailUpdated: now,
	}
	if !shouldSkipPairForRecentFailure(stat, now) {
		t.Fatalf("expected permanent fail score to extend skip ttl beyond normal no-path ttl")
	}

	stat.LastFailAt = now.Add(-2 * time.Hour)
	if shouldSkipPairForRecentFailure(stat, now) {
		t.Fatalf("did not expect pair skip after permanent score ttl expires")
	}

	stat.LastFailAt = now.Add(-2 * time.Hour)
	stat.LastSuccessAt = now.Add(-1 * time.Minute)
	if shouldSkipPairForRecentFailure(stat, now) {
		t.Fatalf("did not expect permanent fail score to override a newer success")
	}
}

func TestIsStructuralRebalanceFailureNormalizesMppPrefix(t *testing.T) {
	if !isStructuralRebalanceFailure("mpp shard: rpc error: code = Unknown desc = unable to find a path to destination") {
		t.Fatalf("expected mpp no-path failure to be structural")
	}
	if !isStructuralRebalanceFailure("mpp structural failure") {
		t.Fatalf("expected mpp structural abort to be structural")
	}
	if !isStructuralRebalanceFailure("no route returned") {
		t.Fatalf("expected empty route result to be structural")
	}
	if isStructuralRebalanceFailure("route fee exceeds limit") {
		t.Fatalf("did not expect fee limit failure to be structural")
	}
}

func TestMissionControlStateExposesResetTelemetry(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	svc := &RebalanceService{
		lastMCResetAt:     now.Add(-time.Minute),
		lastMCResetReason: "auto",
		mcResetCount:      3,
	}

	state := svc.missionControlState(now)
	if state.LastMCResetAt != svc.lastMCResetAt.UTC().Format(time.RFC3339) {
		t.Fatalf("unexpected last reset timestamp %q", state.LastMCResetAt)
	}
	if state.LastMCResetReason != "auto" {
		t.Fatalf("unexpected reset reason %q", state.LastMCResetReason)
	}
	if state.MCResetCount != 3 {
		t.Fatalf("unexpected reset count %d", state.MCResetCount)
	}
	if state.MCResetCooldownSec != int64(mcResetCooldown/time.Second) {
		t.Fatalf("unexpected cooldown seconds %d", state.MCResetCooldownSec)
	}
	if state.MCResetCooldownRemainingSec != int64((mcResetCooldown-time.Minute)/time.Second) {
		t.Fatalf("unexpected remaining cooldown %d", state.MCResetCooldownRemainingSec)
	}
}

func TestShouldBlockPairForCurrentJobFailure(t *testing.T) {
	cases := []struct {
		reason string
		want   bool
	}{
		{"rpc error: code = Unknown desc = unable to find a path to destination", true},
		{"mpp shard: probe returned no amount", true},
		{"route failed: TEMPORARY_CHANNEL_FAILURE", true},
		{"route fee exceeds limit", false},
	}
	for _, tc := range cases {
		if got := shouldBlockPairForCurrentJobFailure(tc.reason); got != tc.want {
			t.Fatalf("shouldBlockPairForCurrentJobFailure(%q)=%v want %v", tc.reason, got, tc.want)
		}
	}
}

func TestHasRebalanceFallbackCandidateSkipsBlockedMppSources(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	sources := []RebalanceChannel{
		{ChannelID: 1},
		{ChannelID: 2},
		{ChannelID: 3},
	}
	sourceAvailable := map[uint64]int64{
		1: 100_000,
		2: 100_000,
		3: 100_000,
	}
	pairStats := map[uint64]pairStat{
		1: {
			LastFailAt:     now.Add(-time.Minute),
			LastFailReason: "mpp shard: unable to find a path to destination",
			FailCount:      1,
		},
	}
	currentJobBlockedPairs := map[uint64]struct{}{
		2: {},
	}

	if !hasRebalanceFallbackCandidate(sources, sourceAvailable, pairStats, currentJobBlockedPairs, true, 50_000, now) {
		t.Fatalf("expected unblocked source to allow legacy fallback")
	}

	currentJobBlockedPairs[3] = struct{}{}
	if hasRebalanceFallbackCandidate(sources, sourceAvailable, pairStats, currentJobBlockedPairs, true, 50_000, now) {
		t.Fatalf("did not expect fallback when all available sources are blocked or cooling down")
	}

	sourceAvailable[3] = 40_000
	delete(currentJobBlockedPairs, 3)
	if hasRebalanceFallbackCandidate(sources, sourceAvailable, pairStats, currentJobBlockedPairs, true, 50_000, now) {
		t.Fatalf("did not expect fallback when the only open source is below execute minimum")
	}
}

func TestShouldAbortMppStructuralFallbackRequiresDistinctSources(t *testing.T) {
	cases := []struct {
		name                     string
		succeededShards          int
		attemptedShards          int
		structuralFailureShards  int
		attemptedSources         int
		structuralFailureSources int
		want                     bool
	}{
		{
			name:                     "repeated shards from two sources do not abort",
			attemptedShards:          6,
			structuralFailureShards:  6,
			attemptedSources:         2,
			structuralFailureSources: 2,
			want:                     false,
		},
		{
			name:                     "three distinct sources do not abort",
			attemptedShards:          6,
			structuralFailureShards:  6,
			attemptedSources:         3,
			structuralFailureSources: 3,
			want:                     false,
		},
		{
			name:                     "four distinct structural sources abort",
			attemptedShards:          6,
			structuralFailureShards:  6,
			attemptedSources:         4,
			structuralFailureSources: 4,
			want:                     true,
		},
		{
			name:                     "succeeded shard preserves fallback",
			succeededShards:          1,
			attemptedShards:          6,
			structuralFailureShards:  5,
			attemptedSources:         4,
			structuralFailureSources: 4,
			want:                     false,
		},
		{
			name:                     "non structural shard majority preserves fallback",
			attemptedShards:          10,
			structuralFailureShards:  6,
			attemptedSources:         5,
			structuralFailureSources: 4,
			want:                     false,
		},
		{
			name:                     "non structural source majority preserves fallback",
			attemptedShards:          10,
			structuralFailureShards:  8,
			attemptedSources:         6,
			structuralFailureSources: 4,
			want:                     false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := shouldAbortMppStructuralFallback(tc.succeededShards, tc.attemptedShards, tc.structuralFailureShards, tc.attemptedSources, tc.structuralFailureSources)
			if got != tc.want {
				t.Fatalf("shouldAbortMppStructuralFallback()=%v want %v", got, tc.want)
			}
		})
	}
}

func TestFilterExecutableSourcesSkipsBelowExecuteMinimum(t *testing.T) {
	sources := []RebalanceChannel{
		{ChannelID: 1},
		{ChannelID: 2},
		{ChannelID: 3},
		{ChannelID: 4},
		{ChannelID: 5},
	}
	sourceAvailable := map[uint64]int64{
		1: 1_038,
		2: 6_406,
		3: 50_000,
		4: 250_000,
		5: 0,
	}

	got := filterExecutableSources(sources, sourceAvailable, 10_000)
	if len(got) != 2 {
		t.Fatalf("expected 2 executable sources, got %d", len(got))
	}
	if got[0].ChannelID != 3 || got[1].ChannelID != 4 {
		t.Fatalf("unexpected executable source order: %+v", got)
	}
}

func TestDelegatedFastPathSourceIDsStrictPaybackRequiresFullAmount(t *testing.T) {
	sources := []RebalanceChannel{
		{ChannelID: 1},
		{ChannelID: 2},
		{ChannelID: 3},
		{ChannelID: 4},
	}
	sourceAvailable := map[uint64]int64{
		1: 9_000,
		2: 40_000,
		3: 120_000,
		4: 250_000,
	}

	loose := delegatedFastPathSourceIDs(sources, sourceAvailable, 100_000, 10_000, false)
	if len(loose) != 3 || loose[0] != 2 || loose[1] != 3 || loose[2] != 4 {
		t.Fatalf("unexpected loose fast-path source ids: %+v", loose)
	}

	strict := delegatedFastPathSourceIDs(sources, sourceAvailable, 100_000, 10_000, true)
	if len(strict) != 2 || strict[0] != 3 || strict[1] != 4 {
		t.Fatalf("unexpected strict fast-path source ids: %+v", strict)
	}
}

func TestPreferredDelegatedFastPathSourceIDsRanksLowOpportunityFullSources(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	sources := []RebalanceChannel{
		{ChannelID: 1, PeerAlias: "expensive", LocalPct: 90, MaxSourceSat: 1_000_000, DrainRateSatPerHour: 500, SourceOpportunityCost: 10_000},
		{ChannelID: 2, PeerAlias: "full", LocalPct: 80, MaxSourceSat: 700_000, DrainRateSatPerHour: 10},
		{ChannelID: 3, PeerAlias: "moving", LocalPct: 70, MaxSourceSat: 600_000, DrainRateSatPerHour: 1_000},
		{ChannelID: 4, PeerAlias: "small", LocalPct: 85, MaxSourceSat: 250_000, DrainRateSatPerHour: 2_000},
	}
	sourceAvailable := map[uint64]int64{
		1: 1_000_000,
		2: 700_000,
		3: 600_000,
		4: 250_000,
	}

	got := preferredDelegatedFastPathSourceIDs(sources, sourceAvailable, nil, 200_000, 10_000, true, 3, now)
	want := []uint64{2, 3, 4}
	if len(got) != len(want) {
		t.Fatalf("expected %d preferred sources, got %+v", len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("unexpected preferred source order: got %+v want %+v", got, want)
		}
	}
}

func TestPreferredDelegatedFastPathSourceIDsPrioritizesRecentPairSuccess(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	sources := []RebalanceChannel{
		{ChannelID: 1, PeerAlias: "full", LocalPct: 90, MaxSourceSat: 1_000_000},
		{ChannelID: 2, PeerAlias: "proven", LocalPct: 60, MaxSourceSat: 500_000},
		{ChannelID: 3, PeerAlias: "failed", LocalPct: 95, MaxSourceSat: 1_200_000},
	}
	sourceAvailable := map[uint64]int64{
		1: 1_000_000,
		2: 500_000,
		3: 1_200_000,
	}
	pairStats := map[uint64]pairStat{
		2: {
			LastSuccessAt:    now.Add(-10 * time.Minute),
			SuccessAmountSat: 400_000,
			SuccessFeePpm:    100,
			SuccessCount:     2,
		},
		3: {
			LastFailAt:     now.Add(-5 * time.Minute),
			LastFailReason: "unable to find a path to destination",
		},
	}

	got := preferredDelegatedFastPathSourceIDs(sources, sourceAvailable, pairStats, 400_000, 10_000, true, 3, now)
	if len(got) != 3 {
		t.Fatalf("expected 3 preferred sources, got %+v", got)
	}
	if got[0] != 2 {
		t.Fatalf("expected recent proven source first, got %+v", got)
	}
	if got[2] != 3 {
		t.Fatalf("expected recent failed source last, got %+v", got)
	}
}

func TestHasPreferredFastPathRouteProofRequiresRecentUsableSuccess(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	sourceIDs := []uint64{1, 2, 3}
	pairStats := map[uint64]pairStat{
		1: {
			LastSuccessAt: now.Add(-pairSuccessTTL - time.Minute),
		},
		2: {
			LastSuccessAt: now.Add(-10 * time.Minute),
			LastFailAt:    now.Add(-5 * time.Minute),
		},
	}
	if hasPreferredFastPathRouteProof(pairStats, sourceIDs, now) {
		t.Fatalf("did not expect stale or superseded pair success to enable preferred fast-path")
	}

	pairStats[3] = pairStat{
		LastSuccessAt: now.Add(-10 * time.Minute),
		LastFailAt:    now.Add(-20 * time.Minute),
	}
	if !hasPreferredFastPathRouteProof(pairStats, sourceIDs, now) {
		t.Fatalf("expected recent pair success to enable preferred fast-path")
	}
	if hasPreferredFastPathRouteProof(pairStats, []uint64{1, 2}, now) {
		t.Fatalf("did not expect route proof from an ineligible source to enable preferred fast-path")
	}
}

func TestTargetCooldownProbeHelpers(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	if !shouldRunTargetCooldownProbe(time.Time{}, now) {
		t.Fatalf("expected missing last auto time to allow cooldown probe")
	}
	if shouldRunTargetCooldownProbe(now.Add(-targetCooldownProbeInterval+time.Second), now) {
		t.Fatalf("did not expect cooldown probe before interval")
	}
	if !shouldRunTargetCooldownProbe(now.Add(-targetCooldownProbeInterval-time.Second), now) {
		t.Fatalf("expected cooldown probe after interval")
	}
	if shouldRunTargetCooldownProbeAfter(now.Add(-targetCooldownProbeBackoffInterval+time.Second), now, targetCooldownProbeBackoffInterval) {
		t.Fatalf("did not expect cooldown probe before backoff interval")
	}
	if !shouldRunTargetCooldownProbeAfter(now.Add(-targetCooldownProbeBackoffInterval-time.Second), now, targetCooldownProbeBackoffInterval) {
		t.Fatalf("expected cooldown probe after backoff interval")
	}

	cfg := RebalanceConfig{MinSplitEnabled: true, MinProbeSat: 5_000, MinExecuteSat: 50_000, MinAmountSat: 10_000}
	if got := rebalanceCooldownProbeAmount(250_000, cfg); got != 50_000 {
		t.Fatalf("expected cooldown probe to use execute minimum, got %d", got)
	}
	if got := rebalanceCooldownProbeAmount(30_000, cfg); got != 30_000 {
		t.Fatalf("expected cooldown probe to cap at target amount, got %d", got)
	}
}

func TestTargetCooldownProbeIntervalBacksOffStrongFailurePressure(t *testing.T) {
	if got := targetCooldownProbeIntervalForStats(recentCooldownStat{}, recentCooldownStat{}, recentCooldownStat{}, recentCooldownStat{}); got != targetCooldownProbeInterval {
		t.Fatalf("expected base probe interval, got %v", got)
	}
	failed := recentCooldownStat{
		Attempts: targetFailedCooldownMinFailures,
		Failures: targetFailedCooldownMinFailures,
	}
	if got := targetCooldownProbeIntervalForStats(recentCooldownStat{}, recentCooldownStat{}, failed, recentCooldownStat{}); got != targetCooldownProbeBackoffInterval {
		t.Fatalf("expected backed-off probe interval for failed target pressure, got %v", got)
	}
	distinct := recentCooldownStat{DistinctSources: targetDistinctSourceMinFailures}
	if got := targetCooldownProbeIntervalForStats(recentCooldownStat{}, recentCooldownStat{}, recentCooldownStat{}, distinct); got != targetCooldownProbeBackoffInterval {
		t.Fatalf("expected backed-off probe interval for distinct source pressure, got %v", got)
	}
}

func TestCooldownProbeSemaphoreIsSingleSlotAndIndependent(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	svc.stop = make(chan struct{})

	if !svc.cooldownProbeSlotAvailable() {
		t.Fatalf("expected empty cooldown probe slot to be available")
	}
	if !svc.acquireCooldownProbeSem(context.Background()) {
		t.Fatalf("expected first cooldown probe acquire to succeed")
	}
	if svc.cooldownProbeSlotAvailable() {
		t.Fatalf("did not expect cooldown probe slot to remain available")
	}
	if svc.acquireCooldownProbeSem(context.Background()) {
		t.Fatalf("did not expect second cooldown probe acquire to succeed")
	}

	svc.releaseCooldownProbeSem()
	if !svc.acquireCooldownProbeSem(context.Background()) {
		t.Fatalf("expected cooldown probe acquire after release to succeed")
	}
	svc.releaseCooldownProbeSem()
}

func TestBuildAndOrderRebalanceCandidatesBacksOffCooldownProbe(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	cfg := defaultRebalanceConfig()
	cfg.MinSplitEnabled = true
	cfg.MinExecuteSat = 10_000
	cfg.MinAmountSat = 50_000
	cfg.CooldownProbeEnabled = true

	input := rebalanceAutoScanCandidateInput{
		Channels: []RebalanceChannel{{
			ChannelID:         1,
			ChannelPoint:      "abc:0",
			PeerAlias:         "target",
			TargetAmountSat:   100_000,
			TargetOutboundPct: 20,
			EligibleAsTarget:  true,
		}},
		Settings: map[uint64]channelSetting{
			1: {AutoEnabled: true},
		},
		Cfg:              cfg,
		ScanAt:           now,
		LastAutoByTarget: map[uint64]time.Time{1: now.Add(-30 * time.Minute)},
		TargetFailedCooldowns: map[uint64]recentCooldownStat{
			1: {
				Attempts:      targetFailedCooldownMinFailures,
				Failures:      targetFailedCooldownMinFailures,
				LastAttemptAt: now.Add(-5 * time.Minute),
			},
		},
	}

	plan := buildAndOrderRebalanceCandidates(input)
	if len(plan.Candidates) != 0 {
		t.Fatalf("expected cooldown probe to stay backed off, got %d candidates", len(plan.Candidates))
	}
	if plan.SkipReasons["target_cooldown_probe_backoff"] != 1 {
		t.Fatalf("expected probe backoff skip reason, got %+v", plan.SkipReasons)
	}

	input.LastAutoByTarget[1] = now.Add(-targetCooldownProbeBackoffInterval - time.Second)
	plan = buildAndOrderRebalanceCandidates(input)
	if len(plan.Candidates) != 1 || !plan.Candidates[0].CooldownProbe {
		t.Fatalf("expected backed-off probe after interval, got %+v", plan.Candidates)
	}
}

func TestBuildAndOrderRebalanceCandidatesSkipsCooldownProbeWhenDisabled(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	cfg := defaultRebalanceConfig()
	cfg.MinSplitEnabled = true
	cfg.MinExecuteSat = 10_000
	cfg.MinAmountSat = 50_000
	cfg.CooldownProbeEnabled = false

	input := rebalanceAutoScanCandidateInput{
		Channels: []RebalanceChannel{{
			ChannelID:         1,
			ChannelPoint:      "abc:0",
			PeerAlias:         "target",
			TargetAmountSat:   100_000,
			TargetOutboundPct: 20,
			EligibleAsTarget:  true,
		}},
		Settings: map[uint64]channelSetting{
			1: {AutoEnabled: true},
		},
		Cfg:              cfg,
		ScanAt:           now,
		LastAutoByTarget: map[uint64]time.Time{1: now.Add(-2 * time.Hour)},
		TargetFailedCooldowns: map[uint64]recentCooldownStat{
			1: {
				Attempts:      targetFailedCooldownMinFailures,
				Failures:      targetFailedCooldownMinFailures,
				LastAttemptAt: now.Add(-5 * time.Minute),
			},
		},
	}

	plan := buildAndOrderRebalanceCandidates(input)
	if len(plan.Candidates) != 0 {
		t.Fatalf("expected disabled cooldown probe to produce no candidates, got %d", len(plan.Candidates))
	}
	if plan.SkipReasons["target_cooldown"] != 1 {
		t.Fatalf("expected target_cooldown skip when probes are disabled, got %+v", plan.SkipReasons)
	}
}

func TestBuildAndOrderRebalanceCandidatesCanIncludeManualRestartTargets(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	cfg := defaultRebalanceConfig()
	cfg.ROIMin = 0
	cfg.MinSplitEnabled = true
	cfg.MinExecuteSat = 10_000
	cfg.MinAmountSat = 50_000

	channels := []RebalanceChannel{
		{
			ChannelID:         1,
			ChannelPoint:      "auto:0",
			PeerAlias:         "auto",
			CapacitySat:       1_000_000,
			LocalBalanceSat:   100_000,
			OutgoingFeePpm:    1_000,
			TargetAmountSat:   100_000,
			TargetOutboundPct: 20,
			EligibleAsTarget:  true,
			Revenue7dSat:      10_000,
		},
		{
			ChannelID:         2,
			ChannelPoint:      "manual:0",
			PeerAlias:         "manual",
			CapacitySat:       1_000_000,
			LocalBalanceSat:   100_000,
			OutgoingFeePpm:    1_000,
			TargetAmountSat:   100_000,
			TargetOutboundPct: 20,
			EligibleAsTarget:  true,
			Revenue7dSat:      10_000,
		},
	}
	settings := map[uint64]channelSetting{
		1: {AutoEnabled: true},
		2: {ManualRestartEnabled: true},
	}

	plan := buildAndOrderRebalanceCandidates(rebalanceAutoScanCandidateInput{
		Channels: channels,
		Settings: settings,
		Cfg:      cfg,
		ScanAt:   now,
	})
	if len(plan.Candidates) != 1 || plan.Candidates[0].Channel.ChannelID != 1 {
		t.Fatalf("expected only auto-enabled target by default, got %+v", plan.Candidates)
	}

	plan = buildAndOrderRebalanceCandidates(rebalanceAutoScanCandidateInput{
		Channels:                    channels,
		Settings:                    settings,
		Cfg:                         cfg,
		ScanAt:                      now,
		IncludeManualRestartTargets: true,
	})
	if len(plan.Candidates) != 2 {
		t.Fatalf("expected auto and manual-restart targets, got %+v", plan.Candidates)
	}
	seen := map[uint64]bool{}
	for _, candidate := range plan.Candidates {
		seen[candidate.Channel.ChannelID] = true
	}
	if !seen[1] || !seen[2] {
		t.Fatalf("expected candidates for channels 1 and 2, got %+v", plan.Candidates)
	}
}

func TestBuildAndOrderRebalanceCandidatesCanDisableCooldownProbePerPlan(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	cfg := defaultRebalanceConfig()
	cfg.MinSplitEnabled = true
	cfg.MinExecuteSat = 10_000
	cfg.MinAmountSat = 50_000
	cfg.CooldownProbeEnabled = true

	input := rebalanceAutoScanCandidateInput{
		Channels: []RebalanceChannel{{
			ChannelID:         1,
			ChannelPoint:      "abc:0",
			PeerAlias:         "target",
			TargetAmountSat:   100_000,
			TargetOutboundPct: 20,
			EligibleAsTarget:  true,
		}},
		Settings: map[uint64]channelSetting{
			1: {AutoEnabled: true},
		},
		Cfg:                  cfg,
		ScanAt:               now,
		LastAutoByTarget:     map[uint64]time.Time{1: now.Add(-targetCooldownProbeBackoffInterval - time.Second)},
		DisableCooldownProbe: true,
		TargetFailedCooldowns: map[uint64]recentCooldownStat{
			1: {
				Attempts:      targetFailedCooldownMinFailures,
				Failures:      targetFailedCooldownMinFailures,
				LastAttemptAt: now.Add(-5 * time.Minute),
			},
		},
	}

	plan := buildAndOrderRebalanceCandidates(input)
	if len(plan.Candidates) != 0 {
		t.Fatalf("expected per-plan cooldown probe disable to produce no candidates, got %+v", plan.Candidates)
	}
	if plan.SkipReasons["target_cooldown"] != 1 {
		t.Fatalf("expected target_cooldown skip when plan disables probes, got %+v", plan.SkipReasons)
	}

	input.DisableCooldownProbe = false
	plan = buildAndOrderRebalanceCandidates(input)
	if len(plan.Candidates) != 1 || !plan.Candidates[0].CooldownProbe {
		t.Fatalf("expected normal cooldown probe when plan allows probes, got %+v", plan.Candidates)
	}
}

func TestExecuteSovereignAutopilotShadowRecordsWouldQueueAndSkips(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 50

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{
		{
			Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "low:0", PeerAlias: "low", TargetAmountSat: 100_000},
			ExpectedGainSat:  120,
			EstimatedCostSat: 100,
			Score:            20,
		},
		{
			Channel:          RebalanceChannel{ChannelID: 2, ChannelPoint: "good:0", PeerAlias: "good", TargetAmountSat: 100_000},
			ExpectedGainSat:  300,
			EstimatedCostSat: 100,
			Score:            200,
		},
		{
			Channel:          RebalanceChannel{ChannelID: 3, ChannelPoint: "cap:0", PeerAlias: "cap", TargetAmountSat: 100_000},
			ExpectedGainSat:  500,
			EstimatedCostSat: 100,
			Score:            400,
		},
	}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), false)
	if result.Status != "sovereign_shadow" {
		t.Fatalf("expected shadow status, got %q", result.Status)
	}
	if result.Selected != 1 || result.ExpectedProfitSat != 200 {
		t.Fatalf("expected one selected decision with 200 sat expected profit, got selected=%d profit=%d", result.Selected, result.ExpectedProfitSat)
	}
	if len(result.Decisions) != 3 {
		t.Fatalf("expected 3 decisions, got %d", len(result.Decisions))
	}
	if result.Decisions[0].Reason != "expected_profit_below_min" {
		t.Fatalf("expected first decision below min profit, got %+v", result.Decisions[0])
	}
	if !result.Decisions[1].Selected || result.Decisions[1].Reason != "would_queue" {
		t.Fatalf("expected second decision to be a shadow queue, got %+v", result.Decisions[1])
	}
	if result.Decisions[2].Reason != "cycle_limit" {
		t.Fatalf("expected third decision to be cycle-limited, got %+v", result.Decisions[2])
	}
}

func TestExecuteSovereignAutopilotSkipsLowSuccessOnlyWhenProfitIsLow(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 50

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{
		{
			Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "dead:0", PeerAlias: "dead", TargetAmountSat: 100_000},
			ExpectedGainSat:  700,
			EstimatedCostSat: 500,
			Score:            200,
			PairStats: rebalanceTargetPairStats{
				Attempts:  sovereignLowSuccessMinAttempts,
				Successes: 0,
				Failures:  sovereignLowSuccessMinAttempts,
			},
		},
		{
			Channel:          RebalanceChannel{ChannelID: 2, ChannelPoint: "healthy:0", PeerAlias: "healthy", TargetAmountSat: 100_000},
			ExpectedGainSat:  200,
			EstimatedCostSat: 100,
			Score:            100,
			PairStats: rebalanceTargetPairStats{
				Attempts:  100,
				Successes: 5,
				Failures:  95,
			},
		},
	}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), false)
	if result.Selected != 1 {
		t.Fatalf("expected one selected decision, got %d", result.Selected)
	}
	if result.Decisions[0].Reason != sovereignLowSuccessOpportunityReason {
		t.Fatalf("expected low success history skip, got %+v", result.Decisions[0])
	}
	if !result.Decisions[1].Selected || result.Decisions[1].Reason != "would_queue" {
		t.Fatalf("expected healthier candidate selected, got %+v", result.Decisions[1])
	}
}

func TestExecuteSovereignAutopilotAllowsLowSuccessHighProfit(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 80

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{{
		Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "high-profit:0", PeerAlias: "high-profit", TargetAmountSat: 1_000_000},
		ExpectedGainSat:  6_000,
		EstimatedCostSat: 500,
		Score:            5_500,
		PairStats: rebalanceTargetPairStats{
			Attempts:  sovereignLowSuccessMinAttempts,
			Successes: 0,
			Failures:  sovereignLowSuccessMinAttempts,
		},
	}}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), false)
	if result.Selected != 1 {
		t.Fatalf("expected high-profit low-success candidate selected, got %d", result.Selected)
	}
	if !result.Decisions[0].Selected || result.Decisions[0].Reason != "would_queue" {
		t.Fatalf("expected high-profit low-success opportunity to remain eligible, got %+v", result.Decisions[0])
	}
}

// Production regression: N21 channel had 2017 attempts and 0 successes but
// the autopilot was still selecting it because the conditional profit/cost
// ratio (347/57 ≈ 6.09) cleared the 3.0x very-weak threshold. With a
// success rate of 0 the expected value of attempting is negative regardless
// of conditional profit, so the dead-zero-attempts guard must skip.
func TestExecuteSovereignAutopilotSkipsEmpiricallyDeadZeroSuccess(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 0

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{{
		Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "n21:0", PeerAlias: "n21", TargetAmountSat: 1_000_000},
		ExpectedGainSat:  404,
		EstimatedCostSat: 57,
		BudgetCostSat:    57,
		Score:            347,
		PairStats: rebalanceTargetPairStats{
			Attempts:  2017,
			Successes: 0,
			Failures:  2017,
		},
	}}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), false)
	if result.Selected != 0 {
		t.Fatalf("expected empirically dead channel skipped, got selected=%d", result.Selected)
	}
	if result.Decisions[0].Reason != sovereignLowSuccessOpportunityReason {
		t.Fatalf("expected low_success skip reason, got %+v", result.Decisions[0])
	}
}

// Production regression: JoyeuxNoeuel channel had 25927 attempts with only 2
// successes (0.0077%). Conditional ratio 8.83x cleared the very-weak 3.0x
// gate so it was queued. With rate well below 0.1% and >1000 attempts, the
// empirically-dead guard must skip.
func TestExecuteSovereignAutopilotSkipsEmpiricallyDeadBelowDeadRate(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 0

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{{
		Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "joyeux:0", PeerAlias: "joyeux", TargetAmountSat: 1_000_000},
		ExpectedGainSat:  728,
		EstimatedCostSat: 74,
		BudgetCostSat:    74,
		Score:            654,
		PairStats: rebalanceTargetPairStats{
			Attempts:  25927,
			Successes: 2,
			Failures:  25925,
		},
	}}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), false)
	if result.Selected != 0 {
		t.Fatalf("expected sub-deadRate channel skipped, got selected=%d", result.Selected)
	}
	if result.Decisions[0].Reason != sovereignLowSuccessOpportunityReason {
		t.Fatalf("expected low_success skip reason, got %+v", result.Decisions[0])
	}
}

func TestExecuteSovereignAutopilotRecentPositiveSignalPreventsLifetimeDeadBan(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 0

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{{
		Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "old-dead-now-selling:0", PeerAlias: "old-dead-now-selling", TargetAmountSat: 1_000_000},
		ExpectedGainSat:  728,
		EstimatedCostSat: 74,
		BudgetCostSat:    74,
		Score:            654,
		PairStats: rebalanceTargetPairStats{
			Attempts:                   25_927,
			Successes:                  2,
			Failures:                   25_925,
			RecentStatsLoaded:          true,
			RecentForwardSlowAmountSat: 750_000,
			RecentForwardSlowFeeSat:    1_200,
			RecentRealizedNetSlowSat:   1_100,
		},
	}}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), false)
	if result.Selected != 1 {
		t.Fatalf("expected recent positive signal not to hard-ban the candidate, got selected=%d decisions=%+v", result.Selected, result.Decisions)
	}
	if !result.Decisions[0].Selected || result.Decisions[0].Reason != "would_queue" {
		t.Fatalf("expected candidate selected once recent demand is positive, got %+v", result.Decisions[0])
	}
}

func TestExecuteSovereignAutopilotSkipsLifetimeDeadWhenRecentSampleInsufficient(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 50

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{{
		Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "rigel:0", PeerAlias: "Rigel", TargetAmountSat: 874_850},
		ExpectedGainSat:  647,
		EstimatedCostSat: 549,
		BudgetCostSat:    549,
		Score:            1,
		PairStats: rebalanceTargetPairStats{
			Attempts:          12_955,
			Successes:         3,
			Failures:          12_952,
			RecentStatsLoaded: true,
			RecentAttempts:    2,
			RecentFailures:    2,
		},
	}}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), false)
	if result.Selected != 0 {
		t.Fatalf("expected lifetime-dead candidate with thin recent sample skipped, got selected=%d decisions=%+v", result.Selected, result.Decisions)
	}
	if result.Decisions[0].Reason != sovereignLowSuccessOpportunityReason {
		t.Fatalf("expected low_success skip reason, got %+v", result.Decisions[0])
	}
}

func TestExecuteSovereignAutopilotRecentEmpiricalDeadIsCooldown(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 0
	scanAt := time.Date(2026, 5, 14, 20, 0, 0, 0, time.UTC)

	makePlan := func(lastFail time.Time) rebalanceAutoScanCandidatePlan {
		return rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{{
			Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "recent-dead:0", PeerAlias: "recent-dead", TargetAmountSat: 1_000_000},
			ExpectedGainSat:  6_000,
			EstimatedCostSat: 500,
			BudgetCostSat:    500,
			Score:            5_500,
			PairStats: rebalanceTargetPairStats{
				RecentStatsLoaded:   true,
				RecentAttempts:      sovereignRecentEmpiricalDeadMinJobs,
				RecentFailures:      sovereignRecentEmpiricalDeadMinJobs,
				RecentLastFailAt:    lastFail,
				RecentLastSuccessAt: time.Time{},
			},
		}}}
	}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, makePlan(scanAt.Add(-30*time.Minute)), scanAt, false)
	if result.Selected != 0 {
		t.Fatalf("expected active recent-dead cooldown to skip, got selected=%d", result.Selected)
	}
	if result.Decisions[0].Reason != sovereignLowSuccessOpportunityReason {
		t.Fatalf("expected low_success cooldown reason, got %+v", result.Decisions[0])
	}

	result = svc.executeSovereignAutopilot(context.Background(), cfg, nil, makePlan(scanAt.Add(-3*time.Hour)), scanAt, false)
	if result.Selected != 1 {
		t.Fatalf("expected recent-dead cooldown to expire and allow high-premium candidate, got selected=%d decisions=%+v", result.Selected, result.Decisions)
	}
	if !result.Decisions[0].Selected || result.Decisions[0].Reason != "would_queue" {
		t.Fatalf("expected candidate selected after cooldown expiry, got %+v", result.Decisions[0])
	}
}

func TestExecuteSovereignAutopilotRecentLowSuccessWeakPremiumStillSkips(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 0
	scanAt := time.Date(2026, 5, 14, 20, 0, 0, 0, time.UTC)

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{{
		Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "recent-low-success:0", PeerAlias: "recent-low-success", TargetAmountSat: 1_000_000},
		ExpectedGainSat:  700,
		EstimatedCostSat: 500,
		BudgetCostSat:    500,
		Score:            200,
		PairStats: rebalanceTargetPairStats{
			RecentStatsLoaded: true,
			RecentAttempts:    sovereignRecentLowSuccessMinJobs,
			RecentFailures:    sovereignRecentLowSuccessMinJobs,
			RecentLastFailAt:  scanAt.Add(-3 * time.Hour),
		},
	}}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, scanAt, false)
	if result.Selected != 0 {
		t.Fatalf("expected recent low-success weak premium skipped, got selected=%d", result.Selected)
	}
	if result.Decisions[0].Reason != sovereignLowSuccessOpportunityReason {
		t.Fatalf("expected low_success skip reason, got %+v", result.Decisions[0])
	}
}

func TestExecuteSovereignAutopilotAllowsLowSuccessWhenExpectedCostPremiumIsStrong(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 50

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{{
		Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "low-success-profitable:0", PeerAlias: "low-success-profitable", TargetAmountSat: 1_914_409},
		ExpectedGainSat:  5_870,
		EstimatedCostSat: 288,
		BudgetCostSat:    4_698,
		Score:            5_582,
		PairStats: rebalanceTargetPairStats{
			Attempts:  143_853,
			Successes: 227,
			Failures:  143_626,
		},
	}}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), false)
	if result.Selected != 1 {
		t.Fatalf("expected low-success candidate with strong expected-cost premium selected, got %d", result.Selected)
	}
	if !result.Decisions[0].Selected || result.Decisions[0].Reason != "would_queue" {
		t.Fatalf("expected low-success candidate to remain eligible, got %+v", result.Decisions[0])
	}
}

func TestExecuteSovereignAutopilotAllowsBudgetInefficientLowSuccessWhenBudgetUnlimited(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 50

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{{
		Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "budget-inefficient-low-success:0", PeerAlias: "budget-inefficient-low-success", TargetAmountSat: 1_914_409},
		ExpectedGainSat:  5_870,
		EstimatedCostSat: 288,
		BudgetCostSat:    40_000,
		Score:            5_582,
		PairStats: rebalanceTargetPairStats{
			Attempts:  143_853,
			Successes: 227,
			Failures:  143_626,
		},
	}}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), false)
	if result.Selected != 1 {
		t.Fatalf("expected budget-inefficient candidate to remain selectable with unlimited budget, got %d", result.Selected)
	}
	if !result.Decisions[0].Selected || result.Decisions[0].Reason != "would_queue" {
		t.Fatalf("expected budget efficiency to be a score penalty with unlimited budget, got %+v", result.Decisions[0])
	}
}

func TestExecuteSovereignAutopilotSkipsLowSuccessWhenProfitCostRatioIsWeak(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 100

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{
		{
			Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "big-but-weak:0", PeerAlias: "big-but-weak", TargetAmountSat: 1_000_000},
			ExpectedGainSat:  7_333,
			EstimatedCostSat: 3_352,
			Score:            3_981,
			PairStats: rebalanceTargetPairStats{
				Attempts:  100_000,
				Successes: 100,
				Failures:  99_900,
			},
		},
		{
			Channel:          RebalanceChannel{ChannelID: 2, ChannelPoint: "healthy:0", PeerAlias: "healthy", TargetAmountSat: 100_000},
			ExpectedGainSat:  300,
			EstimatedCostSat: 100,
			Score:            200,
			PairStats: rebalanceTargetPairStats{
				Attempts:  100,
				Successes: 5,
				Failures:  95,
			},
		},
	}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), false)
	if result.Selected != 1 {
		t.Fatalf("expected one selected decision, got %d", result.Selected)
	}
	if result.Decisions[0].Reason != sovereignLowSuccessOpportunityReason {
		t.Fatalf("expected weak percent return low-success skip, got %+v", result.Decisions[0])
	}
	if !result.Decisions[1].Selected || result.Decisions[1].Reason != "would_queue" {
		t.Fatalf("expected healthier candidate selected, got %+v", result.Decisions[1])
	}
}

func TestExecuteSovereignAutopilotAllowsLowSuccessBestAvailableBand(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 50
	cfg.SovereignLowSuccessMinProfitCostRatio = 0.70

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{{
		Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "best-available:0", PeerAlias: "best-available", TargetAmountSat: 100_000},
		ExpectedGainSat:  175,
		EstimatedCostSat: 100,
		BudgetCostSat:    100,
		Score:            75,
		PairStats: rebalanceTargetPairStats{
			Attempts:  1_000,
			Successes: 12,
			Failures:  988,
		},
	}}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), false)
	if result.Selected != 1 {
		t.Fatalf("expected best-available low-success candidate selected, got %d", result.Selected)
	}
	if !result.Decisions[0].Selected || result.Decisions[0].Reason != "would_queue" {
		t.Fatalf("expected best-available low-success candidate to remain eligible, got %+v", result.Decisions[0])
	}
}

func TestExecuteSovereignAutopilotAllowsBudgetInefficientModerateSuccessWhenBudgetUnlimited(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 100

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{
		{
			Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "budget-heavy:0", PeerAlias: "budget-heavy", TargetAmountSat: 1_216_284},
			ExpectedGainSat:  1_447,
			EstimatedCostSat: 1_081,
			BudgetCostSat:    2_500,
			Score:            366,
			PairStats: rebalanceTargetPairStats{
				Attempts:  100_000,
				Successes: 2_700,
				Failures:  97_300,
			},
		},
		{
			Channel:          RebalanceChannel{ChannelID: 2, ChannelPoint: "efficient:0", PeerAlias: "efficient", TargetAmountSat: 500_000},
			ExpectedGainSat:  900,
			EstimatedCostSat: 200,
			BudgetCostSat:    700,
			Score:            200,
			PairStats: rebalanceTargetPairStats{
				Attempts:  1_000,
				Successes: 30,
				Failures:  970,
			},
		},
	}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), false)
	if result.Selected != 1 {
		t.Fatalf("expected one selected decision, got %d", result.Selected)
	}
	if !result.Decisions[0].Selected || result.Decisions[0].Reason != "would_queue" {
		t.Fatalf("expected budget-heavy candidate to remain selectable with unlimited budget, got %+v", result.Decisions[0])
	}
	if result.Decisions[1].Reason != "cycle_limit" {
		t.Fatalf("expected efficient candidate to be cycle-limited after first selection, got %+v", result.Decisions[1])
	}
}

func TestHardBudgetEfficiencySkipStillAppliesWhenBudgetIsLimited(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = false
	cfg.SovereignBudgetEfficiencyMinRatio = 0.35

	stats := rebalanceTargetPairStats{
		Attempts:  100_000,
		Successes: 2_700,
		Failures:  97_300,
	}
	if !shouldHardSkipSovereignBudgetEfficiencyOpportunity(stats, 366, 2_500, cfg) {
		t.Fatalf("expected budget efficiency hard skip when daily budget is enforced")
	}

	cfg.BudgetUnlimited = true
	if shouldHardSkipSovereignBudgetEfficiencyOpportunity(stats, 366, 2_500, cfg) {
		t.Fatalf("did not expect budget efficiency hard skip with unlimited budget")
	}
}

func TestExecuteSovereignAutopilotAllowsBudgetInefficientHighSuccess(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 100

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{{
		Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "high-hit-rate:0", PeerAlias: "high-hit-rate", TargetAmountSat: 500_000},
		ExpectedGainSat:  600,
		EstimatedCostSat: 300,
		BudgetCostSat:    1_000,
		Score:            300,
		PairStats: rebalanceTargetPairStats{
			Attempts:  1_000,
			Successes: 100,
			Failures:  900,
		},
	}}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), false)
	if result.Selected != 1 {
		t.Fatalf("expected high-hit-rate budget-heavy candidate selected, got %d", result.Selected)
	}
	if !result.Decisions[0].Selected || result.Decisions[0].Reason != "would_queue" {
		t.Fatalf("expected high-hit-rate budget-heavy opportunity to remain eligible, got %+v", result.Decisions[0])
	}
}

func TestExecuteSovereignAutopilotSkipsRouteDeadLowProfit(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 50

	plan := rebalanceAutoScanCandidatePlan{EligibleSources: 37, Candidates: []rebalanceTarget{
		{
			Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "route-dead:0", PeerAlias: "route-dead", TargetAmountSat: 100_000},
			ExpectedGainSat:  700,
			EstimatedCostSat: 500,
			Score:            200,
			PairStats: rebalanceTargetPairStats{
				RecentStructuralFailures: 25,
			},
		},
		{
			Channel:          RebalanceChannel{ChannelID: 2, ChannelPoint: "healthy:0", PeerAlias: "healthy", TargetAmountSat: 100_000},
			ExpectedGainSat:  200,
			EstimatedCostSat: 100,
			Score:            100,
		},
	}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), false)
	if result.Selected != 1 {
		t.Fatalf("expected one selected decision, got %d", result.Selected)
	}
	if result.Decisions[0].Reason != sovereignRouteDeadOpportunityReason {
		t.Fatalf("expected route-dead opportunity skip, got %+v", result.Decisions[0])
	}
	if !result.Decisions[1].Selected || result.Decisions[1].Reason != "would_queue" {
		t.Fatalf("expected healthy candidate selected, got %+v", result.Decisions[1])
	}
}

func TestExecuteSovereignAutopilotAllowsRouteDeadHighProfit(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 50

	plan := rebalanceAutoScanCandidatePlan{EligibleSources: 37, Candidates: []rebalanceTarget{{
		Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "route-dead-high-profit:0", PeerAlias: "route-dead-high-profit", TargetAmountSat: 1_000_000},
		ExpectedGainSat:  6_000,
		EstimatedCostSat: 500,
		Score:            5_500,
		PairStats: rebalanceTargetPairStats{
			RecentStructuralFailures: 8,
		},
	}}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), false)
	if result.Selected != 1 {
		t.Fatalf("expected high-profit route-dead candidate selected, got %d", result.Selected)
	}
	if !result.Decisions[0].Selected || result.Decisions[0].Reason != "would_queue" {
		t.Fatalf("expected high-profit route-dead opportunity to remain eligible, got %+v", result.Decisions[0])
	}
}

func TestExecuteSovereignAutopilotSkipsSevereRouteDeadEvenWhenProfitRatioIsHigh(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 50

	plan := rebalanceAutoScanCandidatePlan{EligibleSources: 37, Candidates: []rebalanceTarget{
		{
			Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "severe-route-dead:0", PeerAlias: "severe-route-dead", TargetAmountSat: 1_000_000},
			ExpectedGainSat:  6_000,
			EstimatedCostSat: 500,
			Score:            5_500,
			PairStats: rebalanceTargetPairStats{
				RecentStructuralFailures: 25,
			},
		},
		{
			Channel:          RebalanceChannel{ChannelID: 2, ChannelPoint: "healthy:0", PeerAlias: "healthy", TargetAmountSat: 100_000},
			ExpectedGainSat:  300,
			EstimatedCostSat: 100,
			Score:            200,
		},
	}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), false)
	if result.Selected != 1 {
		t.Fatalf("expected one selected decision, got %d", result.Selected)
	}
	if result.Decisions[0].Reason != sovereignRouteDeadOpportunityReason {
		t.Fatalf("expected severe route-dead skip, got %+v", result.Decisions[0])
	}
	if !result.Decisions[1].Selected || result.Decisions[1].Reason != "would_queue" {
		t.Fatalf("expected healthy candidate selected, got %+v", result.Decisions[1])
	}
}

func TestExecuteSovereignAutopilotSkipsStructuralCooldownAndContinues(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 50
	scanAt := time.Now()

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{
		{
			Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "structural:0", PeerAlias: "structural", TargetAmountSat: 1_000_000},
			ExpectedGainSat:  5_000,
			EstimatedCostSat: 500,
			BudgetCostSat:    1_000,
			Score:            4_500,
			PairStats: rebalanceTargetPairStats{
				Attempts:  1_000,
				Successes: 50,
				Failures:  950,
			},
			StructuralCooldown: sovereignTargetStructuralCooldownStat{
				TargetChannelID:     1,
				Failures:            1,
				LastFailureAttempts: 40,
				LastFailureAt:       scanAt.Add(-90 * time.Minute),
			},
		},
		{
			Channel:          RebalanceChannel{ChannelID: 2, ChannelPoint: "next-best:0", PeerAlias: "next-best", TargetAmountSat: 100_000},
			ExpectedGainSat:  300,
			EstimatedCostSat: 100,
			BudgetCostSat:    200,
			Score:            200,
			PairStats: rebalanceTargetPairStats{
				Attempts:  1_000,
				Successes: 50,
				Failures:  950,
			},
		},
	}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, scanAt, false)
	if result.Selected != 1 {
		t.Fatalf("expected one selected decision, got %d", result.Selected)
	}
	if result.Decisions[0].Reason != sovereignTargetStructuralCooldownReason {
		t.Fatalf("expected structural cooldown skip, got %+v", result.Decisions[0])
	}
	if result.Decisions[0].RecentStructuralFailures != 40 {
		t.Fatalf("expected structural failure attempts to be visible, got %d", result.Decisions[0].RecentStructuralFailures)
	}
	if !result.Decisions[1].Selected || result.Decisions[1].Reason != "would_queue" {
		t.Fatalf("expected next candidate selected, got %+v", result.Decisions[1])
	}
}

func TestSovereignStructuralCooldownDurationProgresses(t *testing.T) {
	cfg := defaultRebalanceConfig()
	scanAt := time.Now()
	firstFailure := sovereignTargetStructuralCooldownStat{
		Failures:      1,
		LastFailureAt: scanAt.Add(-3 * time.Hour),
	}
	if shouldSkipSovereignTargetStructuralCooldown(firstFailure, cfg, scanAt) {
		t.Fatalf("expected first structural cooldown to expire after 3h")
	}
	repeatedFailure := sovereignTargetStructuralCooldownStat{
		Failures:      2,
		LastFailureAt: scanAt.Add(-3 * time.Hour),
	}
	if !shouldSkipSovereignTargetStructuralCooldown(repeatedFailure, cfg, scanAt) {
		t.Fatalf("expected repeated structural cooldown to remain active after 3h (default 6h)")
	}
}

func TestSovereignStructuralCooldownDurationHonorsConfig(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.SovereignStructuralCooldownRepeatHours = 2
	scanAt := time.Now()
	repeatedFailure := sovereignTargetStructuralCooldownStat{
		Failures:      2,
		LastFailureAt: scanAt.Add(-3 * time.Hour),
	}
	if shouldSkipSovereignTargetStructuralCooldown(repeatedFailure, cfg, scanAt) {
		t.Fatalf("expected repeated structural cooldown to expire after 3h when configured to 2h")
	}
	cfg.SovereignStructuralCooldownRepeatHours = 0 // 0 falls back to default 6h
	if !shouldSkipSovereignTargetStructuralCooldown(repeatedFailure, cfg, scanAt) {
		t.Fatalf("expected zero config to fall back to default 6h")
	}
}

func TestEstimateSovereignTargetCostUsesBudgetUntilHistoryReliable(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.RebalanceCostFloorPpm = 150
	amount := int64(1_000_000)
	budgetCost := int64(2_500)

	got := estimateSovereignTargetCost(amount, 100, amount/2, budgetCost, cfg)
	if got != budgetCost {
		t.Fatalf("expected conservative budget cost for unreliable history, got %d", got)
	}

	got = estimateSovereignTargetCost(amount, 100, amount, budgetCost, cfg)
	if got != 150 {
		t.Fatalf("expected historical/floor cost after reliable history, got %d", got)
	}
}

func TestShouldSkipSovereignUnsoldPaidLiquidity(t *testing.T) {
	cfg := defaultRebalanceConfig()
	now := time.Date(2026, 5, 15, 12, 0, 0, 0, time.UTC)
	stat := sovereignUnsoldLiquidityStat{
		CompletedAt:      now.Add(-3 * time.Hour),
		TargetAmountSat:  1_000_000,
		SentSat:          1_000_000,
		FeePaidSat:       1_000,
		ForwardAmountSat: 50_000,
		ForwardFeeSat:    100,
	}
	if !shouldSkipSovereignUnsoldPaidLiquidity(stat, cfg, now) {
		t.Fatalf("expected unsold paid liquidity to be skipped")
	}

	stat.ForwardAmountSat = 100_000
	if shouldSkipSovereignUnsoldPaidLiquidity(stat, cfg, now) {
		t.Fatalf("expected enough forwarded liquidity to clear cooldown")
	}

	stat.ForwardAmountSat = 0
	stat.ForwardFeeSat = 250
	if shouldSkipSovereignUnsoldPaidLiquidity(stat, cfg, now) {
		t.Fatalf("expected enough fee payback to clear cooldown")
	}

	stat.ForwardFeeSat = 0
	stat.CompletedAt = now.Add(-30 * time.Minute)
	if !shouldSkipSovereignUnsoldPaidLiquidity(stat, cfg, now) {
		t.Fatalf("expected fresh paid inventory to prevent immediate repeat purchases")
	}
}

func TestSovereignUnsoldPaidLiquiditySoftPenaltyAfterHardWindow(t *testing.T) {
	cfg := defaultRebalanceConfig()
	now := time.Date(2026, 5, 15, 12, 0, 0, 0, time.UTC)
	stat := sovereignUnsoldLiquidityStat{
		CompletedAt:     now.Add(-5 * time.Hour),
		TargetAmountSat: 1_000_000,
		SentSat:         500_000,
		FeePaidSat:      1_000,
	}
	if shouldSkipSovereignUnsoldPaidLiquidity(stat, cfg, now) {
		t.Fatalf("expected moderate unsold liquidity to become a score penalty after hard window")
	}
	multiplier := sovereignUnsoldPaidLiquidityScoreMultiplier(stat, cfg, now)
	if multiplier <= 0 || multiplier >= 1 {
		t.Fatalf("expected soft penalty multiplier between 0 and 1, got %f", multiplier)
	}

	severe := stat
	severe.SentSat = 900_000
	severe.CompletedAt = now.Add(-80 * time.Hour)
	if !shouldSkipSovereignUnsoldPaidLiquidity(severe, cfg, now) {
		t.Fatalf("expected severe large unsold fill with zero sale to remain hard skipped")
	}
}

func TestClassifySovereignTargetUsesFastAndSlowSellerWindows(t *testing.T) {
	cfg := defaultRebalanceConfig()

	slow := rebalanceTargetPairStats{
		RecentStatsLoaded:          true,
		RecentAttempts:             2,
		RecentSentSat:              1_000_000,
		RecentForward24hAmountSat:  100_000,
		RecentRealizedNet24hSat:    -200,
		RecentForwardSlowAmountSat: 650_000,
		RecentRealizedNetSlowSat:   2_000,
	}
	if got := classifySovereignTarget(slow, cfg); got != sovereignTargetClassSlowHighMargin {
		t.Fatalf("expected slow high-margin class, got %s", got)
	}

	fast := rebalanceTargetPairStats{
		RecentStatsLoaded:         true,
		RecentAttempts:            2,
		RecentSentSat:             1_000_000,
		RecentForward24hAmountSat: 600_000,
		RecentRealizedNet24hSat:   100,
	}
	if got := classifySovereignTarget(fast, cfg); got != sovereignTargetClassFastSeller {
		t.Fatalf("expected fast seller class, got %s", got)
	}

	cold := rebalanceTargetPairStats{
		RecentStatsLoaded: true,
		RecentAttempts:    sovereignRecentEmpiricalDeadMinJobs,
		RecentFailures:    sovereignRecentEmpiricalDeadMinJobs,
	}
	if got := classifySovereignTarget(cold, cfg); got != sovereignTargetClassColdOrDead {
		t.Fatalf("expected cold/dead class, got %s", got)
	}
}

func TestSovereignRealizedEconomicsScoreMultiplierRewardsAndPenalizes(t *testing.T) {
	good := rebalanceTargetPairStats{
		RecentSentJobs:         3,
		RecentSentSat:          3_000_000,
		RecentRebalanceFeeSat:  900,
		RecentForwardAmountSat: 2_400_000,
		RecentForwardFeeSat:    1_200,
		RecentRealizedNetSat:   300,
	}
	if got := sovereignRealizedEconomicsScoreMultiplier(good); got <= 1 {
		t.Fatalf("expected profitable sell-through to boost score, got %f", got)
	}

	poor := rebalanceTargetPairStats{
		RecentSentJobs:         3,
		RecentSentSat:          3_000_000,
		RecentRebalanceFeeSat:  900,
		RecentForwardAmountSat: 90_000,
		RecentForwardFeeSat:    50,
		RecentRealizedNetSat:   -850,
	}
	if got := sovereignRealizedEconomicsScoreMultiplier(poor); got >= 1 {
		t.Fatalf("expected poor sell-through/payback to penalize score, got %f", got)
	}

	sparsePoor := poor
	sparsePoor.RecentSentJobs = 1
	if got := sovereignRealizedEconomicsScoreMultiplier(sparsePoor); got <= sovereignRealizedEconomicsScoreMultiplier(poor) {
		t.Fatalf("expected sparse evidence to be penalized less aggressively, got %f", got)
	}
}

func TestApplySovereignRiskAdjustedScoresUsesRealizedEconomics(t *testing.T) {
	cfg := defaultRebalanceConfig()
	now := time.Date(2026, 5, 16, 12, 0, 0, 0, time.UTC)
	candidates := []rebalanceTarget{
		{
			Channel:          RebalanceChannel{ChannelID: 1, PeerAlias: "good"},
			ExpectedGainSat:  1_000,
			EstimatedCostSat: 200,
			BudgetCostSat:    200,
			ExpectedROI:      5,
			ExpectedROIValid: true,
			Score:            800,
			PairStats: rebalanceTargetPairStats{
				RecentStatsLoaded:      true,
				RecentAttempts:         3,
				RecentSuccesses:        3,
				RecentSentJobs:         3,
				RecentSentSat:          3_000_000,
				RecentRebalanceFeeSat:  900,
				RecentForwardAmountSat: 3_000_000,
				RecentForwardFeeSat:    1_200,
				RecentRealizedNetSat:   300,
			},
		},
		{
			Channel:          RebalanceChannel{ChannelID: 2, PeerAlias: "poor"},
			ExpectedGainSat:  1_000,
			EstimatedCostSat: 200,
			BudgetCostSat:    200,
			ExpectedROI:      5,
			ExpectedROIValid: true,
			Score:            800,
			PairStats: rebalanceTargetPairStats{
				RecentStatsLoaded:      true,
				RecentAttempts:         3,
				RecentSuccesses:        3,
				RecentSentJobs:         3,
				RecentSentSat:          3_000_000,
				RecentRebalanceFeeSat:  900,
				RecentForwardAmountSat: 0,
				RecentForwardFeeSat:    0,
				RecentRealizedNetSat:   -900,
			},
		},
	}

	applySovereignRiskAdjustedScores(candidates, cfg, now)
	if candidates[0].RealizedEconomicsMultiplier <= 1 {
		t.Fatalf("expected good realized economics multiplier > 1, got %f", candidates[0].RealizedEconomicsMultiplier)
	}
	if candidates[1].RealizedEconomicsMultiplier >= 1 {
		t.Fatalf("expected poor realized economics multiplier < 1, got %f", candidates[1].RealizedEconomicsMultiplier)
	}
	if candidates[0].Score <= candidates[1].Score {
		t.Fatalf("expected realized economics to rank good above poor, got good=%d poor=%d", candidates[0].Score, candidates[1].Score)
	}
}

func TestExecuteSovereignAutopilotSkipsUnsoldPaidLiquidityAndContinues(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 0
	scanAt := time.Date(2026, 5, 15, 12, 0, 0, 0, time.UTC)

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{
		{
			Channel:          RebalanceChannel{ChannelID: 1, ChannelPoint: "unsold:0", PeerAlias: "unsold", TargetAmountSat: 1_000_000},
			ExpectedGainSat:  2_000,
			EstimatedCostSat: 500,
			BudgetCostSat:    700,
			Score:            1_500,
			UnsoldLiquidity: sovereignUnsoldLiquidityStat{
				CompletedAt:     scanAt.Add(-3 * time.Hour),
				TargetAmountSat: 1_000_000,
				SentSat:         1_000_000,
				FeePaidSat:      500,
			},
		},
		{
			Channel:          RebalanceChannel{ChannelID: 2, ChannelPoint: "healthy:0", PeerAlias: "healthy", TargetAmountSat: 1_000_000},
			ExpectedGainSat:  800,
			EstimatedCostSat: 200,
			BudgetCostSat:    400,
			Score:            600,
		},
	}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, scanAt, false)
	if result.Selected != 1 {
		t.Fatalf("expected one selected decision, got %d", result.Selected)
	}
	if len(result.Decisions) < 2 {
		t.Fatalf("expected skip and selected decisions, got %+v", result.Decisions)
	}
	if result.Decisions[0].Reason != sovereignUnsoldPaidLiquidityReason {
		t.Fatalf("expected unsold paid liquidity skip, got %+v", result.Decisions[0])
	}
	if !result.Decisions[1].Selected || result.Decisions[1].Reason != "would_queue" {
		t.Fatalf("expected next candidate selected, got %+v", result.Decisions[1])
	}
}

func TestExecuteSovereignAutopilotContinuesPastDecisionDetailLimit(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	cfg.SovereignMinExpectedProfitSat = 50

	plan := rebalanceAutoScanCandidatePlan{Candidates: make([]rebalanceTarget, 0, scanSkipDetailLimit+1)}
	for i := 0; i < scanSkipDetailLimit; i++ {
		plan.Candidates = append(plan.Candidates, rebalanceTarget{
			Channel:          RebalanceChannel{ChannelID: uint64(i + 1), ChannelPoint: fmt.Sprintf("low-%d:0", i), PeerAlias: fmt.Sprintf("low-%d", i), TargetAmountSat: 100_000},
			ExpectedGainSat:  120,
			EstimatedCostSat: 100,
			Score:            int64(1_000 - i),
		})
	}
	plan.Candidates = append(plan.Candidates, rebalanceTarget{
		Channel:          RebalanceChannel{ChannelID: 999, ChannelPoint: "good:0", PeerAlias: "good", TargetAmountSat: 100_000},
		ExpectedGainSat:  300,
		EstimatedCostSat: 100,
		Score:            1,
	})

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), false)
	if result.Selected != 1 {
		t.Fatalf("expected candidate after detail cap to be selected, got %d", result.Selected)
	}
	if result.ExpectedProfitSat != 200 {
		t.Fatalf("expected selected profit 200 sats, got %d", result.ExpectedProfitSat)
	}
	foundSelected := false
	for _, decision := range result.Decisions {
		if decision.ChannelID == 999 && decision.Selected {
			foundSelected = true
			break
		}
	}
	if !foundSelected {
		t.Fatalf("expected selected decision after detail cap to be retained, got %+v", result.Decisions)
	}
}

func TestExecuteSovereignAutopilotLiveKeepsBudgetExhaustedStatus(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = false
	cfg.MinSplitEnabled = true
	cfg.MinExecuteSat = 10_000
	cfg.SovereignMaxJobsPerCycle = 2

	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{{
		Channel: RebalanceChannel{
			ChannelID:       1,
			ChannelPoint:    "budget:0",
			PeerAlias:       "budget",
			TargetAmountSat: 100_000,
			OutgoingFeePpm:  1_000,
		},
		ExpectedGainSat: 1_000,
		Score:           1_000,
	}}}

	result := svc.executeSovereignAutopilot(context.Background(), cfg, nil, plan, time.Now(), true)
	if result.Status != "budget_exhausted" {
		t.Fatalf("expected budget_exhausted status, got %q", result.Status)
	}
	if result.Selected != 0 {
		t.Fatalf("expected no selected decisions, got %d", result.Selected)
	}
	if result.SkipReasons["budget_too_low"] == 0 && result.SkipReasons["budget_below_min"] == 0 {
		t.Fatalf("expected budget skip reason, got %+v", result.SkipReasons)
	}
}

func TestShouldCooldownRecentFailuresRequiresRecentFailurePressure(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	stat := recentCooldownStat{
		Attempts:      25,
		Failures:      25,
		Successes:     0,
		LastAttemptAt: now.Add(-5 * time.Minute),
	}
	if !shouldCooldownRecentFailures(stat, 25, 0, now) {
		t.Fatalf("expected recent high-failure stat to enter cooldown")
	}

	stat.Attempts = 24
	if shouldCooldownRecentFailures(stat, 25, 0, now) {
		t.Fatalf("did not expect cooldown below attempt threshold")
	}

	stat.Attempts = 25
	stat.Successes = 1
	if shouldCooldownRecentFailures(stat, 25, 0, now) {
		t.Fatalf("did not expect cooldown above success threshold")
	}

	stat.Successes = 0
	stat.LastAttemptAt = now.Add(-recentCooldownTTL - time.Second)
	if shouldCooldownRecentFailures(stat, 25, 0, now) {
		t.Fatalf("did not expect expired failure pressure to remain in cooldown")
	}
}

func TestShouldCooldownRecentFailuresOnlySuccessAfterFailureResets(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	stat := recentCooldownStat{
		Attempts:      5,
		Failures:      5,
		Successes:     1,
		LastAttemptAt: now.Add(-5 * time.Minute),
		LastFailureAt: now.Add(-5 * time.Minute),
		LastSuccessAt: now.Add(-20 * time.Minute),
	}
	if !shouldCooldownRecentFailures(stat, 5, 0, now) {
		t.Fatalf("expected success before the latest failure to keep cooldown active")
	}

	stat.LastSuccessAt = now.Add(-2 * time.Minute)
	if shouldCooldownRecentFailures(stat, 5, 0, now) {
		t.Fatalf("did not expect cooldown after a newer success")
	}
}

func TestShouldCooldownTargetRecentFailuresIncludesNoAttemptJobs(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	noAttempt := recentCooldownStat{
		Attempts:      targetNoAttemptCooldownMinFailures,
		Failures:      targetNoAttemptCooldownMinFailures,
		LastAttemptAt: now.Add(-5 * time.Minute),
	}
	if !shouldCooldownTargetRecentFailures(recentCooldownStat{}, noAttempt, recentCooldownStat{}, recentCooldownStat{}, now) {
		t.Fatalf("expected repeated no-attempt target failures to trigger target cooldown")
	}

	noAttempt.Successes = 1
	if shouldCooldownTargetRecentFailures(recentCooldownStat{}, noAttempt, recentCooldownStat{}, recentCooldownStat{}, now) {
		t.Fatalf("did not expect no-attempt cooldown after a recent target success")
	}

	noAttempt.Successes = 0
	noAttempt.LastAttemptAt = now.Add(-recentCooldownTTL - time.Second)
	if shouldCooldownTargetRecentFailures(recentCooldownStat{}, noAttempt, recentCooldownStat{}, recentCooldownStat{}, now) {
		t.Fatalf("did not expect expired no-attempt target failures to keep target in cooldown")
	}
}

func TestShouldCooldownTargetRecentFailuresIncludesAllSourcesFailedJobs(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	failed := recentCooldownStat{
		Attempts:      targetFailedCooldownMinFailures,
		Failures:      targetFailedCooldownMinFailures,
		LastAttemptAt: now.Add(-5 * time.Minute),
	}
	if !shouldCooldownTargetRecentFailures(recentCooldownStat{}, recentCooldownStat{}, failed, recentCooldownStat{}, now) {
		t.Fatalf("expected repeated all-sources-failed jobs to trigger target cooldown")
	}

	failed.Attempts = targetFailedCooldownMinFailures - 1
	failed.Failures = failed.Attempts
	if shouldCooldownTargetRecentFailures(recentCooldownStat{}, recentCooldownStat{}, failed, recentCooldownStat{}, now) {
		t.Fatalf("did not expect all-sources-failed cooldown below failure threshold")
	}

	failed.Attempts = targetFailedCooldownMinFailures
	failed.Failures = targetFailedCooldownMinFailures
	failed.Successes = 1
	if shouldCooldownTargetRecentFailures(recentCooldownStat{}, recentCooldownStat{}, failed, recentCooldownStat{}, now) {
		t.Fatalf("did not expect all-sources-failed cooldown after a recent target success")
	}
}

func TestShouldCooldownTargetRecentFailuresIncludesDistinctSourceFailures(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	distinct := recentCooldownStat{
		Attempts:        targetDistinctSourceMinFailures,
		Failures:        targetDistinctSourceMinFailures,
		DistinctSources: targetDistinctSourceMinFailures,
		LastFailureAt:   now.Add(-5 * time.Minute),
	}
	if !shouldCooldownTargetRecentFailures(recentCooldownStat{}, recentCooldownStat{}, recentCooldownStat{}, distinct, now) {
		t.Fatalf("expected distinct source structural failures to trigger target cooldown")
	}

	distinct.DistinctSources = targetDistinctSourceMinFailures - 1
	if shouldCooldownTargetRecentFailures(recentCooldownStat{}, recentCooldownStat{}, recentCooldownStat{}, distinct, now) {
		t.Fatalf("did not expect distinct source cooldown below source threshold")
	}

	distinct.DistinctSources = targetDistinctSourceMinFailures
	distinct.LastSuccessAt = now.Add(-2 * time.Minute)
	if shouldCooldownTargetRecentFailures(recentCooldownStat{}, recentCooldownStat{}, recentCooldownStat{}, distinct, now) {
		t.Fatalf("did not expect distinct source cooldown after a newer target success")
	}
}

func TestNormalizeRebalanceConfigClampsMppBounds(t *testing.T) {
	cfg := RebalanceConfig{
		MppMaxShards:       99,
		MppParallelism:     99,
		MppMinShardSat:     1,
		MppRoundTimeoutSec: 1,
	}
	got := normalizeRebalanceConfig(cfg)
	if got.MppMaxShards != 20 {
		t.Fatalf("expected MppMaxShards clamped to 20, got %d", got.MppMaxShards)
	}
	if got.MppParallelism != got.MppMaxShards {
		t.Fatalf("expected MppParallelism clamped to MppMaxShards=%d, got %d", got.MppMaxShards, got.MppParallelism)
	}
	if got.MppRoundTimeoutSec != 1 {
		t.Fatalf("expected positive MppRoundTimeoutSec preserved, got %d", got.MppRoundTimeoutSec)
	}
}

func TestNormalizeRebalanceConfigNormalizesBudgetAndManualReserveModes(t *testing.T) {
	cfg := RebalanceConfig{
		BudgetMode:           "weird",
		ManualReserveEnabled: true,
		ManualReserveMode:    "odd",
		ManualReserveValue:   -15,
	}
	got := normalizeRebalanceConfig(cfg)
	if got.BudgetMode != rebalanceBudgetModeRevenue24hPct {
		t.Fatalf("expected budget mode fallback=%q, got %q", rebalanceBudgetModeRevenue24hPct, got.BudgetMode)
	}
	if got.ManualReserveMode != rebalanceManualReserveModeFixedSat {
		t.Fatalf("expected manual reserve mode fallback=%q, got %q", rebalanceManualReserveModeFixedSat, got.ManualReserveMode)
	}
	if got.ManualReserveValue != 0 {
		t.Fatalf("expected manual reserve value clamped to 0, got %v", got.ManualReserveValue)
	}
}

func TestComputeDailyBudgetFromRevenueHybrid(t *testing.T) {
	cfg := RebalanceConfig{
		DailyBudgetPct: 50,
		BudgetMode:     rebalanceBudgetModeHybridRevenue,
	}
	total, base, shortTerm := computeDailyBudgetFromRevenue(cfg, 1000, 2000)
	if base != 1000 {
		t.Fatalf("expected base budget 1000, got %d", base)
	}
	if shortTerm != 500 {
		t.Fatalf("expected short-term budget 500, got %d", shortTerm)
	}
	if total != 850 {
		t.Fatalf("expected hybrid total budget 850, got %d", total)
	}
}

func TestComputeRemainingForAutoRespectsManualReserve(t *testing.T) {
	remainingTotal := computeRemainingTotalBudget(1000, 400)
	remainingForAuto := computeRemainingForAuto(1000, 300, 400, 300, false)
	if remainingTotal != 600 {
		t.Fatalf("expected remaining total 600, got %d", remainingTotal)
	}
	if remainingForAuto != 400 {
		t.Fatalf("expected remaining for auto 400, got %d", remainingForAuto)
	}
}

func TestComputeRemainingForAutoUsesAutoSpendCap(t *testing.T) {
	remainingForAuto := computeRemainingForAuto(1000, 850, 850, 300, false)
	if remainingForAuto != 0 {
		t.Fatalf("expected remaining for auto 0 when auto spend exceeds auto cap, got %d", remainingForAuto)
	}
}

func TestComputeRemainingForAutoUsesTotalSpendWhenBudgetNotAutoOnly(t *testing.T) {
	remainingForAuto := computeRemainingForAuto(1000, 300, 1100, 0, false)
	if remainingForAuto != 0 {
		t.Fatalf("expected remaining for auto 0 when total budget exhausted, got %d", remainingForAuto)
	}
}

func TestComputeRemainingForAutoIgnoresManualSpendWhenBudgetAutoOnly(t *testing.T) {
	remainingForAuto := computeRemainingForAuto(1000, 300, 1100, 0, true)
	if remainingForAuto != 700 {
		t.Fatalf("expected remaining for auto to ignore manual spend in auto-only mode, got %d", remainingForAuto)
	}
}

func TestShouldEnforceAutoBudgetHonorsUnlimitedMode(t *testing.T) {
	cfg := RebalanceConfig{}
	if !shouldEnforceAutoBudget(cfg) {
		t.Fatalf("expected auto budget enforcement by default")
	}
	cfg.BudgetUnlimited = true
	if shouldEnforceAutoBudget(cfg) {
		t.Fatalf("expected unlimited budget to bypass auto budget enforcement")
	}
}

func TestCheckManualBudgetAllowanceBudgetExhausted(t *testing.T) {
	cfg := RebalanceConfig{
		DailyBudgetPct:       20,
		ManualReserveEnabled: true,
		ManualReserveMode:    rebalanceManualReserveModePct,
		ManualReserveValue:   10,
		EconRatio:            0.6,
	}
	target := lndclient.ChannelInfo{
		ChannelID:       1,
		CapacitySat:     1_000_000,
		LocalBalanceSat: 100_000,
		BaseFeeMsat:     ptrInt64(0),
		FeeRatePpm:      ptrInt64(500),
	}
	err := checkManualBudgetAllowance(cfg, channelSetting{}, target, 100_000, 1000, 100, 1000)
	if !errors.Is(err, errManualBudgetExhausted) {
		t.Fatalf("expected manual budget exhausted, got %v", err)
	}
}

func TestCheckManualBudgetAllowanceBudgetInsufficient(t *testing.T) {
	cfg := RebalanceConfig{
		EconRatio:      1,
		DailyBudgetPct: 20,
	}
	target := lndclient.ChannelInfo{
		ChannelID:       1,
		CapacitySat:     1_000_000,
		LocalBalanceSat: 100_000,
		BaseFeeMsat:     ptrInt64(0),
		FeeRatePpm:      ptrInt64(5000),
	}
	err := checkManualBudgetAllowance(cfg, channelSetting{}, target, 100_000, 400, 0, 100)
	if !errors.Is(err, errManualBudgetInsufficient) {
		t.Fatalf("expected manual budget insufficient, got %v", err)
	}
}

func TestCheckManualBudgetAllowanceAllowsWhenBudgetFits(t *testing.T) {
	cfg := RebalanceConfig{
		EconRatio:      0.5,
		DailyBudgetPct: 20,
	}
	target := lndclient.ChannelInfo{
		ChannelID:       1,
		CapacitySat:     1_000_000,
		LocalBalanceSat: 100_000,
		BaseFeeMsat:     ptrInt64(0),
		FeeRatePpm:      ptrInt64(500),
	}
	err := checkManualBudgetAllowance(cfg, channelSetting{}, target, 100_000, 1000, 0, 100)
	if err != nil {
		t.Fatalf("expected manual budget allowance, got %v", err)
	}
}

func TestIsManualRestartJobDistinguishesOneShotManual(t *testing.T) {
	if isManualRestartJob("manual", "", false) {
		t.Fatalf("expected one-shot manual run to bypass manual restart budget gate")
	}
	if !isManualRestartJob("manual", "", true) {
		t.Fatalf("expected manual run with auto restart enabled to use manual restart budget gate")
	}
	if !isManualRestartJob("manual", "auto-restart", false) {
		t.Fatalf("expected background auto-restart to use manual restart budget gate")
	}
	if isManualRestartJob("auto", "", false) {
		t.Fatalf("expected auto scan jobs to use auto budget gate, not manual restart gate")
	}
}

func TestShouldUseRecentFailureCacheIncludesManualAutoRestart(t *testing.T) {
	if !shouldUseRecentFailureCache("auto", "") {
		t.Fatalf("expected auto jobs to use recent failure cache")
	}
	if shouldUseRecentFailureCache("auto", targetCooldownProbeReason) {
		t.Fatalf("expected cooldown probes to bypass recent failure cache")
	}
	if shouldUseRecentFailureCache("auto", rebalanceGuaranteedReason) {
		t.Fatalf("expected guaranteed slots to match one-shot manual jobs and bypass recent failure cache")
	}
	if !shouldUseRecentFailureCache("manual", "auto-restart") {
		t.Fatalf("expected manual auto-restart jobs to use recent failure cache")
	}
	if shouldUseRecentFailureCache("manual", "") {
		t.Fatalf("expected one-shot manual jobs to bypass recent failure cache")
	}
}

func TestShouldEnforceManualRestartBudgetHonorsAutoOnlyMode(t *testing.T) {
	cfg := RebalanceConfig{}
	if !shouldEnforceManualRestartBudget(cfg, "manual", "", true) {
		t.Fatalf("expected manual restart budget enforcement when auto-only mode is disabled")
	}
	cfg.BudgetUnlimited = true
	if shouldEnforceManualRestartBudget(cfg, "manual", "", true) {
		t.Fatalf("expected unlimited budget to bypass manual restart budget enforcement")
	}
	cfg.BudgetUnlimited = false
	cfg.BudgetAutoOnly = true
	if shouldEnforceManualRestartBudget(cfg, "manual", "", true) {
		t.Fatalf("expected manual restart budget to be bypassed when budget_auto_only is enabled")
	}
}

func TestShouldRunMppShadowRules(t *testing.T) {
	cfg := RebalanceConfig{}
	if shouldRunMppExecute(cfg, "auto") {
		t.Fatalf("expected execute disabled when mpp_enabled=false")
	}
	if shouldRunMppShadow(cfg, "auto") {
		t.Fatalf("expected shadow disabled when mpp_enabled=false")
	}

	cfg.MppEnabled = true
	cfg.MppAutoOnly = false
	if !shouldRunMppExecute(cfg, "manual") {
		t.Fatalf("expected execute enabled for manual when auto-only=false")
	}
	if !shouldRunMppShadow(cfg, "manual") {
		t.Fatalf("expected shadow enabled for manual when auto-only=false")
	}

	cfg.MppAutoOnly = true
	if shouldRunMppExecute(cfg, "manual") {
		t.Fatalf("expected execute disabled for manual when auto-only=true")
	}
	if shouldRunMppShadow(cfg, "manual") {
		t.Fatalf("expected shadow disabled for manual when auto-only=true")
	}
	if !shouldRunMppExecute(cfg, "auto") {
		t.Fatalf("expected execute enabled for auto when auto-only=true")
	}
	if !shouldRunMppShadow(cfg, "auto") {
		t.Fatalf("expected shadow enabled for auto when auto-only=true")
	}
}

func TestBuildMppShadowPlanRespectsShardFloorAndCapacity(t *testing.T) {
	cfg := RebalanceConfig{
		MppMaxShards:   3,
		MppMinShardSat: 1000,
	}
	sources := []RebalanceChannel{
		{ChannelID: 11, MaxSourceSat: 12000},
		{ChannelID: 22, MaxSourceSat: 10000},
		{ChannelID: 33, MaxSourceSat: 8000},
	}
	plan := buildMppShadowPlan(25000, sources, cfg)

	if plan.PlannedShards <= 0 {
		t.Fatalf("expected planned shards > 0")
	}
	if plan.PlannedShards > cfg.MppMaxShards {
		t.Fatalf("expected planned shards <= %d, got %d", cfg.MppMaxShards, plan.PlannedShards)
	}
	if plan.PlannedTotalSat+plan.PlannedRemainderSat != 25000 {
		t.Fatalf("expected planned+remainder to equal target, got %d+%d", plan.PlannedTotalSat, plan.PlannedRemainderSat)
	}
	for _, shard := range plan.Shards {
		if shard.AmountSat < cfg.MppMinShardSat {
			t.Fatalf("expected shard >= min shard (%d), got %d", cfg.MppMinShardSat, shard.AmountSat)
		}
	}
}

// R3 — dominant single source (huge capacity) should NOT receive all shards
// when other viable sources exist. The 40% cap forces diversity: with
// maxShards=6 and cap=40%, no source can take more than ceil(2.4)=3 shards.
func TestBuildMppShadowPlanCapsDominantSourceShare(t *testing.T) {
	cfg := RebalanceConfig{
		MppMaxShards:   6,
		MppMinShardSat: 50_000,
	}
	sources := []RebalanceChannel{
		{ChannelID: 1, MaxSourceSat: 10_000_000}, // dominant — could carry all
		{ChannelID: 2, MaxSourceSat: 1_000_000},  // smaller
		{ChannelID: 3, MaxSourceSat: 1_000_000},
		{ChannelID: 4, MaxSourceSat: 1_000_000},
	}
	plan := buildMppShadowPlan(1_110_000, sources, cfg)

	// With cap=40% (ceil(2.4)=3), source 1 must hold at most 3 of 6 shards.
	counts := map[uint64]int{}
	for _, s := range plan.Shards {
		counts[s.SourceChannelID]++
	}
	if counts[1] > 3 {
		t.Fatalf("dominant source 1 has %d shards (cap=3 with ceil(maxShards × 40%%))", counts[1])
	}
	if plan.PlannedSources < 2 {
		t.Fatalf("expected >= 2 distinct sources in plan, got %d", plan.PlannedSources)
	}
	if plan.PlannedShards != cfg.MppMaxShards {
		t.Fatalf("expected %d shards planned, got %d", cfg.MppMaxShards, plan.PlannedShards)
	}
}

// R3 fallback — when only ONE source has any capacity, the cap is relaxed
// so the plan still builds. Critical to avoid empty plans when network
// state is degraded.
func TestBuildMppShadowPlanFallsBackWhenOnlyOneSourceViable(t *testing.T) {
	cfg := RebalanceConfig{
		MppMaxShards:   6,
		MppMinShardSat: 50_000,
	}
	sources := []RebalanceChannel{
		{ChannelID: 1, MaxSourceSat: 10_000_000}, // only viable source
		{ChannelID: 2, MaxSourceSat: 1_000},      // below minShard
		{ChannelID: 3, MaxSourceSat: 0},          // empty
	}
	plan := buildMppShadowPlan(1_110_000, sources, cfg)

	if plan.PlannedShards == 0 {
		t.Fatalf("expected plan to be built when only one source is viable, got 0 shards")
	}
	// All shards SHOULD be on source 1 (cap relaxed as last resort).
	counts := map[uint64]int{}
	for _, s := range plan.Shards {
		counts[s.SourceChannelID]++
	}
	if counts[1] != plan.PlannedShards {
		t.Fatalf("expected all %d shards on source 1, got %d on source 1", plan.PlannedShards, counts[1])
	}
}

// R3 — with maxShards=2 and cap=40%, the ceiling is ceil(0.8)=1, forcing
// each shard to a distinct source when at least 2 viable sources exist.
func TestBuildMppShadowPlanForcesDistinctSourcesWhenPossible(t *testing.T) {
	cfg := RebalanceConfig{
		MppMaxShards:   2,
		MppMinShardSat: 10_000,
	}
	sources := []RebalanceChannel{
		{ChannelID: 1, MaxSourceSat: 5_000_000},
		{ChannelID: 2, MaxSourceSat: 5_000_000},
	}
	plan := buildMppShadowPlan(100_000, sources, cfg)

	counts := map[uint64]int{}
	for _, s := range plan.Shards {
		counts[s.SourceChannelID]++
	}
	if plan.PlannedShards == 2 && (counts[1] != 1 || counts[2] != 1) {
		t.Fatalf("expected 1 shard per source, got %v", counts)
	}
}

func TestBuildMppShadowPlanHandlesInsufficientSourceLiquidity(t *testing.T) {
	cfg := RebalanceConfig{
		MppMaxShards:   4,
		MppMinShardSat: 5000,
	}
	sources := []RebalanceChannel{
		{ChannelID: 1, MaxSourceSat: 4000},
		{ChannelID: 2, MaxSourceSat: 3000},
	}
	plan := buildMppShadowPlan(20000, sources, cfg)

	if plan.EligibleSources != 0 {
		t.Fatalf("expected no eligible sources, got %d", plan.EligibleSources)
	}
	if plan.PlannedShards != 0 || plan.PlannedTotalSat != 0 {
		t.Fatalf("expected no planned shards/sat, got shards=%d total=%d", plan.PlannedShards, plan.PlannedTotalSat)
	}
	if plan.PlannedRemainderSat != 20000 {
		t.Fatalf("expected full remainder=20000, got %d", plan.PlannedRemainderSat)
	}
}

// A resize updates the count-based limit without replacing a capacity-sized
// channel or losing the current in-flight count.
func TestResetSemaphoreAppliesResizeWhileInflight(t *testing.T) {
	s := &RebalanceService{}
	s.cfg = RebalanceConfig{MaxConcurrent: 2}
	s.cfgLoaded = true
	s.resetSemaphore()
	if s.sem == nil || s.semDesiredCap != 2 {
		t.Fatalf("expected initial desired cap=2, got %v", s.semDesiredCap)
	}

	// Acquire 2 slots (simulate 2 in-flight jobs).
	if !s.acquireSem(context.Background()) {
		t.Fatalf("acquire slot 1 failed")
	}
	if !s.acquireSem(context.Background()) {
		t.Fatalf("acquire slot 2 failed")
	}
	if s.semInflight != 2 {
		t.Fatalf("expected inflight=2, got %d", s.semInflight)
	}

	// Bump MaxConcurrent to 5 while jobs remain in flight.
	s.cfg.MaxConcurrent = 5
	s.resetSemaphore()
	if s.semDesiredCap != 5 {
		t.Fatalf("expected desired cap=5, got %d", s.semDesiredCap)
	}

	// Release both in-flight slots under the resized limit.
	s.releaseSem()

	s.releaseSem()
	if s.semInflight != 0 {
		t.Fatalf("expected inflight=0, got %d", s.semInflight)
	}
}

// When no jobs are in flight, resetSemaphore applies the limit immediately.
func TestResetSemaphoreAppliesImmediatelyWhenIdle(t *testing.T) {
	s := &RebalanceService{}
	s.cfg = RebalanceConfig{MaxConcurrent: 1}
	s.cfgLoaded = true
	s.resetSemaphore()

	s.cfg.MaxConcurrent = 4
	s.resetSemaphore()
	if s.semDesiredCap != 4 {
		t.Fatalf("expected immediate desired cap 4 when idle, got %d", s.semDesiredCap)
	}
}

func TestResetSemaphoreCapsOperatorControlledCapacity(t *testing.T) {
	s := &RebalanceService{
		cfg:       RebalanceConfig{MaxConcurrent: rebalanceMaxConcurrent + 1},
		cfgLoaded: true,
	}
	s.resetSemaphore()
	if got := s.semDesiredCap; got != rebalanceMaxConcurrent {
		t.Fatalf("expected semaphore cap=%d, got %d", rebalanceMaxConcurrent, got)
	}
}

func TestAcquireSemaphoreHonorsCountLimit(t *testing.T) {
	s := &RebalanceService{
		cfg:       RebalanceConfig{MaxConcurrent: 1},
		cfgLoaded: true,
		stop:      make(chan struct{}),
	}
	s.resetSemaphore()
	if !s.acquireSem(context.Background()) {
		t.Fatal("first semaphore acquisition failed")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if s.acquireSem(ctx) {
		t.Fatal("second acquisition bypassed the configured limit")
	}
	s.releaseSem()
}

// Golden happy-path test for sortRebalanceTargets: with three healthy
// candidates differing in score and fairness age, the sorter must put the
// top-10% bucket first (broken by oldest LastAutoAt), then fall back to raw
// score for candidates outside the bucket.
func TestSortRebalanceTargetsHappyPathOrder(t *testing.T) {
	now := time.Now()
	candidates := []rebalanceTarget{
		{
			Channel:    RebalanceChannel{ChannelID: 1, PeerAlias: "fresh-top"},
			Score:      1000,
			LastAutoAt: now.Add(-1 * time.Hour),
		},
		{
			Channel:    RebalanceChannel{ChannelID: 2, PeerAlias: "stale-top"},
			Score:      950, // within 10% of 1000 → same bucket
			LastAutoAt: now.Add(-24 * time.Hour),
		},
		{
			Channel:    RebalanceChannel{ChannelID: 3, PeerAlias: "midfield"},
			Score:      500, // outside top bucket
			LastAutoAt: now.Add(-72 * time.Hour),
		},
	}

	sortRebalanceTargets(candidates, 1000, true, 10)

	if candidates[0].Channel.PeerAlias != "stale-top" {
		t.Fatalf("expected stale-top to win fairness tiebreak, got %q", candidates[0].Channel.PeerAlias)
	}
	if candidates[1].Channel.PeerAlias != "fresh-top" {
		t.Fatalf("expected fresh-top second in bucket, got %q", candidates[1].Channel.PeerAlias)
	}
	if candidates[2].Channel.PeerAlias != "midfield" {
		t.Fatalf("expected midfield last (outside bucket), got %q", candidates[2].Channel.PeerAlias)
	}
}

func TestSovereignOutboundUrgencyThresholds(t *testing.T) {
	tests := []struct {
		name     string
		localPct float64
		want     int
	}{
		{name: "below critical", localPct: 1.49, want: sovereignOutboundUrgencyCritical},
		{name: "critical boundary is high", localPct: 1.5, want: sovereignOutboundUrgencyHigh},
		{name: "below high", localPct: 4.99, want: sovereignOutboundUrgencyHigh},
		{name: "high boundary is normal", localPct: 5, want: sovereignOutboundUrgencyNormal},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sovereignOutboundUrgency(RebalanceChannel{CapacitySat: 1_000_000, LocalPct: tt.localPct})
			if got != tt.want {
				t.Fatalf("local_pct=%v: expected urgency %d, got %d", tt.localPct, tt.want, got)
			}
		})
	}
}

func TestSortRebalanceTargetsPrioritizesOutboundUrgencyBeforeScore(t *testing.T) {
	candidates := []rebalanceTarget{
		{Channel: RebalanceChannel{ChannelID: 1, CapacitySat: 1_000_000, LocalPct: 20}, Score: 1_000},
		{Channel: RebalanceChannel{ChannelID: 2, CapacitySat: 1_000_000, LocalPct: 4.9}, Score: 100},
		{Channel: RebalanceChannel{ChannelID: 3, CapacitySat: 1_000_000, LocalPct: 1.4}, Score: 10},
	}

	sortRebalanceTargets(candidates, 1_000, true, 10)

	if candidates[0].Channel.ChannelID != 3 || candidates[1].Channel.ChannelID != 2 || candidates[2].Channel.ChannelID != 1 {
		t.Fatalf("expected critical, high, normal order; got channels %d, %d, %d",
			candidates[0].Channel.ChannelID, candidates[1].Channel.ChannelID, candidates[2].Channel.ChannelID)
	}
}

func TestInjectSovereignExplorationSlotsDoesNotDisplaceUrgentTargets(t *testing.T) {
	candidates := make([]rebalanceTarget, 15)
	for i := range candidates {
		candidates[i] = rebalanceTarget{
			Channel: RebalanceChannel{ChannelID: uint64(i + 1), CapacitySat: 1_000_000, LocalPct: 20},
			Score:   int64(150 - i*10),
		}
	}
	// Five urgent targets fill maxJobs=5. The configured exploration slot must
	// follow them, so it can only run as fallback if a later gate rejects one.
	for i := 0; i < 2; i++ {
		candidates[i].Channel.LocalPct = 1.4
	}
	for i := 2; i < 5; i++ {
		candidates[i].Channel.LocalPct = 4.9
	}

	out := injectSovereignExplorationSlots(candidates, 5, 20, nil, nil)
	for i := 0; i < 5; i++ {
		if sovereignOutboundUrgency(out[i].Channel) == sovereignOutboundUrgencyNormal {
			t.Fatalf("normal target displaced urgent target at position %d", i)
		}
		if out[i].ExplorationSlot {
			t.Fatalf("urgent target at position %d must remain deterministic", i)
		}
	}
	if len(out) <= 5 || !out[5].ExplorationSlot {
		t.Fatalf("expected exploration fallback immediately after urgent prefix")
	}
}

func TestInjectSovereignExplorationSlotsDrawsDrainedSecondChanceTarget(t *testing.T) {
	// Two urgent targets that pass the guardrails, one urgent target held for
	// the second chance, and normal-liquidity targets behind them. The held
	// one used to sit inside the deterministic urgent prefix and was never
	// drawn.
	candidates := []rebalanceTarget{
		{Channel: RebalanceChannel{ChannelID: 1, CapacitySat: 1_000_000, LocalPct: 1.0}, Score: 100},
		{Channel: RebalanceChannel{ChannelID: 2, CapacitySat: 1_000_000, LocalPct: 1.2}, Score: 90, SecondChanceOnly: true},
		{Channel: RebalanceChannel{ChannelID: 3, CapacitySat: 1_000_000, LocalPct: 4.0}, Score: 80},
		{Channel: RebalanceChannel{ChannelID: 4, CapacitySat: 1_000_000, LocalPct: 20}, Score: 70},
		{Channel: RebalanceChannel{ChannelID: 5, CapacitySat: 1_000_000, LocalPct: 20}, Score: 60},
		{Channel: RebalanceChannel{ChannelID: 6, CapacitySat: 1_000_000, LocalPct: 20}, Score: 50},
	}
	drawn := false
	for i := 0; i < 200 && !drawn; i++ {
		out := injectSovereignExplorationSlots(append([]rebalanceTarget(nil), candidates...), 3, 34, nil, nil)
		if len(out) != len(candidates) {
			t.Fatalf("length mismatch: %d vs %d", len(out), len(candidates))
		}
		if out[0].Channel.ChannelID != 1 || out[1].Channel.ChannelID != 3 {
			t.Fatalf("urgent targets that pass the guardrails must keep the head in order: %+v", out[:2])
		}
		if out[0].ExplorationSlot || out[1].ExplorationSlot {
			t.Fatalf("urgent targets that pass the guardrails must stay deterministic")
		}
		marked := 0
		for _, candidate := range out {
			if candidate.ExplorationSlot {
				marked++
				if candidate.Channel.ChannelID == 2 {
					drawn = true
				}
			}
		}
		if marked != 1 {
			t.Fatalf("expected exactly one exploration candidate, got %d", marked)
		}
	}
	if !drawn {
		t.Fatalf("a drained target held for the second chance was never drawn in 200 scans")
	}
}

func TestInjectSovereignExplorationSlotsDrawsWhenOnlyHeldTargetsRemain(t *testing.T) {
	// One runnable target and held ones only: the slot goes to a held target
	// instead of a deterministic position being spent on it.
	candidates := []rebalanceTarget{
		{Channel: RebalanceChannel{ChannelID: 1, CapacitySat: 1_000_000, LocalPct: 1.0}, Score: 100, SecondChanceOnly: true},
		{Channel: RebalanceChannel{ChannelID: 2, CapacitySat: 1_000_000, LocalPct: 20}, Score: 90},
		{Channel: RebalanceChannel{ChannelID: 3, CapacitySat: 1_000_000, LocalPct: 3.0}, Score: 80, SecondChanceOnly: true},
	}
	out := injectSovereignExplorationSlots(candidates, 6, 20, nil, nil)
	if out[0].Channel.ChannelID != 2 || out[0].ExplorationSlot {
		t.Fatalf("the runnable target must lead and stay deterministic: %+v", out[0])
	}
	if !out[1].ExplorationSlot || !out[1].SecondChanceOnly {
		t.Fatalf("expected a held target to receive the slot right after it: %+v", out[1])
	}
	if out[2].ExplorationSlot {
		t.Fatalf("the configured share allows one slot, got a second one")
	}
}

func TestSovereignSecondChanceTargetsLastKeepsOrderAndProbes(t *testing.T) {
	candidates := []rebalanceTarget{
		{Channel: RebalanceChannel{ChannelID: 9}, CooldownProbe: true},
		{Channel: RebalanceChannel{ChannelID: 1}, SecondChanceOnly: true},
		{Channel: RebalanceChannel{ChannelID: 2}},
		{Channel: RebalanceChannel{ChannelID: 3}, SecondChanceOnly: true},
		{Channel: RebalanceChannel{ChannelID: 4}},
	}
	out, held := sovereignSecondChanceTargetsLast(candidates, 1)
	if held != 2 {
		t.Fatalf("expected 2 held targets, got %d", held)
	}
	want := []uint64{9, 2, 4, 1, 3}
	for i, id := range want {
		if out[i].Channel.ChannelID != id {
			t.Fatalf("position %d: want channel %d, got %d", i, id, out[i].Channel.ChannelID)
		}
	}
	if same, none := sovereignSecondChanceTargetsLast(candidates[:1], 1); none != 0 || len(same) != 1 {
		t.Fatalf("a list without held targets must come back unchanged")
	}
}

func TestInjectSovereignExplorationSlotsKeepsLaneWhenAllCandidatesUrgent(t *testing.T) {
	candidates := []rebalanceTarget{
		{Channel: RebalanceChannel{ChannelID: 1, CapacitySat: 1_000_000, LocalPct: 1.0}, Score: 100},
		{Channel: RebalanceChannel{ChannelID: 2, CapacitySat: 1_000_000, LocalPct: 1.2}, Score: 90},
		{Channel: RebalanceChannel{ChannelID: 3, CapacitySat: 1_000_000, LocalPct: 1.4}, Score: 80},
		{Channel: RebalanceChannel{ChannelID: 4, CapacitySat: 1_000_000, LocalPct: 2.5}, Score: 70},
		{Channel: RebalanceChannel{ChannelID: 5, CapacitySat: 1_000_000, LocalPct: 2.9}, Score: 60},
	}

	// Production shape observed on BRLN HUB: maxJobs=3, pct=20 gives two
	// deterministic urgent positions plus one exploration position. Before the
	// all-urgent fallback, the urgent prefix consumed the entire list and no
	// candidate ever received the exploration bypass.
	out := injectSovereignExplorationSlots(candidates, 3, 20, nil, nil)
	if len(out) != len(candidates) {
		t.Fatalf("length mismatch: %d vs %d", len(out), len(candidates))
	}
	if out[0].ExplorationSlot || out[1].ExplorationSlot {
		t.Fatalf("top urgent exploitation positions must remain deterministic: %+v", out[:2])
	}
	marked := 0
	for _, candidate := range out {
		if candidate.ExplorationSlot {
			marked++
		}
	}
	if marked != 1 {
		t.Fatalf("expected exactly one urgent exploration candidate, got %d", marked)
	}
	if !out[2].ExplorationSlot {
		t.Fatalf("expected exploration candidate in the configured third slot: %+v", out)
	}
}

func TestOrderGuaranteedRebalanceTargetsUsesExactChannelIDAndRoundRobin(t *testing.T) {
	now := time.Now()
	channels := []RebalanceChannel{
		{
			ChannelID:                  884138190664040449,
			ChannelIDStr:               "884138190664040449",
			RemotePubkey:               "same-bfx-peer",
			CapacitySat:                7_000_000,
			LocalPct:                   4,
			GuaranteedRebalanceEnabled: true,
			EligibleAsManualTarget:     true,
		},
		{
			ChannelID:                  1005750773843558400,
			ChannelIDStr:               "1005750773843558400",
			RemotePubkey:               "same-bfx-peer",
			CapacitySat:                50_000_000,
			LocalPct:                   4,
			GuaranteedRebalanceEnabled: true,
			EligibleAsManualTarget:     true,
		},
		{
			ChannelID:                  982701711585312771,
			ChannelIDStr:               "982701711585312771",
			RemotePubkey:               "same-bfx-peer",
			CapacitySat:                20_000_000,
			LocalPct:                   1.4,
			GuaranteedRebalanceEnabled: true,
			EligibleAsManualTarget:     true,
		},
	}
	last := map[uint64]time.Time{
		884138190664040449:  now.Add(-24 * time.Hour),
		1005750773843558400: now.Add(-48 * time.Hour),
		982701711585312771:  now.Add(-1 * time.Hour),
	}

	ordered := orderGuaranteedRebalanceTargets(channels, last)
	if len(ordered) != 3 {
		t.Fatalf("expected 3 exact parallel channels, got %d", len(ordered))
	}
	if ordered[0].ChannelID != 1005750773843558400 {
		t.Fatalf("oldest guaranteed selection must come first, got %d", ordered[0].ChannelID)
	}
	if ordered[1].ChannelID != 884138190664040449 {
		t.Fatalf("second-oldest guaranteed selection must come second, got %d", ordered[1].ChannelID)
	}
	if ordered[0].ChannelIDStr != "1005750773843558400" {
		t.Fatalf("channel ID string lost precision: %q", ordered[0].ChannelIDStr)
	}
	if ordered[2].ChannelID != 982701711585312771 {
		t.Fatalf("recent critical channel must not bypass older channels, got %d", ordered[2].ChannelID)
	}
}

func TestOrderGuaranteedRebalanceTargetsUsesUrgencyOnlyAsTieBreaker(t *testing.T) {
	channels := []RebalanceChannel{
		{ChannelID: 1, CapacitySat: 1_000_000, LocalPct: 20, GuaranteedRebalanceEnabled: true, EligibleAsManualTarget: true},
		{ChannelID: 2, CapacitySat: 1_000_000, LocalPct: 4, GuaranteedRebalanceEnabled: true, EligibleAsManualTarget: true},
		{ChannelID: 3, CapacitySat: 1_000_000, LocalPct: 1.4, GuaranteedRebalanceEnabled: true, EligibleAsManualTarget: true},
	}

	ordered := orderGuaranteedRebalanceTargets(channels, nil)
	if len(ordered) != 3 || ordered[0].ChannelID != 3 || ordered[1].ChannelID != 2 || ordered[2].ChannelID != 1 {
		t.Fatalf("expected urgency to break equal never-selected timestamps, got %+v", ordered)
	}
}

func TestOrderGuaranteedRebalanceTargetsRotatesAllChannelsBeforeRepeating(t *testing.T) {
	channels := []RebalanceChannel{
		{ChannelID: 1, CapacitySat: 1_000_000, LocalPct: 20, GuaranteedRebalanceEnabled: true, EligibleAsManualTarget: true},
		{ChannelID: 2, CapacitySat: 1_000_000, LocalPct: 4, GuaranteedRebalanceEnabled: true, EligibleAsManualTarget: true},
		{ChannelID: 3, CapacitySat: 1_000_000, LocalPct: 1.4, GuaranteedRebalanceEnabled: true, EligibleAsManualTarget: true},
	}
	last := map[uint64]time.Time{}
	start := time.Date(2026, time.July, 22, 12, 0, 0, 0, time.UTC)
	want := []uint64{3, 2, 1, 3, 2, 1}

	for i, wantID := range want {
		ordered := orderGuaranteedRebalanceTargets(channels, last)
		if len(ordered) != 3 || ordered[0].ChannelID != wantID {
			t.Fatalf("round %d: expected channel %d, got %+v", i+1, wantID, ordered)
		}
		last[ordered[0].ChannelID] = start.Add(time.Duration(i) * time.Minute)
	}
}

func TestOrderGuaranteedRebalanceTargetsRequiresOptInAndManualEligibility(t *testing.T) {
	channels := []RebalanceChannel{
		{ChannelID: 1, CapacitySat: 1_000_000, LocalPct: 1, GuaranteedRebalanceEnabled: false, EligibleAsManualTarget: true},
		{ChannelID: 2, CapacitySat: 1_000_000, LocalPct: 1, GuaranteedRebalanceEnabled: true, EligibleAsManualTarget: false},
		{ChannelID: 3, CapacitySat: 1_000_000, LocalPct: 4, GuaranteedRebalanceEnabled: true, EligibleAsManualTarget: true},
	}
	ordered := orderGuaranteedRebalanceTargets(channels, nil)
	if len(ordered) != 1 || ordered[0].ChannelID != 3 {
		t.Fatalf("expected only opted-in eligible channel 3, got %+v", ordered)
	}
}

func TestExecuteSovereignAutopilotReservedSlotCountsTowardCycleLimit(t *testing.T) {
	svc := NewRebalanceService(nil, nil, nil)
	cfg := defaultRebalanceConfig()
	cfg.BudgetUnlimited = true
	cfg.SovereignMaxJobsPerCycle = 1
	plan := rebalanceAutoScanCandidatePlan{Candidates: []rebalanceTarget{{
		Channel:          RebalanceChannel{ChannelID: 7, ChannelPoint: "regular:0", TargetAmountSat: 100_000},
		ExpectedGainSat:  1_000,
		EstimatedCostSat: 100,
		BudgetCostSat:    100,
		Score:            900,
	}}}

	result := svc.executeSovereignAutopilotWithReservedSlot(context.Background(), cfg, nil, plan, time.Now(), false, 1, 100)
	if result.Selected != 0 {
		t.Fatalf("guaranteed slot must consume the only cycle slot, selected=%d", result.Selected)
	}
	if len(result.Decisions) != 1 || result.Decisions[0].Reason != "cycle_limit" {
		t.Fatalf("expected regular target blocked by cycle_limit, got %+v", result.Decisions)
	}
}

func TestIncludeGuaranteedRebalanceSlotCountsWholeAutopilotRound(t *testing.T) {
	regularDecision := RebalanceSovereignDecision{
		ChannelID:    7,
		ChannelPoint: "regular:0",
		Reason:       "target_structural_cooldown",
	}
	result := sovereignAutopilotResult{
		Candidates:         5,
		Selected:           0,
		ExpectedProfitSat:  3,
		BudgetRemainingSat: 244,
		Decisions:          []RebalanceSovereignDecision{regularDecision},
		SkipReasons:        map[string]int{"target_structural_cooldown": 1},
		Status:             "no_queue",
	}
	guaranteedDecision := RebalanceSovereignDecision{
		ChannelID:         9,
		ChannelPoint:      "guaranteed:0",
		Selected:          true,
		Reason:            "guaranteed_slot_queued",
		ExpectedProfitSat: 7,
	}

	got := includeGuaranteedRebalanceSlot(result, guaranteedRebalanceSlotResult{
		Queued:   true,
		Decision: guaranteedDecision,
	})

	if got.Candidates != 6 || got.Selected != 1 {
		t.Fatalf("expected full round totals 1/6, got %d/%d", got.Selected, got.Candidates)
	}
	if got.ExpectedProfitSat != 10 {
		t.Fatalf("expected guaranteed profit in round total, got %d", got.ExpectedProfitSat)
	}
	if got.Status != "queued" {
		t.Fatalf("expected queued status, got %q", got.Status)
	}
	if got.SkipReasons["guaranteed_slot_queued"] != 1 {
		t.Fatalf("expected guaranteed selection marker, got %+v", got.SkipReasons)
	}
	if len(got.Decisions) != 2 || got.Decisions[0].ChannelID != guaranteedDecision.ChannelID || !got.Decisions[0].Selected {
		t.Fatalf("expected guaranteed decision first in the round, got %+v", got.Decisions)
	}
	if !strings.Contains(got.Detail, "Queued 1 job(s). Candidates after guardrails: 6.") {
		t.Fatalf("expected corrected totals in detail, got %q", got.Detail)
	}
}

func TestIncludeGuaranteedRebalanceSlotPreservesShadowStatus(t *testing.T) {
	result := sovereignAutopilotResult{
		SkipReasons: map[string]int{},
		Status:      "sovereign_shadow",
	}
	got := includeGuaranteedRebalanceSlot(result, guaranteedRebalanceSlotResult{
		Queued: true,
		Decision: RebalanceSovereignDecision{
			Selected: true,
			Reason:   "guaranteed_slot_queued",
		},
	})
	if got.Status != "sovereign_shadow" {
		t.Fatalf("expected shadow status to remain explicit, got %q", got.Status)
	}
	if got.Candidates != 1 || got.Selected != 1 {
		t.Fatalf("expected guaranteed slot in shadow round totals, got %d/%d", got.Selected, got.Candidates)
	}
}

// estimateTargetGainV3 must use the strongest demand signal (historical
// revenue vs projected throughput) and cap by the theoretical max.
func TestEstimateTargetGainV3UsesStrongestDemandSignal(t *testing.T) {
	// Theoretical max for 1M sats at 500 ppm with peer at 100 ppm:
	//   gain = 1_000_000 * 500/1e6 * (1 - 100/500) = 500 * 0.8 = 400
	const amount = int64(1_000_000)
	const outFee = int64(500)
	const peerFee = int64(100)

	// Channel with strong drain rate (saturates amount) and no revenue.
	// Projected volume = drainRate(10_000) × 168h = 1_680_000 > amount → cap.
	gain := estimateTargetGainV3(amount, outFee, peerFee, 0, amount, amount*2, 10_000, sovereignGainV3ColdStartPct)
	if gain != 400 {
		t.Fatalf("expected 400 sats from saturating drain rate, got %d", gain)
	}

	// Channel with weak drain rate (only 500 sat/h × 168 = 84_000 of volume).
	// Raw projected gain = 84_000 * 500/1e6 * 0.8 = 33.6, but observed volume
	// (84_000) is far below the requested amount (1M) → confidence = 0.084 → the
	// demand is blended toward the cold-start prior (300):
	//   blended = 33.6*0.084 + 300*0.916 = 277.6 → rounds to 278.
	// Pre-blend this returned 34; the lift is the cold-start-cliff fix so a thin
	// sample is not scored below a brand-new channel.
	gain = estimateTargetGainV3(amount, outFee, peerFee, 0, amount, amount*2, 500, sovereignGainV3ColdStartPct)
	if gain != 278 {
		t.Fatalf("expected 278 sats from confidence-blended weak drain, got %d", gain)
	}

	// Channel with strong revenue7d (10k sats) and no drain rate signal —
	// historical wins. historical = 10_000 * (amount/amount) = 10_000, but
	// capped by theoretical 400.
	gain = estimateTargetGainV3(amount, outFee, peerFee, 10_000, amount, amount*2, 0, sovereignGainV3ColdStartPct)
	if gain != 400 {
		t.Fatalf("expected theoretical cap at 400, got %d", gain)
	}

	// Cold-start: no demand signals → 75% of theoretical = 300.
	// Prior was 0.5 (=200); raised to 0.75 to let cold-start channels survive
	// the profit_guardrail gate at Funnel A.
	gain = estimateTargetGainV3(amount, outFee, peerFee, 0, amount, amount*2, 0, sovereignGainV3ColdStartPct)
	if gain != 300 {
		t.Fatalf("expected cold-start 75%% discount = 300, got %d", gain)
	}

	// Idle channel with neither revenue nor drain rate and no spread → 0.
	gain = estimateTargetGainV3(amount, 100, 100, 0, amount, amount*2, 0, sovereignGainV3ColdStartPct)
	if gain != 0 {
		t.Fatalf("expected 0 when spread is non-positive, got %d", gain)
	}
}

func TestEstimateTargetGainV3ConfidenceBlendLiftsThinHistory(t *testing.T) {
	// Models the Corn🌽Sabok cold-start cliff: a newly-opened channel with a
	// single small forward (revenue7d=182 sats earned forwarding ~438k) while the
	// autopilot wants to refill a 937k deficit.
	const amount = int64(937_676)
	const outFee = int64(415)
	const peerFee = int64(10)
	const localBal = int64(62_324)
	const capacity = int64(4_936_390)

	// Thin history. Pre-fix this returned min(demand=182, theoretical)=182 →
	// ROI 0.64 → filtered by roi_guardrail before exploration could see it.
	// Now: observed ≈ 182*1e6/415 = 438_554, conf = 438_554/937_676 = 0.4677,
	// coldStartGain = theoretical(379.76)*0.75 = 284.82,
	// blended = 182*0.4677 + 284.82*0.5323 = 236.7 → 237.
	thin := estimateTargetGainV3(amount, outFee, peerFee, 182, localBal, capacity, 0, sovereignGainV3ColdStartPct)
	if thin != 237 {
		t.Fatalf("thin-history blend: expected 237 sats, got %d", thin)
	}
	if thin <= 182 {
		t.Fatalf("thin-history blend must lift above the raw demand floor (182), got %d", thin)
	}

	// Same channel with zero history (brand new) gets the full cold-start prior.
	// The blended thin-history value must sit BELOW the brand-new prior (it has a
	// weak observed signal) yet ABOVE the raw-demand cliff — softening, not
	// erasing, the empirical reading.
	fresh := estimateTargetGainV3(amount, outFee, peerFee, 0, localBal, capacity, 0, sovereignGainV3ColdStartPct)
	if !(thin < fresh) {
		t.Fatalf("thin-history (%d) should stay below brand-new cold-start (%d)", thin, fresh)
	}

	// Full confidence: once observed volume reaches the requested amount the
	// empirical demand stands on its own with no lift toward the prior. A strong
	// drain rate saturates the amount (10k/h × 168h = 1.68M ≥ 937k) → conf=1 →
	// gain equals the theoretical cap, identical to pre-fix behavior.
	saturated := estimateTargetGainV3(amount, outFee, peerFee, 0, localBal, capacity, 10_000, sovereignGainV3ColdStartPct)
	theo := int64(math.Round(float64(amount) * float64(outFee) / 1_000_000.0 * (1.0 - float64(peerFee)/float64(outFee))))
	if saturated != theo {
		t.Fatalf("saturated demand should equal theoretical %d, got %d", theo, saturated)
	}
}

func TestEvWeightedSuccessProbabilityShrinksTowardPrior(t *testing.T) {
	// No history: full prior weight (0.5).
	if got := evWeightedSuccessProbability(rebalanceTargetPairStats{}); got != 0.5 {
		t.Fatalf("expected 0.5 cold-start prior with no attempts, got %f", got)
	}

	// 10 attempts, all successful: confidence = 0.1, observed = 1.0
	// → 1.0*0.1 + 0.5*0.9 = 0.55
	got := evWeightedSuccessProbability(rebalanceTargetPairStats{Attempts: 10, Successes: 10})
	if math.Abs(got-0.55) > 1e-9 {
		t.Fatalf("expected 0.55 shrinkage at 10 perfect attempts, got %f", got)
	}

	// 100+ attempts (full confidence): observed rate trusted directly.
	got = evWeightedSuccessProbability(rebalanceTargetPairStats{Attempts: 200, Successes: 50})
	if math.Abs(got-0.25) > 1e-9 {
		t.Fatalf("expected 0.25 at 200/50, got %f", got)
	}

	// Empirically dead pair (0/2017): rate 0, confidence 1 → 0.0
	got = evWeightedSuccessProbability(rebalanceTargetPairStats{Attempts: 2017, Successes: 0})
	if got != 0 {
		t.Fatalf("expected 0 for fully-dead pair, got %f", got)
	}
}

// EV-weighted score must turn the production "JoyeuxNoeuel" pattern (high
// conditional profit + near-zero success rate) into a strongly negative
// score so it never reaches the candidate top of the list, even when better
// candidates are in cooldown. Mirror N21 (0/2017) and JoyeuxNoeuel
// (2/25927) shapes.
func TestEvWeightedEconomicScorePunishesDeadPairs(t *testing.T) {
	// N21: gain=347, cost=57, 0/2017 attempts. p=0 → EV = -57.
	score := evWeightedEconomicScore(347, 57, rebalanceTargetPairStats{Attempts: 2017, Successes: 0})
	if score != -57 {
		t.Fatalf("expected N21-shape EV = -57, got %d", score)
	}

	// JoyeuxNoeuel: gain=654, cost=74, 2/25927 attempts. p≈0.000077
	// EV ≈ 654*0.000077 - 74*0.999923 ≈ 0.05 - 73.99 ≈ -74
	score = evWeightedEconomicScore(654, 74, rebalanceTargetPairStats{Attempts: 25927, Successes: 2})
	if score > -70 {
		t.Fatalf("expected JoyeuxNoeuel-shape EV strongly negative (<=-70), got %d", score)
	}

	// Healthy pair: gain=400, cost=50, 50/100 → p=0.5 (full confidence).
	// EV = 400*0.5 - 50*0.5 = 175.
	score = evWeightedEconomicScore(400, 50, rebalanceTargetPairStats{Attempts: 100, Successes: 50})
	if score != 175 {
		t.Fatalf("expected healthy-pair EV = 175, got %d", score)
	}

	// Cold start (no attempts): prior 0.5 → EV = gain*0.5 - cost*0.5.
	// For gain=400 cost=50 → 175 (same as healthy with full data at 50% rate).
	score = evWeightedEconomicScore(400, 50, rebalanceTargetPairStats{})
	if score != 175 {
		t.Fatalf("expected cold-start prior EV = 175, got %d", score)
	}
}

// When SovereignEVWeightedScoring is on, buildAndOrderRebalanceCandidates
// must replace score = (gain - cost) with the EV-weighted formula. Dead
// pairs end up with negative scores and rank below healthy pairs even when
// their conditional profit is much higher.
// When ROIMin is below 1 the user is explicitly opting into loss-tolerant
// operation. profit_guardrail (gain >= cost, i.e. ROI >= 1) must stand down
// in that case so roi_guardrail with the user's threshold is the sole gate.
func TestBuildAndOrderRebalanceCandidatesProfitGuardrailRespectsLowROIMin(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.GainModelVersion = 3
	cfg.ROIMin = 0.5
	cfg.DeadbandPct = 0
	cfg.RebalanceCostFloorPpm = 0

	// Channel where v3 demand-capped gain lands between 0.5*cost and cost:
	// revenue7d=600, amount=1M, local=1M => historical = 600 (capped <= theoretical)
	// theoretical = 1M * 1000ppm * spread(=1-50/1000=0.95) = 950
	// demand>0 => gain=min(600, 950)=600. RebalanceCost7d=900 ppm * 1M = 900.
	// gain/cost = 0.667 => roi_guardrail (0.5) passes, profit_guardrail would
	// have killed it before this fix.
	channels := []RebalanceChannel{
		{
			ChannelID:            42,
			PeerAlias:            "loss-tolerant-target",
			Active:               true,
			EligibleAsTarget:     true,
			OutgoingFeePpm:       1000,
			PeerFeeRatePpm:       50,
			TargetAmountSat:      1_000_000,
			TargetOutboundPct:    100,
			LocalPct:             0,
			Revenue7dSat:         600,
			LocalBalanceSat:      1_000_000,
			CapacitySat:          2_000_000,
			RebalanceCost7dPpm:   900,
			RebalanceAmount7dSat: 1_000_000,
		},
	}
	plan := buildAndOrderRebalanceCandidates(rebalanceAutoScanCandidateInput{
		Channels: channels,
		Settings: map[uint64]channelSetting{42: {AutoEnabled: true}},
		Cfg:      cfg,
		ScanAt:   time.Now(),
	})
	if plan.ProfitSkipped != 0 {
		t.Fatalf("expected ProfitSkipped=0 when ROIMin<1, got %d", plan.ProfitSkipped)
	}
	if len(plan.Candidates) != 1 {
		t.Fatalf("expected 1 candidate to survive under loss-tolerant ROIMin, got %d", len(plan.Candidates))
	}
}

// Regression guard: when ROIMin is at the default (>=1), profit_guardrail
// must still fire for unprofitable candidates. This is the original behavior.
func TestBuildAndOrderRebalanceCandidatesProfitGuardrailFiresAtDefaultROIMin(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.GainModelVersion = 3
	cfg.ROIMin = 1.0 // default-equivalent
	cfg.DeadbandPct = 0
	cfg.RebalanceCostFloorPpm = 0

	// Same shape as the loss-tolerant test above: gain=600, cost=900, roi=0.67.
	channels := []RebalanceChannel{
		{
			ChannelID:            42,
			PeerAlias:            "unprofitable",
			Active:               true,
			EligibleAsTarget:     true,
			OutgoingFeePpm:       1000,
			PeerFeeRatePpm:       50,
			TargetAmountSat:      1_000_000,
			TargetOutboundPct:    100,
			LocalPct:             0,
			Revenue7dSat:         600,
			LocalBalanceSat:      1_000_000,
			CapacitySat:          2_000_000,
			RebalanceCost7dPpm:   900,
			RebalanceAmount7dSat: 1_000_000,
		},
	}
	plan := buildAndOrderRebalanceCandidates(rebalanceAutoScanCandidateInput{
		Channels: channels,
		Settings: map[uint64]channelSetting{42: {AutoEnabled: true}},
		Cfg:      cfg,
		ScanAt:   time.Now(),
	})
	// ROIMin=1 and roi=0.67 → roi_guardrail catches it first (it sits before
	// profit_guardrail in the code path), so either skip reason is acceptable
	// as long as the candidate is rejected.
	if len(plan.Candidates) != 0 {
		t.Fatalf("expected candidate blocked when ROIMin>=1, got %d candidates", len(plan.Candidates))
	}
	if plan.ROISkipped == 0 && plan.ProfitSkipped == 0 {
		t.Fatalf("expected roi_guardrail or profit_guardrail to fire, got neither")
	}
}

func TestBuildAndOrderRebalanceCandidatesUsesEVScoreWhenEnabled(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.GainModelVersion = 3
	cfg.SovereignEVWeightedScoring = true
	cfg.ROIMin = 0
	cfg.DeadbandPct = 0
	cfg.RebalanceCostFloorPpm = 0

	channels := []RebalanceChannel{
		{
			ChannelID:            1,
			PeerAlias:            "dead-high-conditional",
			Active:               true,
			EligibleAsTarget:     true,
			OutgoingFeePpm:       1000,
			PeerFeeRatePpm:       0,
			TargetAmountSat:      1_000_000,
			TargetOutboundPct:    100,
			LocalPct:             0,
			Revenue7dSat:         100,
			LocalBalanceSat:      1_000_000,
			CapacitySat:          2_000_000,
			RebalanceCost7dPpm:   50,
			RebalanceAmount7dSat: 1_000_000,
		},
		{
			ChannelID:            2,
			PeerAlias:            "healthy",
			Active:               true,
			EligibleAsTarget:     true,
			OutgoingFeePpm:       500,
			PeerFeeRatePpm:       50,
			TargetAmountSat:      1_000_000,
			TargetOutboundPct:    100,
			LocalPct:             0,
			Revenue7dSat:         100,
			LocalBalanceSat:      1_000_000,
			CapacitySat:          2_000_000,
			RebalanceCost7dPpm:   50,
			RebalanceAmount7dSat: 1_000_000,
		},
	}
	plan := buildAndOrderRebalanceCandidates(rebalanceAutoScanCandidateInput{
		Channels:         channels,
		Settings:         map[uint64]channelSetting{1: {AutoEnabled: true}, 2: {AutoEnabled: true}},
		Cfg:              cfg,
		SovereignRanking: true,
		PairStatsByTarget: map[uint64]rebalanceTargetPairStats{
			1: {Attempts: 2000, Successes: 0},  // empirically dead
			2: {Attempts: 200, Successes: 100}, // 50% rate
		},
		ScanAt: time.Now(),
	})
	if len(plan.Candidates) != 2 {
		t.Fatalf("expected 2 candidates, got %d", len(plan.Candidates))
	}
	// Healthy must rank above dead even though dead's conditional gain is
	// roughly 2× larger.
	if plan.Candidates[0].Channel.PeerAlias != "healthy" {
		t.Fatalf("expected healthy candidate first under v3 EV scoring, got %q (score=%d)",
			plan.Candidates[0].Channel.PeerAlias, plan.Candidates[0].Score)
	}
	if plan.Candidates[0].Score <= 0 {
		t.Fatalf("expected healthy candidate positive score, got %d", plan.Candidates[0].Score)
	}
	if plan.Candidates[1].Score >= 0 {
		t.Fatalf("expected dead candidate non-positive EV score, got %d", plan.Candidates[1].Score)
	}
}

func TestComputeDailyBudgetFromRevenueAppliesFloor(t *testing.T) {
	cfg := RebalanceConfig{
		DailyBudgetPct:    70,
		BudgetMode:        rebalanceBudgetModeHybridRevenue,
		DailyBudgetMinSat: 5000,
	}
	// 70% of (0.7*2600 + 0.3*2000) = 1694 → floored to 5000.
	total, base, shortTerm := computeDailyBudgetFromRevenue(cfg, 2000, 2600)
	if total != 5000 {
		t.Fatalf("expected floored total 5000, got %d", total)
	}
	if base != 1820 || shortTerm != 1400 {
		t.Fatalf("expected base/short-term untouched (1820/1400), got %d/%d", base, shortTerm)
	}
	cfg.DailyBudgetMinSat = 0
	total, _, _ = computeDailyBudgetFromRevenue(cfg, 2000, 2600)
	if total != 1694 {
		t.Fatalf("expected raw total 1694 without floor, got %d", total)
	}
	cfg.DailyBudgetMinSat = 1000
	total, _, _ = computeDailyBudgetFromRevenue(cfg, 2000, 2600)
	if total != 1694 {
		t.Fatalf("floor below the raw budget must not change it, got %d", total)
	}
}

func TestNormalizeRebalanceConfigClampsBudgetFloorAndKeepalive(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.DailyBudgetMinSat = -5
	cfg.DailyBudgetBaseDays = 3
	cfg.KeepaliveRefillAfterHours = 0
	cfg.KeepaliveRefillPct = 90
	cfg = normalizeRebalanceConfig(cfg)
	if cfg.DailyBudgetMinSat != 0 {
		t.Fatalf("expected negative floor clamped to 0, got %d", cfg.DailyBudgetMinSat)
	}
	if cfg.DailyBudgetBaseDays != dailyBudgetBaseDaysDefault {
		t.Fatalf("expected base days reset to default, got %d", cfg.DailyBudgetBaseDays)
	}
	if cfg.KeepaliveRefillAfterHours != keepaliveRefillAfterHoursDefault {
		t.Fatalf("expected keepalive hours reset to default, got %d", cfg.KeepaliveRefillAfterHours)
	}
	if cfg.KeepaliveRefillPct != keepaliveRefillPctDefault {
		t.Fatalf("expected keepalive pct reset to default, got %v", cfg.KeepaliveRefillPct)
	}
}

func TestEstimateSovereignTargetCostUsesNodeReferenceWhenHistoryThin(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.RebalanceCostFloorPpm = 50
	amount := int64(300_000)
	budgetCost := int64(400) // fee cap: 1333 ppm

	// No history, node reference 545 ppm → 654 ppm × 300k = 197 sat (< cap).
	got := estimateSovereignTargetCostWithReference(amount, 0, 0, budgetCost, 545, cfg)
	if got != 197 {
		t.Fatalf("expected reference-based cost 197, got %d", got)
	}
	// Reference above the cap is capped at the fee cap.
	got = estimateSovereignTargetCostWithReference(amount, 0, 0, budgetCost, 2000, cfg)
	if got != budgetCost {
		t.Fatalf("expected cost capped at budget %d, got %d", budgetCost, got)
	}
	// Thin per-channel history above the reference still wins.
	got = estimateSovereignTargetCostWithReference(amount, 1000, amount/4, budgetCost, 545, cfg)
	if got != 300 {
		t.Fatalf("expected historical 1000 ppm cost 300, got %d", got)
	}
	// Reliable history ignores the reference entirely.
	got = estimateSovereignTargetCostWithReference(amount, 100, amount, budgetCost, 545, cfg)
	if got != 30 {
		t.Fatalf("expected reliable historical cost 30, got %d", got)
	}
	// referencePpm 0 keeps the legacy full-cap behavior.
	got = estimateSovereignTargetCostWithReference(amount, 0, 0, budgetCost, 0, cfg)
	if got != budgetCost {
		t.Fatalf("expected legacy full-cap cost %d, got %d", budgetCost, got)
	}
}

func TestNodeRebalanceReferencePpm(t *testing.T) {
	costs := map[uint64]rebalanceCost7dStat{
		1: {FeeSat: 100, AmountSat: 200_000},
		2: {FeeSat: 300, AmountSat: 400_000},
		3: {FeeSat: 0, AmountSat: 900_000}, // free lot ignored
	}
	if got := nodeRebalanceReferencePpm(costs); got != 667 {
		t.Fatalf("expected 667 ppm (400 sat / 600k, ceil), got %d", got)
	}
	if got := nodeRebalanceReferencePpm(nil); got != 0 {
		t.Fatalf("expected 0 for empty map, got %d", got)
	}
}

func TestSovereignBudgetEfficiencyMinRatioAutofeeAligned(t *testing.T) {
	cfg := defaultRebalanceConfig()
	cfg.EconRatio = 0.75
	cfg.SovereignBudgetEfficiencyMinRatio = 0.20
	if got := sovereignBudgetEfficiencyMinRatioForConfig(cfg); got != 0.20 {
		t.Fatalf("alignment off must return configured 0.20, got %v", got)
	}
	cfg.SovereignEfficiencyAutofeeAligned = true
	// (1 - 1/1.10) / 0.75 = 0.1212 → 0.121
	if got := sovereignBudgetEfficiencyAutofeeAlignedCeiling(cfg); got != 0.121 {
		t.Fatalf("expected aligned ceiling 0.121, got %v", got)
	}
	if got := sovereignBudgetEfficiencyMinRatioForConfig(cfg); got != 0.121 {
		t.Fatalf("expected configured floor capped at 0.121, got %v", got)
	}
	cfg.SovereignBudgetEfficiencyMinRatio = 0.05
	if got := sovereignBudgetEfficiencyMinRatioForConfig(cfg); got != 0.05 {
		t.Fatalf("configured floor below the ceiling must be kept, got %v", got)
	}
}

func TestSovereignKeepaliveRefillEligibility(t *testing.T) {
	now := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)
	cfg := defaultRebalanceConfig()
	cfg.KeepaliveRefillEnabled = true
	cfg.KeepaliveRefillAfterHours = 48
	cfg.KeepaliveRefillPct = 5
	cfg.MinExecuteSat = 10_000
	cfg.MinSplitEnabled = true
	target := rebalanceTarget{
		Channel: RebalanceChannel{CapacitySat: 10_000_000, LocalBalanceSat: 100_000},
		AutomationIntent: &AutomationIntent{
			Kind:        automationIntentKindRefillTarget,
			ReasonCode:  "autofee_drained_target",
			FirstSeenAt: now.Add(-72 * time.Hour),
		},
	}
	if !sovereignKeepaliveRefillEligible(target, cfg, now) {
		t.Fatal("expected drained sink with 72h-old intent to be keepalive eligible")
	}
	if got := sovereignKeepaliveRefillAmount(target.Channel, cfg); got != 500_000 {
		t.Fatalf("expected keepalive amount 5%% of 10M = 500k, got %d", got)
	}

	disabled := cfg
	disabled.KeepaliveRefillEnabled = false
	if sovereignKeepaliveRefillEligible(target, disabled, now) {
		t.Fatal("keepalive must be opt-in")
	}
	young := target
	young.AutomationIntent = &AutomationIntent{Kind: automationIntentKindRefillTarget, ReasonCode: "autofee_drained_target", FirstSeenAt: now.Add(-10 * time.Hour)}
	if sovereignKeepaliveRefillEligible(young, cfg, now) {
		t.Fatal("intent younger than keepalive_refill_after_hours must not qualify")
	}
	wrongReason := target
	wrongReason.AutomationIntent = &AutomationIntent{Kind: automationIntentKindRefillTarget, ReasonCode: "autofee_low_outbound_target", FirstSeenAt: now.Add(-72 * time.Hour)}
	if sovereignKeepaliveRefillEligible(wrongReason, cfg, now) {
		t.Fatal("only drained/extreme-drained intents qualify")
	}
	notDrained := target
	notDrained.Channel.LocalBalanceSat = 900_000 // 9% > 5%
	if sovereignKeepaliveRefillEligible(notDrained, cfg, now) {
		t.Fatal("channel above keepalive pct must not qualify")
	}
	exploring := target
	exploring.ExplorationSlot = true
	if sovereignKeepaliveRefillEligible(exploring, cfg, now) {
		t.Fatal("exploration slots already bypass the same gates; no double mark")
	}
	noIntent := target
	noIntent.AutomationIntent = nil
	if sovereignKeepaliveRefillEligible(noIntent, cfg, now) {
		t.Fatal("keepalive requires an admitted AutoFee refill intent")
	}
	small := rebalanceTarget{Channel: RebalanceChannel{CapacitySat: 100_000, LocalBalanceSat: 0}}
	if got := sovereignKeepaliveRefillAmount(small.Channel, cfg); got != 10_000 {
		t.Fatalf("expected keepalive amount raised to min_execute 10k, got %d", got)
	}
}

func TestSovereignKeepaliveRecentlyFailedBackoff(t *testing.T) {
	now := time.Date(2026, 9, 27, 18, 0, 0, 0, time.UTC)
	clean := rebalanceTarget{}
	if sovereignKeepaliveRecentlyFailed(clean, defaultRebalanceConfig(), now) {
		t.Fatal("target without failures must not be in backoff")
	}
	structural := rebalanceTarget{StructuralCooldown: sovereignTargetStructuralCooldownStat{Failures: 1, LastFailureAt: now.Add(-2 * time.Hour)}}
	if !sovereignKeepaliveRecentlyFailed(structural, defaultRebalanceConfig(), now) {
		t.Fatal("structural failure 2h ago must hold keepalive back")
	}
	old := rebalanceTarget{StructuralCooldown: sovereignTargetStructuralCooldownStat{Failures: 1, LastFailureAt: now.Add(-7 * time.Hour)}}
	if sovereignKeepaliveRecentlyFailed(old, defaultRebalanceConfig(), now) {
		t.Fatal("failure older than the backoff must not hold keepalive back")
	}
	recovered := rebalanceTarget{StructuralCooldown: sovereignTargetStructuralCooldownStat{Failures: 1, LastFailureAt: now.Add(-2 * time.Hour), LastSuccessAt: now.Add(-1 * time.Hour)}}
	if sovereignKeepaliveRecentlyFailed(recovered, defaultRebalanceConfig(), now) {
		t.Fatal("a success after the failure clears the backoff")
	}
	pair := rebalanceTarget{PairStats: rebalanceTargetPairStats{RecentLastFailAt: now.Add(-30 * time.Minute)}}
	if !sovereignKeepaliveRecentlyFailed(pair, defaultRebalanceConfig(), now) {
		t.Fatal("recent pair-level failure must hold keepalive back")
	}
	pairRecovered := rebalanceTarget{PairStats: rebalanceTargetPairStats{RecentLastFailAt: now.Add(-30 * time.Minute), RecentLastSuccessAt: now.Add(-10 * time.Minute)}}
	if sovereignKeepaliveRecentlyFailed(pairRecovered, defaultRebalanceConfig(), now) {
		t.Fatal("pair-level success after the failure clears the backoff")
	}
}

func TestShouldQuarantineBroadSourceFailuresRequiresReachableTargets(t *testing.T) {
	now := time.Now()
	base := recentCooldownStat{Attempts: 40, Failures: 40, DistinctTargets: 8, LastFailureAt: now.Add(-10 * time.Minute)}
	// Legacy stat (reachability not computed): unchanged behaviour.
	if !shouldQuarantineBroadSourceFailures(base, now) {
		t.Fatal("legacy stat without reachability must still quarantine")
	}
	// All targets dead for everyone: the source is not the problem.
	dead := base
	dead.ReachabilityKnown = true
	dead.ReachableFailedTargets = 0
	if shouldQuarantineBroadSourceFailures(dead, now) {
		t.Fatal("failures only on unreachable targets must not quarantine the source")
	}
	// Failing on targets other sources reach: genuinely bad source.
	bad := base
	bad.ReachabilityKnown = true
	bad.ReachableFailedTargets = sourceRouteabilityMinTargets
	if !shouldQuarantineBroadSourceFailures(bad, now) {
		t.Fatal("failures on reachable targets must quarantine the source")
	}
	few := bad
	few.ReachableFailedTargets = sourceRouteabilityMinTargets - 1
	if shouldQuarantineBroadSourceFailures(few, now) {
		t.Fatal("below the reachable-target threshold must not quarantine")
	}
}

func TestSourceRouteabilityQuarantineHoursKnob(t *testing.T) {
	cfg := defaultRebalanceConfig()
	if got := sourceRouteabilityTTLForConfig(cfg); got != sourceRouteabilityTTL {
		t.Fatalf("default knob must equal the legacy TTL, got %v", got)
	}
	cfg.SourceRouteabilityQuarantineHours = 2
	if got := sourceRouteabilityTTLForConfig(cfg); got != 2*time.Hour {
		t.Fatalf("expected 2h TTL, got %v", got)
	}
	cfg.SourceRouteabilityQuarantineHours = 0
	if got := normalizeRebalanceConfig(cfg).SourceRouteabilityQuarantineHours; got != sourceRouteabilityHoursDefault {
		t.Fatalf("expected out-of-range knob reset to default, got %d", got)
	}
	cfg.SourceRouteabilityQuarantineHours = 99
	if got := normalizeRebalanceConfig(cfg).SourceRouteabilityQuarantineHours; got != sourceRouteabilityHoursDefault {
		t.Fatalf("expected out-of-range knob reset to default, got %d", got)
	}

	now := time.Now()
	stat := recentCooldownStat{Attempts: 40, Failures: 40, DistinctTargets: 8, ReachabilityKnown: true, ReachableFailedTargets: 8, LastFailureAt: now.Add(-3 * time.Hour)}
	if !shouldQuarantineBroadSourceFailuresWithTTL(stat, now, 6*time.Hour) {
		t.Fatal("failure 3h ago is inside a 6h TTL")
	}
	if shouldQuarantineBroadSourceFailuresWithTTL(stat, now, 2*time.Hour) {
		t.Fatal("failure 3h ago is outside a 2h TTL")
	}
	// Keepalive backoff follows the same knob.
	short := defaultRebalanceConfig()
	short.SourceRouteabilityQuarantineHours = 1
	target := rebalanceTarget{StructuralCooldown: sovereignTargetStructuralCooldownStat{Failures: 1, LastFailureAt: now.Add(-2 * time.Hour)}}
	if sovereignKeepaliveRecentlyFailed(target, short, now) {
		t.Fatal("2h-old failure must not hold keepalive back with a 1h window")
	}
}

func TestDeriveRebalanceEconomicEnvelopeIgnoresSmallPaidLots(t *testing.T) {
	cfg := RebalanceConfig{DeadbandPct: 3, EconRatio: 0.8, MinAmountSat: 100_000, MinSplitEnabled: true, MinExecuteSat: 10_000}
	setting := channelSetting{AutoEnabled: true, UseDefaultEconRatio: true}
	// BitcoinVN, 15/10: one 100k lot at 1034 ppm in a 6M channel, peer at 29 ppm.
	got := deriveRebalanceEconomicEnvelope(cfg, setting, true, true, false, true, 1, 25, 923, 0, 29, 0, 1034, 100_000, 6_000_000)
	if got.RequiredCostPpm != 0 || got.FeeFloorPpm != 0 {
		t.Fatalf("a lot under 10%% of capacity must not floor the channel (we opened it: seed-driven), got %+v", got)
	}
	// Same small lot on a peer-opened channel: the peer price still floors a refill.
	got = deriveRebalanceEconomicEnvelope(cfg, setting, false, true, false, true, 1, 25, 923, 0, 29, 0, 1034, 100_000, 6_000_000)
	if got.RequiredCostPpm != 29 || got.FloorReason != "peer_fee_budget" {
		t.Fatalf("small lot ignored, peer floor kept, got %+v", got)
	}
	// The same cost on 1.9M of a 10M channel (Authenticity) still counts.
	got = deriveRebalanceEconomicEnvelope(cfg, setting, true, true, false, true, 22, 40, 860, 0, 0, 0, 864, 1_900_000, 10_000_000)
	if got.RequiredCostPpm != 864 || got.FloorReason != "rebalance_cost_budget" {
		t.Fatalf("a lot of 19%% of capacity keeps its floor, got %+v", got)
	}
	// Unknown capacity: the cost counts as before.
	got = deriveRebalanceEconomicEnvelope(cfg, setting, true, true, false, true, 1, 25, 923, 0, 29, 0, 1034, 100_000, 0)
	if got.RequiredCostPpm != 1034 {
		t.Fatalf("without capacity the rule is inert, got %+v", got)
	}
}

func TestDeriveRebalanceEconomicEnvelopeReferenceLotIsTheFirstLot(t *testing.T) {
	// Harry Potter, Friendspool 17/10/2026: peer 24 ppm + 1 sat base fee,
	// realized sale 119 ppm, econ 0.8, 11% local against a 30% target. With
	// the 10k rung as reference the peer cost was 124 ppm against a 95 ppm
	// budget: pricing infeasible, no job for days, 1.8k sats sold in 7d.
	cfg := RebalanceConfig{DeadbandPct: 2, EconRatio: 0.8, MinAmountSat: 100_000, MinSplitEnabled: true, MinExecuteSat: 10_000}
	setting := channelSetting{AutoEnabled: true, UseDefaultEconRatio: true}
	got := deriveRebalanceEconomicEnvelope(cfg, setting, false, true, false, true, 11, 30, 119, 0, 24, 1000, 0, 0, 10_000_000)
	if got.ReferenceAmountSat != 100_000 {
		t.Fatalf("reference must be the first executed lot, got %+v", got)
	}
	if got.PeerCostPpm != 34 || got.RequiredCostPpm != 34 || got.FeeFloorPpm != 43 || got.FloorReason != "peer_fee_budget" {
		t.Fatalf("peer cost must amortise the base fee over 100k, got %+v", got)
	}
	if got.FeeBudgetPpm < got.PeerCostPpm {
		t.Fatalf("a 119 ppm sale must afford a 24 ppm + 1 sat peer: budget %d < cost %d", got.FeeBudgetPpm, got.PeerCostPpm)
	}
}

func TestNewChannelAutoEnabledDefaultFollowsTheInitiator(t *testing.T) {
	if !newChannelAutoEnabledDefault(true) {
		t.Fatal("a channel we opened is born with the autopilot enabled")
	}
	if newChannelAutoEnabledDefault(false) {
		t.Fatal("a remotely opened channel waits for the operator")
	}
}

func TestFilterGuaranteedRunnableTargetsMatchesJobEligibility(t *testing.T) {
	cfg := RebalanceConfig{DeadbandPct: 1}
	targets := []RebalanceChannel{
		// Our fee equals the peer's: the pool accepts it, the job refuses it.
		{ChannelID: 1, Active: true, LocalPct: 3, TargetOutboundPct: 10, TargetAmountSat: 350_000, OutgoingFeePpm: 1, PeerFeeRatePpm: 1},
		// Our fee above the peer's and a deficit beyond the deadband: runs.
		{ChannelID: 2, Active: true, LocalPct: 2, TargetOutboundPct: 50, TargetAmountSat: 2_000_000, OutgoingFeePpm: 2_400, PeerFeeRatePpm: 0},
		// Deficit inside the deadband.
		{ChannelID: 3, Active: true, LocalPct: 9.5, TargetOutboundPct: 10, TargetAmountSat: 25_000, OutgoingFeePpm: 500, PeerFeeRatePpm: 10},
		// Inactive channel.
		{ChannelID: 4, Active: false, LocalPct: 2, TargetOutboundPct: 50, TargetAmountSat: 2_000_000, OutgoingFeePpm: 500, PeerFeeRatePpm: 10},
	}
	kept, skipped := filterGuaranteedRunnableTargets(targets, cfg)
	if skipped != 3 || len(kept) != 1 || kept[0].ChannelID != 2 {
		t.Fatalf("expected only channel 2 kept and 3 skipped, got kept=%+v skipped=%d", kept, skipped)
	}
	for _, target := range targets {
		runs := rebalanceTargetEligibleForJob(target, cfg, target.TargetAmountSat, false)
		inKept := len(kept) == 1 && kept[0].ChannelID == target.ChannelID
		if runs != inKept {
			t.Fatalf("channel %d: job eligibility %v but filter kept %v", target.ChannelID, runs, inKept)
		}
	}
}

func TestFilterGuaranteedRebalanceTargetsStructuralCooldown(t *testing.T) {
	now := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	cfg := RebalanceConfig{SovereignStructuralCooldownRepeatHours: 6}
	targets := []RebalanceChannel{
		{ChannelID: 1, GuaranteedRebalanceEnabled: true, EligibleAsManualTarget: true},
		{ChannelID: 2, GuaranteedRebalanceEnabled: true, EligibleAsManualTarget: true},
		{ChannelID: 3, GuaranteedRebalanceEnabled: true, EligibleAsManualTarget: true},
		{ChannelID: 4, GuaranteedRebalanceEnabled: true, EligibleAsManualTarget: true},
	}
	cooldowns := map[uint64]sovereignTargetStructuralCooldownStat{
		// first structural failure 30 min ago: inside the 2h window.
		1: {TargetChannelID: 1, Failures: 1, LastFailureAttempts: 24, LastFailureAt: now.Add(-30 * time.Minute)},
		// repeated failures, last one 5h ago: inside the 6h repeat window.
		2: {TargetChannelID: 2, Failures: 4, LastFailureAttempts: 31, LastFailureAt: now.Add(-5 * time.Hour)},
		// repeated failures but a success came after: cooldown cleared.
		3: {TargetChannelID: 3, Failures: 4, LastFailureAttempts: 31, LastFailureAt: now.Add(-1 * time.Hour), LastSuccessAt: now.Add(-20 * time.Minute)},
	}
	kept, skipped := filterGuaranteedRebalanceTargets(targets, cooldowns, cfg, now)
	if skipped != 2 {
		t.Fatalf("expected 2 guaranteed targets skipped by structural cooldown, got %d", skipped)
	}
	if len(kept) != 2 || kept[0].ChannelID != 3 || kept[1].ChannelID != 4 {
		t.Fatalf("expected channels 3 and 4 to stay eligible, got %+v", kept)
	}
	// Once the window elapses the target is eligible again.
	kept, skipped = filterGuaranteedRebalanceTargets(targets, cooldowns, cfg, now.Add(7*time.Hour))
	if skipped != 0 || len(kept) != 4 {
		t.Fatalf("expected no skips after the repeat window, got skipped=%d kept=%d", skipped, len(kept))
	}
	// No cooldown data keeps the pool untouched.
	kept, skipped = filterGuaranteedRebalanceTargets(targets, nil, cfg, now)
	if skipped != 0 || len(kept) != 4 {
		t.Fatalf("expected untouched pool without cooldown data, got skipped=%d kept=%d", skipped, len(kept))
	}
}

func TestSovereignStructuralCooldownMinAttemptsFollowsSourcePool(t *testing.T) {
	cases := map[int]int{
		0:  sovereignTargetStructuralCooldownMinAttempts, // unknown pool keeps the fixed floor
		-1: sovereignTargetStructuralCooldownMinAttempts,
		1:  1,
		12: 12,
		14: 14,
		20: sovereignTargetStructuralCooldownMinAttempts,
		32: sovereignTargetStructuralCooldownMinAttempts, // never above the fixed floor
	}
	for pool, want := range cases {
		if got := sovereignStructuralCooldownMinAttempts(pool); got != want {
			t.Fatalf("pool=%d: min attempts=%d want %d", pool, got, want)
		}
	}
	channels := []RebalanceChannel{
		{ChannelID: 1, EligibleAsSource: true},
		{ChannelID: 2},
		{ChannelID: 3, EligibleAsSource: true},
		{ChannelID: 4, EligibleAsSource: false},
	}
	if got := countEligibleRebalanceSources(channels); got != 2 {
		t.Fatalf("expected 2 eligible sources, got %d", got)
	}
	if got := countEligibleRebalanceSources(nil); got != 0 {
		t.Fatalf("expected 0 eligible sources for empty pool, got %d", got)
	}
}
