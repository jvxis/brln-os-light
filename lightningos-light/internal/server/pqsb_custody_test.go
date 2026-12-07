package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"github.com/go-chi/chi/v5"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

// A public, non-secret witness isolates the receipt and network checks from
// signing performance. Native integration exercises the real level-80 signer.
func TestVaultRecoveryBindings(t *testing.T) {
	params := &chaincfg.MainNetParams
	witness := []byte{txscript.OP_TRUE}
	digest := sha256.Sum256(witness)
	addr, _ := btcutil.NewAddressWitnessScriptHash(digest[:], params)
	dest, _ := btcutil.NewAddressWitnessPubKeyHash(make([]byte, 20), params)
	pk, _ := txscript.PayToAddrScript(addr)
	dst, _ := txscript.PayToAddrScript(dest)
	fund := wire.NewMsgTx(2)
	fund.AddTxIn(wire.NewTxIn(&wire.OutPoint{}, nil, nil))
	fund.AddTxOut(wire.NewTxOut(100000, pk))
	ret := wire.NewMsgTx(2)
	ret.AddTxIn(wire.NewTxIn(&wire.OutPoint{Hash: fund.TxHash()}, nil, wire.TxWitness{witness}))
	ret.AddTxOut(wire.NewTxOut(98000, dst))
	encode := func(tx *wire.MsgTx) string {
		var b bytes.Buffer
		if e := tx.Serialize(&b); e != nil {
			t.Fatal(e)
		}
		return hex.EncodeToString(b.Bytes())
	}
	v := vaultFile{custodyVault: custodyVault{Source: fund.TxIn[0].PreviousOutPoint.String(), Address: addr.EncodeAddress(), Destination: dest.EncodeAddress(), Amount: 100000, ReturnFee: 2000, FundingID: fund.TxHash().String(), RecoveryID: ret.TxHash().String()}, FundingHex: encode(fund), ReturnHex: encode(ret), Network: "main"}
	if _, e := verifyVault(v, params); e != nil {
		t.Fatal(e)
	}
	if _, e := verifyVault(v, &chaincfg.RegressionNetParams); e == nil {
		t.Fatal("wrong chain accepted")
	}
	for _, mutate := range []func(*vaultFile){
		func(v *vaultFile) { v.ReturnFee++ }, func(v *vaultFile) { v.Source = v.FundingID + ":1" }, func(v *vaultFile) { v.Destination = v.Address },
		func(v *vaultFile) {
			bad := ret.Copy()
			bad.TxIn[0].Witness[0] = []byte{txscript.OP_FALSE}
			v.ReturnHex = encode(bad)
		},
	} {
		bad := v
		mutate(&bad)
		if _, e := verifyVault(bad, params); e == nil {
			t.Fatal("inconsistent receipt accepted")
		}
	}
}

func TestCustodyBrowserBackupPath(t *testing.T) {
	source := strings.Repeat("a", 64) + ":1"
	router := chi.NewRouter()
	router.Get("/{source}/backup", func(w http.ResponseWriter, r *http.Request) {
		if got := custodyRouteSource(r); got != source {
			t.Fatalf("unexpected outpoint %q", got)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	for _, path := range []string{source, strings.Replace(source, ":", "%3A", 1)} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest("GET", "/"+path+"/backup", nil))
		if response.Code != http.StatusNoContent {
			t.Fatal(response.Code)
		}
	}
}
