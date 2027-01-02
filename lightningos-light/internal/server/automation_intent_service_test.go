package server

import (
	"testing"
	"time"

	"lightningos-light/internal/lndclient"
)

func TestValidateAutomationIntentConfigUpdate(t *testing.T) {
	validMode := automationIntentModeShadow
	validMultiplier := 1.2
	validConfidence := 0.7
	if err := validateAutomationIntentConfigUpdate(AutomationIntentConfigUpdate{
		Mode: &validMode, RefillScoreMultiplier: &validMultiplier, MinConfidence: &validConfidence,
	}); err != nil {
		t.Fatalf("expected valid config: %v", err)
	}

	invalidMode := "automatic"
	if err := validateAutomationIntentConfigUpdate(AutomationIntentConfigUpdate{Mode: &invalidMode}); err == nil {
		t.Fatal("expected invalid mode to fail")
	}
	invalidMultiplier := 1.6
	if err := validateAutomationIntentConfigUpdate(AutomationIntentConfigUpdate{RefillScoreMultiplier: &invalidMultiplier}); err == nil {
		t.Fatal("expected invalid multiplier to fail")
	}
}

func TestApplyRefillTargetIntentsHonorsModeProfileAndConfidence(t *testing.T) {
	intent := AutomationIntent{
		ID: 1, ChannelID: 42, Kind: automationIntentKindRefillTarget,
		Confidence: 0.8, ReasonCode: "test",
	}
	makeCandidates := func() []rebalanceTarget {
		return []rebalanceTarget{{Channel: RebalanceChannel{ChannelID: 42}, Score: 1000}}
	}

	shadow := makeCandidates()
	count := applyRefillTargetIntents(shadow, map[uint64][]AutomationIntent{42: {intent}}, AutomationIntentConfig{
		Mode: automationIntentModeShadow, RefillScoreMultiplier: 1.2, MinConfidence: 0.7,
	}, rebalanceProfileBalanced)
	if count != 1 || shadow[0].Score != 1000 || !shadow[0].IntentShadow || shadow[0].IntentScoreAfter != 1160 {
		t.Fatalf("unexpected shadow result: count=%d target=%+v", count, shadow[0])
	}

	enforced := makeCandidates()
	applyRefillTargetIntents(enforced, map[uint64][]AutomationIntent{42: {intent}}, AutomationIntentConfig{
		Mode: automationIntentModeEnforce, RefillScoreMultiplier: 1.2, MinConfidence: 0.7,
	}, rebalanceProfileBalanced)
	if enforced[0].Score != 1160 || !enforced[0].IntentApplied {
		t.Fatalf("expected balanced enforce score 1160, got %+v", enforced[0])
	}

	conservative := makeCandidates()
	applyRefillTargetIntents(conservative, map[uint64][]AutomationIntent{42: {intent}}, AutomationIntentConfig{
		Mode: automationIntentModeEnforce, RefillScoreMultiplier: 1.2, MinConfidence: 0.7,
	}, rebalanceProfileConservative)
	if conservative[0].Score != 1080 {
		t.Fatalf("expected conservative score 1080, got %d", conservative[0].Score)
	}
	negative := []rebalanceTarget{{Channel: RebalanceChannel{ChannelID: 42}, Score: -1000}}
	applyRefillTargetIntents(negative, map[uint64][]AutomationIntent{42: {intent}}, AutomationIntentConfig{
		Mode: automationIntentModeEnforce, RefillScoreMultiplier: 1.2, MinConfidence: 0.7,
	}, rebalanceProfileBalanced)
	if negative[0].Score != -862 {
		t.Fatalf("expected negative score to move toward zero, got %d", negative[0].Score)
	}

	lowConfidence := makeCandidates()
	intent.Confidence = 0.6
	if got := applyRefillTargetIntents(lowConfidence, map[uint64][]AutomationIntent{42: {intent}}, AutomationIntentConfig{
		Mode: automationIntentModeEnforce, RefillScoreMultiplier: 1.2, MinConfidence: 0.7,
	}, rebalanceProfileAggressive); got != 0 || lowConfidence[0].Score != 1000 {
		t.Fatalf("low-confidence intent must not apply: count=%d score=%d", got, lowConfidence[0].Score)
	}
}

