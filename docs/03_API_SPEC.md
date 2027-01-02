# API Spec (v0.2)

Base URL: https://127.0.0.1:8443

## Browser security policy

The Manager enforces CSP with same-origin scripts, API/SSE/WebSocket connections,
fonts and core frames, no inline scripts or eval, no plugins/objects or document base
URL changes, and same-origin framing/forms. Inline styles remain necessary for
React/graph layouts. QR workers may use same-origin or blob URLs, and camera
media may use blob URLs. Images allow same-origin, data/blob and HTTP(S) because
custom shortcut icons and provider QR images may be external; these permissions
do not allow external scripts. Fonts may also use embedded data URLs. GoTTY and
same-origin terminal frames use the same policy, with `wasm-unsafe-eval` only
under `/terminal/` for GoTTY 1.8's WebAssembly renderer. This exception does not
permit JavaScript eval or inline scripts.
The existing Hardwallet frame on the same node's HTTPS port 4449 remains allowed;
this is a narrow frame-origin allowance, not a policy or security review of App
Store applications.

HSTS defaults to off to preserve private-CA installation and rotation. An
operator who has established certificate trust for a DNS origin may opt in via
`server.hsts_max_age_seconds` in the Manager config (0 through 31536000; start
with 300). HSTS is sent only on direct TLS for qualified DNS names, without
`includeSubDomains` or `preload`; client forwarding headers cannot enable it.
IP literals and localhost never receive HSTS, retaining the certificate
bootstrap/recovery path through a certificate-covered node IP. An HTTPS reverse
proxy may manage its own host-only HSTS after its certificate trust is ready.

