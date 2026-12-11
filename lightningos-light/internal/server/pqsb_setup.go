package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"
	"lightningos-light/tools/pqsb"
)

type custodySetup struct {
	Recipient string `json:"recipient"`
	Identity  string `json:"identity"` // password-encrypted age identity
	Network   string `json:"network"`
}

func loadCustodySetup() (custodySetup, error) {
	var cfg custodySetup
	data, err := os.ReadFile(filepath.Join(vaultRoot, "setup.json"))
	if err != nil {
		return cfg, err
	}
	err = json.Unmarshal(data, &cfg)
	return cfg, err
}
func (s *Server) getCustodySetup(w http.ResponseWriter, r *http.Request) {
	_, err := loadCustodySetup()
	if err != nil && !os.IsNotExist(err) {
		writeError(w, 409, "invalid vault configuration")
		return
	}
	_, network := custodyNetwork()
	writeJSON(w, 200, map[string]bool{"active": err == nil, "legacy": network != nil && err != nil, "supported": pqsb.Available()})
}

func (s *Server) activateCustody(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Recipient string `json:"recipient"`
		Identity  string `json:"identity"`
		Password  string `json:"confirm_password"`
	}
	if readJSON(r, &req) != nil || len(req.Identity) > 16000 {
		writeError(w, 400, "invalid recovery setup")
		return
	}
	if !s.custodyAuth(w, r, req.Password) {
		return
	}
	if !pqsb.Available() {
		writeError(w, 409, "signer unavailable for this platform")
		return
	}
	if _, err := age.ParseHybridRecipient(req.Recipient); err != nil {
		writeError(w, 400, "invalid recovery recipient")
		return
	}
	encrypted, err := base64.StdEncoding.DecodeString(req.Identity)
	if err != nil || !bytes.HasPrefix(encrypted, []byte("age-encryption.org/v1\n-> scrypt ")) {
		writeError(w, 400, "password-encrypted identity required")
		return
	}
	info, err := s.lnd.FinancialIntentNodeState(r.Context())
	if err != nil || !info.GetSyncedToChain() || len(info.GetChains()) != 1 || info.GetChains()[0].GetChain() != "bitcoin" {
		writeError(w, 409, "synced Bitcoin wallet required")
		return
	}
	network := "main"
	if info.GetChains()[0].GetNetwork() != "mainnet" {
		host, _ := os.Hostname()
		marker, _ := os.ReadFile("/etc/los-regtest/LAB_ONLY")
		if info.GetChains()[0].GetNetwork() != "regtest" || host != "los-regtest" || strings.TrimSpace(string(marker)) != "LOS_REGTEST_ONLY" {
			writeError(w, 409, "unsupported wallet network")
			return
		}
		network = "regtest"
	}
	signingMu.Lock()
	defer signingMu.Unlock()
	if _, err := loadCustodySetup(); err == nil || !os.IsNotExist(err) || signingSource != "" {
		writeError(w, 409, "signer already configured or busy")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := pqsb.Run(ctx, vaultRoot, "selftest", nil); err != nil {
		writeError(w, 409, "signer self-test failed")
		return
	}
	cfg := custodySetup{req.Recipient, req.Identity, network}
	if err := saveCustodySetup(cfg); err != nil {
		writeError(w, 409, "could not save signer setup")
		return
	}
	writeJSON(w, 200, map[string]bool{"active": true})
}

func saveCustodySetup(cfg custodySetup) error {
	f, err := os.CreateTemp(vaultRoot, ".setup-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(cfg)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Link(f.Name(), filepath.Join(vaultRoot, "setup.json")); err != nil {
		return err
	}
	dir, err := os.Open(vaultRoot)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