func TestApplyProtectFeeFloorIntentEnforcesUpwardAndDownwardFloor(t *testing.T) {
	intent := AutomationIntent{ID: 7, Kind: automationIntentKindProtectFeeFloor, Confidence: 0.9, FeeFloorPPM: 400}
	cfg := AutomationIntentConfig{Mode: automationIntentModeEnforce, MinConfidence: 0.7}

	ppm, apply, selected, shadow := applyProtectFeeFloorIntent(500, 300, true, []AutomationIntent{intent}, cfg, 1, 2000)
	if ppm != 400 || !apply || selected == nil || shadow {
		t.Fatalf("expected downward decision capped at 400: ppm=%d apply=%v selected=%v shadow=%v", ppm, apply, selected, shadow)
	}
	ppm, apply, selected, _ = applyProtectFeeFloorIntent(350, 300, true, []AutomationIntent{intent}, cfg, 1, 2000)
	if ppm != 400 || !apply || selected == nil {
		t.Fatalf("floor above local fee should raise current fee: ppm=%d apply=%v selected=%v", ppm, apply, selected)
	}
	ppm, apply, selected, _ = applyProtectFeeFloorIntent(300, 450, true, []AutomationIntent{intent}, cfg, 1, 2000)
	if ppm != 450 || !apply || selected != nil {
		t.Fatalf("upward decision must remain untouched: ppm=%d apply=%v selected=%v", ppm, apply, selected)
	}
	ppm, apply, selected, _ = applyProtectFeeFloorIntent(350, 350, false, []AutomationIntent{intent}, cfg, 1, 2000)
	if ppm != 400 || !apply || selected == nil {
		t.Fatalf("floor must repair a held decision below the economic minimum: ppm=%d apply=%v selected=%v", ppm, apply, selected)
	}
	ppm, apply, selected, _ = applyProtectFeeFloorIntent(350, 300, true, []AutomationIntent{intent}, cfg, 1, 375)
	if ppm != 375 || !apply || selected == nil {
		t.Fatalf("external fee ceiling must clamp the floor: ppm=%d apply=%v selected=%v", ppm, apply, selected)
	}

	cfg.Mode = automationIntentModeShadow
	ppm, apply, selected, shadow = applyProtectFeeFloorIntent(500, 300, true, []AutomationIntent{intent}, cfg, 1, 2000)
	if ppm != 400 || !apply || selected == nil || !shadow {
		t.Fatalf("shadow must return the hypothetical effect without applying it: ppm=%d apply=%v selected=%v shadow=%v", ppm, apply, selected, shadow)
	}
}

func TestDeriveRefillTargetIntentUsesAutofeeCalibrationAndRebalanceEligibility(t *testing.T) {
	now := time.Date(2026, 7, 14, 12, 0, 0, 0, time.UTC)
	engine := &autofeeEngine{
		profile: autofeeProfile{Name: "moderate"},
		calib:   autofeeCalibration{NodeClass: "M", LiquidityClass: "balanced"},
		now:     now,
		automationIntentConfig: AutomationIntentConfig{
			Mode: automationIntentModeShadow, RefillTargetTTLSec: 21600,
			RefillScoreMultiplier: 1.2, MinConfidence: 0.7,
		},
		rebalanceRuntime: map[uint64]autofeeRebalanceRuntimeSnapshot{
			42: {AutoEnabled: true, EligibleAsTarget: true, TargetAmountSat: 500_000, TargetOutboundPct: 20, LocalBalancePct: 1, ROIEstimate: 1.4, ROIEstimateValid: true},
		},
	}
	channel := lndclient.ChannelInfo{ChannelID: 42, ChannelPoint: "tx:0", Active: true}
	decision := &decision{ChannelID: 42, LiquidityState: "extreme-drained", OutRatio: 0.01, LocalPpm: 500, Target: 650, NewPpm: 600, FwdCount: 3}
	intent, ok := engine.deriveRefillTargetIntent(channel, decision, "run-1")
	if !ok {
		t.Fatal("expected eligible extreme-drained channel to publish intent")
	}
	if intent.ProducerProfile != "moderate" || intent.ProducerNodeClass != "M" || intent.ProducerLiquidityClass != "balanced" {
		t.Fatalf("producer calibration provenance missing: %+v", intent)
	}
	if intent.ExpiresAt.Sub(now) != 6*time.Hour {
		t.Fatalf("unexpected ttl: %s", intent.ExpiresAt.Sub(now))
	}

	engine.rebalanceRuntime[42] = autofeeRebalanceRuntimeSnapshot{AutoEnabled: true, EligibleAsTarget: false}
	if _, ok := engine.deriveRefillTargetIntent(channel, decision, "run-2"); ok {
		t.Fatal("intent must not bypass rebalance eligibility")
	}
}

