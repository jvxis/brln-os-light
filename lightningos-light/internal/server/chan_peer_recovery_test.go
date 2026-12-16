package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lightningos-light/internal/lndclient"
)

type recoveryFake struct {
	fakeChanStatusLND
	peerReads                              int
	peersAfterFirst                        []lndclient.PeerInfo
	changePeers                            bool
	pending                                []lndclient.PendingChannelInfo
	pendingErr, channelsErr, disconnectErr error
	disconnected                           []string
}

func (f *recoveryFake) ListPeers(ctx context.Context) ([]lndclient.PeerInfo, error) {
	f.peerReads++
	if f.changePeers && f.peerReads > 1 {
		return f.peersAfterFirst, nil
	}
	return f.fakeChanStatusLND.ListPeers(ctx)
}

func (f *recoveryFake) ListPendingChannels(context.Context) ([]lndclient.PendingChannelInfo, error) {
	return f.pending, f.pendingErr
}
func (f *recoveryFake) ListChannels(ctx context.Context) ([]lndclient.ChannelInfo, error) {
	if f.channelsErr != nil {
		return nil, f.channelsErr
	}
	return f.fakeChanStatusLND.ListChannels(ctx)
}
func (f *recoveryFake) DisconnectPeer(_ context.Context, key string) error {
	f.disconnected = append(f.disconnected, key)
	return f.disconnectErr
}

