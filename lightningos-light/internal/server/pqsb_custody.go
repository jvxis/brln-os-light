package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"lightningos-light/tools/pqsb"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
	"github.com/go-chi/chi/v5"
)

const vaultRoot = "/var/lib/lightningos/pqsb-mainnet"
const vaultLabel = "pqsb-v1:"
const vaultTool = "/opt/lightningos-pqsb/vault.py"

type custodyVault struct {
	BackupFormat string `json:"backup_format,omitempty"`
	Source       string `json:"source"`
	Address      string `json:"address"`
	Destination  string `json:"return_address"`
	Amount       int64  `json:"amount_sat"`
	ReturnFee    int64  `json:"return_fee_sat"`
	FundingFee   int64  `json:"funding_fee_sat"`
	Rate         int64  `json:"sat_per_vbyte"`
	FundingID    string `json:"funding_txid"`
	RecoveryID   string `json:"recovery_txid"`
}
type vaultFile struct {
	custodyVault
	FundingHex string `json:"funding_hex"`
	ReturnHex  string `json:"return_hex"`
	ProofHash  string `json:"proof_hash"`
	Network    string `json:"network"`
}
type vaultStatus struct {
	custodyVault
	Verified      bool  `json:"verified"`
	Funded        bool  `json:"funded"`
	Confirmations int32 `json:"confirmations"`
	Returned      bool  `json:"returned"`
	ReturnPending bool  `json:"return_pending"`
}

var signingMu sync.Mutex
var signingSource, failedSource string

func dirForVault(source string) string {
	return filepath.Join(vaultRoot, strings.ReplaceAll(source, ":", "-"))
}
func custodyRouteSource(r *http.Request) string {
	source, _ := url.PathUnescape(chi.URLParam(r, "source"))
	return source
}
func readVault(source string) (vaultFile, error) {
	var v vaultFile
	if !pqsbSource.MatchString(source) {
		return v, errors.New("invalid source")
	}
	raw, err := os.ReadFile(filepath.Join(dirForVault(source), "vault.json"))
	if err != nil {
		return v, err
	}
	if json.Unmarshal(raw, &v) != nil || v.Source != source {
		return v, errors.New("invalid local vault record")
	}
	return v, nil
}
func custodyNetwork() (string, *chaincfg.Params) {
	var cfg struct {
		Network string `json:"network"`
	}
	raw, err := os.ReadFile("/etc/lightningos/pqsb-mainnet.json")
	if os.IsNotExist(err) {
		if setup, e := loadCustodySetup(); e == nil {
			cfg.Network = setup.Network
		} else {
			return "", nil
		}
	} else if err != nil || json.Unmarshal(raw, &cfg) != nil {
		return "", nil
	}
	if cfg.Network == "main" || cfg.Network == "" {
		return "mainnet", &chaincfg.MainNetParams
	}
	if cfg.Network == "regtest" {
		host, _ := os.Hostname()
		marker, _ := os.ReadFile("/etc/los-regtest/LAB_ONLY")
		if host == "los-regtest" && strings.TrimSpace(string(marker)) == "LOS_REGTEST_ONLY" {
			return "regtest", &chaincfg.RegressionNetParams
		}
	}
	return "", nil
}
func (s *Server) vaultNetwork(ctx context.Context) (*chaincfg.Params, error) {
	name, params := custodyNetwork()
	if params == nil {
		return nil, errors.New("vault signer is disabled")
	}
	info, err := s.lnd.FinancialIntentNodeState(ctx)
	if err != nil || !info.GetSyncedToChain() || len(info.GetChains()) != 1 || info.GetChains()[0].GetChain() != "bitcoin" || info.GetChains()[0].GetNetwork() != name {
		return nil, errors.New("vault network does not match synced LND")
	}
	return params, nil
}
func decodeVaultTx(raw string) (*wire.MsgTx, error) {
	data, err := hex.DecodeString(raw)
	if err != nil {
		return nil, err
	}
	r := bytes.NewReader(data)
	var tx wire.MsgTx
	if tx.Deserialize(r) != nil || r.Len() != 0 || len(tx.TxIn) != 1 || len(tx.TxOut) != 1 {
		return nil, errors.New("invalid vault transaction")
	}
	return &tx, nil
}
func verifyVault(v vaultFile, params *chaincfg.Params) (*wire.MsgTx, error) {
	bad := errors.New("recovery transaction does not match the vault")
	if (params == &chaincfg.MainNetParams && v.Network != "main") || (params == &chaincfg.RegressionNetParams && v.Network != "regtest") {
		return nil, bad
	}
	fund, e := decodeVaultTx(v.FundingHex)
	if e != nil {
		return nil, bad
	}
	ret, e := decodeVaultTx(v.ReturnHex)
	if e != nil {
		return nil, bad
	}
	addr, e := btcutil.DecodeAddress(v.Address, params)
	if e != nil || !addr.IsForNet(params) {
		return nil, bad
	}
	pk, e := txscript.PayToAddrScript(addr)
	if e != nil || !txscript.IsPayToWitnessScriptHash(pk) {
		return nil, bad
	}
	dst, e := btcutil.DecodeAddress(v.Destination, params)
	if e != nil || !dst.IsForNet(params) {
		return nil, bad
	}
	dest, e := txscript.PayToAddrScript(dst)
	if e != nil {
		return nil, bad
	}
	prev := fund.TxOut[0]
	if fund.TxHash().String() != v.FundingID || ret.TxHash().String() != v.RecoveryID || fund.TxIn[0].PreviousOutPoint.String() != v.Source || !bytes.Equal(pk, prev.PkScript) || prev.Value != v.Amount || v.Amount <= 0 || v.ReturnFee <= 0 || v.ReturnFee >= v.Amount || ret.TxOut[0].Value != v.Amount-v.ReturnFee || !bytes.Equal(dest, ret.TxOut[0].PkScript) || ret.TxIn[0].PreviousOutPoint.Hash != fund.TxHash() || ret.TxIn[0].PreviousOutPoint.Index != 0 {
		return nil, bad
	}
	fetch := txscript.NewCannedPrevOutputFetcher(pk, v.Amount)
	eng, e := txscript.NewEngine(pk, ret, 0, txscript.StandardVerifyFlags, nil, txscript.NewTxSigHashes(ret, fetch), v.Amount, fetch)
	if e != nil || eng.Execute() != nil {
		return nil, bad
	}
	return fund, nil
}

