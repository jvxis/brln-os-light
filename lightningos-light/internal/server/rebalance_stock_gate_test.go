package server

import (
	"context"
	"testing"
	"time"
)

func stockGateTestConfig() RebalanceConfig {
	cfg := defaultRebalanceConfig()
	cfg.StockGateEnabled = true
	cfg.StockGateMinStockPct = 10
	cfg.StockGateCoverDays = 3
	return cfg
}

func stockGateLot(jobID int64, channelID uint64, completedAt time.Time, sentSat int64) rebalanceAttributionLot {
	return rebalanceAttributionLot{JobID: jobID, TargetChannelID: channelID, Status: "succeeded",
		TriggerReason: rebalanceSovereignReason, CompletedAt: completedAt, SentSat: sentSat, FeePaidSat: sentSat / 2000}
}

func TestStockGateNeverBlocksTheFirstRefills(t *testing.T) {
	cfg := stockGateTestConfig()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	channels := []sovereignStockChannel{{ChannelID: 1, PeerPubkey: "peer-a", LocalBalanceSat: 5_000_000}}
	const capacity = int64(5_000_000)

	// One unsold lot bigger than the whole working stock: still allowed. The
	// operator asked that the gate never fires on the first rebalance.
	one := []rebalanceAttributionLot{stockGateLot(1, 1, now.Add(-6*time.Hour), 900_000)}
	level := buildSovereignStockLevels(one, nil, channels, cfg, now)[1]
	if !level.Known || level.UnsoldSat != 900_000 || level.UnsoldLots != 1 {
		t.Fatalf("unexpected level for a single lot: %+v", level)
	}
	if sovereignStockGateBlocks(level, capacity, cfg) {
		t.Fatal("a single unsold lot must never block the next purchase")
	}

	// Two small lots below the working stock (10% of 5M = 500k) while the peer
	// sells more than that share: allowed.
	small := []rebalanceAttributionLot{
		stockGateLot(1, 1, now.Add(-8*time.Hour), 150_000),
		stockGateLot(2, 1, now.Add(-6*time.Hour), 150_000),
	}
	selling := []rebalanceAttributionForward{{ID: 1, TargetChannelID: 1, OccurredAt: now.Add(-48 * time.Hour), AmountSat: 600_000, FeeMsat: 1}}
	level = buildSovereignStockLevels(small, selling, channels, cfg, now)[1]
	if sovereignStockGateBlocks(level, capacity, cfg) {
		t.Fatalf("300k unsold is below the 500k working stock, must not block: %+v", level)
	}

	// Two lots that fill the working stock with no sale: now it waits.
	full := []rebalanceAttributionLot{
		stockGateLot(1, 1, now.Add(-8*time.Hour), 250_000),
		stockGateLot(2, 1, now.Add(-6*time.Hour), 250_000),
	}
	level = buildSovereignStockLevels(full, selling, channels, cfg, now)[1]
	if !sovereignStockGateBlocks(level, capacity, cfg) {
		t.Fatalf("working stock reached with zero sales must block: %+v", level)
	}
}

