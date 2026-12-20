package server

import (
	"testing"
	"time"

	"lightningos-light/internal/lndclient"
)

func TestAggregatePeerOutStatsSumsChannelsOfTheSamePeer(t *testing.T) {
	channels := []lndclient.ChannelInfo{
		{ChannelID: 1, RemotePubkey: "peer-a"},
		{ChannelID: 2, RemotePubkey: " peer-a "},
		{ChannelID: 3, RemotePubkey: "peer-b"},
		{ChannelID: 4, RemotePubkey: "peer-c"},
		{ChannelID: 5, RemotePubkey: ""},
	}
	stats := map[uint64]forwardStat{
		1: {FeeMsat: 1_000, AmtMsat: 1_000_000, Count: 2},
		2: {FeeMsat: 3_000, AmtMsat: 2_000_000, Count: 5},
		3: {FeeMsat: 500, AmtMsat: 9_000_000, Count: 1},
		5: {FeeMsat: 9, AmtMsat: 9, Count: 9},
	}
	got := aggregatePeerOutStats(channels, stats)
	if a := got["peer-a"]; a.FeeMsat != 4_000 || a.AmtMsat != 3_000_000 || a.Count != 7 {
		t.Errorf("peer-a: got %+v", a)
	}
	if b := got["peer-b"]; b.Count != 1 || b.AmtMsat != 9_000_000 {
		t.Errorf("peer-b: got %+v", b)
	}
	if _, ok := got["peer-c"]; ok {
		t.Error("a peer without forwards must not appear")
	}
	if _, ok := got[""]; ok {
		t.Error("a channel without a peer key must be ignored")
	}
}

func TestPeerSaleReferencePpm(t *testing.T) {
	const capacity = 10_000_000                                                   // needs 350k sats in a 7-day window
	sibling := forwardStat{FeeMsat: 2_600_000, AmtMsat: 1_000_000_000, Count: 10} // 1M sats at 2600 ppm

	if ppm, ok := peerSaleReferencePpm(sibling, forwardStat{}, capacity, 7); !ok || ppm != 2600 {
		t.Errorf("sibling with real volume: got (%d, %v), want (2600, true)", ppm, ok)
	}

	// The channel's own forwards are taken out of the peer total, so a
	// channel never uses itself as the reference.
	if _, ok := peerSaleReferencePpm(sibling, sibling, capacity, 7); ok {
		t.Error("a peer total made only of the channel's own forwards is not a reference")
	}
	own := forwardStat{FeeMsat: 300_000, AmtMsat: 100_000_000, Count: 2}
	total := forwardStat{FeeMsat: sibling.FeeMsat + own.FeeMsat, AmtMsat: sibling.AmtMsat + own.AmtMsat, Count: sibling.Count + own.Count}
	if ppm, ok := peerSaleReferencePpm(total, own, capacity, 7); !ok || ppm != 2600 {
		t.Errorf("own forwards must be excluded: got (%d, %v), want (2600, true)", ppm, ok)
	}

	thin := forwardStat{FeeMsat: 520_000, AmtMsat: 200_000_000, Count: 10} // 200k sats
	if _, ok := peerSaleReferencePpm(thin, forwardStat{}, capacity, 7); ok {
		t.Error("sibling volume below the evidence minimum is not a reference")
	}
	// The same sibling volume is evidence for a smaller channel.
	if _, ok := peerSaleReferencePpm(thin, forwardStat{}, 5_000_000, 7); !ok {
		t.Error("the evidence minimum must follow the size of the channel using it")
	}

	few := forwardStat{FeeMsat: 2_600_000, AmtMsat: 1_000_000_000, Count: 3}
	if _, ok := peerSaleReferencePpm(few, forwardStat{}, capacity, 7); ok {
		t.Error("fewer forwards than the sale-price minimum is not a reference")
	}
	if _, ok := peerSaleReferencePpm(forwardStat{}, forwardStat{}, capacity, 7); ok {
		t.Error("no sibling is not a reference")
	}
}

