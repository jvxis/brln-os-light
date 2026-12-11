package lndclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/btcsuite/btcd/btcutil/psbt"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
	"lightningos-light/lnrpc/walletrpc"
)

// PublishVaultFunding signs only the native-SegWit skeleton whose txid the
// already signed recovery spends. WalletKit must never add change or inputs.
func (c *Client) PublishVaultFunding(ctx context.Context, tx *wire.MsgTx, input FinancialIntentInput, label string, beforePublish func() error) (string, error) {
	if len(tx.TxIn) != 1 || len(tx.TxOut) != 1 || tx.TxIn[0].PreviousOutPoint.String() != input.Outpoint {
		return "", errors.New("vault funding input changed")
	}
	pk, err := hex.DecodeString(input.PkScript)
	if err != nil || !(txscript.IsPayToWitnessPubKeyHash(pk) || txscript.IsPayToTaproot(pk)) {
		return "", errors.New("native wallet input required")
	}
	available, err := c.FinancialIntentInputs(ctx, []string{input.Outpoint})
	if err != nil || len(available) != 1 || available[0] != input {
		return "", errors.New("vault input unavailable")
	}
	bal, err := c.GetWalletBalanceDetails(ctx)
	if err != nil || bal.ConfirmedSat-bal.LockedSat-bal.ReservedAnchorSat < input.AmountSat {
		return "", errors.New("insufficient confirmed funds after wallet reserves")
	}
	conn, release, err := c.borrowConn(ctx, grpcRoleAdminUnary)
	if err != nil {
		return "", err
	}
	defer release()
	kit := walletrpc.NewWalletKitClient(conn)
	point, err := parseOutPoint(input.Outpoint)
	if err != nil {
		return "", err
	}
	id := make([]byte, 32)
	if _, err = rand.Read(id); err != nil {
		return "", err
	}
	if _, err = kit.LeaseOutput(ctx, &walletrpc.LeaseOutputRequest{Id: id, Outpoint: point, ExpirationSeconds: 120}); err != nil {
		return "", err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = kit.ReleaseOutput(cleanup, &walletrpc.ReleaseOutputRequest{Id: id, Outpoint: point})
	}()
	packet, err := psbt.NewFromUnsignedTx(tx)
	if err != nil {
		return "", err
	}
	packet.Inputs[0].WitnessUtxo = wire.NewTxOut(input.AmountSat, pk)
	// SIGHASH_DEFAULT is only defined for Taproot. Commit to every input and
	// output explicitly for both supported script types.
	packet.Inputs[0].SighashType = txscript.SigHashAll
	var data bytes.Buffer
	if err = packet.Serialize(&data); err != nil {
		return "", err
	}
	resp, err := kit.FinalizePsbt(ctx, &walletrpc.FinalizePsbtRequest{FundedPsbt: data.Bytes()})
	if err != nil {
		return "", err
	}
	var signed wire.MsgTx
	if signed.Deserialize(bytes.NewReader(resp.RawFinalTx)) != nil || signed.TxHash() != tx.TxHash() || len(signed.TxIn[0].Witness) == 0 {
		return "", errors.New("finalized vault funding differs from recovery commitment")
	}
	prev := txscript.NewCannedPrevOutputFetcher(pk, input.AmountSat)
	engine, err := txscript.NewEngine(pk, &signed, 0, txscript.StandardVerifyFlags, nil, txscript.NewTxSigHashes(&signed, prev), input.AmountSat, prev)
	if err != nil || engine.Execute() != nil {
		return "", errors.New("wallet returned an invalid vault funding signature")
	}
	if err = beforePublish(); err != nil {
		return "", err
	}
	if err = c.PublishTransaction(ctx, hex.EncodeToString(resp.RawFinalTx), label); err != nil {
		return "", err
	}
	return signed.TxHash().String(), nil
}