// 0.5.53: the capacity share is only the working stock while the peer's demand
// is unknown or larger than it. A peer that sold less than the share in the
// whole window gets its demand as working stock, never below the first two
// lots, so paid stock stops piling up in channels that do not sell.
func TestStockGateWorkingStockFollowsDemand(t *testing.T) {
	cfg := stockGateTestConfig()
	cfg.MinAmountSat = 100_000
	now := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	const capacity = int64(50_000_000) // 10% = 5M of working stock on paper
	channels := []sovereignStockChannel{{ChannelID: 1, PeerPubkey: "peer-bfx", LocalBalanceSat: 7_000_000}}

	// No sale in the window: the working stock is the first two lots (200k).
	noSale := sovereignStockLevel{Known: true, WindowDays: 7, UnsoldSat: 3_900_000, UnsoldLots: 4, LocalSat: 7_000_000}
	if allowed := sovereignStockGateAllowedSat(noSale, capacity, cfg); allowed != 200_000 {
		t.Fatalf("zero demand must bound the working stock to two start lots, got %d", allowed)
	}
	if !sovereignStockGateBlocks(noSale, capacity, cfg) {
		t.Fatal("3.9M of unsold paid stock in a peer that sold nothing in 7 days must block")
	}

	// A little demand (600k in 7 days): the working stock is that demand, not 5M.
	thin := sovereignStockLevel{Known: true, WindowDays: 7, UnsoldSat: 1_000_000, UnsoldLots: 2, DemandSat: 600_000, LocalSat: 7_000_000}
	if allowed := sovereignStockGateAllowedSat(thin, capacity, cfg); allowed != 600_000 {
		t.Fatalf("demand below the share must become the working stock, got %d", allowed)
	}
	if !sovereignStockGateBlocks(thin, capacity, cfg) {
		t.Fatal("1M unsold against 600k of weekly demand must block")
	}
	thin.UnsoldSat = 500_000
	if sovereignStockGateBlocks(thin, capacity, cfg) {
		t.Fatal("unsold stock below the demand must still be refillable")
	}

	// Demand above the share: the old rule stands (share, then the cover).
	seller := sovereignStockLevel{Known: true, WindowDays: 7, UnsoldSat: 4_800_000, UnsoldLots: 3, DemandSat: 7_000_000, LocalSat: 10_000_000}
	if allowed := sovereignStockGateAllowedSat(seller, capacity, cfg); allowed != 5_000_000 {
		t.Fatalf("a seller above the share keeps the 5M working stock, got %d", allowed)
	}
	seller.DemandSat = 21_000_000 // 3M/day → 9M of cover
	if allowed := sovereignStockGateAllowedSat(seller, capacity, cfg); allowed != 9_000_000 {
		t.Fatalf("cover_days must still deepen the stock of a proven seller, got %d", allowed)
	}

	// The first refills of a drained peer are untouched: one lot never blocks,
	// and two lots below the start-amount floor do not either.
	first := buildSovereignStockLevels([]rebalanceAttributionLot{stockGateLot(1, 1, now.Add(-6*time.Hour), 900_000)}, nil, channels, cfg, now)[1]
	if sovereignStockGateBlocks(first, capacity, cfg) {
		t.Fatal("a single unsold lot must never block, whatever the demand")
	}
	two := buildSovereignStockLevels([]rebalanceAttributionLot{
		stockGateLot(1, 1, now.Add(-8*time.Hour), 90_000),
		stockGateLot(2, 1, now.Add(-6*time.Hour), 90_000),
	}, nil, channels, cfg, now)[1]
	if sovereignStockGateBlocks(two, capacity, cfg) {
		t.Fatalf("180k unsold is below the two-lot floor of 200k, must not block: %+v", two)
	}

	// The bound needs a pile: a peer that holds less than the working stock
	// (the paid liquidity left by another path) keeps the capacity share.
	empty := sovereignStockLevel{Known: true, WindowDays: 7, UnsoldSat: 900_000, UnsoldLots: 2, LocalSat: 900_000}
	if allowed := sovereignStockGateAllowedSat(empty, capacity, cfg); allowed != 5_000_000 {
		t.Fatalf("below the working stock the capacity share stands, got %d", allowed)
	}
	if sovereignStockGateBlocks(empty, capacity, cfg) {
		t.Fatal("a peer holding less than the working stock must be refillable")
	}
}

