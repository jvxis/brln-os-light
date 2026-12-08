# Experimental PQSB custody on Bitcoin mainnet

The optional signer uses EspressoSystems/PQSB revision `4fac166eaac22ac97fdf49d3242f35451c57f1d9`, SegWit with pins at level 80. This is a classical forgery-work parameter for an exposed signature. The authors describe the implementation as unaudited. See [upstream security assumptions](https://github.com/EspressoSystems/PQSB/blob/4fac166eaac22ac97fdf49d3242f35451c57f1d9/pqai-btc-everything/implementation-app/docs/security.md).

The protection applies while funds are held by the confirmed vault output. The original funding input, the LND return address and any later Lightning channel follow their respective Bitcoin spending rules. A compromised signing node or a lost wallet seed remains a custody risk. Mainnet activation is an operator choice and requires the external recovery setup below.

## Activate in the On-chain Hub

With login enabled and LND synchronized, open **On-chain Hub → UTXOs → PQSB vault**. Select **Activate PQSB vault**, choose and repeat a recovery password of at least 12 characters, and confirm with your panel password. Save the recovery password separately from your files. This activation can be completed in the same browser you use for LightningOS.

The Manager carries the pinned signer and the native Bitcoin consensus verifier. Activation exercises the verifier before saving the setup. The browser generates a random hybrid X25519 + ML-KEM-768 backup identity and wraps it with the recovery password using age scrypt. Only the public recipient and the encrypted identity are sent to the node. Existing vaults retain their original recovery format.

## Deposit and return with a password backup

1. Select a confirmed, unlocked native P2WPKH or Taproot UTXO. Set the deposit and return fees. Authorize preparation with the panel password. Signing on CPU can take minutes.
2. Download the vault's JSON backup and keep it outside the node. Select that same file in the Hub and enter your recovery password. The browser verifies the funding transaction, source and return address against the selected vault. Only its proof of decryption is submitted. Once verified, approve the deposit.
3. After the deposit confirms, **Return to wallet** publishes the pre-signed return. The funding outpoint, return destination and fees are fixed. Each vault accepts exactly its prepared deposit. A low fee can delay confirmation.

## Recover independently

Download **the offline recovery tool** from **Recovery files** in the vault panel and keep a copy. Open the saved `pqsb-recovery.html` locally in a browser, select the vault JSON file and enter the recovery password. The tool works without a network connection and downloads `pqsb-return.hex`. Inspect that signed transaction in Bitcoin Core, compare its destination and amount with your receipt, then broadcast it on the original network. The returned coins are controlled by the original LND wallet, so retain that wallet's seed separately.

The JSON backup also works with standard age tooling. Its `identity` field contains a base64-encoded, passphrase-encrypted age identity. The `archive` field contains a base64-encoded age ciphertext for that identity. The decrypted archive includes the signed transaction in `return_hex`. Keep all decrypted material private. If the node and recovery password are both lost, the backup cannot be unlocked.

## Legacy vaults with a separate age identity

The following instructions apply to vaults prepared with the earlier externally configured signer and their original `.age` backups.

### Independent recovery identity

On a separate trusted computer, create an age X25519 identity with `age-keygen -o pqsb-identity.txt`. Keep the private identity offline, with a separate durable copy. Only its public `age1…` recipient goes on the node. Losing both the identity and the node's prepared return can make the coins unrecoverable.

### Install the optional signer

Use Linux with Python 3.12, age, a C/C++ toolchain and Rust/Cargo supporting lockfile version 4. Build as an unprivileged user. From a reviewed LightningOS checkout, set `LOS_SRC` to its absolute path. Build the exact upstream revision in an empty working directory:

```sh
git clone https://github.com/EspressoSystems/PQSB.git engine
git -C engine checkout --detach 4fac166eaac22ac97fdf49d3242f35451c57f1d9
(cd engine/pqai-btc-everything/implementation-app && bash solver/build.sh)
(cd engine/pqai-btc-everything/implementation-app/verifier && cargo build --release --locked)
(cd engine/pqai-btc-everything/implementation-app && python3 -c 'from qsb2.check import require_verifier; require_verifier()')
```

On a new installation, install the built engine and adapter in a root-owned path. Ensure the Manager can read the config and write private state under `/var/lib/lightningos`. Keep the engine and adapter outside Manager-writable directories. The following installs only the runtime packages and binaries:

```sh
app=pqai-btc-everything/implementation-app
target=/opt/lightningos-pqsb
sudo install -d "$target/engine/$app/solver" "$target/engine/$app/verifier/target/release"
sudo cp -r "engine/$app/qsb2" "$target/engine/$app/"
sudo install -m 755 "engine/$app/verifier/target/release/qsb_verify" "$target/engine/$app/verifier/target/release/"
for solver in search_cpu search_armsha_cpu search_shani_cpu; do
  if test -x "engine/$app/solver/$solver"; then sudo install -m 755 "engine/$app/solver/$solver" "$target/engine/$app/solver/"; fi
done
sudo install -m 644 engine/LICENSE "$target/engine/LICENSE"
sudo install -m 755 "$LOS_SRC/lightningos-light/tools/pqsb/vault.py" "$target/vault.py"
```

Create root-owned `/etc/lightningos/pqsb-mainnet.json` with mode 0644 and the operator's actual public recipient:

```json
{"network":"main","recipient":"REPLACE_WITH_YOUR_AGE_PUBLIC_RECIPIENT"}
```

Use the Manager/UI containing the custody changes, with login protection enabled. Refresh the On-chain Hub. The backend verifies that LND is synchronized on the configured chain. The signer runs on CPU and may take minutes or longer. An interrupted preparation can be retried.

### Deposit and return

1. Select one confirmed, unlocked default-account native P2WPKH or P2TR UTXO. Open **PQSB custody**, set the two fee rates and authorize preparation. The node generates a single-use lock and signs a return to a fresh native LND address before there is a deposit. The funding template spends exactly one input to exactly one output. Using a native witness input keeps the funding txid stable when LND signs it.
2. Download the encrypted recovery file to independent storage. On the recovery computer, open it and verify the expected **network, source, internal return address, net amount and fees**. The included inspector validates the witness using the pinned engine and consensus verifier. It prints the backup proof without printing the private lock. Save the file and identity for recovery and enter the proof in the Hub.
3. Approve the deposit through the wallet's single-use financial intent. A preview or signed recovery alone moves no funds. If the source changes or becomes locked while preparing, funding fails. Use only the prepared deposit. Sending separately to this address, replacing the funding transaction, or funding it twice breaks the pre-signed recovery commitment.
4. After confirmation, **Return to wallet** publishes the previously signed transaction following fresh reauthentication. Replays use identical bytes. Both fees are fixed before the deposit. A low fee can delay relay or confirmation. The LND seed is needed to spend from the return address and should be backed up separately.

### Recover without LightningOS or LND

Using the adapter installed on another machine with the pinned engine and verifier:

```sh
python3 /opt/lightningos-pqsb/vault.py inspect --archive vault.age --identity pqsb-identity.txt
python3 /opt/lightningos-pqsb/vault.py recover --archive vault.age --identity pqsb-identity.txt --output return.hex
```

The resulting transaction is already signed. The recovery tool does not contact a node or broadcast. Independently compare the txid and output with your saved receipt. A mainnet Bitcoin Core node can check and relay it after the exact funding transaction confirms:

```sh
bitcoin-cli decoderawtransaction "$(cat return.hex)"
bitcoin-cli testmempoolaccept "[\"$(cat return.hex)\"]"
bitcoin-cli sendrawtransaction "$(cat return.hex)"
```

If the adapter or upstream software becomes unavailable, the archive is standard age-encrypted JSON. On a trusted recovery computer, extract the signed transaction directly with `age -d -i pqsb-identity.txt vault.age | jq -er '.return_hex' > return.hex`, then verify the transaction against your recorded funding outpoint, payout address and amount. Never publish the decrypted JSON. It contains the private lock. Never sign a second return from it. Restore the original LND wallet to spend the returned coins.