func TestDeriveRefillTargetIntentUsesLiveDeficitForLowLiquidity(t *testing.T) {
	engine := &autofeeEngine{
		now:                    time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC),
		automationIntentConfig: AutomationIntentConfig{Mode: automationIntentModeEnforce, MinConfidence: .8, RefillTargetTTLSec: 3600},
		rebalanceRuntime: map[uint64]autofeeRebalanceRuntimeSnapshot{
			7: {AutoEnabled: true, EligibleAsTarget: true, TargetAmountSat: 300_000, TargetOutboundPct: 20, LocalBalancePct: 9},
		},
	}
	channel := lndclient.ChannelInfo{ChannelID: 7, ChannelPoint: "low:0"}
	intent, ok := engine.deriveRefillTargetIntent(channel, &decision{LiquidityState: autofeeLiquidityStateLow}, "run-low")
	if !ok || intent.ReasonCode != "autofee_low_outbound_target" {
		t.Fatalf("expected low-liquidity intent, got ok=%v intent=%+v", ok, intent)
	}

	runtime := engine.rebalanceRuntime[7]
	runtime.TargetAmountSat = 0
	engine.rebalanceRuntime[7] = runtime
	if _, ok := engine.deriveRefillTargetIntent(channel, &decision{LiquidityState: autofeeLiquidityStateExtremeDrained}, "run-full"); ok {
		t.Fatal("target without a live deficit must not publish a refill intent")
	}
}

func TestProtectFeeFloorIntentsForClassDropsPeerFloorForSelfRefilling(t *testing.T) {
	cfg := AutomationIntentConfig{Mode: automationIntentModeEnforce, MinConfidence: 0.7}
	peer := AutomationIntent{ID: 1, Kind: automationIntentKindProtectFeeFloor, Confidence: 0.92, FeeFloorPPM: 817, ReasonCode: automationIntentReasonPeerFeeBudget}
	paid := AutomationIntent{ID: 2, Kind: automationIntentKindProtectFeeFloor, Confidence: 0.95, FeeFloorPPM: 233, ReasonCode: "rebalance_cost_budget"}
	hold := AutomationIntent{ID: 3, Kind: automationIntentKindProtectFeeFloor, Confidence: 0.85, FeeFloorPPM: 300, ReasonCode: "rebalance_peer_policy_unavailable_hold"}
	refill := AutomationIntent{ID: 4, Kind: automationIntentKindRefillTarget, Confidence: 0.9, ReasonCode: automationIntentReasonPeerFeeBudget}

	// TennisNbtc: router at 53 ppm, AutoFee target 56, peer at 653 ppm.
	for _, class := range []string{"router", "source", " Router "} {
		ppm, apply, selected, _ := applyProtectFeeFloorIntent(53, 56, true, protectFeeFloorIntentsForClass([]AutomationIntent{peer}, class), cfg, 1, 5000)
		if ppm != 56 || !apply || selected != nil {
			t.Fatalf("%q must keep its own target, not the peer floor: ppm=%d apply=%v selected=%v", class, ppm, apply, selected)
		}
	}
	for _, class := range []string{"sink", "", "unknown"} {
		ppm, _, selected, _ := applyProtectFeeFloorIntent(53, 56, true, protectFeeFloorIntentsForClass([]AutomationIntent{peer}, class), cfg, 1, 5000)
		if ppm != 817 || selected == nil {
			t.Fatalf("%q must keep the peer floor: ppm=%d selected=%v", class, ppm, selected)
		}
	}

	// Paid liquidity and the unknown-policy hold protect every class.
	ppm, _, selected, _ := applyProtectFeeFloorIntent(53, 56, true, protectFeeFloorIntentsForClass([]AutomationIntent{peer, paid}, "router"), cfg, 1, 5000)
	if ppm != 233 || selected == nil || selected.ID != 2 {
		t.Fatalf("router must keep the paid-cost floor: ppm=%d selected=%v", ppm, selected)
	}
	ppm, _, selected, _ = applyProtectFeeFloorIntent(53, 56, true, protectFeeFloorIntentsForClass([]AutomationIntent{hold}, "source"), cfg, 1, 5000)
	if ppm != 300 || selected == nil || selected.ID != 3 {
		t.Fatalf("source must keep the unknown-policy hold: ppm=%d selected=%v", ppm, selected)
	}

	// Other intent kinds pass through untouched.
	if got := protectFeeFloorIntentsForClass([]AutomationIntent{peer, refill}, "router"); len(got) != 1 || got[0].ID != 4 {
		t.Fatalf("only the peer-fee floor is dropped: %+v", got)
	}
}