func TestStockGateReopensWhenStockSells(t *testing.T) {
	cfg := stockGateTestConfig()
	cfg.StockGateCoverDays = 0
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	channels := []sovereignStockChannel{{ChannelID: 1, PeerPubkey: "peer-a", LocalBalanceSat: 5_000_000}}
	lots := []rebalanceAttributionLot{
		stockGateLot(1, 1, now.Add(-20*time.Hour), 300_000),
		stockGateLot(2, 1, now.Add(-18*time.Hour), 300_000),
	}
	blocked := buildSovereignStockLevels(lots, nil, channels, cfg, now)[1]
	if !sovereignStockGateBlocks(blocked, 5_000_000, cfg) {
		t.Fatalf("600k unsold over a 500k working stock must block: %+v", blocked)
	}
	forwards := []rebalanceAttributionForward{{ID: 1, TargetChannelID: 1, OccurredAt: now.Add(-2 * time.Hour), AmountSat: 400_000, FeeMsat: 400_000}}
	sold := buildSovereignStockLevels(lots, forwards, channels, cfg, now)[1]
	if sold.UnsoldSat != 200_000 || sold.DemandSat != 400_000 {
		t.Fatalf("FIFO must consume the oldest lot first: %+v", sold)
	}
	if sovereignStockGateBlocks(sold, 5_000_000, cfg) {
		t.Fatal("after selling 400k the channel must be refillable again")
	}
}

func TestStockGateProvenSellerKeepsDeeperStock(t *testing.T) {
	cfg := stockGateTestConfig()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	channels := []sovereignStockChannel{{ChannelID: 1, PeerPubkey: "peer-a", LocalBalanceSat: 8_000_000}}
	lots := []rebalanceAttributionLot{
		stockGateLot(1, 1, now.Add(-5*time.Hour), 600_000),
		stockGateLot(2, 1, now.Add(-4*time.Hour), 600_000),
	}
	// 7M sold in the 7-day window before the lots = 1M/day; cover 3 days = 3M.
	forwards := []rebalanceAttributionForward{{ID: 1, TargetChannelID: 1, OccurredAt: now.Add(-48 * time.Hour), AmountSat: 7_000_000, FeeMsat: 1}}
	level := buildSovereignStockLevels(lots, forwards, channels, cfg, now)[1]
	if level.UnsoldSat != 1_200_000 {
		t.Fatalf("a sale older than the lots must not consume them: %+v", level)
	}
	if allowed := sovereignStockGateAllowedSat(level, 8_000_000, cfg); allowed != 3_000_000 {
		t.Fatalf("expected 3 days of demand (3M) as allowance, got %d", allowed)
	}
	if sovereignStockGateBlocks(level, 8_000_000, cfg) {
		t.Fatal("a seller moving 1M/day must be allowed more than its 800k working stock")
	}
	cfg.StockGateCoverDays = 0
	if !sovereignStockGateBlocks(level, 8_000_000, cfg) {
		t.Fatal("without the demand cover the 800k working stock is the limit")
	}
}

func TestStockGateAggregatesChannelsOfTheSamePeer(t *testing.T) {
	cfg := stockGateTestConfig()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	channels := []sovereignStockChannel{
		{ChannelID: 1, PeerPubkey: "bfx", LocalBalanceSat: 1_300_000},
		{ChannelID: 2, PeerPubkey: "bfx", LocalBalanceSat: 4_300_000},
		{ChannelID: 3, PeerPubkey: "other", LocalBalanceSat: 2_000_000},
	}
	lots := []rebalanceAttributionLot{
		stockGateLot(1, 1, now.Add(-30*time.Hour), 100_000),
		stockGateLot(2, 2, now.Add(-20*time.Hour), 700_000),
		stockGateLot(3, 2, now.Add(-10*time.Hour), 700_000),
	}
	levels := buildSovereignStockLevels(lots, nil, channels, cfg, now)
	if levels[1].UnsoldSat != 1_500_000 || levels[1].UnsoldLots != 3 || levels[2].UnsoldSat != levels[1].UnsoldSat || levels[2].UnsoldLots != levels[1].UnsoldLots || levels[2].LocalSat != levels[1].LocalSat {
		t.Fatalf("both channels must see the peer total: %+v %+v", levels[1], levels[2])
	}
	// The 7M channel bought only 100k itself, but its peer already holds 1.5M
	// of unsold paid stock: more than its own 700k working stock.
	if !sovereignStockGateBlocks(levels[1], 7_000_000, cfg) {
		t.Fatal("unsold stock in a sibling channel must hold the small channel back")
	}
	if levels[3].UnsoldSat != 0 || sovereignStockGateBlocks(levels[3], 10_000_000, cfg) {
		t.Fatalf("another peer must be unaffected: %+v", levels[3])
	}
}

