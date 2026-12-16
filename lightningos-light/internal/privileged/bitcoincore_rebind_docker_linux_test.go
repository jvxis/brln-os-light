//go:build linux

package privileged

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lightningos-light/internal/appmanifest"
)

// Opt-in: uses the real catalog image, Docker project and host ports, but
// owns only temporary ext4 images and never loads another node's data.
func TestBitcoinCoreStorageRebindDockerGate(t *testing.T) {
	if os.Getenv("LIGHTNINGOS_BITCOIN_REBIND_DOCKER_GATE") != "1" {
		t.Skip("requires a marked disposable Linux/Docker lab")
	}
	if marker, err := os.ReadFile("/etc/los-regtest/LAB_ONLY"); err != nil ||
		strings.TrimSpace(string(marker)) != "LOS_REGTEST_ONLY" || os.Geteuid() != 0 {
		t.Fatal("requires root in the marked disposable lab")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	runner := &ExecCommandRunner{}
	// A short root keeps GnuPG's UNIX socket under the Linux path limit.
	privRoot, err := os.MkdirTemp("/tmp", "losbc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mustStorageSpace(t, os.RemoveAll(privRoot)) })
	apps := &ComposeAppManager{Runner: runner, AppsRoot: t.TempDir(), PrivilegedAppsRoot: privRoot}
	storage := &BitcoinCoreStorageManager{PrivilegedAppsRoot: privRoot, LegacyStorageIDPath: filepath.Join(t.TempDir(), "storage_id")}
	config := &BitcoinCoreConfigManager{PrivilegedAppsRoot: privRoot}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(apps.requireBitcoinCoreUninstalledForStorageRebind(ctx))
	state, err := apps.PrepareImage(ctx, appmanifest.BitcoinCoreID, appmanifest.BitcoinCoreImageNode, false)
	must(err)
	for state.Status != "ready" {
		if state.Status != "preparing" {
			t.Fatalf("official image verification/build ended with status %s", state.Status)
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(2 * time.Second):
		}
		state, err = apps.ImageStatus(ctx, appmanifest.BitcoinCoreID, appmanifest.BitcoinCoreImageNode)
		must(err)
	}
	t.Log("verified App Store image ready")

	// The native lab daemon owns two ZMQ ports needed by the catalog image.
	// systemd also stops its dependent test nodes. Restore exactly the lab
	// services that were active; no mainnet services are involved.
	const nativeBitcoin = "los-regtest-bitcoin.service"
	active, err := runner.Run(ctx, systemctlPath, "is-active", nativeBitcoin)
	if err == nil && strings.TrimSpace(active) == "active" {
		resume := []string{"start", nativeBitcoin}
		for _, node := range []string{"alice", "bob", "charlie", "ui-alice", "ui-bob", "ui-charlie"} {
			unit := "los-regtest-" + node + ".service"
			if out, err := runner.Run(ctx, systemctlPath, "is-active", unit); err == nil && strings.TrimSpace(out) == "active" {
				resume = append(resume, unit)
			}
		}
		t.Cleanup(func() {
			restore, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if _, err := runner.Run(restore, systemctlPath, resume...); err != nil {
				t.Errorf("restore lab services: %v", err)
			}
		})
		if _, err := runner.Run(ctx, systemctlPath, "stop", nativeBitcoin); err != nil {
			t.Fatal(err)
		}
	}

	mount := func(name string) (string, string) {
		t.Helper()
		path, err := os.MkdirTemp("/mnt", "los-bitcoin-docker-"+name+"-")
		must(err)
		t.Cleanup(func() { mustStorageSpace(t, os.Remove(path)) })
		image := filepath.Join(t.TempDir(), name+".ext4")
		f, err := os.OpenFile(image, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		must(err)
		must(f.Truncate(16 << 30))
		must(f.Close())
		if out, err := exec.CommandContext(ctx, "/usr/sbin/mkfs.ext4", "-q", "-F", image).CombinedOutput(); err != nil {
			t.Fatalf("format temporary volume: %v: %s", err, out)
		}
		if out, err := exec.CommandContext(ctx, "/usr/bin/mount", "-o", "loop,nosuid,nodev", image, path).CombinedOutput(); err != nil {
			t.Fatalf("mount temporary volume: %v: %s", err, out)
		}
		return path, image
	}
	unmount := func(path string) error {
		out, err := exec.Command("/usr/bin/umount", path).CombinedOutput()
		if err != nil {
			return fmt.Errorf("unmount %s: %w: %s", path, err, out)
		}
		return nil
	}
	diskA, _ := mount("a")
	t.Cleanup(func() { mustStorageSpace(t, unmount(diskA)) })
	diskB, _ := mount("b")
	mountedB := true
	t.Cleanup(func() {
		if mountedB {
			mustStorageSpace(t, unmount(diskB))
		}
	})
	wrongDisk, wrongImage := mount("wrong")
	must(unmount(wrongDisk))
	a, b := filepath.Join(diskA, "bitcoin"), filepath.Join(diskB, "bitcoin")
	// Mainnet chain parameters are needed by the real startup probe; disable
	// peer connections so the lab never syncs mainnet or uses a wallet.
	const configText = "server=1\nprinttoconsole=1\ndisablewallet=1\nlisten=0\nconnect=0\ndnsseed=0\nrpcbind=0.0.0.0:8332\nrpcallowip=127.0.0.1\nzmqpubrawblock=tcp://0.0.0.0:28332\nzmqpubrawtx=tcp://0.0.0.0:28333\n"
	started := false
	t.Cleanup(func() {
		if started {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := apps.Remove(cleanupCtx, appmanifest.BitcoinCoreID, false); err != nil {
				t.Errorf("remove owned Docker fixture: %v", err)
			}
		}
	})
	enroll := func(dir string, confirm bool) error {
		if !confirm {
			_, err := storage.Ensure(ctx, dir, false)
			return err
		}
		_, err := storage.ensure(ctx, dir, false, apps.requireBitcoinCoreUninstalledForStorageRebind)
		return err
	}
	install := func(dir string, confirm bool) {
		t.Helper()
		must(enroll(dir, confirm))
		_, err := config.Ensure(ctx, dir, configText, true, false)
		must(err)
		started = true
		must(apps.Lifecycle(ctx, appmanifest.BitcoinCoreID, AppLifecycleStart, false))
		runtime, found, err := apps.inspectBitcoinCoreCatalogRuntime(ctx)
		if err != nil || !found || !runtime.Running || runtime.DataDir != dir || runtime.ImageRef != appmanifest.BitcoinCoreImage {
			t.Fatalf("Bitcoin runtime does not match the selected volume or attested image: %v", err)
		}
	}
	remove := func() {
		t.Helper()
		must(apps.Remove(ctx, appmanifest.BitcoinCoreID, false))
		started = false
		must(apps.requireBitcoinCoreUninstalledForStorageRebind(ctx))
	}
	install(a, false)
	oldEntry, err := readBitcoinCoreEnrollment(storage.storageRoot())
	must(err)
	if err := enroll(b, true); !errors.Is(err, errBitcoinStorageRebindBlocked) {
		t.Fatalf("active container did not block the switch: %v", err)
	}
	// With both manifests absent, Docker's project inventory must still
	// refuse the switch; do not remove the live fixture's real manifests.
	orphanCheck := &ComposeAppManager{Runner: runner, AppsRoot: t.TempDir(), PrivilegedAppsRoot: t.TempDir()}
	if err := orphanCheck.requireBitcoinCoreUninstalledForStorageRebind(ctx); !errors.Is(err, errBitcoinStorageRebindBlocked) {
		t.Fatalf("Docker did not detect a remaining project container: %v", err)
	}
	remove()
	blocks := filepath.Join(a, "blocks", "blk00000.dat")
	oldBlocks, err := os.Stat(blocks)
	must(err)
	install(a, false)
	remove()
	t.Log("install, remove, and reinstall on the same ext4 volume passed")
	if err := enroll(b, false); !errors.Is(err, errBitcoinStorageTargetMismatch) {
		t.Fatalf("different disk accepted without confirmation: %v", err)
	}
	install(b, true)
	remove()
	newEntry, err := readBitcoinCoreEnrollment(storage.storageRoot())
	must(err)
	if newEntry.dataDir != b || newEntry.id == oldEntry.id {
		t.Fatal("the new volume does not have a separate enrollment")
	}
	remaining, err := os.Stat(blocks)
	must(err)
	if !os.SameFile(remaining, oldBlocks) || remaining.Size() != oldBlocks.Size() {
		t.Fatal("Bitcoin data changed on the old volume")
	}
	must(validateBitcoinCoreStorageMarker(a, oldEntry.id, true))
	must(unmount(diskB))
	mountedB = false
	if err := enroll(b, false); err == nil || !strings.Contains(err.Error(), "mounted non-root filesystem") {
		t.Fatalf("absent disk was not rejected as an unmounted volume: %v", err)
	}
	if out, err := exec.CommandContext(ctx, "/usr/bin/mount", "-o", "loop,nosuid,nodev", wrongImage, diskB).CombinedOutput(); err != nil {
		t.Fatalf("mount different volume: %v: %s", err, out)
	}
	mountedB = true
	must(os.Mkdir(b, 0750))
	if err := enroll(b, true); err == nil || !strings.Contains(err.Error(), "storage marker") {
		t.Fatalf("different disk at the same path was not rejected: %v", err)
	}
	if _, err := os.Stat(filepath.Join(b, appmanifest.BitcoinCoreStorageMarker)); !os.IsNotExist(err) {
		t.Fatalf("wrong volume received a marker: %v", err)
	}
	must(unmount(diskB))
	mountedB = false
	t.Log("confirmed switch, untouched old blockchain, absent volume and wrong volume passed")
}
