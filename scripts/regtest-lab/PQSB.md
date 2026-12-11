# PQSB-SegWit on the disposable regtest panel

Install this optional experiment on the existing los-regtest VM with Bitcoin Core, native LND and the Manager/UI built from this branch. It uses the upstream real level-64 SegWit parameters to keep signing fast on a CPU. All amounts are fictitious. The backup is private plaintext on the VM. This profile is unsuitable for mainnet custody.

Run as root on the VM, from the source checkout:

```sh
test "$(hostname)" = los-regtest && test "$(cat /etc/los-regtest/LAB_ONLY)" = LOS_REGTEST_ONLY || exit 1
cd /opt/los-regtest
git clone https://github.com/EspressoSystems/PQSB.git pqsb-0562
git -C pqsb-0562 checkout --detach 4fac166eaac22ac97fdf49d3242f35451c57f1d9
(cd pqsb-0562/pqai-btc-everything/implementation-app && bash solver/build.sh)
```

From the LightningOS checkout, opt in Bob's panel:

```sh
install -m 644 scripts/regtest-lab/pqsb.py /opt/los-regtest/pqsb.py
install -d -m 700 -o los-regtest -g los-regtest /var/lib/los-regtest/pqsb-backups/bob
install -d /etc/systemd/system/los-regtest-ui-bob.service.d
printf '[Service]\nEnvironment=LOS_PQSB_REGTEST_NODE=bob\n' > /etc/systemd/system/los-regtest-ui-bob.service.d/pqsb.conf
systemctl daemon-reload
systemctl restart los-regtest-ui-bob
```

Select one confirmed, unlocked UTXO of at least 5,000 sats in On-chain Hub. Review the sweep at 2 sat/vB and approve its financial intent. Refresh the vault list after mining. Return spends always use the internal LND address generated during preparation and deduct 2,200 sats. The signer restores the key from the backup into a fresh directory for each first return. Bitcoin Core verifies the resulting witness before broadcast. Retrying broadcasts the previously saved bytes.

To preserve recovery state, stop the lab panel before copying the **complete** private per-node backup directory. It contains the key, return address, source outpoint and any signed transaction. Restore the current directory to the same location with the same private permissions and original regtest chain/wallet. A stale snapshot predating a signature must never be used to sign again. Never publish this directory or fund a vault address twice. The experiment uses the source UTXO as a stable identifier so concurrent preparations for the same coin return the same vault.

Run the native regression from this checkout with `sudo env PYTHONPATH=/opt/los-regtest python3 scripts/regtest-lab/verify-pqsb.py`. It funds a new Bob UTXO from the local miner and checks leases, approval, confirmation, recovery and replay.