func TestStockGateIgnoresLiquidityThatAlreadyLeft(t *testing.T) {
	cfg := stockGateTestConfig()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	// 2M bought and never forwarded, but the channel holds only 150k now: the
	// liquidity left by another path, so it is not stock.
	channels := []sovereignStockChannel{{ChannelID: 1, PeerPubkey: "peer-a", LocalBalanceSat: 150_000}}
	lots := []rebalanceAttributionLot{
		stockGateLot(1, 1, now.Add(-30*time.Hour), 1_000_000),
		stockGateLot(2, 1, now.Add(-20*time.Hour), 1_000_000),
	}
	level := buildSovereignStockLevels(lots, nil, channels, cfg, now)[1]
	if level.UnsoldSat != 150_000 {
		t.Fatalf("unsold stock must be capped by the local balance: %+v", level)
	}
	if sovereignStockGateBlocks(level, 5_000_000, cfg) {
		t.Fatal("a channel that is physically empty must be refillable")
	}
}

func TestStockGateScopeAndDefaults(t *testing.T) {
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	channels := []sovereignStockChannel{{ChannelID: 1, PeerPubkey: "peer-a", LocalBalanceSat: 5_000_000}}
	manual := stockGateLot(1, 1, now.Add(-9*time.Hour), 600_000)
	manual.TriggerReason = ""
	old := stockGateLot(2, 1, now.Add(-16*24*time.Hour), 600_000)
	lots := []rebalanceAttributionLot{manual, old,
		stockGateLot(3, 1, now.Add(-8*time.Hour), 300_000),
		stockGateLot(4, 1, now.Add(-7*time.Hour), 300_000),
	}
	cfg := stockGateTestConfig()
	level := buildSovereignStockLevels(lots, nil, channels, cfg, now)[1]
	if level.UnsoldSat != 600_000 || level.UnsoldLots != 2 {
		t.Fatalf("only Sovereign lots inside the gate window count: %+v", level)
	}
	if !sovereignStockGateBlocks(level, 5_000_000, cfg) {
		t.Fatal("expected the gate to hold with it enabled")
	}
	off := defaultRebalanceConfig()
	if off.StockGateEnabled || sovereignStockGateBlocks(level, 5_000_000, off) {
		t.Fatal("the stock gate is opt-in and must not change behavior when off")
	}
	if sovereignStockGateBlocks(sovereignStockLevel{}, 5_000_000, cfg) {
		t.Fatal("an unknown stock level must not block")
	}

	bad := cfg
	bad.StockGateMinStockPct = 0
	bad.StockGateCoverDays = 99
	bad = normalizeRebalanceConfig(bad)
	if bad.StockGateMinStockPct != stockGateMinStockPctDefault || bad.StockGateCoverDays != stockGateCoverDaysDefault {
		t.Fatalf("out-of-range knobs must fall back to defaults: %+v %+v", bad.StockGateMinStockPct, bad.StockGateCoverDays)
	}
}