// peerSaleDecision evaluates a channel just opened to a peer, full and with no
// forwards of its own, while the market seed for that peer sits well below
// the current fee. siblingOut is what the node's other channels with the
// same peer forwarded in the window.
func peerSaleDecision(t *testing.T, siblingOut forwardStat, own forwardStat) *decision {
	t.Helper()
	now := time.Date(2026, 4, 30, 12, 0, 0, 0, time.UTC)
	cfg := goldenDefaultCfg()
	cfg.MaxPpm = 3500
	cfg.NativeSeedEnabled = true
	cfg.NativeSeedV2Enabled = true
	calib := goldenDefaultCalib()
	calib.AvgCapacitySat = 8_000_000
	calib.MedianCapacitySat = 6_000_000
	engine := newGoldenEngine(t, cfg, calib, now)

	const id = 401
	ch := goldenChannel(id, 10_000_000, 9_999_000, 2600, true)
	engine.nativeSeedV2Cache = map[string]autofeeSeedV2Result{
		ch.RemotePubkey: {Seed: 1965, Ok: true, Tags: []string{"seed:native-v2"}},
	}
	if siblingOut.Count > 0 || own.Count > 0 {
		engine.peerOutStats = map[string]forwardStat{ch.RemotePubkey: {
			FeeMsat: siblingOut.FeeMsat + own.FeeMsat,
			AmtMsat: siblingOut.AmtMsat + own.AmtMsat,
			Count:   siblingOut.Count + own.Count,
		}}
	}
	st := &autofeeChannelState{ChannelID: id, LastPpm: 2600, FirstSeen: now.Add(-2 * time.Hour)}
	forward := map[uint64]forwardStat{}
	if own.Count > 0 {
		forward[id] = own
	}
	empty := map[uint64]forwardStat{}
	inbound := map[uint64]inboundStat{}
	rebal := rebalStats{ByChannel: map[uint64]rebalStat{}}
	d := engine.evaluateChannel(
		ch, st,
		forward, empty, forward, forward,
		inbound, inbound, rebal, rebal, rebal, map[uint64]recentRebalanceSignal{},
		map[uint64]htlcFailureSignal{},
		0, 600, false,
	)
	if d == nil {
		t.Fatal("decision is nil")
	}
	return d
}

func TestEvaluateChannelNewChannelStartsFromPeerSalePrice(t *testing.T) {
	// No other channel with the peer: the market seed is the reference and
	// the fee takes a full step down toward it.
	market := peerSaleDecision(t, forwardStat{}, forwardStat{})
	if containsTag(market.Tags, "seed:peer-sale") {
		t.Fatalf("no sibling: peer reference must not apply (tags=%v)", market.Tags)
	}
	if market.Target >= 2000 {
		t.Fatalf("no sibling: target should follow the market seed, got %d", market.Target)
	}

	// Another channel with the same peer sold 1.76M at about 2593 ppm.
	sibling := forwardStat{FeeMsat: 4_563_680, AmtMsat: 1_760_000_000, Count: 10}
	peer := peerSaleDecision(t, sibling, forwardStat{})
	if !containsTag(peer.Tags, "seed:peer-sale") {
		t.Fatalf("sibling with real volume: missing seed:peer-sale (tags=%v)", peer.Tags)
	}
	if peer.Target <= market.Target || peer.Target < 2400 || peer.Target > 2600 {
		t.Errorf("target must sit near the peer sale price: got %d (market case %d)", peer.Target, market.Target)
	}
	if peer.NewPpm <= market.NewPpm {
		t.Errorf("fee must stay closer to the peer sale price: got %d, market case %d", peer.NewPpm, market.NewPpm)
	}

	// A sibling that sold too little is not proof of a price.
	thin := peerSaleDecision(t, forwardStat{FeeMsat: 259_300, AmtMsat: 100_000_000, Count: 10}, forwardStat{})
	if containsTag(thin.Tags, "seed:peer-sale") || thin.Target != market.Target {
		t.Errorf("thin sibling: must behave as the market case (target=%d tags=%v)", thin.Target, thin.Tags)
	}

	// Once the channel has sale evidence of its own, its own price rules.
	own := forwardStat{FeeMsat: 1_000_000, AmtMsat: 500_000_000, Count: 8} // 500k sats at 2000 ppm
	selling := peerSaleDecision(t, sibling, own)
	if containsTag(selling.Tags, "seed:peer-sale") {
		t.Errorf("own sale evidence: peer reference must not apply (tags=%v)", selling.Tags)
	}
}