func recoveryFixture(t *testing.T) (*chanPeerRecovery, *recoveryFake, []lndclient.ChannelInfo, time.Time) {
	t.Helper()
	channels := []lndclient.ChannelInfo{{RemotePubkey: "peer", ChannelPoint: "tx:0"}}
	f := &recoveryFake{fakeChanStatusLND: fakeChanStatusLND{channelsSeq: [][]lndclient.ChannelInfo{channels}, peers: []lndclient.PeerInfo{{PubKey: "peer"}}}}
	r := newChanPeerRecovery(f, nil, filepath.Join(t.TempDir(), "state.json"), 15*time.Minute)
	return r, f, channels, time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
}
func recoveryStep(t *testing.T, r *chanPeerRecovery, at time.Time, channels []lndclient.ChannelInfo) map[string]bool {
	t.Helper()
	blocked, _, err := r.step(at, 5*time.Minute, channels, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	return blocked
}
func observeRecovery(t *testing.T, r *chanPeerRecovery, at time.Time, channels []lndclient.ChannelInfo) {
	t.Helper()
	for i := 0; i < 4; i++ {
		recoveryStep(t, r, at.Add(time.Duration(i)*5*time.Minute), channels)
	}
}

func TestChanRecoveryWaitVerifyAndBudgetAcrossRestart(t *testing.T) {
	r, f, ch, at := recoveryFixture(t)
	for i := 0; i < 3; i++ {
		recoveryStep(t, r, at.Add(time.Duration(i)*5*time.Minute), ch)
	}
	if len(f.disconnected) != 0 {
		t.Fatal("disconnected before persistence threshold")
	}
	if !recoveryStep(t, r, at.Add(15*time.Minute), ch)["peer"] || len(f.disconnected) != 1 {
		t.Fatal("expected one disconnect and legacy suppression")
	}
	loaded := newChanPeerRecovery(f, nil, r.path, r.wait)
	if len(loaded.peers["peer"].Attempts) != 1 || !loaded.peers["peer"].Since.IsZero() {
		t.Fatal("restart lost budget or restored observation")
	}
	recoveryStep(t, loaded, at.Add(20*time.Minute), ch)
	if loaded.peers["peer"].State != "verifying" {
		t.Fatal("premature verification failure")
	}
	recoveryStep(t, loaded, at.Add(25*time.Minute), ch)
	if loaded.peers["peer"].State != "failed" {
		t.Fatal("missing channel-inactive failure")
	}
	observeRecovery(t, loaded, at.Add(time.Hour), ch)
	if len(f.disconnected) != 1 {
		t.Fatal("cooldown bypassed")
	}
	observeRecovery(t, loaded, at.Add(80*time.Minute), ch)
	if len(f.disconnected) != 2 {
		t.Fatal("expected second bounded attempt")
	}
	recoveryStep(t, loaded, at.Add(110*time.Minute), ch)
	loaded = newChanPeerRecovery(f, nil, r.path, r.wait)
	observeRecovery(t, loaded, at.Add(3*time.Hour), ch)
	if len(f.disconnected) != 2 || loaded.peers["peer"].State != "exhausted" {
		t.Fatal("attempt budget bypassed after restart")
	}
}

func TestChanRecoveryCancellationAndUnsafeConditions(t *testing.T) {
	for _, name := range []string{"active-sibling", "pending-htlc", "htlc-detail", "unsettled", "pending-channel", "unknown-pending-peer", "closing-flag", "missing-point", "disconnected"} {
		t.Run(name, func(t *testing.T) {
			r, f, ch, at := recoveryFixture(t)
			switch name {
			case "active-sibling":
				ch = append(ch, lndclient.ChannelInfo{RemotePubkey: "peer", ChannelPoint: "tx:1", Active: true})
			case "pending-htlc":
				ch[0].PendingHtlcCount = 1
			case "htlc-detail":
				ch[0].PendingHtlcs = []lndclient.ChannelPendingHtlcInfo{{}}
			case "unsettled":
				ch[0].UnsettledBalanceSat = 1
			case "pending-channel":
				f.pending = []lndclient.PendingChannelInfo{{RemotePubkey: "peer"}}
			case "unknown-pending-peer":
				f.pending = []lndclient.PendingChannelInfo{{}}
			case "closing-flag":
				ch[0].ChanStatusFlags = "ChanStatusCoopBroadcasted"
			case "missing-point":
				ch[0].ChannelPoint = ""
			case "disconnected":
				f.peers = nil
			}
			observeRecovery(t, r, at, ch)
			if len(f.disconnected) != 0 {
				t.Fatal("unsafe disconnect")
			}
		})
	}
}

func TestChanRecoveryRevalidatesImmediatelyBeforeAction(t *testing.T) {
	for _, name := range []string{"active", "peer-gone", "pending", "channels-error", "peers-error", "pending-error", "disabled", "new-channel"} {
		t.Run(name, func(t *testing.T) {
			r, f, ch, at := recoveryFixture(t)
			for i := 0; i < 3; i++ {
				recoveryStep(t, r, at.Add(time.Duration(i)*5*time.Minute), ch)
			}
			enabled := true
			switch name {
			case "active":
				f.channelsSeq = [][]lndclient.ChannelInfo{{{RemotePubkey: "peer", ChannelPoint: "tx:0", Active: true}}}
			case "peer-gone":
				f.peers = nil
			case "pending":
				f.pending = []lndclient.PendingChannelInfo{{RemotePubkey: "peer"}}
			case "channels-error":
				f.channelsErr = errors.New("RPC error")
			case "peers-error":
				f.listPeersErr = errors.New("RPC error")
			case "pending-error":
				f.pendingErr = errors.New("RPC error")
			case "disabled":
				enabled = false
			case "new-channel":
				f.channelsSeq = [][]lndclient.ChannelInfo{{{RemotePubkey: "peer", ChannelPoint: "new:0"}}}
			}
			_, _, err := r.step(at.Add(15*time.Minute), 5*time.Minute, ch, func() bool { return enabled })
			if (name == "channels-error" || name == "peers-error" || name == "pending-error") && err == nil {
				t.Fatal("query error hidden")
			}
			if len(f.disconnected) != 0 {
				t.Fatal("stale snapshot caused disconnect")
			}
		})
	}
}

func TestChanRecoveryResetsObservationAfterGapOrChangedChannels(t *testing.T) {
	for _, name := range []string{"gap", "rpc-error", "channel-change", "disable"} {
		t.Run(name, func(t *testing.T) {
			r, f, ch, at := recoveryFixture(t)
			for i := 0; i < 3; i++ {
				recoveryStep(t, r, at.Add(time.Duration(i)*5*time.Minute), ch)
			}
			when := at.Add(15 * time.Minute)
			switch name {
			case "gap":
				when = at.Add(time.Hour)
			case "rpc-error":
				f.listPeersErr = errors.New("RPC error")
				_, _, _ = r.step(when, 5*time.Minute, ch, func() bool { return true })
				f.listPeersErr = nil
				when = when.Add(5 * time.Minute)
			case "channel-change":
				ch[0].ChannelPoint = "new:0"
			case "disable":
				r.resetObservation()
			}
			recoveryStep(t, r, when, ch)
			if len(f.disconnected) != 0 {
				t.Fatal("observation was not reset")
			}
		})
	}
}

func TestChanRecoveryResultAndNotification(t *testing.T) {
	for _, name := range []string{"success", "partial", "peer-offline", "disconnect-failure"} {
		t.Run(name, func(t *testing.T) {
			r, f, ch, at := recoveryFixture(t)
			ch = append(ch, lndclient.ChannelInfo{RemotePubkey: "peer", ChannelPoint: "tx:1"})
			f.channelsSeq = [][]lndclient.ChannelInfo{ch}
			var events []string
			r.notify = func(evt chanRecoveryEvent) { events = append(events, evt.State) }
			if name == "disconnect-failure" {
				f.disconnectErr = errors.New("LND refused")
			}
			observeRecovery(t, r, at, ch)
			if len(f.disconnected) != 1 {
				t.Fatal("must deduplicate by peer")
			}
			want := "failed"
			switch name {
			case "success":
				ch[0].Active = true
				ch[1].Active = true
				want = "recovered"
			case "partial":
				ch[0].Active = true
				want = "cancelled"
			case "peer-offline":
				f.peers = nil
			}
			recoveryStep(t, r, at.Add(25*time.Minute), ch)
			if r.peers["peer"].State != want {
				t.Fatalf("want %s got %s", want, r.peers["peer"].State)
			}
			if want != "cancelled" && (len(events) != 1 || events[0] != want) {
				t.Fatalf("bad notifications: %v", events)
			}
		})
	}
}

func TestChanRecoveryCannotDisconnectWithoutDurableBudget(t *testing.T) {
	r, f, ch, at := recoveryFixture(t)
	for i := 0; i < 3; i++ {
		recoveryStep(t, r, at.Add(time.Duration(i)*5*time.Minute), ch)
	}
	r.path = filepath.Join(t.TempDir(), "missing-directory", "state.json")
	if _, _, err := r.step(at.Add(15*time.Minute), 5*time.Minute, ch, func() bool { return true }); err == nil {
		t.Fatal("save failure hidden")
	}
	if len(f.disconnected) != 0 {
		t.Fatal("disconnect before saving budget")
	}
	r.path = filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(r.path, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	r = newChanPeerRecovery(f, nil, r.path, r.wait)
	if _, _, err := r.step(at.Add(time.Hour), 5*time.Minute, ch, func() bool { return true }); err == nil {
		t.Fatal("invalid state reset budget")
	}
}

func TestChanRecoveryOnePeerPerCycle(t *testing.T) {
	r, f, ch, at := recoveryFixture(t)
	ch = append(ch, lndclient.ChannelInfo{RemotePubkey: "peer2", ChannelPoint: "tx:2"})
	f.channelsSeq = [][]lndclient.ChannelInfo{ch}
	f.peers = append(f.peers, lndclient.PeerInfo{PubKey: "peer2"})
	observeRecovery(t, r, at, ch)
	if len(f.disconnected) != 1 {
		t.Fatal("more than one peer disconnected in cycle")
	}
}

func TestChanRecoveryVerificationSuppressesLegacyReconnect(t *testing.T) {
	r, f, _, at := recoveryFixture(t)
	f.peers = nil
	r.peers["peer"] = &chanRecoveryPeer{Pubkey: "peer", State: "verifying", VerifyUntil: time.Now().Add(time.Hour), Points: []string{"tx:0"}, Attempts: []time.Time{at}}
	healer := &ChanStatusHealer{lnd: f, enabled: true, recovery: r}
	healer.tick()
	if len(f.connectCalls) != 0 || len(f.disconnected) != 0 {
		t.Fatal("verification invoked a connect/disconnect RPC")
	}
}

func TestChanRecoveryPeerLeavesDuringFinalRevalidation(t *testing.T) {
	r, f, ch, at := recoveryFixture(t)
	for i := 0; i < 3; i++ {
		recoveryStep(t, r, at.Add(time.Duration(i)*5*time.Minute), ch)
	}
	f.peerReads = 0
	f.changePeers = true
	recoveryStep(t, r, at.Add(15*time.Minute), ch)
	if len(f.disconnected) != 0 || !r.peers["peer"].Since.IsZero() {
		t.Fatal("peer disappeared but recovery was not cancelled")
	}
}

func TestChanRecoveryErrorDoesNotDisableExistingHeal(t *testing.T) {
	r, f, ch, _ := recoveryFixture(t)
	r.loadErr = errors.New("unreadable state")
	ch[0].Active = true
	ch[0].LocalDisabled = true
	f.channelsSeq = [][]lndclient.ChannelInfo{ch}
	healer := &ChanStatusHealer{lnd: f, enabled: true, recovery: r}
	healer.tick()
	if len(f.updateCalls) != 1 || len(f.disconnected) != 0 {
		t.Fatal("new recovery failure blocked the existing healer")
	}
	if healer.Snapshot().Status != "warn" {
		t.Fatal("recovery error hidden")
	}
}

func TestChanRecoveryWaitConfiguration(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{{"60", time.Minute}, {"900", 15 * time.Minute}, {"86400", 24 * time.Hour}, {"0", 15 * time.Minute}, {"59", 15 * time.Minute}, {"86401", 15 * time.Minute}, {"invalid", 15 * time.Minute}} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv(chanRecoveryWaitEnv, tc.value)
			if got := readChanRecoveryWait(); got != tc.want {
				t.Fatalf("got %s want %s", got, tc.want)
			}
		})
	}
}