func TestExecuteSovereignStockGateWaitsForSales(t *testing.T) {
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	newPlan := func(level sovereignStockLevel) rebalanceAutoScanCandidatePlan {
		return rebalanceAutoScanCandidatePlan{
			Candidates: []rebalanceTarget{{
				Channel:         RebalanceChannel{ChannelID: 1, ChannelPoint: "test:0", CapacitySat: 5_000_000, TargetAmountSat: 300_000, OutgoingFeePpm: 1_000},
				ExpectedGainSat: 300, EstimatedCostSat: 120, BudgetCostSat: 120,
				ExpectedROI: 2.5, ExpectedROIValid: true,
			}},
			StockLevels: map[uint64]sovereignStockLevel{1: level},
		}
	}
	base := defaultRebalanceConfig()
	base.BudgetUnlimited = true
	base.SovereignMaxJobsPerCycle = 1
	base.SovereignMinExpectedProfitSat = 0
	full := sovereignStockLevel{Known: true, UnsoldSat: 600_000, UnsoldLots: 2, WindowDays: 7}

	svc := NewRebalanceService(nil, nil, nil)
	on := base
	on.StockGateEnabled = true
	result := svc.executeSovereignAutopilot(context.Background(), on, nil, newPlan(full), now, false)
	if len(result.Decisions) != 1 {
		t.Fatalf("missing decision: %+v", result)
	}
	d := result.Decisions[0]
	if d.Selected || d.Reason != sovereignStockGateReason || result.SkipReasons[sovereignStockGateReason] != 1 {
		t.Fatalf("unsold stock above the working stock must wait for sales: %+v", d)
	}
	if d.StockUnsoldSat != 600_000 || d.StockAllowedSat != 500_000 {
		t.Fatalf("decision must carry the stock evidence: %+v", d)
	}

	// First refill of a drained channel: one unsold lot never holds it back.
	first := sovereignStockLevel{Known: true, UnsoldSat: 600_000, UnsoldLots: 1, WindowDays: 7}
	result = svc.executeSovereignAutopilot(context.Background(), on, nil, newPlan(first), now, false)
	if len(result.Decisions) != 1 || !result.Decisions[0].Selected {
		t.Fatalf("the gate must not fire on the first rebalance: %+v", result.Decisions)
	}

	// Gate off: same stock, previous behavior.
	result = svc.executeSovereignAutopilot(context.Background(), base, nil, newPlan(full), now, false)
	if len(result.Decisions) != 1 || !result.Decisions[0].Selected || result.Decisions[0].StockUnsoldSat != 0 {
		t.Fatalf("with the gate off nothing may change: %+v", result.Decisions)
	}
}

func TestStockGateRemembersStockOlderThanTheInventoryWindow(t *testing.T) {
	cfg := stockGateTestConfig()
	cfg.StockGateCoverDays = 0
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	channels := []sovereignStockChannel{{ChannelID: 1, PeerPubkey: "lqwd", LocalBalanceSat: 2_400_000}}
	// Bought 9 and 10 days ago, never sold, still in the channel: with a 7-day
	// memory the gate forgot it and let the autopilot buy again.
	lots := []rebalanceAttributionLot{
		stockGateLot(1, 1, now.Add(-10*24*time.Hour), 600_000),
		stockGateLot(2, 1, now.Add(-9*24*time.Hour), 600_000),
	}
	level := buildSovereignStockLevels(lots, nil, channels, cfg, now)[1]
	if level.UnsoldSat != 1_200_000 || level.UnsoldLots != 2 {
		t.Fatalf("stock from 9-10 days ago must still count: %+v", level)
	}
	if !sovereignStockGateBlocks(level, 10_000_000, cfg) {
		t.Fatal("1.2M unsold over a 1M working stock must block")
	}
	// A sale 8 days after the purchase still clears that old lot.
	forwards := []rebalanceAttributionForward{{ID: 1, TargetChannelID: 1, OccurredAt: now.Add(-2 * 24 * time.Hour), AmountSat: 600_000, FeeMsat: 1}}
	sold := buildSovereignStockLevels(lots, forwards, channels, cfg, now)[1]
	if sold.UnsoldSat != 600_000 || sold.UnsoldLots != 1 {
		t.Fatalf("the late sale must consume the oldest lot: %+v", sold)
	}
	if sovereignStockGateBlocks(sold, 10_000_000, cfg) {
		t.Fatal("one unsold lot never blocks")
	}
	// Beyond twice the inventory window the lot is out of scope.
	stale := []rebalanceAttributionLot{stockGateLot(3, 1, now.Add(-15*24*time.Hour), 600_000), stockGateLot(4, 1, now.Add(-16*24*time.Hour), 600_000)}
	if got := buildSovereignStockLevels(stale, nil, channels, cfg, now)[1]; got.UnsoldSat != 0 {
		t.Fatalf("lots older than the gate window must not count: %+v", got)
	}
}

