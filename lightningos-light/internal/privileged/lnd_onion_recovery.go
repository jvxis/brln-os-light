package privileged

import (
	"context"
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

//go:embed assets/lnd-onion.py
var lndOnionHelper string

const (
	lndOnionHelperPath    = "/usr/local/libexec/lightningos-lnd-onion"
	lndOnionDropIn        = "/etc/systemd/system/lnd.service.d/50-lightningos-onion.conf"
	lndOnionDropInContent = "[Service]\nExecStartPre=-+/usr/local/libexec/lightningos-lnd-onion release\n"

	defaultSystemdUnitDirectory = "/etc/systemd/system"
	torOnionDropInName          = "50-lightningos-lnd-onion.conf"
	// Runs after every Tor start (apt upgrade, manual restart, the LOS Tor
	// upgrade). Tor drops the onion LND registered over the old control
	// connection; the helper re-adds the same v3 identity without restarting
	// LND. "-" never fails Tor's start, "+" runs outside Tor's sandbox so the
	// helper can read LND's configuration and Tor's control cookie.
	torOnionDropInContent = "[Service]\nExecStartPost=-+/usr/local/libexec/lightningos-lnd-onion recover\n"

	// The helper is larger than the 16 KiB system-integration units.
	lndOnionHelperMaxSize = 64 * 1024
)

// torOnionUnits lists the Tor daemon units in preference order. On Debian and
// Ubuntu tor.service is a oneshot wrapper and tor@default.service runs the
// daemon, so the start hook must live on the instance.
var torOnionUnits = []string{"tor@default.service", "tor.service"}

type lndOnionRecoveryFile struct {
	path    string
	content string
	mode    os.FileMode
	limit   int64
}

// reconcileLNDOnionRecovery installs the onion recovery helper, LND's release
// hook and the Tor start hook. Before 0.5.62 they were installed only by the
// LOS Tor upgrade and by installers, and recovery ran only inside that upgrade:
// any other Tor restart left LND unreachable over Tor until LND restarted.
// It reports whether the Tor start hook is in place.
func (manager *NativeSystemIntegrationsManager) reconcileLNDOnionRecovery(ctx context.Context) (changed bool, torHooked bool, err error) {
	files := []lndOnionRecoveryFile{
		{path: manager.Paths.LNDOnionHelper, content: lndOnionHelper, mode: 0o755, limit: lndOnionHelperMaxSize},
		{path: manager.Paths.LNDOnionDropIn, content: lndOnionDropInContent, mode: 0o644, limit: 16 * 1024},
	}
	unit := manager.torDaemonUnit(ctx)
	if unit != "" {
		files = append(files, lndOnionRecoveryFile{
			path:    filepath.Join(manager.Paths.SystemdUnitDirectory, unit+".d", torOnionDropInName),
			content: torOnionDropInContent,
			mode:    0o644,
			limit:   16 * 1024,
		})
	}
	for _, file := range files {
		current, err := integrationFileMatchesLimit(file.path, []byte(file.content), file.mode, file.limit)
		if err != nil {
			return false, false, err
		}
		if current {
			continue
		}
		if err := ensureDirectoryTreeNoSymlink(filepath.Dir(file.path), 0755); err != nil {
			return false, false, errors.New("LND onion recovery directory is unsafe")
		}
		if err := refuseNonRegularDestination(file.path); err != nil {
			return false, false, err
		}
		if err := writeAtomicRegularFile(file.path, []byte(file.content), file.mode); err != nil {
			return false, false, errors.New("LND onion recovery installation failed")
		}
		if err := validateSystemIntegrationFile(file.path, file.mode); err != nil {
			return false, false, errors.New("LND onion recovery installation is unsafe")
		}
		changed = true
	}
	return changed, unit != "", nil
}

// torDaemonUnit returns the loaded unit that runs the Tor daemon, or "" when
// Tor is not installed as a systemd service. An unknown state is treated as
// absent: the onion hook is optional and must not block other integrations.
func (manager *NativeSystemIntegrationsManager) torDaemonUnit(ctx context.Context) string {
	for _, unit := range torOnionUnits {
		output, err := manager.Runner.Run(ctx, systemctlPath, "show", "--property=LoadState", "--value", unit)
		if err == nil && strings.TrimSpace(output) == "loaded" {
			return unit
		}
	}
	return ""
}

// recoverLNDOnion repairs a node whose onion is already missing because Tor
// restarted before this release. The helper only re-adds LND's own advertised
// v3 identity, never restarts LND and skips when LND is stopped, so a warning
// never fails the reconciliation. It runs outside the broker's sandbox, which
// hides /home and /root where existing nodes may keep LND.
func (manager *NativeSystemIntegrationsManager) recoverLNDOnion(ctx context.Context) {
	_, _ = manager.Runner.Run(ctx, systemdRunPath, "--wait", "--pipe", "--collect",
		"--unit=lightningos-lnd-onion-recover", manager.Paths.LNDOnionHelper, "recover")
}