func TestChanRecoveryWarningClearsWhenChannelsRecoverLater(t *testing.T) {
	r, f, ch, at := recoveryFixture(t)
	f.disconnectErr = errors.New("refused")
	observeRecovery(t, r, at, ch)
	ch[0].Active = true
	recoveryStep(t, r, at.Add(20*time.Minute), ch)
	if r.peers["peer"].State != "recovered" {
		t.Fatal("stale failure after recovery")
	}
}

func TestChanRecoveryIsNotMirroredToTelegram(t *testing.T) {
	// The dedicated alert (chan_recovery_alerts_enabled) replaces the mirror.
	msg := telegramActivityMirrorMessage(Notification{Type: "channel", Action: "recovery", Status: "FAILED", PeerPubkey: "peer", Memo: "manual review required"})
	if msg != "" {
		t.Fatalf("recovery outcome must not be mirrored: %s", msg)
	}
}

func TestChanRecoveryTelegramOnlyWhenOperatorShouldLook(t *testing.T) {
	r, _, _, at := recoveryFixture(t)
	var got []chanRecoveryEvent
	r.notify = func(evt chanRecoveryEvent) { got = append(got, evt) }
	p := &chanRecoveryPeer{Pubkey: "peer", Alias: "BCash_Is_Trash"}
	// The sequence reported on 16/12: a peer flapping all morning.
	steps := []struct {
		state    string
		after    time.Duration
		telegram bool
	}{
		{"failed", 0, false},                              // a retry is still due: card only
		{"recovered", 45 * time.Minute, false},            // nothing was alerted, nothing to close
		{"failed", 2 * time.Hour, false},                  //
		{"exhausted", 2*time.Hour + 5*time.Minute, true},  // budget spent: look at it
		{"recovered", 2*time.Hour + 45*time.Minute, true}, // closes the alert
		{"exhausted", 3 * time.Hour, false},               // same peer again within 24h
		{"recovered", 4 * time.Hour, false},               // that one was not alerted
		{"exhausted", 27 * time.Hour, true},               // a new 24h window
	}
	for i, step := range steps {
		r.event(p, step.state, "detail "+step.state, at.Add(step.after))
		if len(got) != i+1 {
			t.Fatalf("step %d (%s): card notification missing", i, step.state)
		}
		evt := got[i]
		if evt.State != step.state || evt.Telegram != step.telegram || evt.Alias != "BCash_Is_Trash" {
			t.Fatalf("step %d (%s): got %+v, want telegram=%v", i, step.state, evt, step.telegram)
		}
	}
	// Unchanged state (called on every tick while exhausted) sends nothing.
	r.event(p, "exhausted", "detail exhausted", at.Add(28*time.Hour))
	if len(got) != len(steps) {
		t.Fatal("repeated state must not notify")
	}
}