var errCustodyApproval = errors.New("PQSB deposit requires login protection and an approved wallet send")

func validateCustodySend(r *http.Request, req walletSendRequest) error {
	addr := strings.ToLower(strings.TrimSpace(req.Address))
	managed := strings.HasPrefix(req.Label, vaultLabel)
	if len(addr) > 10 && len(addr) < 100 && !strings.ContainsAny(addr, "/\\.") && (strings.HasPrefix(addr, "bc1q") || strings.HasPrefix(addr, "bcrt1q")) {
		raw, e := os.ReadFile(filepath.Join(vaultRoot, "addresses", addr))
		if e == nil && req.Label != vaultLabel+string(raw) {
			return errors.New("use the prepared PQSB deposit for this single-use address")
		}
		if e != nil && !os.IsNotExist(e) {
			return errors.New("cannot verify vault address registration")
		}
	}
	if managed && !financialIntentApproved(r, authScopeWalletSendExternal) {
		return errCustodyApproval
	}
	return nil
}
func backupVerified(v vaultFile) bool {
	digest, err := os.ReadFile(filepath.Join(dirForVault(v.Source), "verified"))
	return err == nil && len(v.ProofHash) == 64 && string(digest) == v.ProofHash
}
func (s *Server) vaultFunding(ctx context.Context, req walletSendRequest, b financialIntentBinding, beforePublish func() error) (string, error) {
	params, err := s.vaultNetwork(ctx)
	if err != nil {
		return "", err
	}
	v, err := readVault(strings.TrimPrefix(req.Label, vaultLabel))
	if err != nil {
		return "", err
	}
	if v.FundingID != b.VaultFundingID || !backupVerified(v) || v.Address != req.Address || !req.SweepAll || len(b.Inputs) != 1 || b.Inputs[0].Outpoint != v.Source || v.Rate != req.SatPerVbyte || v.FundingFee <= 0 || v.FundingFee != b.Inputs[0].AmountSat-v.Amount || b.Summary.MaxFeeSat == nil || v.FundingFee > *b.Summary.MaxFeeSat {
		return "", errors.New("vault backup or approved funding terms do not match")
	}
	tx, err := verifyVault(v, params)
	if err != nil {
		return "", err
	}
	return s.lnd.PublishVaultFunding(ctx, tx, b.Inputs[0], b.NativeLabel, beforePublish)
}
func (s *Server) custodyRoutes(r chi.Router) {
	r.Route("/api/onchain/pqsb-custody", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				setNoStore(w)
				if s.auth == nil || !s.auth.Enabled() {
					writeError(w, 403, "login protection required")
					return
				}
				if _, ok := authSessionFromContext(r.Context()); !ok {
					writeError(w, 401, "authentication required")
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		r.Get("/setup", s.getCustodySetup)
		r.Post("/activate", s.activateCustody)
		r.Group(func(r chi.Router) {
			r.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if _, params := custodyNetwork(); params == nil {
						writeError(w, 404, "vault signer disabled")
						return
					}
					next.ServeHTTP(w, r)
				})
			})
			r.Get("/", s.listCustody)
			r.Post("/prepare", s.prepareCustody)
			r.Get("/{source}/backup", func(w http.ResponseWriter, r *http.Request) {
				v, e := readVault(custodyRouteSource(r))
				if e != nil {
					writeError(w, 404, "vault unavailable")
					return
				}
				if v.BackupFormat == "los-pqsb-1" {
					data, err := os.ReadFile(filepath.Join(dirForVault(v.Source), "recovery.json"))
					if err != nil || !json.Valid(data) {
						writeError(w, 409, "encrypted backup unavailable")
						return
					}
					w.Header().Set("Content-Type", "application/octet-stream")
					w.Header().Set("Content-Disposition", `attachment; filename="pqsb-`+v.FundingID+`.json"`)
					_, _ = w.Write(data)
					return
				}
				data, e := os.ReadFile(filepath.Join(dirForVault(v.Source), "recovery.age"))
				if e != nil || !bytes.HasPrefix(data, []byte("age-encryption.org/v1\n")) {
					writeError(w, 409, "encrypted backup unavailable")
					return
				}
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Content-Disposition", `attachment; filename="pqsb-`+v.FundingID+`.age"`)
				_, _ = w.Write(data)
			})
			r.Post("/{source}/verify", func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Proof string `json:"proof"`
				}
				v, e := readVault(custodyRouteSource(r))
				if e != nil || readJSON(r, &req) != nil || len(req.Proof) != 48 {
					writeError(w, 400, "invalid backup proof")
					return
				}
				hash := sha256.Sum256([]byte(req.Proof))
				got := hex.EncodeToString(hash[:])
				if subtle.ConstantTimeCompare([]byte(got), []byte(v.ProofHash)) != 1 {
					writeError(w, 400, "backup proof mismatch")
					return
				}
				if os.WriteFile(filepath.Join(dirForVault(v.Source), "verified"), []byte(got), 0600) != nil {
					writeError(w, 500, "cannot save backup verification")
					return
				}
				writeJSON(w, 200, map[string]bool{"verified": true})
			})
			r.Post("/{source}/return", s.returnCustody)
		})
	})
}
func (s *Server) custodyAuth(w http.ResponseWriter, r *http.Request, password string) bool {
	session, ok := authSessionFromContext(r.Context())
	if !ok || password == "" {
		writeError(w, 428, "fresh password required")
		return false
	}
	if _, e := s.auth.reauth(w, r, session.ID, password, pqsbReturnScope); e != nil {
		if !errors.Is(e, errReauthRateLimited) {
			writeError(w, 401, "invalid credentials")
		}
		return false
	}
	return true
}
func (s *Server) listCustody(w http.ResponseWriter, r *http.Request) {
	if _, e := s.vaultNetwork(r.Context()); e != nil {
		writeError(w, 503, e.Error())
		return
	}
	dirs, e := os.ReadDir(vaultRoot)
	if e != nil && !os.IsNotExist(e) {
		writeError(w, 500, "vault inventory unavailable")
		return
	}
	vs := []vaultStatus{}
	for _, d := range dirs {
		if !d.IsDir() || d.Name() == "addresses" {
			continue
		}
		source := strings.Replace(d.Name(), "-", ":", 1)
		if !pqsbSource.MatchString(source) {
			continue
		}
		v, e := readVault(source)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			writeError(w, 409, "damaged vault record")
			return
		}
		item := vaultStatus{custodyVault: v.custodyVault, Verified: backupVerified(v)}
		funding, e := s.lnd.OPReturnTransaction(r.Context(), v.FundingID)
		if e == nil && funding.GetTxHash() == v.FundingID {
			item.Funded = true
			item.Confirmations = funding.GetNumConfirmations()
		}
		refund, e := s.lnd.OPReturnTransaction(r.Context(), v.RecoveryID)
		if e == nil && refund.GetTxHash() == v.RecoveryID {
			item.ReturnPending = refund.GetNumConfirmations() == 0
			item.Returned = refund.GetNumConfirmations() > 0
		}
		vs = append(vs, item)
	}
	signingMu.Lock()
	running, failed := signingSource, failedSource
	signingMu.Unlock()
	writeJSON(w, 200, map[string]any{"vaults": vs, "preparing": running, "failed": failed})
}
func (s *Server) prepareCustody(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Source     string `json:"source"`
		Rate       int64  `json:"sat_per_vbyte"`
		ReturnRate int64  `json:"return_sat_per_vbyte"`
		Password   string `json:"confirm_password"`
	}
	if readJSON(r, &req) != nil || !pqsbSource.MatchString(req.Source) || req.Rate < 1 || req.Rate > 1000 || req.ReturnRate < 1 || req.ReturnRate > 1000 {
		writeError(w, 400, "invalid outpoint or fee rate")
		return
	}
	if !s.custodyAuth(w, r, req.Password) {
		return
	}
	params, e := s.vaultNetwork(r.Context())
	if e != nil {
		writeError(w, 409, e.Error())
		return
	}
	if _, e = readVault(req.Source); e == nil {
		writeJSON(w, 200, map[string]bool{"ready": true})
		return
	} else if !os.IsNotExist(e) {
		writeError(w, 409, "vault record unavailable")
		return
	}
	inputs, e := s.lnd.FinancialIntentInputs(r.Context(), []string{req.Source})
	if e != nil || len(inputs) != 1 {
		writeError(w, 409, "confirmed unlocked input required")
		return
	}
	pk, e := hex.DecodeString(inputs[0].PkScript)
	if e != nil || !(txscript.IsPayToTaproot(pk) || txscript.IsPayToWitnessPubKeyHash(pk)) {
		writeError(w, 400, "select a native P2WPKH or P2TR input")
		return
	}
	placeholder, e := btcutil.NewAddressWitnessScriptHash(make([]byte, 32), params)
	if e != nil {
		writeError(w, 500, "invalid network")
		return
	}
	preview, e := s.lnd.PreviewOnchainSend(r.Context(), placeholder.EncodeAddress(), 0, req.Rate, true, []string{req.Source})
	// Upper bound for the pinned P2WSH profile paying a fresh P2WPKH address.
	refundFee := req.ReturnRate * 1061
	if e != nil || !preview.EnoughFunds || refundFee > preview.RecipientAmountSat/5 || preview.RecipientAmountSat-refundFee < 546 {
		writeError(w, 400, "insufficient input for funding and return fees")
		return
	}
	signingMu.Lock()
	defer signingMu.Unlock()
	if signingSource != "" {
		writeError(w, 409, "signer busy")
		return
	}
	dst, e := s.lnd.NewAddress(r.Context())
	if e != nil {
		writeError(w, 503, "wallet return address unavailable")
		return
	}
	args := map[string]any{"source": req.Source, "return_address": dst, "sat_per_vbyte": req.Rate, "funding_fee_sat": preview.FeeSat, "amount_sat": preview.RecipientAmountSat, "return_fee_sat": refundFee, "return_rate": req.ReturnRate}
	setup, setupErr := loadCustodySetup()
	if setupErr != nil && !os.IsNotExist(setupErr) {
		writeError(w, 409, "backup setup unavailable")
		return
	}
	managed := setupErr == nil
	if managed {
		if (params == &chaincfg.MainNetParams && setup.Network != "main") || (params == &chaincfg.RegressionNetParams && setup.Network != "regtest") {
			writeError(w, 409, "configured vault network mismatch")
			return
		}
		args["managed_setup"] = setup
	}
	data, _ := json.Marshal(args)
	signingSource = req.Source
	failedSource = ""
	go func(source string) {
		ctx, cancel := context.WithTimeout(context.Background(), 24*time.Hour)
		defer cancel()
		var err error
		if managed {
			err = pqsb.Run(ctx, vaultRoot, "prepare", data)
		} else {
			cmd := exec.CommandContext(ctx, "/usr/bin/python3", vaultTool, "prepare")
			cmd.Stdin = bytes.NewReader(data)
			err = cmd.Run()
		}
		signingMu.Lock()
		defer signingMu.Unlock()
		signingSource = ""
		if err != nil {
			failedSource = source
		}
	}(req.Source)
	writeJSON(w, 202, map[string]bool{"preparing": true})
}
func (s *Server) returnCustody(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"confirm_password"`
	}
	if readJSON(r, &req) != nil {
		writeError(w, 400, "invalid request")
		return
	}
	if !s.custodyAuth(w, r, req.Password) {
		return
	}
	ctx := r.Context()
	params, e := s.vaultNetwork(ctx)
	if e != nil {
		writeError(w, 409, e.Error())
		return
	}
	v, e := readVault(custodyRouteSource(r))
	if e != nil {
		writeError(w, 404, "vault unavailable")
		return
	}
	if _, e = verifyVault(v, params); e != nil {
		writeError(w, 409, "recovery verification failed")
		return
	}
	seen, e := s.lnd.OPReturnTransaction(ctx, v.RecoveryID)
	if e != nil || seen.GetTxHash() != v.RecoveryID {
		fund, e := s.lnd.OPReturnTransaction(ctx, v.FundingID)
		if e != nil || fund.GetNumConfirmations() < 1 || fund.GetTxHash() != v.FundingID {
			writeError(w, 409, "confirmed vault deposit required")
			return
		}
		if e = s.lnd.PublishTransaction(ctx, v.ReturnHex, "PQSB return"); e != nil {
			writeError(w, 409, "return not accepted; refresh before retrying")
			return
		}
	}
	writeJSON(w, 200, map[string]string{"txid": v.RecoveryID})
}
