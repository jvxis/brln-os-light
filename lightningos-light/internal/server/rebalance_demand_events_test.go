package server

import (
	"testing"
	"time"

	"lightningos-light/lnrpc/routerrpc"
)

func TestNormalizeRebalanceDemandEventMode(t *testing.T) {
	cases := map[string]string{
		"":         rebalanceDemandEventModeOff,
		"off":      rebalanceDemandEventModeOff,
		" Shadow ": rebalanceDemandEventModeShadow,
		"enforce":  rebalanceDemandEventModeOff,
	}
	for raw, want := range cases {
		if got := normalizeRebalanceDemandEventMode(raw); got != want {
			t.Fatalf("normalize(%q) = %q, want %q", raw, got, want)
		}
	}
	if got := normalizeRebalanceConfig(defaultRebalanceConfig()).DemandEventMode; got != rebalanceDemandEventModeOff {
		t.Fatalf("default mode = %q, want off", got)
	}
}

func TestValidateRebalanceConfigPayloadDemandEventMode(t *testing.T) {
	shadow, enforce := "shadow", "enforce"
	if err := validateRebalanceConfigPayload(rebalanceConfigPayload{DemandEventMode: &shadow}); err != nil {
		t.Fatalf("shadow rejected: %v", err)
	}
	if err := validateRebalanceConfigPayload(rebalanceConfigPayload{DemandEventMode: &enforce}); err == nil {
		t.Fatalf("a mode that does not exist yet must be rejected, not silently stored as off")
	}
}

func TestNoteUnmetDemandIgnoredWhileOff(t *testing.T) {
	svc := &RebalanceService{}
	svc.cfg = defaultRebalanceConfig()
	svc.cfgLoaded = true
	svc.NoteUnmetDemand(7, 1_000_000, 500, time.Now())
	if len(svc.demandEpisodes) != 0 {
		t.Fatalf("mode off recorded %d episodes", len(svc.demandEpisodes))
	}

	// Config not loaded yet: the mode is unknown, so nothing is recorded.
	svc = &RebalanceService{}
	svc.cfg.DemandEventMode = rebalanceDemandEventModeShadow
	svc.NoteUnmetDemand(7, 1_000_000, 500, time.Now())
	if len(svc.demandEpisodes) != 0 {
		t.Fatalf("recorded before the config was loaded")
	}
}

func TestNoteUnmetDemandGroupsFailuresPerChannel(t *testing.T) {
	svc := &RebalanceService{}
	svc.cfg = defaultRebalanceConfig()
	svc.cfg.DemandEventMode = rebalanceDemandEventModeShadow
	svc.cfgLoaded = true

	t0 := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	// One payment retried three times on channel 7, a different one on 9.
	svc.NoteUnmetDemand(7, 2_000_000_000, 900_000, t0)
	svc.NoteUnmetDemand(7, 2_000_000_000, 900_000, t0.Add(20*time.Second))
	svc.NoteUnmetDemand(7, 500_000_000, 200_000, t0.Add(40*time.Second))
	svc.NoteUnmetDemand(9, 100_000_000, -5, t0.Add(10*time.Minute))
	svc.NoteUnmetDemand(0, 100_000_000, 10, t0)

	scanAt := t0.Add(5 * time.Minute)
	got := svc.takeDemandEpisodes(scanAt)
	if len(got) != 1 || got[0].ChannelID != 7 {
		t.Fatalf("episodes before the scan = %+v, want only channel 7", got)
	}
	ep := got[0]
	if ep.HTLCs != 3 || ep.MaxAmountMsat != 2_000_000_000 || ep.PotentialFeeMsat != 2_000_000 || ep.MaxPotentialFeeMsat != 900_000 {
		t.Fatalf("episode = %+v", ep)
	}
	if !ep.FirstAt.Equal(t0) || !ep.LastAt.Equal(t0.Add(40*time.Second)) {
		t.Fatalf("episode window = %s .. %s", ep.FirstAt, ep.LastAt)
	}
	// The failure after the scan waits for the next one; a negative fee is
	// not a potential fee.
	if rest := svc.demandEpisodes[9]; rest == nil || rest.PotentialFeeMsat != 0 {
		t.Fatalf("channel 9 episode = %+v, want it kept with fee 0", rest)
	}
	if _, kept := svc.demandEpisodes[7]; kept {
		t.Fatalf("channel 7 episode must be consumed by the scan")
	}

	event := demandEventFromEpisode(ep, rebalanceDemandEventModeShadow, scanAt, "queued", RebalanceChannel{
		ChannelID: 7, ChannelPoint: "aa:1", PeerAlias: "peer", AutopilotReason: "target_cooldown", LocalPct: 1.5, TargetOutboundPct: 50,
	}, true)
	if event.WaitSec != 300 || event.ScanReason != "target_cooldown" || event.ScanStatus != "queued" {
		t.Fatalf("event = %+v", event)
	}
	if event.MaxAmountSat != 2_000_000 || event.PotentialFeeSat != 2_000 || event.MaxPotentialFeeSat != 900 {
		t.Fatalf("event amounts = %+v", event)
	}

	gone := demandEventFromEpisode(ep, rebalanceDemandEventModeShadow, scanAt, "queued", RebalanceChannel{}, false)
	if gone.ScanReason != "channel_gone" || gone.PeerAlias != "" {
		t.Fatalf("closed channel event = %+v", gone)
	}

	// Turning the mode off forgets what shadow collected.
	svc.resolveDemandEpisodes(rebalanceDemandEventModeOff, scanAt.Add(time.Hour), "scanned")
	if len(svc.demandEpisodes) != 0 {
		t.Fatalf("mode off kept %d episodes", len(svc.demandEpisodes))
	}
}