Before changing a CA/certificate, provision client trust or retain a trusted
certificate during the transition. Disabling the server option does not clear
an HSTS policy already cached in a browser: use the covered IP recovery URL to
install trust, or wait for the previous max-age to expire. HSTS does not justify
exposing the Manager publicly. This policy follows
[CSP Level 3](https://www.w3.org/TR/CSP3/) and
[RFC 6797](https://www.rfc-editor.org/rfc/rfc6797).

## Terminal connection lifecycle

An established terminal WebSocket is bound to the live login session and the
terminal runtime configuration. Logout, session expiration, password change or
recovery (which revoke prior sessions), credential rotation, disabling the
terminal, and changing its write mode close existing connections within one
second. An unreadable or invalid runtime file also closes the connection.
Reconnection runs the normal session and same-origin checks again, using the
current terminal configuration. GoTTY continues to enforce its configured
view-only/write mode; the proxy does not grant shell privileges. Background
monitoring never extends the login session. The Manager session cookie is
removed before requests reach GoTTY. GoTTY retains its native authenticated
frontend handshake with a separate terminal-only credential; terminal responses
are marked `no-store`. This credential is not a Linux login password or a wallet
credential.

## HTTP request budgets

Request bodies are fully bounded before handlers run: 16 KiB for `/api/auth/*`,
16 MiB for `/api/lnops/channel/scb/restore`, 16 MiB plus 64 KiB for the
`/api/financial/intents` envelope, and 1 MiB otherwise. This includes
chunked bodies and trailing data after a JSON value. Oversized bodies return
`413` (`request_too_large`, or `auth_request_too_large` for authentication).
Uploads have a 30-second read budget; expiration returns `408`
(`request_read_timeout`). A shared 32 MiB reservation budget bounds simultaneous
uploads; capacity exhaustion returns `503` (`request_capacity_exceeded`) with
`Retry-After: 1`. Reservations last until the handler returns. Retrying a
financial mutation still requires checking its result before resubmission.

Headers retain their 10-second read budget, and idle keep-alive connections have
a 90-second timeout. There is no global response write timeout: reports, SSE and
upgraded terminal connections retain their existing response lifetimes.

## Channel auto-heal: connected-peer recovery (0.5.41)

`GET/POST /api/lnops/channel/auto-heal` preserve existing fields and POST
parameters (`enabled`, `interval_sec`). Responses add `recovery_wait_sec` and
`recovery_peers`: entries contain `pubkey`, `state`, `detail`, `attempts` (UTC
timestamps), `channel_points` and `verify_until`. States are `observing`,
`verifying`, `recovered`, `failed`, `exhausted`, `cancelled`. Unused timestamps
may be the Go zero timestamp. `status` becomes `warn` for failed/exhausted peers.

When auto-heal is enabled, connected peers with only inactive channels are
observed for 900 seconds by default. The manager environment/secrets setting
`LND_CHAN_HEAL_RECOVERY_WAIT_SEC` may select 60–86400 seconds (read on manager
startup; absent/invalid values use 900). This is a persistence threshold, not
the configurable check interval. Observation resets after process restart,
disable/re-enable, RPC errors, channel-set changes or a gap over two intervals.

All channels and pending channels are re-read before disconnecting. Any active
channel, pending HTLC, unsettled balance, missing channel point, non-default
channel-status flag, pending opening/closing or unknown pending peer blocks the
action. Uncertain RPC results fail closed. LND still arbitrates concurrent state
changes; these separate RPC reads cannot form an atomic LND snapshot.

At most one peer is disconnected per cycle, twice per rolling 24h, separated by
at least one hour. Attempt reservations are written before the disconnect RPC
to `/var/lib/lightningos/channel-peer-recovery.json` (manager-owned, mode 0600).
Invalid/unreadable state or a failed reservation write blocks new recovery;
do not delete the file to reset the safety budget. Observation timestamps are
not restored; attempt budgets and pending verification survive restart.

The new recovery path never calls ConnectPeer: LND performs reconnection. Its
peer is excluded from legacy reconnect during verification. Verification runs
on subsequent auto-heal cycles for up to two check intervals (minimum 120s),
ending successfully only when all observed channels are active and the peer is
connected. Changed channel sets or an active sibling cancel further recovery.
Failures do not escalate to restarts, channel closes or force-closes. Disabling
auto-heal pauses verification and prevents further recovery disconnects.

Transitions appear in manager logs and the existing auto-heal card. Recovery,
failure and exhausted-budget events use the existing notification mechanism when
available (`type=channel`, `action=recovery`, explanatory `memo`). No new route,
broker permission, LND configuration or separate automation menu is introduced.

## Application upgrade start failures

`POST /api/app/upgrade/start` retains the `{ "target_version": "..." }` request
and existing success response. A missing/unreachable privileged broker now returns
HTTP `503` in the normal error envelope, explaining that no upgrade started and
pointing to [manual upgrade recovery](UPGRADE_RECOVERY.md). Other broker start
failures return `500` and direct the operator to the Manager service journal;
there may be no log from the upgrade process if that process never started.
Underlying transport errors and credential contents are not returned to the UI.

## Auth
- Session auth with secure HTTP-only cookie when `features.enable_login=true`.
- Public auth endpoints:
  - `GET /api/auth/state`
  - `POST /api/auth/setup`
  - `POST /api/auth/login`
  - `POST /api/auth/recovery`
- Authenticated auth endpoints:
  - `POST /api/auth/logout`
  - `POST /api/auth/reauth`
- With login protection enabled, every manual on-chain send (`POST /api/wallet/send`) requires fresh reauthentication, including consolidations and destinations listed in imported/watch-only accounts. Address classification never exempts a send from approval.
- Covered core financial operations use the intent protocol below. Existing challenge codes remain, with `requires_financial_intent=true`; a reusable `wallet_send_external` or `lightning_funds` grant and inline `confirm_password` cannot authorize these operations. Session/CSRF protection and password quotas remain enforced.
- `POST /api/wallet/send/preview` stays read-only and does not require reauthentication. Its `requires_password_confirmation` is true whenever login protection is enabled, including for `wallet_internal`; this classification only means a known address and is not proof of private-key control. The flag is false when login protection is disabled.
- Preview funding uses LND's `default` account, matching the account used by manual sends. Monitored/imported and custom-account balances remain visible in the full wallet UTXO listing but are not counted as default funding. Explicit inputs outside that account return an unavailable-selection preview; an unselected preview lets LND choose inputs. Default-account remote signers are not filtered by key ownership. Temporary preview leases are released with an independent bounded context even when the HTTP request is canceled.
- Inline password confirmations and `POST /api/auth/reauth` share global, client-IP and session quotas. Exhaustion returns HTTP 429 with `code=auth_rate_limited` and `Retry-After`. Client identity uses the direct connection; untrusted forwarded headers do not create additional quotas.
- Sensitive scopes accepted by `POST /api/auth/reauth` include:
  - `wallet_send_external`
  - `macaroon_export`
  - `node_retirement_control`
  - `succession_live_control`
  - `financial_intent:<32 lowercase hexadecimal characters>` for a live draft owned by this session.

## Financial approval and retry protocol (0.5.50)

With login enabled, prepare an immutable operation before asking for its password:

1. `POST /api/financial/intents` with `{ "method":"POST", "path":"/api/wallet/send", "payload":{ "address":"bc1...", "amount_sat":1000, "sat_per_vbyte":5 } }`.
2. Review the returned `summary` and normalized `payload`. A required approval returns HTTP 201 with `intent_id`, `scope`, `method`, `path`, `expires_at` and `required:true`. Confirm the returned `scope` using `POST /api/auth/reauth`.
3. Submit **that normalized payload**, method and path with `X-LOS-Financial-Intent: <intent_id>` and the usual session cookie/CSRF header. Do not rebuild the body from a mutable form. Passwords are not part of the prepared/persisted payload.

Drafts expire after three minutes. The approval is consumed once, only for its
session and exact method, escaped URL, invoice/destination, amount, funding
selection, fee settings and resource snapshot. Changed bodies/terms return 409;
an absent approval returns 428. A broad grant cannot authorize a different
operation. Logout, password change/recovery and session expiration revoke unused
approval. An already submitted native operation may still finish after logout.

`GET /api/financial/intents/{id}` returns `state`, `running`, `can_confirm`,
operation/method, expiration and a safe summary. States are `draft`, `executing`,
`uncertain`, `completed`, `rejected` and `cancelled`. An owned live draft also
returns its normalized `payload` and `scope`; native proof is never returned.
Terminal states return the original HTTP `status` and `result`. A new
authenticated administrative session can inspect prior results, but cannot
inherit an old session's execution approval.

After a lost response, consult that same ID. An identical completed request
replays its cached result with `X-LOS-Financial-Replay: true`; an executing or
uncertain request returns 409 `financial_intent_pending` without calling the
financial handler again. `POST /api/financial/intents/{id}/reconcile` observes
native/recorded state and returns a proven original result, or 409 while the
outcome is still uncertain. It never creates another payment, funds/signs a new
transaction, or rebroadcasts. Missing native history alone does not prove that a
dispatched operation failed. Unresolved spending reservations remain held.

Balanced-open prefunding can be located even when the proposal or signing step
did not finish. Reconciliation only locates the original output and updates its
existing workflow record; it does not call funding, signing or protocol-send
RPCs again. This known partial result includes
`financial_intent_needs_review:true` and `financial_intent_message` alongside
the current session. It is a recorded financial result, **not** a claim that the
channel/protocol completed. The UI reports that continuation needs review. An
explicit subsequent continuation requires a new intent/password confirmation
against the now-funded workflow snapshot, and the native prefund ledger reuses
that original output. Identical retries of the old intent only replay its
partial result. If the existing output cannot be proven, the result stays
uncertain and no continuation is submitted automatically.

`POST /api/financial/intents/{id}/cancel` cancels only a draft, including one
owned by a previous session. It cannot discard an executing/uncertain operation.
The browser retains only opaque references and hashed request keys in session
storage, requires that reference to be saved before confirmation/execution, and
offers result review after reload. It does not store passwords, invoices or
backup bodies there. Result review and reconciliation never repeat execution.

Covered core mutations:

| Family | Operations |
| --- | --- |
| Wallet | On-chain send; standard, validated-route and MPP Lightning payments; Chat keysend |
| Channels | Single/batch open, close, pending-open fee bump, SCB restore |
| On-chain management | UTXO fee bump; lock/unlock when their optional reauthentication setting is enabled |
| Workflows | Balanced open propose/accept/execute; Close Manager force-close/bump; live retirement creation/coop confirmation/force decision; live succession policy updates |
| Spending policy | Relaxation/disabling of the spending guard, using its independent policy scope |

Previews, decoding, simulations, policy tightening and disabling live automation
retain their existing behavior. Preparation returns `required:false` when no
approval is required. Recovery endpoints for previously prepared balanced-open
transactions retain their existing safeguards and do not create a fresh funding
approval. App Store operations and nonfinancial administrative grants retain
their own contracts; they are outside this protocol.

On-chain approval fixes the positive fee rate and eligible default-account input
set before execution; a maximum send cannot include later deposits. Execution
continues through native LND SendCoins and preserves anchor reserves and native
validation. Recovery checks the actual transaction inputs, destination, amount,
change, fees and native/mempool/chain evidence. A tracking label is restored to
the operator's original label only after the result is durably committed.

Lightning Addresses resolve to one validated invoice before confirmation.
Payment hash, exact millisatoshis, routing fee ceiling and outgoing channel IDs
are bound. `amount_msat` and `max_fee_msat` in summaries are decimal strings to
preserve integer precision in browsers. A zero requested routing fee keeps the
existing deterministic native default; preparation reports that exact ceiling.
Amountless invoice execution is not supported. Keysend records the native hash
before submission; retries cannot generate another keysend payment.

Channel funding retains native LND funding/coin-selection contracts at the fixed
approved fee rate. Cooperative close reports its bounded negotiation ceiling;
force close uses the existing commitment transaction. Fee bumps freeze explicit
outpoints, rates and native budgets. Workflow terms are checked again within
their services before effects. All intent responses are `no-store`.

Execution metadata is kept in private durable storage under
`/var/lib/lightningos/financial-intents`. A process lock prevents two Managers
from owning it. Disk/commit failures block new execution; process interruption
leaves an uncertain record instead of an executable draft. Unknown records are
not discarded by age. Capacity exhaustion fails closed. Preparation and native
reconciliation have per-session quotas with HTTP 429/`Retry-After`. Audit entries
use intent IDs/digests and safe outcomes, without copying private request/proof
or raw session cookies.

## Local TLS trust

The following read-only endpoints are public so a new device can establish
trust before the administrator logs in:

- `GET /api/tls/info`: preferred `.local` URL, private-IP fallback URLs,
  public CA name/fingerprint and download endpoints.
- `GET /api/tls/ca`: downloads only the node's public local CA certificate.
- `GET /api/tls/windows`: downloads a self-contained Windows launcher that
  runs its fingerprint-verifying PowerShell payload with execution-policy
  bypass for that file and installs into the current user's trust store.

The local CA private key is never returned or read by these handlers.

## Wallet activity timestamps

`GET /api/wallet/activity` returns activity items with an event `timestamp`.
Optional `created_at` and `settled_at` timestamps are included only when known;
unknown values are omitted instead of serialized as year-one dates. Consumers
must not infer creation or settlement times from the event timestamp.

`GET /api/wallet/payments/{paymentHash}` additionally returns these optional
RFC3339 timestamps when LND retains the corresponding data:
- `invoice_created_at`: BOLT11 timestamp decoded from the payment request;
  absent for Keysend, missing invoices, or decode failures.
- `started_at`: LND payment creation time, preferring nanosecond precision.
- `settled_at`: latest resolution time among successful HTLC attempts, only
  for successful payments with known resolution times for every successful shard.

The legacy payment-detail `created_at` field retains its existing meaning
(payment creation); the UI uses the explicit fields above to distinguish
invoice creation from payment initiation. Missing dates are not estimated.

## Optional native LND cooperative-close destination

`GET /api/lnd/config/upfront-shutdown` returns `current: {mode, address}`,
`origin` (`native`, `existing`, `unknown`), `editable`, `reason`, and an opaque
`config_revision`. No unrelated LND options or credentials are returned.

`POST /api/lnd/config/upfront-shutdown` accepts `mode` (`off`, `wallet`,
`external`), `address` (empty except for external), `config_revision`, and
`confirm_external` (required true for external). Uses the normal authenticated
session/CSRF protection and fresh `lnd_config` reauthentication. The optional
`confirm_password` follows the existing config API contract.

Only a root-owned, non-writable native installation marker and reachable LND
0.21+ permit changes. Unknown/install_existing origins receive 403; unsupported
LND or stale configuration revisions receive 409. Invalid addresses, ambiguous
existing options or missing external acknowledgement receive 400. Mainnet
addresses only. Successful changes use the existing transactional config
write/restart/readiness/rollback path and response shape. Maintenance blocks
mutation. This changes defaults for future channels, never existing commitments.
See [scope and validation](LND_UPFRONT_SHUTDOWN.md).

## Error format

- Non-2xx responses return JSON: `{"error":"message","code":"optional_code"}`

## UI preferences

GET /api/ui/preferences/menu
- Returns the node-wide menu preferences used by every authenticated browser.
- `exists=false` indicates that no preference has been saved yet.

PUT /api/ui/preferences/menu
Body:
{
  "version": 1,
  "favorites": ["dashboard", "wallet", "fee-center"],
  "hidden": ["terminal", "logs"]
}
- Route keys are stored instead of translated labels.
- Hidden items are removed from favorites during normalization.
- Preferences are persisted in PostgreSQL. Browser storage remains a fallback when the service is unavailable.

GET /api/ui/preferences/apps
- Returns the node-wide App Store card preferences.

PUT /api/ui/preferences/apps
Body:
{
  "version": 1,
  "hidden": ["fedimint-guardian", "cpuminer"]
}
- Hidden app IDs are persisted in PostgreSQL for the node.
- The UI permits hiding only stopped or uninstalled apps. Running apps and active operations remain visible even if an older preference still contains their IDs.

## Health and system

GET /api/health
- Returns overall status and issues.
- A WARN for `notifications`, `rebalance` or `autofee` means its background workers have not started. This reports startup readiness, not the result of each later cycle. Rebalance requests receive HTTP 503 during startup recovery to avoid admitting jobs before orphan cleanup.

GET /api/system
- System stats (uptime, CPU, RAM, disks, temperature).

GET /api/disk
- SMART and disk health details.

GET /api/postgres
- Postgres service status and DB stats.

## Bitcoin

GET /api/bitcoin
- Remote Bitcoin RPC and ZMQ status.

GET /api/bitcoin/active
- Returns active source (remote or local) with status.

GET /api/bitcoin/source
- Returns {"source":"remote"|"local"}.

POST /api/bitcoin/source
Body:
{
  "source": "remote"|"local"
}
- Updates lnd.conf for the selected source and restarts LND.

GET /api/bitcoin-local/status
- Status and chain info for local Bitcoin Core (if installed).

GET /api/bitcoin-local/config
- Current prune mode and settings.

POST /api/bitcoin-local/config
Body:
{
  "mode": "full"|"pruned",
  "prune_size_gb": 10,
  "apply_now": true
}

## Elements

GET /api/elements/status
- Status and chain info for the Elements (Liquid) node (if installed).
  - Includes mainchain source and RPC host/port.

GET /api/elements/mainchain
- Returns Elements mainchain source, RPC host/port, and local readiness.
  - local_ready: true when a local Bitcoin RPC (App Store or external) is reachable and fully synced.

POST /api/elements/mainchain
Body:
{
  "source": "remote"|"local"
}
- Updates elements.conf and restarts the Elements service.

GET /api/mempool/fees
- Recommended fee rates from mempool.space.

## LND status and config

GET /api/lnd/status
- LND state, sync, channels, balances.
- For Bolt-backed nodes, `channel_db_size_gb` is populated through the fixed read-only broker operation when the hardened Manager cannot traverse a legacy `install_existing.sh` LND directory.
- `channels` includes `active`, `inactive`, and `pending`; `peers.connected` is derived from LND's lightweight runtime status.
- During initial chain or graph synchronization, expensive balance and channel-detail RPCs are deferred and the last cached runtime status may be returned.
- If `GetInfo` is temporarily unavailable, `block_height` and `graph_sync` can be populated from a bounded, read-only tail of the current LND systemd journal invocation.
- While the graph is syncing, `graph_sync` may include a lightweight journal-derived estimate with `progress_percent`, `known_channels`, `total_channels`, `remaining_channels`, `channels_per_hour`, `eta_seconds`, and `approximate`.
- The graph estimate is cached and does not call `DescribeGraph` or walk the LND database.
- Rate and ETA appear after at least two minutes of progress samples and use a rolling 15-minute window.

GET /api/lnd/config
- `raw_user_conf` is redacted. Stored credential values never appear in this response. `sensitive_options` lists `{id,section,key,configured}`; `config_revision` is an opaque editor revision that expires when the Manager restarts. Responses use `Cache-Control: no-store`.
- Supported settings, current values, detected network mode, and raw lnd.conf.
- `current.network_mode` is `private`, `hybrid`, or `custom`.
- `private` routes clearnet and onion peers through Tor with stream isolation.
- `hybrid` routes onion peers through Tor and connects to clearnet peers directly.

POST /api/lnd/config
Body:
{
  "alias": "MyNode",
  "color": "#ff9900",
  "min_channel_size_sat": 20000,
  "max_channel_size_sat": 5000000,
  "network_mode": "private"|"hybrid",
  "graph_sync_peers": 1,
  "disconnect_unresponsive_peers": true,
  "apply_now": true
}
- All configuration fields except `apply_now` are optional, so basic and network settings can be updated independently.
- Rejects incompatible Tor settings, including stream isolation combined with direct clearnet proxy bypass.

POST /api/lnd/config/raw
Body:
{
  "raw_user_conf": "redacted lnd.conf text from GET, with non-secret edits",
  "config_revision": "opaque revision from GET",
  "secret_updates": {
    "bitcoind/bitcoind.rpcpass": {"action": "keep"}
  },
  "apply_now": true,
  "confirm_password": "current admin password, or use prior lnd_config reauth"
}
- Both structured and raw writes require fresh `lnd_config` reauthentication when login is enabled; `lnd_maintenance` does not authorize configuration writes. Missing approval returns 428. The UI uses `/api/auth/reauth` before submitting its captured change.
- Raw writes require the current revision (409 `lnd_config_revision_conflict` on stale/missing revision). Reload before retrying after another writer or a Manager restart.
- Omitted secret updates or `{action:"keep"}` preserve server values, even if their placeholder rows are omitted. `{action:"replace",value:"new credential"}` replaces one value; `{action:"clear"}` explicitly removes it. Keep/clear cannot include `value`. Only advertised sensitive IDs are accepted; the common Bitcoind/Btcd RPC slots remain available when unset. Plaintext credentials in the editor and unknown placeholders are rejected. Never persist `__LOS_KEEP_SECRET__` as a credential.
- Existing storage/credential/startup paths are preserved; new paths, public RPC listeners, disabling RPC authentication or REST TLS, and unsafe Tor combinations are rejected before writing. Existing secure nonlocal REST listeners are preserved. Unknown operator settings remain supported and are validated by LND at startup.
- Applying waits for a fresh uncached State/GetState and authenticated GetInfo after a blocking restart. Manual unlock/setup may return `wallet_unlock_required`/`wallet_setup_required`; this is explicitly pending verification. Startup failure restores the prior file, restarts and verifies recovery with an independent bounded context even if the client disconnects. Errors report `config_restored` and `rollback_verified` separately; pending/unverified recovery is never reported as verified. Writes preserve the existing inode/ownership/mode; this is not a crash-atomic file replacement.

GET /api/lnd/maintenance
- Returns the persisted maintenance state, effective LND protection flags, rebalance/Magma automation state, LND reachability, and the current pending HTLC count.
- `phase` is `off`, `activating`, `active`, `draining`, `verifying`, `deactivating`, or `degraded`.

POST /api/lnd/maintenance
Body:
{
  "enabled": true,
  "confirm_password": "current admin password"
}
- Requires fresh reauthentication and restarts only LND.
- Activation persists the previous values, applies `rejecthtlc=true` and `maxpendingchannels=0`, disables and stops rebalances, pauses Magma automatic channel opens, and blocks LightningOS channel-opening APIs.
- Deactivation restores the exact previous option presence/value, rebalance master switch, and Magma mode.
- Direct external clients using LND credentials are outside LightningOS API gates; `maxpendingchannels=0` still rejects remote-initiated opens.

## Tor status and upgrade

GET /api/tor/lnd-rest
- Read-only, authenticated status through the privileged broker: `status`
  (`absent`, `pending`, `configured`), `rest_reachable` (TCP reachability of a
  verified local native-LND listener on port 8080), optional `hostname`, `url`, and `managed`.
- `configured` means a matching torrc block and a public hostname file exist;
  it does not certify external Tor connectivity or the client's TLS trust.

POST /api/tor/lnd-rest/ensure
- Body: `{"confirm":true,"confirm_password":"..."}`. Requires normal session/
  CSRF protection and fresh `lnd_config` reauthentication when login is enabled.
- No caller-selected port, target, path or command. Prefers a loopback listener
  owned by the running native LND PID; also accepts a private address assigned
  to an active local Docker bridge. Remote/private LAN addresses are not accepted.
  Creates virtual port 8080 or reuses a matching manually configured service;
  an existing unmatched port-8080 service requires review instead of duplication.
- Requires native Tor and the local REST listener. Checks the candidate with
  Tor before atomically replacing `/etc/tor/torrc`, then reloads the running
  native Tor daemon. A failed reload restores the previous configuration.
- Does not restart LND/Tor, edit lnd.conf, regenerate TLS material, create a
  macaroon or open a clearnet firewall port. Include-based/quoted/ambiguous
  configurations and unsafe paths require manual review and are not rewritten.
- The onion exposes the REST API with **any valid macaroon's permissions**.
  External invoice services should receive only a dedicated invoice macaroon,
  never admin. This is not the node's P2P onion. Existing TLS certificates may
  not contain the onion name: clients must establish TLS trust securely; this
  operation does not disable certificate validation or change certificates.
- Returns the same status shape as GET; `pending` allows a later GET refresh.
  `400` invalid confirmation/input, `428` reauthentication required, `409`
  preparation failure, `503` enforcing broker unavailable. Removal is not
  provided in this first version.

GET /api/tor/upgrade/status
- Returns the installed Tor/runtime version, current APT candidate, package source, service/port health, update availability, transient upgrade state, and check timestamp.
- `force=1` refreshes APT metadata before returning status.
- `can_update` is also true for a recognized `Signed-By` conflict on the exact official Tor repository, even when APT cannot resolve a candidate. `error` explains the conflict and the confirmed upgrade/reconciliation action. Unrelated APT errors do not enable this recovery path.

POST /api/tor/upgrade/start
- Starts a transient `lightningos-tor-upgrade` systemd unit after the authenticated UI confirmation.
- The embedded helper configures the official Tor Project repository when missing, upgrades `tor`, `tor-geoipdb`, and the repository keyring, restarts Tor, and waits for bootstrap.
- After authenticating the pinned key and repository signature, it backs up and reconciles active Tor entries for the current OS suite in `.list` and `.sources` files. Unrelated repositories and disabled entries are preserved; mixed URI/suite stanzas are refused before writes. Reconciliation also handles a recognized conflict that left the APT candidate unavailable. It does not force a package downgrade or a service restart when no package update occurs.
- Returns `409` when an upgrade is already running or the official candidate is already installed.
- Broker preparation has a 30-second minimum budget, within a 45-second request budget. If the start reply times out, the manager performs a separate bounded service-state check, never a second start. A confirmed running unit returns the normal success response; an unconfirmed timeout returns `504` and asks the operator to check status/logs before retrying. Explicit broker rejections remain errors.

## Wizard

GET /api/wizard/status
- {"wallet_exists": true|false}

POST /api/wizard/bitcoin-remote
Body:
{
  "rpcuser": "...",
  "rpcpass": "..."
}
- Validates RPC and ZMQ, stores secrets, updates lnd.conf, restarts LND.

POST /api/wizard/lnd/create-wallet
Body:
{
  "seed_passphrase": "optional"
}
- Returns seed words.

POST /api/wizard/lnd/init-wallet
Body:
{
  "wallet_password": "...",
  "seed_words": ["..."]
}

POST /api/wizard/lnd/unlock
Body:
{
  "wallet_password": "..."
}

## Actions and logs

GET /api/system-check
- Returns grouped read-only diagnostics for the app, LND, Bitcoin, Postgres, Tor, host system, and security.
- The `security` group reports whether UFW is installed/active and whether manager port `8443` is restricted to the saved LAN CIDR. This endpoint never enables or changes firewall rules.
- The `kernel_tcp` item reports recent root-verified IPv4 TCP-options filtering for CVE-2026-98432. Missing, stale (over 90 seconds), unsafe or operator-disabled status is a warning, never proof of protection. A verified filter is a temporary mitigation and does not certify that the running kernel is patched.

GET /api/security/manager-exposure
- Returns the effective Manager exposure state, including the selected access mode, UFW availability/activity, verified LAN or Tailscale rules, broad rules, and explicit unprotected acknowledgement.

POST /api/security/manager-exposure
Body:
```json
{"mode":"lan","lan_cidr":"192.168.1.0/24"}
```
- Supported modes are `lan`, `vpn`, and `unprotected`.
- `lan` requires an active UFW, an IPv4 CIDR entirely within RFC1918 (`10/8`, `172.16/12`, `192.168/16`), and the current client must be inside that CIDR (loopback is allowed for local recovery). Public, CGNAT, IPv6, and private/public-spanning CIDRs are rejected with `manager_exposure_invalid_cidr` before invoking the broker.
- `vpn` requires an active UFW and `tailscale0`; a non-loopback request must already arrive from a Tailscale address.
- VPN-only policy permits `8443/tcp` on `tailscale0` and explicitly blocks that port on the default uplink (IPv4/IPv6), preserving restricted Docker bridge access used by apps. On installation/upgrade, no detected private LAN defaults to this policy; a saved non-private LAN is re-evaluated. If Tailscale is absent, the helper blocks the uplink but returns a warning rather than verified success. An inactive/missing UFW is never automatically enabled.
- `unprotected` requires `{"acknowledge_unprotected":true}` and records that LightningOS cannot verify protection for port 8443.
- This endpoint never installs or enables UFW, changes SSH rules, switches the Manager bind address, or restarts Bitcoin/LND.

POST /api/actions/restart
Body:
{
  "service": "lnd"|"lightningos-manager"|"postgresql"
}

GET /api/audit/events?limit=100&action=utxo.lock
- Returns recent structured audit events.
- Optional filters: `action`, `session_id`, `target`.
- `session_id` is a non-authenticating `audit:v1:<SHA-256>` correlation reference (or `anonymous`), never the login cookie. Existing records are converted on initialization; inserts and responses also normalize legacy identifiers.
- IP records the direct connection peer. Forwarding headers are not trusted; behind a proxy this is the proxy's IP.
- Responses use `Cache-Control: no-store`. Session-reference conversion preserves other event fields and retention behavior.
- `limit` defaults to 100 and is capped at 500.
- Authentication outcomes, rate-limit blocks, payments, on-chain sends, and manual channel fund operations are recorded without passwords, invoices, tokens, macaroons, or destination addresses.

GET /api/logs?service=lnd&lines=200
- Returns a list of log lines.
- `service=bitcoin` returns local Bitcoin logs from the LightningOS Docker app when installed, otherwise from a local bitcoind systemd unit.

GET /api/logs/query?service=lnd&limit=200&since=2026-10-08T17:00:00Z&until=2026-10-08T18:00:00Z&level=error&event=connection&q=peer
- Authenticated under the same login rules as `/api/logs`; responds with `Cache-Control: no-store`.
- Separate structured query contract; the original `/api/logs` tail, `lines` and relative `since` behavior used by restart/upgrade views is unchanged.
- `service`: the existing log service allowlist, including Bitcoin aliases and installed Fedimint apps.
- `limit`: integer 1–1000, default 200. The newest matching records are selected **after** filtering and returned chronologically.
- Optional `since` and `until` must be supplied together as RFC3339 timestamps with timezone. Bounds are inclusive and the maximum interval is seven days. Without them, search recent retained records up to the request time. Journal timestamps have microsecond precision.
- Optional `level`: `error`, `warning`, `info`, `debug` (includes trace), `unknown`. Recognized application severity overrides journal priority; journal priority is the fallback. Empty means all.
- Optional `event` (LND only): `connection`, `channel_open`, `cooperative_close`, `force_close`, `lifecycle`, `sync`, `other`. These are heuristic message categories, including attempts/failures, not confirmed channel state transitions. Unrecognized messages remain accessible via all/other or text search.
- Optional `q`: case-insensitive literal substring, up to 256 UTF-8 bytes. Filters combine with AND and operate on sanitized/redacted messages; regular expressions are not accepted.
- Journal and Autofee support period/text/level filters. Autofee preserves grouped summary+seed records, filters by the run's maximum timestamp and returns chronological results. Docker Bitcoin/Fedimint retain recent-only behavior, up to 500 lines and the existing broker size budget; period or search filters on these sources return 400 rather than silently searching an incomplete tail.
- Response: `{query, source, entries, capabilities, scanned, matched, partial, reason?, result_limited, queried_at}`. `query` echoes normalized parameters (`since` is the zero timestamp for recent mode); timestamps are UTC. Each entry has `{time?, message, level, event, context?}`. Source-provided Docker timestamps stay in the original message, so `time` may be absent.
- `capabilities` contains booleans `period`, `filters`, `events`, `context`. Events and context are enabled for LND. Context includes up to three neighboring retained records on either side plus the selected record, inside the chosen interval and from the same redacted query snapshot. Neighbors need not match the filters; boundary/scan limits can shorten context.
- Scans are bounded to 50,000 records, approximately 16 MiB and a 12-second I/O deadline. Messages above 8 KiB are truncated; results (including context) have a 4 MiB text/metadata budget. `scanned`/`matched` refer to the scanned snapshot, not all historical records.
- `partial` discloses incomplete source reads. `reason` is `scan_limit`, `byte_limit`, `record_limit`, `unreadable_record`, `timeout`, or `source_tail` (always set for Docker's recent-only snapshot). `result_limited` separately indicates that matching results exceeded the output count/size budget. Narrow the interval or filters to investigate further.
- Only retained records are searchable. The API does not claim retention coverage or distinguish no events from removed historical records. Source failures return 503; invalid or unsupported query parameters return 400.
- The Logs UI exports the **displayed matching records** to UTF-8 TXT, with service, source, normalized period, timezone, filters, query time, counts and partial-result notices. Expanded context is excluded and this scope is declared in the file. Export uses the existing redacted response without repeating the query; changing filters disables export until a new successful query.

## Wallet

GET /api/wallet/summary
- Returns live wallet balances, an `updated_at` RFC3339 timestamp, and recent activity.
- Lightning fields distinguish local settled balance, local/remote unsettled HTLCs, remote-side balance, pending-open balances, and closing balances. Remote-side values are an inbound-liquidity reference and are not funds owned by the local wallet.

GET /api/wallet/spending-guard
- Returns the Lightning Spending Guard policy and rolling 24-hour usage (`used_sat`, `reserved_sat`, and `remaining_sat`).
- The guard is disabled by default for compatibility with existing installations.

PUT /api/wallet/spending-guard
Body:
{
  "enabled": true,
  "max_payment_sat": 100000,
  "rolling_24h_limit_sat": 500000
}
- At least one positive limit is required while enabled. `0` means no cap for that dimension.
- Removing a positive limit with `0`, increasing it, or disabling an active guard requires an exact financial intent with independent spending-policy authorization. A payment intent or reusable policy grant does not authorize a different policy change. Missing approval returns HTTP 428 with `code=spending_guard_reauth_required` and `requires_financial_intent=true`.
- The protected debit is the payment amount plus its maximum routing fee. Reservations are atomic, so concurrent protected requests cannot spend the same allowance.
- Unresolved reservations continue consuming allowance regardless of age. The rolling window applies to settled debits, starting at settlement. Inconclusive LND lookups or transport errors do not release allowance; reconciliation uses definitive payment outcomes. Legacy reservations without a payment hash are retained for investigation, rather than automatically released on age.
- Covers Wallet Lightning payments, Chat Keysend, and Loop Out BRLN tranches. It intentionally excludes routing forwards, LOS rebalances, channel operations, on-chain sends, and apps connected directly to LND.
- A blocked payment returns HTTP 429 with code `spending_guard_limit_exceeded`.

GET /api/wallet/onchain-spending-guard
- Returns the independent on-chain policy (`enabled`, `max_send_sat`, `rolling_24h_limit_sat`, `updated_at`) and `used_sat`, `reserved_sat`, `remaining_sat`. Responses are authenticated and `Cache-Control: no-store`.
- Disabled by default. A zero cap is unlimited for that dimension. The Lightning guard, its database tables and accounting are unchanged.

PUT /api/wallet/onchain-spending-guard
Body: `{"enabled":true,"max_send_sat":100000,"rolling_24h_limit_sat":500000}`
- Limits are whole sats, between zero and 2100000000000000. At least one positive cap is required when enabled. Both caps apply independently.
- Relaxing/removing an active cap or disabling the guard requires a single-use exact financial intent under `onchain_spending_guard_policy`. Missing approval returns HTTP 428, `onchain_spending_guard_reauth_required`, `requires_financial_intent=true`. Tightening a policy does not require spending approval. Existing authentication and CSRF checks still apply.
- Protects **manual `POST /api/wallet/send` requests**, including the Wallet and On-chain Hub, selected inputs, send-all, imported and watch-only destinations. Protection is server-side, including when UI login is disabled; it is not a global LND restriction.
- A fixed send consumes its external destination amount only: not input debit, mining fee or change. Transfers verified against WalletKit's non-watch-only `default` account and derived-address metadata are exempt; unavailable/unknown/imported/watch-only ownership is not exempt. All manual sends, including exempt consolidations, retain their existing reauthentication requirements.
- Send-all initially reserves the **selected input total** because native SendCoins determines its final mining fee. Once the native transaction is verified, only the destination output is settled and unused reservation is released. Near a cap, a fixed amount avoids conservative sweep rejection; fee previews are not trusted as exact native fees.
- Reservations are durable and serialized with policy updates in `financial-intents/onchain-spending-guard.state` (private permissions and the existing process lock). Concurrent sends cannot reuse allowance. A restarted Manager retains policy/holds. Existing intent replay never dispatches again; settlement/reconciliation is idempotent by operation ID, not replacement txid. RBF/CPFP fee operations do not create another outgoing-value charge.
- A native dispatch error/lost reply remains reserved unless non-dispatch is proven. Pending holds do not expire merely because 24 hours passed. Reconciliation observes native transaction evidence and never resubmits; settled value expires from the rolling window 24 hours after settlement. This can conservatively extend usage after a delayed native result.
- Channel operations, maintenance sweeps, Loop/PeerSwap funding, OP_RETURN, retirement/succession and apps/CLI with direct LND access are outside this first scope. Their operational fees are not blocked by this guard; normal fee controls remain in force.
- Limit rejection: HTTP 429, `onchain_spending_guard_limit_exceeded`, with `reason` (`per_send` or `rolling_24h`), `requested_sat`, `remaining_sat`. Storage failure/unsafe state: HTTP 503, `onchain_spending_guard_unavailable`; no new manual send is submitted. Never interpret unavailable as disabled. Filesystem capacity/read/write/fsync errors fail closed.

POST /api/wallet/address
- Returns a new on-chain address.

POST /api/wallet/invoice
Body:
{
  "amount_sat": 1000,
  "memo": "optional"
}

### Redeem an LNURL-withdraw voucher

`POST /api/wallet/lnurl-withdraw/preview`

Body: `{"lnurl":"LNURL1..."}` (also accepts a `lightning:` prefix).
Decodes a Bech32 LNURL, queries its public HTTPS endpoint and accepts only a
LUD-03 `withdrawRequest`. Returns `token`, `service`, `callback_service`,
`description`, `min_sat`, `max_sat`, `expires_at`. Bounds round inward to whole
satoshis. Empty balances, other LNURL types, unsafe URLs and invalid responses
are rejected. Preview does not create an invoice or claim the voucher.

`POST /api/wallet/lnurl-withdraw`

Body: `{"token":"<preview token>","amount_sat":100}`. Creates a receiving
invoice (600-second expiry), then submits that invoice and the provider's `k1`
to the callback. Returns `status` (`accepted`, `rejected`, or `unknown`),
`payment_hash` and `amount_sat`. **Accepted means provider acknowledgement,
not settled funds.** Receipt appears through the existing LND-backed wallet
activity and balances. Inbound liquidity and a usable route are still required.

Both routes use existing session/CSRF protection when login is enabled. Tickets
are session-bound, valid for ten minutes and held in memory (maximum 64 active
tickets); a Manager restart invalidates them. Repeating redemption with the same
ticket serializes execution and reuses the same invoice and amount. Accepted
requests are cached and do not contact the provider again. If a callback fails or
times out, check activity before retrying that same ticket. A fresh preview is a
new request, so do not generate another while a payment is still uncertain.
Refreshing the page loses its pending ticket; check activity before restarting.

Only receiving-invoice RPCs are used, with no outgoing payment or on-chain send.
Public HTTPS, TLS verification, DNS/dial address restrictions, bounded responses
and timeouts apply to discovery, callbacks and redirects. No public inbound LOS
endpoint is needed. Voucher URLs and callback credentials are not returned in
errors or audit events; audit stores only callback hostname, amount, invoice hash
and request outcome. Fixed error messages use the `lnurl_withdraw_*` prefix.

POST /api/wallet/decode
Body:
{
  "payment_request": "lnbc..."
}

POST /api/wallet/pay
Body:
{
  "payment_request": "lnbc..."
}
- Final Lightning payment routes (`/pay`, `/pay/validated-route`, and `/pay/mpp`) require the financial approval protocol above when login protection is enabled. A missing confirmation returns HTTP 428; previews remain available without reauthentication.
- Lightning Address invoices are decoded by LND and checked for exact requested millisatoshis, mainnet, expiry and the LUD-06 metadata description hash. Preview/preparation reuse one validated invoice per session/address/amount/comment until invoice expiry or five minutes. Execution uses the exact prepared invoice rather than resolving the address again. Changed invoice, amount, maximum fee or channel selection invalidates its `financial_intent:<id>` approval. Previews continue to work without password confirmation.

POST /api/wallet/send
Body:
{
  "address": "bc1...",
  "amount_sat": 1000,
  "sat_per_vbyte": 5
}

GET /api/onchain/utxos?limit=500
- Returns wallet UTXOs enriched with local UTXO Manager metadata and lease state.
- Includes active leased outputs omitted by native spendable `ListUnspent`, with native wallet ownership, value/script/address, confirmations and spend-history reconciliation. Reads do not create/release leases or make locked outputs spendable. An incomplete native inventory returns an error rather than pruning metadata from partial results.
- `locked`, `lease_expiration` and `lease_managed_here` describe the current native lease. `lease_managed_here` is true only for the deterministic UTXO Manager lease ID; native/external lease IDs are never returned.
- `include_unconfirmed`, `min_conf` and `max_conf` filter the displayed rows after full inventory enrichment; they do not discard live metadata from filtered-out outputs.
- `limit` caps the response size only. The backend intentionally lists and enriches the full wallet UTXO set before slicing so metadata maintenance sees the complete live outpoint set.

GET /api/onchain/provenance/metrics
- Returns in-memory Wallet Flow source-chain counters since process start.
- Includes per-source-class calls, hits, errors, unavailable errors, fallthroughs, and recent p95 latency in milliseconds for `bitcoind`, `electrs`, and `public`.

## Lightning Ops

GET /api/lnops/channels
- Channel rows with pending HTLCs may include `forwarding_channel_alias` and `forwarding_channel_short_id` in each pending HTLC entry, alongside the existing numeric `forwarding_channel_id`.
- Pending opening rows include `funding_initiator` (`local`, `remote`, `both`, or `unknown`). When the public transaction lookup is attempted, they also include `funding_tx_status` (`mempool`, `confirmed`, `not_found`, or `unavailable`) and may include `funding_tx_fee_sat`, `funding_tx_vsize`, `funding_tx_effective_fee_rate_sat_vb`, and `funding_tx_rbf`.
- `funding_tx_effective_fee_rate_sat_vb` is calculated from the observed funding transaction fee and weight. It is distinct from `funding_fee_rate_sat_vb`, which is the LND funding/commitment fee reference used by the existing bump workflow.

GET /api/lnops/closed-channels
- Returns the existing `channels` history, including `peer_alias` when available from the local graph index. Missing peer names are looked up in one deduplicated batch with a two-second deadline; graph unavailability does not fail or remove the history.
- Missing aliases remain empty so clients can display `remote_pubkey`. Channel identifiers, close/sweep transactions, balances, ordering and close types are unchanged. This read-only enrichment does not query LND for each peer or alter financial close/reconciliation callers.

GET /api/lnops/channel-db-impact
- Returns a channel.db maintenance report for nodes using LND's Bolt channel database.
- For Postgres-backed LND nodes, returns HTTP 200 with `available=false` and `db_backend="postgres"`.
- Uses LND `ListChannels.num_updates` to rank open channels by update count, update share, estimated channel.db footprint, updates/day, and updates per 1M sats capacity.
- On hardened nodes, obtains only the fixed `channel.db` file size through the read-only privileged broker boundary; the Manager does not receive broader access to the LND data directory or database contents.
- `estimated_db_bytes` and `estimated_db_gb` are proportional estimates based on each channel's share of total updates and the physical `channel.db` size. LND/BoltDB do not expose exact bytes per channel over RPC.
- Response shape:
{
  "available": true,
  "db_backend": "bolt",
  "size_available": true,
  "channel_db_size_bytes": 11400000000,
  "channel_db_size_gb": 11.4,
  "total_updates": 232000000,
  "total_channels": 42,
  "top10_updates": 146000000,
  "top10_share_pct": 62.9,
  "channels": [
    {
      "channel_point": "txid:index",
      "channel_id": 1043834558060691457,
      "channel_id_str": "1043834558060691457",
      "short_channel_id": "949362x1404x1",
      "peer_alias": "Peer alias",
      "remote_pubkey": "02...",
      "capacity_sat": 5000000,
      "num_updates": 42800000,
      "share_pct": 18.45,
      "estimated_db_gb": 2.1,
      "updates_per_day": 58000,
      "updates_per_million_sat": 8560000,
      "recommendation": "critical"
    }
  ]
}

GET /api/lnops/peers

POST /api/lnops/peer
Body:
{
  "address": "pubkey@host:port",
  "perm": true
}
- Returns `{ "ok": true, "already_connected": false }`. Connecting an already-connected peer is idempotent and returns `already_connected: true` instead of an error.

POST /api/lnops/peer/disconnect
Body:
{
  "pubkey": "..."
}

POST /api/lnops/peers/boost
Body:
{
  "limit": 3,
  "permanent": false
}
- Temporary peers are the default. With `permanent: true`, the server caps the request at one persistent anchor peer regardless of `limit`.

GET /api/lnops/macaroon/options
- Returns available LND macaroon permissions and LOS presets for the custom macaroon tool.

POST /api/lnops/macaroon/bake
Body:
{
  "preset": "invoice_permissions",
  "permissions": [
    { "entity": "invoices", "action": "read" },
    { "entity": "invoices", "action": "write" }
  ],
  "confirm_password": "..."
}
- Requires an authenticated admin session, CSRF, and recent `macaroon_export` reauthentication or inline `confirm_password`.
- Returns `file_name`, `root_key_id`, selected `permissions`, `macaroon_hex`, and `macaroon_base64`.
- The generated macaroon is returned only in the immediate response and is not persisted by LOS.

GET /api/lnops/channel/fees?channel_point=txid:index

GET /api/lnops/channel/detail?channel_point=txid:index&limit=30
- Returns live channel state plus historical per-channel data for the Lightning Ops detail modal: peer status, balances, policy/settings, period economics, fee logs, routed payments, rebalances, sent/received payments, failed HTLCs, peer events, peer/channel notes, and historical coverage.
- Pending HTLC entries include `forwarding_channel_alias` and `forwarding_channel_short_id` when the forwarding channel is known; `forwarding_channel_id` remains available for compatibility.
- Returns `previous_channel_notes` when older channel notes are available for the same peer.
- `channel_id` can be used instead of `channel_point`; accepted formats are integer channel id or `blockxtransactionxoutput`.
- `limit` defaults to 25 and is capped at 100 for list sections.

POST /api/lnops/channel/notes
Body:
{
  "channel_point": "txid:index",
  "remote_pubkey": "02...",
  "peer_alias": "Peer alias",
  "channel_id": 1043834558060691457,
  "short_channel_id": "949362x1404x1",
  "note": "Operator notes for this channel"
}
- Stores an operator note for the channel detail modal.
- Metadata fields are optional but allow closed-channel notes to be shown later as previous notes for the same peer.

POST /api/lnops/channel/automation
Body:
{
  "channel_id": 1043834558060691457,
  "channel_point": "txid:index",
  "automation_mode": "parked",
  "fixed_fee_ppm": 250,
  "review_at": "2026-08-01",
  "automation_note": "Review after observation window",
  "restore_previous": false
}
- Sets the per-channel automation policy. `automation_mode` accepts `normal`, `parked`, or `close_candidate`.
- `channel_id` or `channel_point` must identify an open channel; both may be supplied.
- Parking a channel disables Autofee for that channel, disables rebalance auto and manual restart, and excludes the channel as a rebalance source.
- Unparking with `restore_previous=false` keeps Autofee and rebalance automations disabled until the operator explicitly enables them again.

### AutoFee per-channel settings

GET /api/lnops/autofee/channels
POST /api/lnops/autofee/channels
- Since 0.5.40, settings include `min_ppm` (integer 0-10000; 0 disables the operator floor).
- A single-channel update accepts `enabled`, `min_ppm`, or both, identified by `channel_id` or `channel_point`. Setting only the floor preserves an existing enabled/disabled setting; a missing setting is created enabled.
- `apply_all` still requires `enabled` and only changes enabled state, not per-channel floors.
- The floor applies to AutoFee outbound decisions and can override a hold/cooldown when the current fee is below it. It does not enable AutoFee globally or change manual fee updates.

### AutoFee results and refresh auditing

GET /api/lnops/autofee/config
POST /api/lnops/autofee/config
- Since 0.5.57, `inbound_discount_exit_share_min_override` selects the minimum
  fraction of a channel's observed inbound flow through a paid-refill exit that
  can cap its balanced inbound discount. `0` uses the profile default; positive
  values are clamped to `0.01..1.0`; `1` disables this exit cap. Profile defaults
  expose `inbound_discount_exit_share_min` (conservative 0.05, moderate 0.10,
  aggressive 0.15). This setting does not enable AutoFee or inbound passive mode.
- Since 0.5.38, `native_seed_v2_enabled` (boolean, default false) opts into corrected native-graph sampling when `native_seed_enabled` is enabled and the sample is sufficient. Otherwise the existing seed selection remains in use.
- With native seed enabled, v2 is also calculated for comparison. Channel results can expose `seed_v2`, `seed_v2_ok`, `seed_v2_days`, `seed_v2_channels`, `seed_v2_self_excluded`, and `seed_v2_delta_pct`; optional zero-valued fields may be omitted.
- Since 0.5.39, `seed_native_raw` exposes the legacy native reference before local caps when available. `seed_v2_delta_pct` compares against that reference, falling back to the applied seed when the legacy reference is unavailable. Comparative-mode samples also contribute to the v2 run counters.

GET /api/lnops/autofee/results?runs=4
- Returns the selected structured run `items` and rendered `lines`.
- Since 0.5.57, channel items may include `inbound_exit_cap_ppm` and
  `inbound_exit_cap_window` (`7d` or `21d`). These diagnostics describe an
  observed paid-exit bound, not realized profit or a guarantee of future flow.
- From 0.5.35, newly evaluated channel items optionally include `cost_evidence`:
  `{source, kind, reference_ppm, effective_ppm, min_adjusted, margin_actionable, forward_count, negative_margin_guard}`.
  This records the input used to compute margin, independently of the final floor.
  `kind` distinguishes `channel_rebalance`, `historical_channel_rebalance`,
  `global_rebalance_reference`, `blended_rebalance_reference`, `outgoing_reference`,
  `market_reference`, `configured_minimum`, and `unknown`. Reference values are
  not realized channel costs/profit. The guard flag records an evaluation tag,
  not exclusive attribution of the final decision. Older/skipped records may
  omit the object. This is diagnostics only; see `docs/AUTOFEE_EXPOSURE.md`.
- Also returns `latest_calibration`, containing the most recent structured node calibration from the complete AutoFee history, or `null` when no calibration has been recorded. This field is independent of the selected run window so channel reference refreshes do not hide the last valid node calibration.

POST /api/lnops/autofee/refresh
- Refreshes reference fees globally or for the channel identified by `channel_point`, `channel_id`, or `channel_id_str`.
- Records completed refreshes in an `autofee.refresh` audit event with the authenticated session, client IP, scope, target, dry-run/inbound parameters, outcome, and aggregate counts. Channel-not-found and service execution failures record a bounded error code without persisting the underlying error text.

### Channel Ranking and capital plan

GET /api/lnops/channel-ranking
- Returns the persisted economic ranking. The existing score, state, reasons, recommendations, 7d/30d economics, liquidity, HTLC and automation fields remain the source of truth.
- Assisted revenue still contributes to the score, but a mature channel holding at least 70% local liquidity receives a bounded capital-turnover penalty when its useful source role moves too little volume for the capital retained. The reason is exposed as `source_liquidity_underused`; this is advisory and never triggers an automatic close.

GET /api/lnops/channel-ranking/plan
- Returns a read-only operational view over the current ranking. Each entry keeps the original ranking item under `channel` and adds `action`, `priority`, `eligible`, observation progress, blockers, recoverable local balance and an optional primary action link.
- Refill entries also expose the live Rebalance deficit (`target_outbound_pct`, `target_amount_sat`), `automation_ready`, `automation_blockers`, and `active_refill_intent`. Strategic recommendation and current automatic executability are intentionally separate.
- `recycle_source` identifies a high-local-liquidity source reservoir with meaningful assisted flow but little direct outbound flow. It recommends using the liquidity as a Rebalance source before considering rotation; it never closes a channel automatically.
- `parked` is treated as an operator policy, not an economic classification. Parked channels continue to carry their ranking evidence but are not eligible for plan execution.
- Active Magma commitments produce `protected` entries and never enter early-close rotation. If Magma state cannot be verified, close candidates fail closed with `magma_state_unavailable`.
- `recoverable_local_sat` uses local balance, not total channel capacity, and is only operationally available after a cooperative close confirms.

POST /api/lnops/channel-ranking/recompute
- Refreshes the existing ranking engine. The capital plan does not recalculate or replace ranking scores.

### AutoFee/Rebalance automation intents

GET /api/lnops/automation-intents/config
- Returns the shared interlock mode (`off`, `shadow`, or `enforce`), intent TTLs,
  refill score multiplier, minimum confidence, and history retention.

POST /api/lnops/automation-intents/config
Body:
```json
{
  "mode": "shadow",
  "refill_score_multiplier": 1.2,
  "min_confidence": 0.7
}
```
- Updates the operator-controlled rollout mode and bounded scoring parameters.
- `shadow` records the hypothetical effect without changing AutoFee or Rebalance decisions.

GET /api/lnops/automation-intents?active=true&consumer=rebalance&kind=refill_target&limit=200
- Lists current intents and their producer profile/node calibration provenance.
- Includes `channel_id_str` so clients can preserve the full unsigned Lightning channel ID without JavaScript number rounding.
- Supported kinds in the MVP are `refill_target` and `protect_fee_floor`.
- `refill_target` requires a live, eligible Rebalance deficit in automation scope. AutoFee may publish it for `low`, `drained`, or `extreme-drained` liquidity and for productive channels below their configured outbound target.
- In `enforce` mode, an admitted refill intent receives an operational priority lane among candidates with the same outbound urgency. It never bypasses ROI, profit, budget, cooldown, busy-channel, or source safety gates. AutoFee settling may neutralize the score boost but cannot invert it below the pre-settling score.
- `protect_fee_floor` evidence exposes the peer fee rate, amount-normalized peer and local base fees,
  effective peer/required costs, econ ratio, reference amount, and calculated floor.
- AutoFee result channel items influenced by that intent include an `economic_floor` object with the
  same machine-readable breakdown plus a compact `formula` used by the UI, persisted result line,
  and Telegram summary. This is decision provenance only and does not change the floor calculation.

GET /api/lnops/automation-intents/history?limit=200
- Lists publish, resolve, and apply events without credentials or payment secrets.
- Events also include the exact `channel_id_str` representation.
- An `applied` event means the intent influenced a consumer decision (for example, a score or fee-floor calculation); it does not by itself mean a rebalance job was queued or completed.
- AutoFee `protect_fee_floor` apply events include `run_id`, `mode`, `shadow`, `dry_run`,
  `decision_apply`, and the before/after ppm targets in metadata. Clients can group the latest
  decision round without interpreting it as confirmation that LND published the policy.
- Returns `{ "ok": true, "policy": ... }`.

POST /api/lnops/peer/notes
Body:
{
  "remote_pubkey": "02...",
  "note": "Operator notes shared by every channel with this peer"
}
- Stores an operator note keyed by peer remote pubkey. It is returned as `peer_note` in channel detail responses for every open channel with that peer.

POST /api/lnops/channel/open
Body:
{
  "peer_address": "pubkey@host:port",
  "local_funding_sat": 200000,
  "private": false,
  "sat_per_vbyte": 5,
  "close_address": "optional",
  "confirm_password": "optional fresh admin confirmation"
}
- Manual single/batch channel opens, balanced-open propose/accept/execute, and assisted Magma channel funding require recent `lightning_funds` reauthentication when login protection is enabled. Balanced-open propose/accept accept an optional `{ "confirm_password": "..." }` body; an absent/expired grant yields HTTP 428 with `lightning_funds_reauth_required` before prefunding, key derivation or signing. The existing three-minute scope grant remains; per-intent single-use approval is separate work (#312).
- Incoming Balanced Open sessions bind ID, peer, role and terms at first receipt. Identical proposals/acceptances are idempotent; conflicting peers, terms, remote artifacts, roles or execution modes are rejected. Accept messages advance only an initiator in `proposal_sent`; a draft cannot be activated by a peer.
- Protocol payloads are capped at 64 KiB. Session IDs contain at most 128 ASCII letters/digits or `._:-`; sender identity must match the transport peer and an explicit recipient must match the local node. Pending incoming proposals are limited to 16 per peer and 256 globally, with serialized quota checks. Unfunded sessions idle in `proposal_received` for seven days expire for acceptance; cancellation/recovery and already-funded progress remain available.
- Prefunding records the unique derived script/key and a durable attempt marker before SendOutputs. An ambiguous RPC/DB response returns HTTP 409, `balanced_open_prefund_unresolved`. Retries reconcile the same output by script and amount and never issue another transfer for that attempt. Custom key-family outputs may be absent from LND's managed UTXOs; in that case reconciliation reads the originating wallet transaction, verifies its raw transaction hash and exact output plus the attempt's label, and rejects ambiguous candidates and known spends. Wallet history is not a chain-wide proof of unspentness; LND validates subsequent spends. If the output cannot be established, the session stays unresolved for inspection/recovery; the marker is not automatically cleared. Existing sessions with complete artifacts remain reusable.
- Proposal state is persisted before sending to the peer, so an immediate acceptance cannot be lost or reset. `proposal_sent` permits resend without recreating the session or prefunding. Funding-submission state changes use compare-and-set to reject concurrent duplicate execution.

POST /api/lnops/channel/close
Body:
{
  "channel_point": "txid:index",
  "force": false,
  "confirm_password": "optional fresh admin confirmation"
}
- Cooperative/force closes and manual pending-open or close-recovery fee bumps require recent `lightning_funds` reauthentication when login protection is enabled.
- Cooperative close is rejected while the channel has an active Magma commitment. Force close remains an explicit emergency path and is never recommended by the capital plan.

POST /api/lnops/channel/fees
Body:
{
  "channel_point": "txid:index",
  "apply_all": false,
  "base_fee_msat": 1000,
  "fee_rate_ppm": 100,
  "time_lock_delta": 40,
  "inbound_enabled": false
}

## Node Retirement and Succession

GET /api/lnops/node-retirement/status
GET /api/lnops/node-retirement/sessions
GET /api/lnops/node-retirement/sessions/{id}
GET /api/lnops/node-retirement/sessions/{id}/events
GET /api/lnops/node-retirement/sessions/{id}/channels
GET /api/lnops/node-retirement/sessions/{id}/transfer

POST /api/lnops/node-retirement/sessions
Body:
{
  "source": "manual",
  "dry_run": false,
  "disclaimer_accepted": true,
  "confirm_password": "optional inline reauth"
}
- API-created sessions must use `source=manual`; `source=succession` is reserved for the internal succession scheduler.
- Live sessions (`dry_run=false`) require recent `node_retirement_control` reauthentication or inline `confirm_password`.
- Missing reauth returns HTTP 428 with `code=node_retirement_control_reauth_required`.

POST /api/lnops/node-retirement/sessions/{id}/confirm-coop
Body:
{
  "confirm_password": "optional inline reauth"
}
- Live cooperative close confirmation requires recent `node_retirement_control` reauthentication.

POST /api/lnops/node-retirement/sessions/{id}/decision
Body:
{
  "channel_point": "txid:index",
  "decision": "wait"|"force_close",
  "confirm_password": "optional inline reauth"
}
- Live `force_close` decisions require recent `node_retirement_control` reauthentication.

GET /api/lnops/succession/status
GET /api/lnops/succession/config

POST /api/lnops/succession/config
Body:
{
  "enabled": true,
  "dry_run": false,
  "destination_address": "bc1...",
  "confirm_password": "optional inline reauth"
}
- Saving a final config with `enabled=true` and `dry_run=false` requires recent `succession_live_control` reauthentication.
- Missing reauth returns HTTP 428 with `code=succession_live_control_reauth_required`.
- The automatic succession scheduler can still start its retirement session without an interactive password prompt once live succession has already been armed.

POST /api/lnops/succession/alive
POST /api/lnops/succession/simulate
- Do not require live-control reauthentication.

## App Store

### BRLN Hardwallet (experimental)

- App ID: `brln-hardwallet`. Uses the standard install/start/stop/uninstall endpoints and requires enabled LOS login, broker enforce mode, and a private LAN/VPN IPv4 address. Tailscale is optional.
- `POST /api/apps/brln-hardwallet/install` accepts optional JSON `{"electrum_source":"local"}` or `{"electrum_source":"club"}`. Omitting the source preserves the saved selection, or defaults to local on first installation. Calling install again applies the selection and starts the app. Other source values are rejected.
- `GET /api/apps` includes `electrum_source` for this app. Local uses the managed Electrs Docker network; club uses the public `electrum.br-ln.com:50002` endpoint over TLS with standard certificate verification and no plaintext fallback. The node's HTTPS app access is separate from its outgoing Electrum connection. There is no automatic fallback between sources.
- `GET /api/apps/brln-hardwallet/authorization` is the HTTPS proxy session check: returns 204 only with enabled LOS login and a valid session; otherwise access is denied. It grants no signing authority. Every app route passes this check.
- The app listens on HTTPS port 4449 on explicit private IPv4 addresses discovered from active host interfaces: RFC1918 LAN/VPN and optional Tailscale/CGNAT addresses. Loopback, down interfaces and Docker `docker0`, `br-*`, `veth*` interfaces are excluded; public/wildcard and IPv6 bindings are not enabled. Installation/start refreshes the addresses and app certificate. The certificate uses a separate key, includes the Manager's SANs and all app bind IPs, and is signed by the LOS CA. New DHCP/VPN addresses require starting/applying the app again; the Manager certificate must also be trusted for the address used to access LOS.
- For an installed app, `GET /api/apps` supplies the relative `external_url` `/#hardwallet-open`. The UI registers this as an installed-app menu entry and the store opens it in the same tab, inside the normal Manager shell. The wallet is embedded from HTTPS port 4449 on the same host, retaining existing public-account storage and the authenticated session. Serial and clipboard permissions are delegated only to that exact app origin; its CSP permits only the same host's HTTPS Manager on port 8443 as an ancestor. Appearance changes propagate without reloading the signer session. If the session expired, normal Manager login appears first. Stopped apps retain their menu entry and show a recovery action. No session token is placed in a URL. The browser must trust the LOS CA and support Web Serial; the signer connects to the browser computer by USB.
- The broker reads legacy `bind_ip` snapshots and migrates them to `bind_ips` on ensure/start while preserving the source and proxy token. Failed stops preserve the previous settings. Start recreates only the Hardwallet containers so atomically replaced certificate/config mounts are reopened. The broker protocol remains closed: callers cannot supply addresses, paths or commands.
- Seeds, wallet passwords and passphrases are entered on the signer. The LOS app handles public account data and transactions, and does not require LND credentials or a USB device mount on the node.
- Generic Electrs removal is blocked while the installed Hardwallet configuration selects local Electrs. Select club or uninstall Hardwallet first.
- This integration remains experimental until the runtime lifecycle and physical signer validation recorded in the PR are complete.

GET /api/apps
- Returns app list with status.
- For running PeerSwap, the Store uses `scheme` and `port` for PSWeb on the current host: HTTPS on 1984 by default starting with 7.0.4, or the retained TLS port. Older HTTP installations keep their existing link until the app is updated.
- Third-party catalog apps, except PeerSwap, may include `available_version`, `installed_version`, and `update_available`. The available release is synchronized to PostgreSQL when the manager starts. The installed release changes only after an existing install or start action succeeds; legacy installations remain with an omitted/unknown `installed_version` until that happens. Version persistence is informational and cannot fail or trigger an app lifecycle operation.
- A historical App Store Bitcoin container is returned as installed with `legacy_migration_required=true`; ordinary lifecycle controls must be replaced by the explicit safe-migration flow.
- A Bitcoin Core container may report `bitcoin_migration_blocker` with a fixed reason code: `bitcoin_legacy_image`, `bitcoin_legacy_storage`, `bitcoin_legacy_ports`, `bitcoin_legacy_network`, or `bitcoin_legacy_apps_running`. This inspection does not change Docker state. Show the blocker before shutdown and do not offer Start or migration while it is present; deliberate shutdown remains available separately. The broker rechecks eligibility before migration. The known upstream 31.2 digest may be adopted only when it resolves locally to the exact image running in the old container; adoption does not pull or start the legacy image. Non-standard RPC/ZMQ publications are not removed automatically, even when the container already uses the current catalog image.
- While a lifecycle action is active, the affected app includes `operation` with `action`, UTC `started_at`, and an optional truthful `stage` for instrumented workflows.
- Apps that currently receive privileged direct LND access include `security_notices=["elevated_lnd_access"]`. `lndg` additionally reports `lnd_data_directory_read`. These values are informational disclosures and do not alter lifecycle behavior.
- Public Pool firewall admission is broker-owned and fixed to its UI and Stratum ports; no executable UFW command is returned to the manager or API client.
- `bark-wallet` reports `scheme=https`, port `4004`, and the path of its generated UI login password. Its Bark daemon and API are not published on the host.

GET /api/apps/operations
- Returns a lightweight object keyed by app ID for active install, start, stop, and uninstall actions.
- Each value contains `action`, UTC `started_at`, and an optional `stage`; completed apps are omitted.
- Intended for App Store progress polling without repeatedly inspecting every app runtime.

GET /api/apps/bark-wallet/reveal-authorization
- Authorizes the Bark Wallet proxy to forward its recovery-phrase reveal endpoint.
- Requires recent `bark_seed_reveal` reauthentication when LightningOS login protection is enabled. Missing reauthentication returns HTTP 428 with `code=bark_seed_reauth_required`.
- Returns HTTP 204 and no sensitive data. The manager never receives the Bark mnemonic, Bark session token, or Bark UI password.

POST /api/apps/{id}/install
- Installs an app.
- For `bitcoincore` and `elements`, optional body:
{
  "data_dir": "/mnt/bitcoin-ssd/bitcoin"
}
- `data_dir` is install-time only; existing blockchain data is not migrated.
- `bitcoincore` defaults to `/data/bitcoin`; `elements` defaults to `/data/elements`.
- Custom `bitcoincore` data directories must be on an already mounted volume; initial enrollment requires at least 10 GiB free.
- Reinstalling `bitcoincore` at a different directory returns HTTP 409 with `bitcoin_storage_target_mismatch`. Resubmit the selected `data_dir` or `storage_mount` with `confirm_storage_rebind: true` only to replace the saved enrollment. This requires Bitcoin Core to be uninstalled and all of its App Store containers to be absent; otherwise the broker refuses the change. The old blockchain is not moved or deleted.
- Reusing a matching, root-enrolled Bitcoin volume requires 1 GiB free; initial or unverified enrollment still requires 10 GiB. This applies to Install/Start storage checks, including pruned nodes. Low space returns the sanitized `bitcoin_storage_space_low` diagnostic. See [storage restart policy](BITCOIN_STORAGE_RESTART.md).
- A detected legacy Bitcoin runtime requires `{"confirm_legacy_migration":true}`. Before cutover, the broker validates the attested official image, enrolled storage, configuration, network, ports, and a local rollback image. It accepts success only after mainnet RPC and loopback RPC/ZMQ probes pass; otherwise it automatically restores the previous runtime. The flow never restarts LND or removes the blockchain volume.
- Installing `electrs` against Bitcoin Core managed by the App Store requires
  `{"confirm_bitcoin_restart":true}`. On a legacy `rpcauth` installation the
  manager adds a root-stored dedicated Electrs credential and may restart
  Bitcoin Core exactly once to activate it. The restart is skipped when the
  credential is already active. Native/systemd Bitcoin configurations and
  services are never modified by this migration.
- Mempool uses a closed lightweight default of `MEMPOOL_INDEXING_BLOCKS_AMOUNT=8` to avoid saturating shared rotational storage during its initial history load. Arbitrary environment overrides remain rejected.

POST /api/apps/{id}/start
- In 0.5.60, Store-managed Bitcoin Core uses the pinned, authenticated 31.3 image (0.5.50 introduced this flow with 31.2). A normal local 31.1 or 31.2 runtime must first be stopped; it remains observable and does not require legacy-migration confirmation. Start preserves enrolled storage/configuration/credentials and reports success only after mainnet RPC, expected version and loopback RPC/ZMQ checks pass. Verification errors are not recorded as an applied catalog version. A failed start can be retried; this is not an automatic binary-downgrade contract.
- Starting a detected legacy `bitcoincore` runtime requires `{"confirm_legacy_migration":true}` and follows the same transactional migration and rollback contract as installation.
- Starting `electrs` against App Store Bitcoin accepts the same
  `confirm_bitcoin_restart` body and restart policy as installation.
POST /api/apps/{id}/stop
- Bitcoin Core shutdown uses an infinite Docker graceful-stop timeout (`-1`), so a request/broker deadline does not schedule SIGKILL. If the request expires, wait for shutdown and check/retry Stop before Start. No new payload is required; the UI asks for confirmation of the temporary Bitcoin connection interruption.
- Bitcoin Core install/start/stop outcomes are also recorded in the UI Audit as `app.bitcoincore.install`, `app.bitcoincore.start` and `app.bitcoincore.stop`, with HTTP status, success/error and target catalog version. Request bodies and raw errors are excluded; broker audit remains independent.
POST /api/apps/{id}/uninstall
- Requires JSON body `{"confirm":true,"app_id":"{id}"}`. Missing or mismatched confirmation is rejected before any lifecycle operation begins.
- Uninstalling `bitcoincore` is rejected while LND uses the local source. When the source is remote, LightningOS verifies that the configured remote RPC is reachable and synchronized; uninstall never switches the source or restarts LND automatically.
- Uninstalling `bark-wallet` removes its containers and app definition but intentionally preserves `/var/lib/lightningos/apps-data/bark-wallet` so wallet/off-chain state is not destroyed by the generic App Store action.
- `loop` is optional. Stop and uninstall are rejected while any Loop swap is pending. Uninstall preserves `/var/lib/lightningos/apps-data/loop` for recovery and history.
- `loopout-brln` is a native internal app. Stop or uninstall pauses its active job after the current attempt and preserves PostgreSQL history.

GET /api/apps/cpuminer/status
- Returns CPU miner configuration and runtime statistics.
- `cpu_percent` is the miner's share of the node's total logical CPU capacity, from 0 to 100. For example, two fully occupied threads on a 16-CPU node report approximately `12.5`.
- `host_cpu_count` reports the logical CPU count used for that normalization. `threads` and `max_threads` describe the miner allocation limits.

GET /api/apps/loop/status
- Returns installed/running state, safe daemon version/network fields, server terms, and pending swap count. It never returns TLS or macaroon paths.

GET /api/apps/loop/swaps?limit=100
- Returns normalized Loop In/Out history. Channel IDs are strings to preserve uint64 precision.

POST /api/apps/loop/quote
- Body: `direction` (`out` or `in`), `amount_sat`, optional `conf_target`, `last_hop_pubkey`, `fast`, `routing_fee_limit_ppm`, and Loop Out `outgoing_channel_ids` as strings.
- Returns separate server and on-chain estimates plus a recommended miner-fee ceiling. For Loop Out, it first attempts a read-only LND route estimate for the quoted server destination and selected channels. If the destination is not present in the public graph, private route hints from previously settled Loop invoices to the same destination are reused in query-only route simulation (`routing_estimate_source=invoice_routes`). Successful swaps with the exact same channel set provide the final empirical fallback (`routing_estimate_source=history`). `routing_estimate_available=false` means no source was available; the routing fee ceiling remains available and enforced.

POST /api/apps/loop/swap
- Starts a manual swap only after obtaining a fresh quote and verifying the approved fee ceilings.
- Loop Out also requires `outgoing_channel_ids` as strings. An optional `destination_address` may be supplied; otherwise Loop uses the local LND wallet.
- Requires recent `loop_swap` reauthentication when login protection is enabled. Missing reauth returns HTTP 428 with `code=loop_swap_reauth_required`.
- Autoloop is intentionally not exposed or enabled.

GET /api/apps/loopout-brln/status
- Returns install/enable state and the current non-terminal job, if any.

GET /api/apps/loopout-brln/strike/status
- Returns only whether a Strike API key is configured. The key is never returned.

POST /api/apps/loopout-brln/strike/connect
- Body: `api_key`, `confirm_password`.
- Validates the key against the Strike balances endpoint before storing it in the node secrets file.
- Requires recent `loopout_brln` reauthentication.

POST /api/apps/loopout-brln/strike/disconnect
- Body: `confirm_password`.
- Removes the stored key. Disconnection is rejected while an automatic Strike return is authorized or an on-chain return is active.
- Requires recent `loopout_brln` reauthentication.

POST /api/apps/loopout-brln/lightning-address/validate
- Body: `lightning_address`.
- Resolves the provider's public LNURL-pay metadata endpoint and validates its `payRequest`, HTTPS callback, and payment range without requesting an invoice or sending a payment.
- Returns the normalized address, provider minimum/maximum in msat, and comment allowance.

POST /api/apps/loopout-brln/preview
- Validates the Lightning Address and execution limits without requesting a payable invoice or sending an HTLC.
- Optional `strike_return_enabled=true` is accepted only for an exact `@strike.me` destination and requires a configured Strike connection before job creation.
- Body fields: `lightning_address`, `total_sat`, `tranche_sat`, `interval_seconds`, `timeout_seconds`, `max_fee_ppm` (1–1,000,000), `min_local_percent`, optional `comment`, optional `selected_channel_ids` as decimal strings, and optional `suppress_failed_telegram`.
- The preview also checks the provider's per-payment minimum/maximum and comment policy for both the regular tranche and the final reduced tranche.
- Returns payment count, final tranche, maximum aggregate fee budget, safely drainable liquidity, warnings, and per-channel projections.

GET  /api/apps/loopout-brln/jobs?limit=50
POST /api/apps/loopout-brln/jobs
- Creates one background job at a time. Creation requires recent `loopout_brln` reauthentication when login protection is enabled; missing reauth returns HTTP 428 with `code=loopout_brln_reauth_required`.
- When `suppress_failed_telegram=true`, failed LND attempts belonging to the job remain in app history but are excluded from the Telegram activity mirror. Successful payment notifications are unchanged.
- A fresh LNURL-pay invoice is requested for each attempt. Its exact msat amount is verified before sending.

GET  /api/apps/loopout-brln/jobs/{id}
- Returns the job, individual payment attempts, the app-local event timeline, and the associated Strike on-chain return when present.

POST /api/apps/loopout-brln/jobs/{id}/pause
POST /api/apps/loopout-brln/jobs/{id}/resume
POST /api/apps/loopout-brln/jobs/{id}/cancel
- Pause and cancel take effect before a new payment begins or immediately after the current in-flight payment reaches a terminal LND state.
- Resume requires recent `loopout_brln` reauthentication.
- The app does not emit global or Telegram-specific notifications; successful payments continue to appear through the existing LND payment notification flow.

POST /api/apps/loopout-brln/jobs/{id}/strike-return
- Body: `confirm_password`.
- Queues a manual return for the successfully sent amount of a completed or cancelled `@strike.me` loop.
- The backend creates a fresh LND wallet address, verifies the available BTC balance, requires Strike's `tier_free` and a zero-fee quote, then executes and reconciles the payment until confirmed.
- The operation is idempotent per job and never sweeps unrelated Strike funds or falls back to a paid tier.
- Requires recent `loopout_brln` reauthentication.

POST /api/apps/{id}/reset-admin
GET /api/apps/{id}/admin-password
- Password read is supported for LNDg, Fedimint Gateway, and Bark Wallet.
- Password reset is supported for LNDg and Bark Wallet. Resetting Bark Wallet invalidates existing UI sessions without changing wallet data.

## Notifications

GET /api/notifications?limit=200&range=7d&type=all&outcome=all&hide_failed_outgoing=false&cursor=...
- Returns stored notifications ordered by `occurred_at DESC, id DESC`.
- Channel notifications include optional `channel_private`: `true` for private channels, `false` for public channels, omitted when visibility is unknown (including older stored events). Visibility comes from LND channel metadata, never from alias lookup results.
- LND alias-lookup error placeholders are omitted from `peer_alias`; clients can fall back to `peer_pubkey`.
- Optional `range`: `7d`, `1m`, `3m`, `6m`, `1y`, or `all`. When omitted, `all` preserves compatibility with older clients.
- Optional `type`: `all`, `onchain`, `lightning`, `keysend`, `channel`, `forward`, `rebalance`, or `security`.
- Optional `outcome`: `all`, `completed`, `failed`, or `pending` (normalized from the stored service status).
- Optional `hide_failed_outgoing=true` excludes only failed outgoing Lightning payments.
- `limit` must be between 1 and 1000. When `has_more` is true, pass `next_cursor` unchanged to fetch the next page.
- Rebalance notifications supersede their duplicate Lightning payment entry before filters and limits are applied.
- Response: `{ "items": [...], "has_more": bool, "next_cursor": string, "range": string, "type": string, "outcome": string, "hide_failed_outgoing": bool }`.

GET /api/notifications/stream
- Server Sent Events stream. Notification payloads use the same fields as the list endpoint, including optional `channel_private`.

GET /api/notifications/backup/telegram
POST /api/notifications/backup/telegram
POST /api/notifications/backup/telegram/test

## Reports

Historical series and summaries derive net figures from the stored daily components
and current activity classifications in one read-only database snapshot. They do
not query LND or rewrite historical rows. Classifications are grouped by the
Reports timezone (SQL dates remain calendar dates); missing daily rows are not
invented. Totals, averages and monthly Telegram summaries use the same daily
figures. Legacy sat-only components are normalized in memory.

Classification edits via `POST /api/wallet/activity/mark` atomically refresh only
the derived fields of affected existing daily rows. Live snapshots reapply current
classifications without recollecting LND data. Classification query errors are
reported, not treated as zero revenue/cost. Response fields remain unchanged.

GET /api/reports/range?range=d-1|month|3m|6m|12m|all
- Returns a daily series. Sat values are floats for msat precision.

GET /api/reports/custom?from=YYYY-MM-DD&to=YYYY-MM-DD
- Custom range, max 730 days.

GET /api/reports/summary?range=d-1|month|3m|6m|12m|all
- Totals and averages for the selected range.

GET /api/reports/live
- Metrics from today 00:00 local time to now.

GET /api/reports/reconciliation
- Returns missing complete local dates plus reconciliation progress and the last error, if any.
- Missing dates start at the first persisted daily report. An empty report history returns no missing dates; days before that first report are never treated as gaps.

POST /api/reports/reconciliation
- Starts an idempotent asynchronous rebuild of missing daily reports. Returns HTTP 202 while work starts, or HTTP 409 when already running.
- Reads LND history and updates only the reports database; it does not restart LND or Bitcoin.

## Rebalance channel automation

GET /api/rebalance/config
POST /api/rebalance/config
- Since 0.5.40, optional stock controls are `stock_gate_enabled` (default false), `stock_gate_min_stock_pct` (1-50, default 10), and `stock_gate_cover_days` (0-14, default 3). Sovereign decisions can expose `stock_unsold_sat`, `stock_allowed_sat`, `stock_demand_sat` and reason `paid_stock_gate`.
- Optional discovery controls are `discovery_steps` (0-4, default 0/off), `discovery_ceiling_pct` (110-200, default 150), and `discovery_daily_budget_sat` (0-100000, default 300; 0 disables discovery). Discovery uses a separate daily fee budget and requires the delegated fast path plus an eligible long-drained refill intent. Decisions can expose `discovery`, `discovery_step`, `discovery_fee_cap_ppm` and reason `discovery_queued` or `would_discover` in shadow mode.
- Since 0.5.38, `source_routeability_quarantine_hours` (integer 1-48, default 6) controls the source routeability observation window, quarantine duration, and per-target keepalive failure backoff. It is distinct from target-to-source liquidity quarantine.
- Since 0.5.36, optional configuration updates include `daily_budget_min_sat` (0–10,000,000, default 0), an absolute floor for the revenue-derived daily budget, and `daily_budget_base_days` (7–30, default 7), the revenue averaging window.
- `sovereign_budget_efficiency_autofee_aligned` (default false) optionally caps the required budget-efficiency ratio at the ratio attainable at the AutoFee economic floor. The overview exposes `sovereign_budget_efficiency_effective_ratio` and `sovereign_budget_efficiency_aligned_ceiling`.
- `keepalive_refill_enabled` (default false), `keepalive_refill_after_hours` (1–720, default 48), and `keepalive_refill_pct` (1–25, default 5) configure small Sovereign refills for eligible long-drained AutoFee refill intents. Sovereign decisions expose optional `keepalive_refill: true`. This is not a guarantee that a peer will keep a channel open.
- New controls preserve prior defaults. Independently of these opt-ins, Sovereign cost estimates for targets without reliable history can use paid node-wide 7-day rebalance cost plus a 20% margin, capped by the fee budget; without that reference, the previous full-cap estimate remains.
- Channel ranking may include reason `peer_close_risk` and recommendation `keepalive_refill` for economically relevant, active public channels observed drained for at least 48 hours. These are advisory signals, not predictions or automatic channel operations.
- Since 0.5.39, ranking items can expose `drained_since`, the first observation of the active drained/extreme-drained refill intent. The age check uses this timestamp when available, falling back to `liquidity_state_at`.

GET /api/rebalance/channels
- Since 0.5.57, each channel snapshot includes `inbound_fee_ppm`, the signed
  local inbound policy when available (zero when unavailable or unset).
- Returns live channel balances, local/peer policies, targets, eligibility and recent economics.
- Economic diagnostics include `initiator`, `peer_policy_known`, `effective_econ_ratio`, `fee_budget_ppm`, `economic_fee_floor_ppm`, `economic_required_cost_ppm`, `economic_reference_amount_sat`, `economic_floor_reason`, and `economic_blocked_reason`.
- For remote-opened channels that need paid refill, `economic_fee_floor_ppm` is the minimum outbound rate whose proportional budget can cover the peer's amount-normalized policy. Fresh total rebalance cost takes precedence when it is higher.

POST /api/rebalance/run/preview
- Resolves the effective amount and fee cap for an operator-triggered Manual Rebal In without creating a job.
- Body: `{"channel_point":"txid:index","target_outbound_pct":10,"amount_sat":10000,"fee_limit_ppm":1200}`.
- `amount_sat` and `fee_limit_ppm` are optional. Omitted values use the channel deficit capped by global `max_amount_sat`, and the configured fee-limit/economic-ratio calculation respectively.
- Returns the defaults, effective values, maximum fee in sats, and warnings when the one-job amount exceeds global `max_amount_sat`, is clamped to the live deficit, or the fee cap exceeds the channel outgoing fee.

POST /api/rebalance/run
- Starts an operator-triggered Manual Rebal In.
- Returns HTTP 409 with an explanatory message if the channel already has a queued or running rebalance job.
- Accepts the same optional `amount_sat` and `fee_limit_ppm` fields as the preview endpoint. Explicit values override global amount/fee mechanics for this job only and do not persist to the channel, Rebalance config, or AutoFee.
- Without overrides, behavior remains unchanged: the job uses the current deficit capped by `max_amount_sat` and derives its fee cap from `fee_limit_ppm` or outgoing policy × effective economic ratio.
- One-job overrides cannot be combined with `auto_restart`.

POST /api/rebalance/channel/guaranteed
- Adds or removes one exact LND channel from the scheduler-independent guaranteed rebalance pool.
- Body: `{"channel_id_str":"1005750773843558400","channel_point":"txid:index","enabled":true}`.
- `channel_id_str` is used to preserve uint64 precision in browser clients and is validated against `channel_point`.
- At most one eligible pool member is queued per automatic scan before the selected scheduler. The job bypasses score and strategic/history gates, but retains the automatic budget, fee cap, channel-busy, target-deficit, and route/source safety checks.

GET /api/rebalance/history
- Returns completed jobs and attempts from the last 24 hours.
- Sovereign jobs include their planned economics and realized forwarding attribution. Jobs selected through the adaptive exploration path expose `exploration_slot: true`; the field is omitted for regular jobs.
- Source routeability is also learned across targets: a source with at least 12 failed attempts after its last success, spanning at least four targets reached successfully by some source in the configured window, can be quarantined. The observation window and quarantine duration follow `source_routeability_quarantine_hours` (default six hours). It becomes eligible for a recovery probe after the quarantine expires, and any success resets the failure pressure.

GET /api/rebalance/overview
- Includes separate 7-day exploration counters and realized economics under the `sovereign_exploration_*_7d` fields. `sovereign_jobs_7d` and `sovereign_exploration_share_7d` expose the actual completed-job mix so operators can compare the effective exploration share with the configured per-cycle slot percentage.
- Exploration attribution starts when the persisted marker is deployed; jobs created by older versions cannot be classified retroactively.

GET /api/rebalance/sovereign-history
- Inventory diagnostics also appear in overview's Sovereign decisions. Since 0.5.33, `recent_rebalance_sent_sat` / `recent_rebalance_target_sat` describe the actual purchased cohort still under observation, not the last job's full channel deficit; `recent_forwarded_after_sat` / `recent_forward_fee_after_sat` are its FIFO-attributed sales and fees.
- Optional `unsold_paid_sat` is the remaining volume in that cohort. It is **not** total local balance or a complete inventory ledger: lots leave observation after material sale/payback or expiry of the configured slow-seller window (minimum 24 hours).
- Optional `unsold_oldest_at` and `unsold_last_paid_at` are UTC RFC3339 timestamps for the oldest observed lot and the latest Sovereign purchase respectively. Missing fields in older history are not evidence of zero inventory.
- `inventory_probe: true` marks reduced exploration of inventory still under observation. Since 0.5.34 its target is the operator's `min_amount_sat` (falling back to the effective start/execution minimum when unset), not a fixed percentage. The execution floor, original batch/deficit ceiling and budget still apply. Existing `amount_sat` and economics fields describe the resulting amount.
- `paid_liquidity_unsold_cooldown` applies to normal and exploration replenishment during observation. `paid_liquidity_inventory_unavailable` pauses Sovereign replenishment when inventory inputs cannot be loaded; explicit operator and guaranteed jobs are unaffected.
- Sovereign jobs now persist the selected execution batch in `target_amount_sat`, clamped to the current deficit at job creation. No historical rows are rewritten.
- Since 0.5.34, with `amount_probe_adaptive` enabled, per-source and MPP-prepass route discovery can halve the queried amount after a no-route response on the same source. There are at most five discovery calls per attempt, including the initial query and a final execution-floor query, under the existing deadline. The source, exact target, exclusions and fee ceilings are preserved. Authentication, transport, timeout and payment-result errors do not trigger this fallback. Attempt history records the final queried/sent amount; manager logs show intermediate `no-route amount fallback` reductions. This is independent of inventory exploration sizing.

## Terminal

GET /api/terminal/status
- Returns whether the web terminal is enabled, whether a credential is configured, the write mode, port and operator username.
- It never returns the GoTTY Basic credential or the Linux operator password.

POST /api/terminal/control
- Body: `{"enabled":true,"allow_write":true,"confirm_password":"..."}`. `allow_write` is required when enabling; `false` keeps view-only mode and `true` enables keyboard input.
- Requires login protection and fresh reauthentication with scope `terminal_control` for both enable and disable.
- Uses the typed privileged-broker operation `terminal.control`; the Manager never edits the runtime environment or invokes `systemctl` directly.
- Enabling validates the fixed root-owned service, launcher and GoTTY binary, preserves the existing dedicated credential, applies the explicit input mode, restarts only the terminal service, verifies it is active/enabled, and waits for the fixed loopback listener before returning success. Legacy nodes missing the dedicated runtime file migrate their already-configured GoTTY credential without exposing it. Disabling stops and disables the service. A failed transition fails closed by forcing the runtime setting off and best-effort stopping/disabling the service.
- Response: `{"enabled":true,"allow_write":true}`.

POST /api/terminal/credential/rotate
- Requires login protection and a recent reauthentication with scope `terminal_credential`.
- Generates only a new GoTTY credential, updates the dedicated root-owned terminal environment, restarts `lightningos-terminal.service` when enabled, and returns the password once with `Cache-Control: no-store`.
- It never changes or unlocks the Linux operator password.
- Response: `{"operator_user":"losop","password":"...","restart_pending":false}`. The password cannot be retrieved after this response.
### Chat

```text
GET    /api/chat/inbox
GET    /api/chat/messages
POST   /api/chat/read
POST   /api/chat/send
```

`POST /api/chat/read` marks the latest inbound message for one `peer_pubkey` as read. The read timestamp is persisted on the node and returned as `last_read_at` by the inbox, so unread state is shared across browsers. Existing browser-local state is migrated by the UI when possible.

`POST /api/chat/send` accepts `peer_pubkey`, `message`, optional positive `amount_sat` (default 1), and optional `confirm_password`. Because Chat sends sats through Keysend, it requires recent `lightning_funds` reauthentication when login is enabled. Missing approval returns HTTP 428 with `code=lightning_funds_reauth_required`. Reading messages and inboxes does not require reauthentication. Sending is blocked with HTTP 503 when Spending Guard cannot be initialized; a policy explicitly loaded as disabled preserves uncapped operation. Wallet invoice payment paths also block when the policy cannot be loaded.
# LOS Mesh API

`GET /api/apps/los-mesh/status` returns `app` (installed/status/device/devices),
`radio` (state/node/protocol/SNR/RSSI/last_receive/dropped), operation `mode`, paired
contact metadata, recent session metadata and pending local payment approvals.
Pairing keys, raw transactions and complete invoices are never returned by status.
Login protection must be enabled; ordinary authentication/CSRF rules apply.

`POST /api/apps/los-mesh/action` accepts a strict JSON object up to 40,000 bytes:

| `action` | Parameters and behavior |
|---|---|
| `install` | `device` stable USB path or `tcp://<private-IP>:<port>` (IPv6 uses brackets), `mode` (`send`, `relay`, `both`), `confirm`, `confirm_password`; broker provisions service and validates Meshtastic identity |
| `mode` | `mode`, `confirm`, `confirm_password`; change relay/send policy |
| `peer` | `node` uint32, `name`, `key` 64 hex characters, `allow_relay`, `confirm`, `confirm_password`; save secret locally and authenticate pairing |
| `remove_peer` | `node`, `confirm`, `confirm_password`; revoke trust and remove pending requests |
| `preview` | `node` and either `raw_tx` hex or `address`, `amount_sat`, `sat_per_vbyte`; returns `{id, expires, preview}`; unsigned funded proposal expires after two minutes |
| `send` | Preview `id`, `confirm`, `confirm_password`; sign approved PSBT if needed, then queue binary transmission without local publication |
| `invoice` | `node` and either `invoice` BOLT11 or `amount_sat`, optional `memo`; create/validate invoice and send to contact |
| `request` | `node`, mainnet `address`, `amount_sat`, optional `memo`; transmit a payment request |
| `request_invoice` | `node`, `amount_sat` (1 to 100000000), optional `memo`; request a BOLT11 from a contact; the remote operator explicitly creates and sends it |
| `pay` | Pending request `id`, exact `amount_sat`, `max_fee_sat`, `confirm`, `confirm_password`; local spending guard plus LND payment, followed by authenticated radio result |
| `cancel` | Preview/session `id`; release unsigned proposal or stop transfer/pending approval; a delivered signature cannot be revoked |

Mutating policy/spending actions use reauthentication scope `los_mesh`. On-chain
and Lightning outcomes can be uncertain and are not automatically retried. App
start/stop/uninstall use the existing `/api/apps/{id}/...` lifecycle with ID
`los-mesh`; initial installation uses the mesh action because a selected radio
device is mandatory. See [LOS_MESH.md](LOS_MESH.md) for limits and protocol.

### Guided LOS Mesh contacts

Mesh status additionally returns `nodes` (up to 256 public radio NodeDB entries:
node, name, short_name, last_heard, via_mqtt) and `pairings` (up to eight pending
sessions: id, node, name, state, code when ready, expires, local_confirmed,
remote_confirmed). Node names and reachability are unverified discovery hints.
No position, radio private keys or channel configuration is returned.

New actions on the existing mesh endpoint:
- `pair_probe`: node; request a correlated LOS Mesh capability response.
- `pair_invite`: node, confirm, confirm_password; start an invitation.
- `pair_accept`: id, confirm, confirm_password; accept an incoming invitation.
- `pair_confirm`: id, code, confirm, confirm_password; confirm the independently
  compared code. Both operators must confirm before saving the contact.
- `pair_cancel`: id; discard a provisional session without granting permissions.
- `peer_permissions`: node, allow_relay, confirm, confirm_password; explicitly
  change relay permission on an already verified contact.

Pairings expire after five minutes and are discarded on Manager restart.
Radio availability and a LOS Mesh response do not constitute authentication.

LOS Mesh TCP transport: `device` accepts literal RFC1918/ULA addresses only, with
an optional port (default 4403); DNS names, public/loopback/link-local addresses
and URL paths are rejected. The same value is returned as `app.device` and
`radio.device`. One bridge owns the active connection, including outside browser
sessions. Switching requires reauthentication and no pending transfers/previews;
a failed connection attempts to restore the previous configuration. No automatic
USB/TCP failover occurs. TCP uses keepalive, bounded I/O, heartbeat nonce zero and
reconnection with backoff; reconnecting does not authorize payments.
`radio.name` and `radio.short_name` optionally expose public user names from the
local NodeInfo. Pairing names use the remote NodeInfo long/short names as display
hints, never as proof of identity. Existing verified contacts are not renamed.

Mesh action `disconnect` requires an authenticated session, CSRF protection and `confirm`, but no password reauthentication, stops the bridge, preserves configuration/contacts and blocks while transfers or previews are pending. `install` reconnects the saved endpoint. Bare private IP TCP targets default to port 4403 and are saved with the explicit port.

## Bitcoin OP_RETURN (optional native app)

App ID: `opreturn`. The standard App Store install/start/stop/uninstall endpoints
persist `installed` and `enabled` in PostgreSQL. Installation enables the app;
navigation follows `installed`, including while stopped. Uninstallation hides
the page and preserves publication history. No container, daemon, broker action,
Core wallet, or external LND credential disclosure is involved.

All five endpoints require an authenticated session with login protection
enabled and the app both installed and running. Mutations use the normal CSRF
and same-origin checks. Production funding requires a synchronized, unlocked
Bitcoin **mainnet** LND wallet and confirmed spendable UTXOs, regardless of
whether its backend is managed Core, native Core, or remote Core.

```text
GET  /api/apps/opreturn/status
POST /api/apps/opreturn/preview
POST /api/apps/opreturn/publish
GET  /api/apps/opreturn/records
GET  /api/apps/opreturn/records/{id}
```

- Status: `{installed:true, enabled:true, ready:boolean, max_bytes:80, max_sat_per_vbyte:1000}`.
- Preview body: `{text:string, sat_per_vbyte:integer}`. Accepts 1–80 encoded UTF-8
  bytes of printable text, rejects controls/NUL, and bounds fee rates to 1–1000
  sat/vB. Constructs exactly one canonical, zero-sat `OP_RETURN` output, funds
  through WalletKit, inspects inputs/change, and releases every returned lease
  with a fresh cleanup context before responding. No transaction is published.
- Preview response: `{preview_id, expires_at, max_fee_sat, text, payload_hex,
  byte_count, selected_input_count, selected_input_sat, estimated_vbytes,
  sat_per_vbyte, fee_sat, total_debit_sat}`. `max_fee_sat` is exactly the displayed
  fee; debit is the fee because all other value returns to wallet change.
  Preview expires after three minutes, is bound to the authenticated session,
  payload hash and fee rate, and is replaced by a new preview from that session.
- Before publishing, call `POST /api/auth/reauth` with
  `{password:string, scope:"opreturn_publish"}`. Publish body:
  `{preview_id:string, idempotency_key:string, confirm_publication:true}`.
  Idempotency keys must contain 16–128 bytes. A preview can fund a publication
  only once. Reusing the same session/key/preview returns its existing record;
  rebinding a key is rejected. Fresh reauthentication is required on retries too.
- Publish rebuilds/funds, rejects any fee above the approved maximum, finalizes
  through WalletKit, verifies the complete transaction skeleton, durably stores
  the deterministic TXID, then publishes through LND. Labels contain only the
  `lightningos:opreturn:` prefix and record ID. Pre-broadcast failures release
  leases. Funding/preview conflicts return 409, missing reauth 403, unavailable
  app 503, and missing login 401.
- Publish/detail return `{id, quote, state, txid, confirmations, block_height,
  created_at}`, where `quote` contains the preview transaction fields (without
  its capability/expiry). List returns the latest 100 such records. States:
  `preparing`, `unknown`, `broadcast`, `confirmed`, `failed`. HTTP 202 may return
  the known transaction snapshot if the final persistence read is unavailable.
  Always inspect `state`; HTTP success alone does not imply confirmation.
- One publication can be in flight for the entire app. A durable `unknown`
  outcome blocks replacements across sessions/restarts. GET/history and a
  bounded 30-second in-process worker reconcile the known TXID; neither
  rebroadcasts nor funds a replacement. An unresolved TXID requires operator
  investigation, not a new idempotency key. Preparations interrupted before
  the durable TXID barrier become failed after three minutes; consumed previews
  remain consumed. WalletKit's lease expiry also bounds locks after process death.
- Audit events cover preview, publish attempt, broadcast success/failure and
  confirmation. Metadata contains payload hash, byte count, TXID, fee and result,
  never plaintext. Text is stored locally in PostgreSQL preview/history records;
  expired unused previews are pruned. Confirmation tracking continues after
  uninstall, but app routes remain inaccessible until reinstalled and running.

Broadcast content enters the blockchain only when a miner confirms the
transaction. Confirmed data is public, permanent and cannot be edited/deleted.
The UI explicitly confirms this and the fee, shows exact text/hex, supports
economy/normal/fast/manual fee selection, and makes each TXID a clickable link.
Links prefer a running locally installed Mempool, with an explicitly labeled
`mempool.space (external)` fallback. Explorer navigation happens only on click,
in a new tab without a referrer; the app does not fetch external TXID lookups
automatically. The separate copy-TXID action remains available.

LOS Mesh status: `radio.last_error_code` and `radio.last_error_at` optionally expose the last correlated Meshtastic routing failure code and UTC timestamp. They contain no invoice or transaction payload and do not change payment approval state.
# LOS Mesh diagnostics additions (0.5.28)

`GET /api/apps/los-mesh/status` adds optional node `snr`, `hops_away`, and
`metrics` (`battery`, `channel_utilization`, `air_util_tx`, `time`). Zero is a
valid reported value; absent values are omitted. `time=0` means unknown sample
time, including cached NodeInfo device metrics. `radio.metrics` describes the
local radio only. Battery greater than 100 indicates external power.

Peers add nullable `last_response`: most recent authenticated LOS packet observed
by Manager, persisted at most once per 30 seconds. Discovery probes alone do not
update this field. It is neither proof of current reachability nor relay authority.

History adds nullable `updated`, `send_attempts`, `bridge_accepted`, `last_error`
and `operation`. Attempts and bridge acceptance count submissions, including
retries, not unique packets or RF acknowledgements. Error codes are
`bridge_unavailable` and `no_los_confirmation`; the existing radio diagnostic
retains firmware errors separately. Old rows retain unknown `updated` and zero
counters. Pending requests have stable ID ordering.


## LOS Mesh linked workflow additions (0.5.28)

`GET /api/apps/los-mesh/status`: peers add `correlated_replies` (short-lived authenticated capability); history adds optional `request_id`, `response_id`, and boolean `can_retry`. New states `responding` and `answered` describe response progress, not settlement.

`POST /api/apps/los-mesh/action`: `preview` and `invoice` accept optional `request_id` referencing a pending request from the same peer. Kind, amount, address and expiry must match; arbitrary raw transaction replies cannot bypass those terms. The subsequent `send` uses the request binding stored in its owner-bound preview. Successful response enqueue removes the original preparation action. Unlinked calls keep their previous contract.

Action `retry` accepts `id`, `confirm: true`, and `confirm_password`; it requires fresh Mesh reauthentication. Only paused, unexpired in-memory transmissions with fewer than two resumptions are eligible. The operation never creates a new invoice or wallet transaction. Clients should render the action only when `can_retry` is true, while the server rechecks eligibility.

## AutoFee policy exposure observations (0.5.34)

`GET /api/lnops/autofee/exposures` is an authenticated, read-only diagnostic.
It does not change the existing `/autofee/outcomes` 24-hour measurements or feed
AutoFee, the interlock, or Sovereign decisions.

Parameters: required `channel_point`; optional RFC3339 `since` and `until`
(default: the 24 hours ending now); `limit` from 1 to 200 (default 100).
Require `since < until <= now`, spanning at most 24 hours. When only `until` is
supplied, `since` defaults to 24 hours before it. Invalid parameters return 400.
Disabled/unavailable observation or a query timeout returns 503, never zero
activity masquerading as a successful measurement.

Response: `channel_point`, `since`, `until`, `measured_at`,
`sample_interval_seconds` (300), `items` newest first, `next_until` (nullable),
and `limitations`. To page backwards, reuse `since` and pass `next_until` as
`until`. A non-null cursor can yield an empty final page.

Each item describes a complete `[start,end)` interval between consecutive local
observations, with `duration_seconds`, `before`, `after`, `confidence`, `flags`,
`applications`, `activity`, and nullable `policy_activity`. Intervals crossing
`since` or `until` are not clipped or extrapolated. No historical backfill is
invented from old outcomes. Absence of intervals means absent coverage.

- Snapshots include acquisition `started_at`, `observed_at`, observer `session`,
  cumulative observation `loss`, channel point, **string** `channel_id`, local
  and unsettled balance in sats, active/local-disabled status and nullable
  `fees` (`base_msat`, `rate_ppm`, `inbound_base_msat`, `inbound_rate_ppm`).
  Zero fees are valid; missing policies are null. Local-disabled status uses
  LND's local channel status flags, not a remote gossip propagation claim.
- `applications` contains Manager RPC attempts overlapping the interval or
  its initial acquisition: start/end time, `source`, requested policy,
  `acknowledged` and `failed_updates`. The request includes the final values
  submitted after any contractual cap, not the evaluator's preliminary target.
  Acknowledgement is not read-back or propagation proof. Timeouts/partial
  failures remain uncertain. Calculated decisions remain in `/autofee/results`.
  From 0.5.35, optional `failure_reasons` contains bounded counts keyed by
  `unknown`, `pending`, `not_found`, `internal`, and `invalid_parameter`.
  No raw daemon error text is included. Legacy records lack the reason counts.
  The policy wrapper now returns an error for any `FailedUpdates`, including
  partial global failure; already applied channels are not rolled back.
- `activity` contains `forward_count`, `forward_amount_msat`,
  `forward_fee_msat`, `incoming_forward_count`, and `rebalance_count`.
  Incoming/assisted activity adds no revenue to the outgoing fee sum.
  Successful rebalances in either channel role are flagged. Zero-fee forwards
  count as movement. Adjacent intervals never count the same forward twice
  within this channel's exposure series.
- `confidence=sampled` means matching observed fees, continuous observer
  session, no recorded loss/gap, and no overlapping recorded application.
  `policy_activity` then contains the sampled interval's activity, **not a
  causal reward or proof that no external change occurred between samples**.
  It is null with `confidence=unknown` for changed/missing policies, restart,
  observation loss, gaps over ten minutes, identity changes or overlapping
  applications. Flags also mark manual intervention, inbound/outgoing changes,
  liquidity changes, unavailable observations and incoming/rebalance movement.

Reads use a consistent database snapshot and a five-second timeout. Immutable
source observations make reconstruction repeatable; metrics can change when
late notifications/applications arrive. Completed application events are
drained before publishing samples; in-flight RPCs or external tools can still
become visible later. FeeReport/ListChannels acquisition is not atomic, and
propagation, HTLC-level policy acceptance and changes between samples remain
unobserved. Reported fees are local observations, not reconstructed exact
application boundaries.

The independent observer uses two batched read-only LND RPCs every five minutes,
records at most 256 queued application observations without blocking policy
RPCs, and retains diagnostic rows for 30 days with bounded cleanup. Migration
is additive; old outcomes remain untouched. Set the manager environment
`LIGHTNINGOS_AUTOFEE_EXPOSURE_ENABLED=0` before restart to disable this observer.
Existing fee/job behavior is unchanged; diagnostic tables can remain in place
through rollback. See [the measurement contract](AUTOFEE_EXPOSURE.md).

## Insights and recommendations (0.5.53 Beta, experimental)

These authenticated routes recommend actions; they do not execute swaps,
payments, channel operations or automation configuration changes. Mutating
requests retain the standard session/CSRF checks when login is enabled.

- `GET /api/lnops/insights`: returns `computed_at`, `sources`, `node`,
  `summary`, `scorecard` and `items`. `node.ready` remains false and no rules
  run until seven full days of ranking history have been observed. Thresholds
  adapt to node size/liquidity. Unavailable sources are reported separately.
- `POST /api/lnops/insights/recompute`: forces recomputation and returns the
  same payload. No financial action is executed.
- Since 0.5.57, items may have `kind: "desconto_entrada"`, rule `R8`, and
  `invalidate_when: "inbound_discount_set_or_refilled"`. This advisory identifies
  productive depleted sinks without an inbound discount when AutoFee will not
  apply one (inbound passive disabled or channel fees pinned). Evidence can
  include `inbound_fee_ppm` and `inbound_discount_suggested_ppm`; suggestions are
  estimates, not an applied policy. Unknown AutoFee configuration suppresses R8.
- `POST /api/lnops/insights/{id}/status`: accepts
  `{"status":"open"|"dismissed"|"done","reason":"..."}` and returns
  `{"ok":true}`. A dismissed item requires `later`, `disagree` or
  `done_manually`; other statuses ignore the reason. Invalid values return
  400, an unknown recommendation returns 404. `later` snoozes for 24 hours;
  `done` hides the recommendation for seven days if the condition persists.
- `GET /api/lnops/insights/outcomes`: returns the measured-results scorecard
  and recent before/after outcomes. Decisions marked done or dismissed
  (except `later`) record a seven-day baseline; an hourly job measures the
  following seven days. Reopening or snoozing cancels a pending measurement.
  A measurement-bookkeeping failure does not undo an already saved decision.

Service initialization failures return 503; computation/storage failures may
return 500. Result estimates and rule verdicts are experimental, not guaranteed
profit or proof of causality. Prefilled shortcuts still require review and
confirmation on the destination screen. See `insights_handlers.go`,
`insights_service.go`, `insights_outcomes.go` and the typed helpers in `api.ts`.


### USDC Treasury

The native App Store runtime requires Linux amd64, the provisioned Treasury
bundle and LightningOS login protection. App lifecycle uses app ID
`stablecoin-treasury`. The Manager serves the restricted browser wallet at
`/apps/stablecoin-treasury/signer`.

- `GET /api/apps/stablecoin-treasury/status` returns available balances, public wallet address, saved Lightning recipient and recent orders.
- `POST /api/apps/stablecoin-treasury/breez-key` accepts `api_key` and `confirm_password`. The encrypted key is omitted from responses.
- `POST /api/apps/stablecoin-treasury/wallet` accepts the public `wallet` and `confirm_password`.
- `POST /api/apps/stablecoin-treasury/quote` accepts `direction`, `amount` in millionths of USDC in either direction, and `lightning_address` for the return. It returns debit, estimated credit, costs, expiry and a market comparison when available.
- `POST /api/apps/stablecoin-treasury/prepare` accepts `quote_id` and refreshes the unsigned Solana transaction if its costs still match.
- `POST /api/apps/stablecoin-treasury/execute` accepts `quote_id` and `confirm_password` for Lightning debit, or `quote_id` and the `signed` transaction for Solana debit. The session-bound quote funds at most one order. HTTP 202 returns an order for reconciliation.

## Disposable regtest PQSB experiment

The authenticated opt-in lab panel exposes `GET /api/onchain/pqsb` (vault list), `POST /api/onchain/pqsb/prepare` (one confirmed source outpoint in `source`), and `POST /api/onchain/pqsb/return` (`source` and fresh `confirm_password`). Each vault exposes its source, deposit and internal return addresses, return fee and available on-chain receipts. Deposits use the existing selected-input wallet send and financial intent. See [lab setup and recovery](../scripts/regtest-lab/PQSB.md).

## Opt-in mainnet PQSB custody

All routes under `/api/onchain/pqsb-custody` require a login-protected node. GET `/setup` reports `active`, `legacy` and `supported`. POST `/activate` accepts a public age `recipient`, its base64 scrypt-encrypted `identity`, and fresh `confirm_password`. Activation self-tests the bundled signer and refuses to overwrite an existing setup. Operational routes require an active or legacy configuration. The inventory GET returns public receipts, chain status and the active preparation. POST `/prepare` takes `source`, `sat_per_vbyte`, `return_sat_per_vbyte` and a fresh `confirm_password`; HTTP 202 means signing is running. GET `/{source}/backup` downloads the per-vault password backup JSON (`backup_format: los-pqsb-1`) or the original age ciphertext for a legacy vault. POST `/{source}/verify` checks the decrypted archive's `proof`. The wallet send uses one selected input, a sweep, and the `pqsb-v1:{source}` label with the normal financial intent. POST `/{source}/return` requires fresh `confirm_password` and publishes only the pre-signed return. See [mainnet installation and independent recovery](PQSB_MAINNET.md).