// Three channels to one peer at the same fee: the two small ones hold weeks of
// the peer's demand, the large one is drained. Nothing was bought yet, so the
// "first refills" exemption used to let two lots through.
func TestStockGateCountsSiblingBalanceAsStock(t *testing.T) {
	cfg := stockGateTestConfig()
	now := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	channels := []sovereignStockChannel{
		{ChannelID: 1, PeerPubkey: "peer", LocalBalanceSat: 3_400_000, OutgoingFeePpm: 1600, Active: true},
		{ChannelID: 2, PeerPubkey: "peer", LocalBalanceSat: 4_400_000, OutgoingFeePpm: 1600, Active: true},
		{ChannelID: 3, PeerPubkey: "peer", LocalBalanceSat: 3_900_000, OutgoingFeePpm: 1600, Active: true},
		{ChannelID: 9, PeerPubkey: "single", LocalBalanceSat: 100_000, OutgoingFeePpm: 500, Active: true},
	}
	// The peer sold 2M in the window, through the siblings.
	forwards := []rebalanceAttributionForward{
		{ID: 1, TargetChannelID: 2, OccurredAt: now.Add(-60 * time.Hour), AmountSat: 1_200_000},
		{ID: 2, TargetChannelID: 3, OccurredAt: now.Add(-30 * time.Hour), AmountSat: 800_000},
	}
	levels := buildSovereignStockLevels(nil, forwards, channels, cfg, now)
	large := levels[1]
	if large.SiblingLocalSat != 8_300_000 || large.OwnUnsoldSat != 0 || large.UnsoldLots != 0 {
		t.Fatalf("large channel must see its siblings' balance and no paid stock: %+v", large)
	}
	const capacity = int64(50_000_000)
	if allowed := sovereignStockGateAllowedSat(large, capacity, cfg); allowed != 2_000_000 {
		t.Fatalf("the limit must stay the peer's demand, got %d", allowed)
	}
	if !sovereignStockGateBlocks(large, capacity, cfg) {
		t.Fatal("siblings holding four times the allowed stock must hold the very first lot back")
	}
	// A peer with one channel keeps the first-refills exemption untouched.
	single := levels[9]
	if single.SiblingLocalSat != 0 || sovereignStockGateBlocks(single, 5_000_000, cfg) {
		t.Fatalf("a single-channel peer must be unaffected: %+v", single)
	}
	// With the gate off nothing blocks.
	off := cfg
	off.StockGateEnabled = false
	if sovereignStockGateBlocks(large, capacity, off) {
		t.Fatal("gate off must not block")
	}
}

