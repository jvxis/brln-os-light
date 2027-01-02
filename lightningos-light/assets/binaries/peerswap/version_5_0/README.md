# Peerswap binaries

## Bundle shipped with LightningOS 0.5.65-Beta

The supplied Linux amd64 binaries are pinned in `internal/appmanifest/peerswap.go`:

| Binary | Version | Source commit | SHA-256 |
| --- | --- | --- | --- |
| peerswapd | v7.0.3 | cf8779b49aa9b0f12798173414aefcaebde0aa54 | ccfc0fd0fbe6bb19a1e21767142e1377cc04ddedc410c32d4e4c4f683aace551 |
| pscli | v7.0.3 | cf8779b49aa9b0f12798173414aefcaebde0aa54 | a018b990b0ffa48b26385b76dc349317de768e37f7476f74ba4cd706c595587f |
| psweb | v7.0.3 | cd8828da6729bc764648fe5be7130adfb7a90ade | c8ffe4a785959fc82345c73cc8cb339bc0690f044ea8a223d4e7a8f06ca7a82b |

PeerSwap is built two commits after [v7.0.3](https://github.com/ElementsProject/peerswap/releases/tag/v7.0.3);
the [only change is README.md](https://github.com/ElementsProject/peerswap/compare/v7.0.3...cf8779b49aa9b0f12798173414aefcaebde0aa54).
PSWeb matches [v7.0.3](https://github.com/Impa10r/peerswap-web/releases/tag/v7.0.3).
Embedded Go build metadata reports clean source trees, Linux/amd64, Go 1.23.4
for peerswapd/pscli and Go 1.27.5 for psweb. Commit metadata and hashes identify
the supplied artifacts; they are not a claim of reproducible-build verification.

The legacy directory name `version_5_0` is retained for packaging compatibility;
it is not the application version. No arm64 binaries are included in this bundle.

## Updating an installed app

Before stopping PeerSwap, follow the [upstream upgrade guide](https://github.com/ElementsProject/peerswap/blob/v7.0.3/docs/upgrade.md).
Disable incoming requests, initiate no new swaps and back up PeerSwap data and wallet.
Keep the wallet and chain backend online until all open swaps complete or refund.
Proceed only if the old CLI check succeeds and returns an empty list:

```bash
sudo -u lightningos-peerswap env PEERSWAP_TOKENFILE=/var/lib/lightningos/apps-data/peerswap/runtime/auth.token /var/lib/lightningos/apps/peerswap/bin/pscli listactiveswaps
```

Upgrade LightningOS so the Manager, privileged broker and staged assets
belong to the same release. Then use **Stop**, wait for PeerSwap to stop, and
**Start** in the App Store. Repeat the CLI check after starting. Verify that
`allow_new_swaps` remains false. New L-BTC swaps are disabled upstream.
The daemon creates a private `auth.token` in the managed runtime directory.
PSWeb receives only its path via `PEERSWAP_TOKENFILE`. Never share the token.

Stop does not depend on the new bundle checksums or Elements/LND credentials.
Start invokes the existing broker Ensure operation: it validates the staged
hashes, installs all three binaries and the version marker, preserves existing
runtime data and supported operator configuration, then starts both services.
The local/remote Elements choice is retained. No LND restart is required by this
bundle update. Do not uninstall the app to update it.

On the target host, copy these into:
/opt/lightningos/manager/assets/binaries/peerswap/version_5_0/<arch>/

Updating only these files on an older LightningOS release is not sufficient:
its compiled checksum allowlist will reject the new bundle on Start.