func TestChanRecoveryAlertSurvivesRestart(t *testing.T) {
	r, _, _, at := recoveryFixture(t)
	p := &chanRecoveryPeer{Pubkey: "peer", Attempts: []time.Time{at.Add(-2 * time.Hour), at.Add(-time.Hour)}}
	r.peers["peer"] = p
	r.event(p, "exhausted", "two attempts in 24 hours; manual review required", at)
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	reloaded := newChanPeerRecovery(r.lnd, nil, r.path, r.wait)
	if reloaded.loadErr != nil {
		t.Fatal(reloaded.loadErr)
	}
	var got []chanRecoveryEvent
	reloaded.notify = func(evt chanRecoveryEvent) { got = append(got, evt) }
	q := reloaded.peers["peer"]
	if q == nil || !q.AlertOpen || !q.AlertedAt.Equal(at) {
		t.Fatalf("alert state not persisted: %+v", q)
	}
	reloaded.event(q, "recovered", "channels are now active; no further recovery required", at.Add(time.Hour))
	if len(got) != 1 || !got[0].Telegram {
		t.Fatalf("recovery after restart must close the alert on Telegram: %+v", got)
	}
}

func TestChanRecoveryTelegramMessage(t *testing.T) {
	pubkey := "0298f6074a45000000000000000000000000000000000000000000000dd28852f"
	exhausted := chanRecoveryTelegramMessage(chanRecoveryEvent{Pubkey: pubkey, Alias: "BCash_Is_Trash", State: "exhausted"}, "Meu node")
	for _, want := range []string{"Auto-reparo de canais", "Meu node", "BCash_Is_Trash (0298f607...dd28852f)", "2 vezes", "Não é fechamento de canal", "Lightning Ops"} {
		if !strings.Contains(exhausted, want) {
			t.Fatalf("exhausted message lacks %q:\n%s", want, exhausted)
		}
	}
	recovered := chanRecoveryTelegramMessage(chanRecoveryEvent{Pubkey: pubkey, State: "recovered"}, "")
	if !strings.Contains(recovered, "0298f607...dd28852f") || !strings.Contains(recovered, "voltaram a ficar ativos") || strings.Contains(recovered, "Node:") {
		t.Fatalf("bad recovered message:\n%s", recovered)
	}
	if chanRecoveryTelegramMessage(chanRecoveryEvent{Pubkey: pubkey, State: "failed"}, "") != "" {
		t.Fatal("failed must not produce a Telegram message")
	}
}