func TestStockGateSiblingMustBeAbleToServeTheSale(t *testing.T) {
	cfg := stockGateTestConfig()
	now := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	const capacity = int64(50_000_000)
	forwards := []rebalanceAttributionForward{{ID: 1, TargetChannelID: 2, OccurredAt: now.Add(-30 * time.Hour), AmountSat: 2_000_000}}
	build := func(sibling sovereignStockChannel) sovereignStockLevel {
		channels := []sovereignStockChannel{
			{ChannelID: 1, PeerPubkey: "peer", LocalBalanceSat: 3_400_000, OutgoingFeePpm: 1600, Active: true},
			sibling,
		}
		return buildSovereignStockLevels(nil, forwards, channels, cfg, now)[1]
	}

	// Priced above the target: whoever pays the target's fee cannot use it.
	dearer := build(sovereignStockChannel{ChannelID: 2, PeerPubkey: "peer", LocalBalanceSat: 8_000_000, OutgoingFeePpm: 1601, Active: true})
	if dearer.SiblingLocalSat != 0 || sovereignStockGateBlocks(dearer, capacity, cfg) {
		t.Fatalf("a dearer sibling must not count: %+v", dearer)
	}
	// Inactive: it serves nothing.
	inactive := build(sovereignStockChannel{ChannelID: 2, PeerPubkey: "peer", LocalBalanceSat: 8_000_000, OutgoingFeePpm: 1600})
	if inactive.SiblingLocalSat != 0 || sovereignStockGateBlocks(inactive, capacity, cfg) {
		t.Fatalf("an inactive sibling must not count: %+v", inactive)
	}
	// Cheaper and active: it counts.
	cheaper := build(sovereignStockChannel{ChannelID: 2, PeerPubkey: "peer", LocalBalanceSat: 8_000_000, OutgoingFeePpm: 900, Active: true})
	if cheaper.SiblingLocalSat != 8_000_000 || !sovereignStockGateBlocks(cheaper, capacity, cfg) {
		t.Fatalf("a cheaper active sibling must count: %+v", cheaper)
	}
	// The dearer channel does not lend its balance to the cheaper one's view,
	// but sees the cheaper one's balance itself.
	channels := []sovereignStockChannel{
		{ChannelID: 1, PeerPubkey: "peer", LocalBalanceSat: 3_000_000, OutgoingFeePpm: 1600, Active: true},
		{ChannelID: 2, PeerPubkey: "peer", LocalBalanceSat: 8_000_000, OutgoingFeePpm: 900, Active: true},
	}
	levels := buildSovereignStockLevels(nil, forwards, channels, cfg, now)
	if levels[1].SiblingLocalSat != 8_000_000 || levels[2].SiblingLocalSat != 0 {
		t.Fatalf("sibling stock must follow the fee order: %+v %+v", levels[1], levels[2])
	}
}

func TestStockGateReopensWhenSiblingsRunLow(t *testing.T) {
	cfg := stockGateTestConfig()
	now := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	const capacity = int64(50_000_000)
	forwards := []rebalanceAttributionForward{{ID: 1, TargetChannelID: 2, OccurredAt: now.Add(-30 * time.Hour), AmountSat: 2_000_000}}
	level := func(targetLocal, siblingLocal int64, lots []rebalanceAttributionLot) sovereignStockLevel {
		channels := []sovereignStockChannel{
			{ChannelID: 1, PeerPubkey: "peer", LocalBalanceSat: targetLocal, OutgoingFeePpm: 1600, Active: true},
			{ChannelID: 2, PeerPubkey: "peer", LocalBalanceSat: siblingLocal, OutgoingFeePpm: 1600, Active: true},
		}
		return buildSovereignStockLevels(lots, forwards, channels, cfg, now)[1]
	}

	// The sibling sold down to 500k and the peer no longer holds the working
	// stock: the drained channel gets its refills again.
	low := level(100_000, 500_000, nil)
	if sovereignStockGateBlocks(low, capacity, cfg) {
		t.Fatalf("siblings below the allowed stock must not block: %+v", low)
	}
	// One lot bought into the target itself counts next to the sibling: 1.2M
	// in the sibling plus 1M unsold here reaches the 2M allowed.
	lot := []rebalanceAttributionLot{stockGateLot(1, 1, now.Add(-2*time.Hour), 1_000_000)}
	both := level(4_000_000, 1_200_000, lot)
	if both.OwnUnsoldSat != 1_000_000 || !sovereignStockGateBlocks(both, capacity, cfg) {
		t.Fatalf("own unsold lot plus sibling balance must add up: %+v", both)
	}
	// A lot bought into the sibling is already inside the sibling's balance
	// and is not counted twice for the target.
	siblingLot := []rebalanceAttributionLot{stockGateLot(1, 2, now.Add(-2*time.Hour), 1_000_000)}
	once := level(4_000_000, 1_200_000, siblingLot)
	if once.OwnUnsoldSat != 0 || once.SiblingLocalSat != 1_200_000 || sovereignStockGateBlocks(once, capacity, cfg) {
		t.Fatalf("a sibling's lot must count once: %+v", once)
	}
}

