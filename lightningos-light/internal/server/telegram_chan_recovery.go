package server

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// chanRecoveryTelegramMessage explains a channel auto-heal outcome to the
// operator. Only "exhausted" (first one of a peer in 24 hours) and the
// "recovered" that follows it reach Telegram; see chanPeerRecovery.event.
func chanRecoveryTelegramMessage(evt chanRecoveryEvent, nodeAlias string) string {
	peer := shortIdentifier(evt.Pubkey)
	if alias := strings.TrimSpace(evt.Alias); alias != "" {
		peer = fmt.Sprintf("%s (%s)", alias, peer)
	}
	lines := []string{}
	switch evt.State {
	case "exhausted":
		lines = append(lines,
			"⚠️ LightningOS — Channel auto-heal",
		)
		if nodeAlias != "" {
			lines = append(lines, fmt.Sprintf("🔖 Node: %s", nodeAlias))
		}
		lines = append(lines,
			fmt.Sprintf("Channels with %s are still inactive while the peer is connected.", peer),
			fmt.Sprintf("Auto-heal tried to reconnect %d times in the last 24 h and stopped trying for now.", chanRecoveryMaxAttempts),
			"This is not a channel close: the channel is still open and the funds are still in it. It is usually instability on the peer's side.",
			"What to do: follow it in Lightning Ops > Channel auto-heal. If it stays inactive for days, contact the peer's operator.",
		)
	case "recovered":
		lines = append(lines,
			"✅ LightningOS — Channel auto-heal",
		)
		if nodeAlias != "" {
			lines = append(lines, fmt.Sprintf("🔖 Node: %s", nodeAlias))
		}
		lines = append(lines,
			fmt.Sprintf("Channels with %s are active again. Nothing to do.", peer),
		)
	default:
		return ""
	}
	return strings.Join(lines, "\n")
}

func (s *Server) sendChanRecoveryTelegram(evt chanRecoveryEvent) {
	if s == nil {
		return
	}
	cfg := readTelegramBackupConfig()
	if !cfg.configured() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	settings, err := loadTelegramNotificationSettings(ctx, s.db)
	cancel()
	if err != nil || !settings.ChanRecoveryAlertsEnabled {
		return
	}
	nodeAlias := ""
	if s.lnd != nil {
		aliasCtx, aliasCancel := context.WithTimeout(context.Background(), 5*time.Second)
		nodeAlias = strings.TrimSpace(getNodeAlias(aliasCtx, s.lnd))
		aliasCancel()
	}
	msg := chanRecoveryTelegramMessage(evt, nodeAlias)
	if msg == "" {
		return
	}
	sendCtx, sendCancel := context.WithTimeout(context.Background(), 20*time.Second)
	err = sendTelegramMessage(sendCtx, cfg.BotToken, cfg.ChatID, msg)
	sendCancel()
	if err != nil && s.logger != nil {
		s.logger.Printf("chan-heal: recovery telegram alert failed: %v", err)
	}
}