func TestChanRecoveryBudgetExpiresAfter24Hours(t *testing.T) {
	r, f, ch, at := recoveryFixture(t)
	r.peers["peer"] = &chanRecoveryPeer{Pubkey: "peer", State: "exhausted", Attempts: []time.Time{at.Add(-25 * time.Hour), at.Add(-24 * time.Hour)}}
	observeRecovery(t, r, at, ch)
	if len(f.disconnected) != 1 || len(r.peers["peer"].Attempts) != 1 {
		t.Fatal("rolling window did not expire")
	}
}

func TestChanRecoveryDropsFinishedEntriesWithoutBudget(t *testing.T) {
	r, _, ch, at := recoveryFixture(t)
	// A short inactive spell that heals by itself: observed, then nothing to do.
	recoveryStep(t, r, at, ch)
	if r.peers["peer"] == nil || r.peers["peer"].State != "observing" {
		t.Fatal("peer was not observed")
	}
	ch[0].Active = true
	recoveryStep(t, r, at.Add(5*time.Minute), ch)
	if _, ok := r.peers["peer"]; ok || len(r.snapshot()) != 0 {
		t.Fatal("cancelled observation without attempts stayed in the list")
	}
	if loaded := newChanPeerRecovery(nil, nil, r.path, r.wait); loaded.loadErr != nil || len(loaded.peers) != 0 {
		t.Fatal("dropped entry survived on disk")
	}

	// Entries left behind by earlier versions go away once the budget is empty,
	// while an entry that still holds an attempt stays visible.
	r.peers["peer"] = &chanRecoveryPeer{Pubkey: "peer", State: "recovered", Attempts: []time.Time{at.Add(-25 * time.Hour)}}
	r.peers["other"] = &chanRecoveryPeer{Pubkey: "other", State: "cancelled", Attempts: []time.Time{at}}
	ch = append(ch, lndclient.ChannelInfo{RemotePubkey: "other", ChannelPoint: "tx:9", Active: true})
	recoveryStep(t, r, at.Add(10*time.Minute), ch)
	if _, ok := r.peers["peer"]; ok {
		t.Fatal("recovered entry with expired budget stayed in the list")
	}
	if p := r.peers["other"]; p == nil || p.State != "cancelled" || len(p.Attempts) != 1 {
		t.Fatal("entry that still holds an attempt was dropped")
	}
}