// 0.5.61: the guaranteed slot waits for sales like the sovereign scheduler,
// and its own lots count as stock.
func TestGuaranteedSlotRespectsStockGate(t *testing.T) {
	cfg := stockGateTestConfig()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	channels := []sovereignStockChannel{
		{ChannelID: 1, PeerPubkey: "peer-idle", LocalBalanceSat: 4_000_000},
		{ChannelID: 2, PeerPubkey: "peer-seller", LocalBalanceSat: 1_000_000},
	}
	guaranteedLot := func(jobID int64, channelID uint64, age time.Duration, sentSat int64) rebalanceAttributionLot {
		lot := stockGateLot(jobID, channelID, now.Add(-age), sentSat)
		lot.TriggerReason = rebalanceGuaranteedReason
		return lot
	}
	// Channel 1: three guaranteed lots, almost nothing sold. Channel 2: three
	// guaranteed lots, and the peer sells more than that every two days.
	lots := []rebalanceAttributionLot{
		guaranteedLot(1, 1, 30*time.Hour, 1_000_000),
		guaranteedLot(2, 1, 20*time.Hour, 1_000_000),
		guaranteedLot(3, 1, 10*time.Hour, 1_000_000),
		guaranteedLot(4, 2, 30*time.Hour, 1_000_000),
		guaranteedLot(5, 2, 20*time.Hour, 1_000_000),
		guaranteedLot(6, 2, 10*time.Hour, 1_000_000),
	}
	forwards := []rebalanceAttributionForward{
		{ID: 1, TargetChannelID: 1, OccurredAt: now.Add(-5 * time.Hour), AmountSat: 300_000, FeeMsat: 1},
		{ID: 2, TargetChannelID: 2, OccurredAt: now.Add(-18 * time.Hour), AmountSat: 1_500_000, FeeMsat: 1},
		{ID: 3, TargetChannelID: 2, OccurredAt: now.Add(-4 * time.Hour), AmountSat: 1_300_000, FeeMsat: 1},
	}
	levels := buildSovereignStockLevels(lots, forwards, channels, cfg, now)
	if levels[1].UnsoldLots < sovereignStockGateMinLots || levels[1].UnsoldSat != 2_700_000 {
		t.Fatalf("lots of the guaranteed slot must count as stock: %+v", levels[1])
	}
	targets := []RebalanceChannel{
		{ChannelID: 1, CapacitySat: 10_000_000},
		{ChannelID: 2, CapacitySat: 10_000_000},
	}
	kept, skipped := filterGuaranteedStockedTargets(targets, levels, cfg, nil)
	if skipped != 1 || len(kept) != 1 || kept[0].ChannelID != 2 {
		t.Fatalf("the idle channel must wait and the seller must stay: kept=%+v skipped=%d", kept, skipped)
	}

	// The first refills of a guaranteed channel are never held back.
	first := buildSovereignStockLevels(lots[:1], nil, channels, cfg, now)
	if kept, skipped := filterGuaranteedStockedTargets(targets[:1], first, cfg, nil); skipped != 0 || len(kept) != 1 {
		t.Fatalf("a single unsold lot must not pause the slot: skipped=%d", skipped)
	}

	// Stock gate off or levels unknown: the slot behaves as before.
	off := cfg
	off.StockGateEnabled = false
	if kept, skipped := filterGuaranteedStockedTargets(targets, levels, off, nil); skipped != 0 || len(kept) != 2 {
		t.Fatalf("with the stock gate off nothing may be dropped: skipped=%d", skipped)
	}
	if kept, skipped := filterGuaranteedStockedTargets(targets, nil, cfg, nil); skipped != 0 || len(kept) != 2 {
		t.Fatalf("unknown levels must not drop a target: skipped=%d", skipped)
	}
}