func TestCaptureFailedHTLCReportsOnlyForwardsShortOfBalance(t *testing.T) {
	type call struct {
		channelID uint64
		amount    uint64
		fee       int64
	}
	var calls []call
	m := &HtlcManager{}
	m.SetUnmetDemandSink(func(channelID uint64, amountMsat uint64, potentialFeeMsat int64, at time.Time) {
		calls = append(calls, call{channelID, amountMsat, potentialFeeMsat})
	})
	linkFail := func(eventType routerrpc.HtlcEvent_EventType, detail routerrpc.FailureDetail) *routerrpc.HtlcEvent {
		return &routerrpc.HtlcEvent{
			IncomingChannelId: 11,
			OutgoingChannelId: 22,
			EventType:         eventType,
			Event: &routerrpc.HtlcEvent_LinkFailEvent{LinkFailEvent: &routerrpc.LinkFailEvent{
				Info:          &routerrpc.HtlcInfo{IncomingAmtMsat: 1_001_000, OutgoingAmtMsat: 1_000_000},
				FailureDetail: detail,
			}},
		}
	}
	m.captureFailedHTLC(linkFail(routerrpc.HtlcEvent_FORWARD, routerrpc.FailureDetail_INSUFFICIENT_BALANCE))
	m.captureFailedHTLC(linkFail(routerrpc.HtlcEvent_SEND, routerrpc.FailureDetail_INSUFFICIENT_BALANCE))
	m.captureFailedHTLC(linkFail(routerrpc.HtlcEvent_FORWARD, routerrpc.FailureDetail_INVOICE_NOT_OPEN))
	m.captureFailedHTLC(&routerrpc.HtlcEvent{
		IncomingChannelId: 11, OutgoingChannelId: 22, EventType: routerrpc.HtlcEvent_FORWARD,
		Event: &routerrpc.HtlcEvent_ForwardFailEvent{ForwardFailEvent: &routerrpc.ForwardFailEvent{}},
	})
	if len(calls) != 1 || calls[0] != (call{22, 1_000_000, 1_000}) {
		t.Fatalf("sink calls = %+v, want one for channel 22", calls)
	}
	if got := len(m.Failed(10)); got != 4 {
		t.Fatalf("failed log has %d entries, want all 4 kept", got)
	}

	m.SetUnmetDemandSink(nil)
	m.captureFailedHTLC(linkFail(routerrpc.HtlcEvent_FORWARD, routerrpc.FailureDetail_INSUFFICIENT_BALANCE))
	if len(calls) != 1 {
		t.Fatalf("cleared sink was still called")
	}
}
