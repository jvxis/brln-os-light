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
			"⚠️ LightningOS — Auto-reparo de canais",
		)
		if nodeAlias != "" {
			lines = append(lines, fmt.Sprintf("🔖 Node: %s", nodeAlias))
		}
		lines = append(lines,
			fmt.Sprintf("Os canais com %s continuam inativos, mesmo com o peer conectado.", peer),
			fmt.Sprintf("O auto-reparo já tentou reconectar %d vezes nas últimas 24 h e parou de tentar por enquanto.", chanRecoveryMaxAttempts),
			"Não é fechamento de canal: o canal continua aberto e os fundos continuam nele. Costuma ser instabilidade do lado do peer.",
			"O que fazer: acompanhe em Lightning Ops > Auto-reparo de canais. Se continuar inativo por dias, fale com quem opera o peer.",
		)
	case "recovered":
		lines = append(lines,
			"✅ LightningOS — Auto-reparo de canais",
		)
		if nodeAlias != "" {
			lines = append(lines, fmt.Sprintf("🔖 Node: %s", nodeAlias))
		}
		lines = append(lines,
			fmt.Sprintf("Os canais com %s voltaram a ficar ativos. Nada a fazer.", peer),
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
