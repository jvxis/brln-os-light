# Peerswap binaries

## Bundle for LightningOS 0.5.66-Beta

The supplied Linux amd64 binaries are pinned in `internal/appmanifest/peerswap.go`:

| Binary | Version | Source commit | SHA-256 |
| --- | --- | --- | --- |
| peerswapd | v7.0.4 | d7645f24acf515358de10482039b71bb14fe5bf5 | ffa58ac0671cdeccc999aa4660266eda805b016dbf907df7a4571abe55460b01 |
| pscli | v7.0.4 | d7645f24acf515358de10482039b71bb14fe5bf5 | ec27f557261d6b90f4ec8646b78d5a3c68d41352565f89fa1ee237750f12f9fb |
| psweb | v7.0.4 | bfd7a326d4364eb2b62db84f49beae040a47ac4f | e5d3f0ad294182175176e279884d1b87d254fb9aadb642e5778c0a4e9d57684e |

PeerSwap now comes from the [Impa10r community fork v7.0.4](https://github.com/Impa10r/peerswap/releases/tag/v7.0.4).
PSWeb matches [v7.0.4](https://github.com/Impa10r/peerswap-web/releases/tag/v7.0.4).
Embedded Go build metadata reports clean source trees, Linux/amd64, Go 1.23.4
for peerswapd/pscli and Go 1.27.5 for psweb. Commit metadata and hashes identify
the supplied artifacts; they are not a claim of reproducible-build verification.

The legacy directory name `version_5_0` is retained for packaging compatibility;
it is not the application version. No arm64 binaries are included in this bundle.

## Updating an installed app

This fork re-enables L-BTC swaps. On Liquid mainnet verify **Elements 23.3.4
or newer** on the selected local or remote backend first: an older backend
prevents the new daemon from starting.

Before stopping PeerSwap, follow the [upgrade guide](https://github.com/Impa10r/peerswap/blob/v7.0.4/docs/upgrade.md).
Disable incoming requests, initiate no new swaps and back up PeerSwap data and wallet.
Keep the wallet and chain backend online until all open swaps complete or refund.
Proceed only if the old CLI check succeeds and returns an empty list:

```bash
sudo -u lightningos-peerswap env PEERSWAP_TOKENFILE=/var/lib/lightningos/apps-data/peerswap/runtime/auth.token /var/lib/lightningos/apps/peerswap/bin/pscli listactiveswaps
```

Upgrade LightningOS so the Manager, privileged broker and staged assets
belong to the same release. Then use **Stop**, wait for PeerSwap to stop, and
**Start** in the App Store. Repeat the CLI check after starting. Verify that
`allow_new_swaps` remains false until you are ready to accept requests.
The daemon creates a private `auth.token` in the managed runtime directory.
PSWeb receives only its path via `PEERSWAP_TOKENFILE`. Never share the token.

Stop does not depend on the new bundle checksums or Elements/LND credentials.
Start invokes the existing broker Ensure operation: it validates the staged
hashes, installs all three binaries and the version marker, preserves existing
runtime data and supported operator configuration, then starts both services.
The local/remote Elements choice is retained. No LND restart is required by this
bundle update. Do not uninstall the app to update it.

## Opening PSWeb

**Open** uses HTTPS on port 1984 by default after the app upgrade. An existing
HTTPS listener keeps its port. LOS does not open additional firewall ports.
PSWeb's HTTP page only provides instructions for trusting its certificate.
Verify the CA through a trusted channel before installing it. If PSWeb generates
a login password, save it privately on the first HTTPS visit; this also applies
to installations previously using client certificates instead of a password.

The release stages the bundle in
`/opt/lightningos/manager/assets/binaries/peerswap/version_5_0/amd64/`.

Updating only these files on an older LightningOS release is not sufficient:
its compiled checksum allowlist will reject the new bundle on Start.
