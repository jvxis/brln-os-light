//go:build linux

package privileged

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"lightningos-light/internal/appmanifest"
)

func TestBitcoinStorageRebindRequiresConfirmationAndPreservesOldVolume(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root and mount privileges")
	}
	mount := func(t *testing.T) string {
		t.Helper()
		path, err := os.MkdirTemp("/mnt", "los-bitcoin-rebind-")
		mustStorageSpace(t, err)
		t.Cleanup(func() { _ = os.Remove(path) })
		if err := unix.Mount("tmpfs", path, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "size=8m"); err != nil {
			if errors.Is(err, unix.EPERM) {
				t.Skip("mount capability is unavailable")
			}
			t.Fatal(err)
		}
		t.Cleanup(func() { mustStorageSpace(t, unix.Unmount(path, 0)) })
		return path
	}
	oldDir := filepath.Join(mount(t), "bitcoin")
	newMount := mount(t)
	newDir := filepath.Join(newMount, "bitcoin")
	manager := &BitcoinCoreStorageManager{
		PrivilegedAppsRoot: t.TempDir(), LegacyStorageIDPath: filepath.Join(t.TempDir(), "storage_id"), MinFreeKiB: 1,
	}
	ctx := context.Background()
	_, err := manager.Ensure(ctx, oldDir, false)
	mustStorageSpace(t, err)
	previous, err := readBitcoinCoreEnrollment(manager.storageRoot())
	mustStorageSpace(t, err)
	legacy := []byte(previous.id + "\n")
	mustStorageSpace(t, os.WriteFile(manager.legacyStorageIDPath(), legacy, 0600))
	chain := filepath.Join(oldDir, "blocks")
	mustStorageSpace(t, os.WriteFile(chain, []byte("old chain"), 0600))
	same, err := manager.Ensure(ctx, oldDir, false)
	if err != nil || same.Status != "ready" {
		t.Fatalf("same disk: %#v, %v", same, err)
	}
	runner := &composeRecordingRunner{}
	apps := &ComposeAppManager{Runner: runner, AppsRoot: t.TempDir(), PrivilegedAppsRoot: manager.PrivilegedAppsRoot}
	broker := testBroker(&recordingRunner{}, &recordingAudit{}, &recordingLocker{})
	broker.BitcoinStorage, broker.Apps = manager, apps
	ensure := func(dir string, confirm bool) Response {
		t.Helper()
		params, err := MarshalParams(BitcoinCoreStorageParams{DataDir: dir, ConfirmRebind: confirm})
		mustStorageSpace(t, err)
		return broker.Handle(ctx, Request{Version: ProtocolVersion, RequestID: "bitcoin_rebind_test", Operation: OperationBitcoinStorageEnsure, Params: params})
	}
	expectCode := func(resp Response, code string) {
		t.Helper()
		if resp.OK || resp.Error == nil || resp.Error.Code != code {
			t.Fatalf("want %s, got %+v", code, resp.Error)
		}
	}
	expectCode(ensure(newDir, false), ErrorCodeBitcoinStorageTargetMismatch)
	if _, err := os.Stat(newDir); !os.IsNotExist(err) {
		t.Fatalf("unconfirmed request touched selected directory: %v", err)
	}
	compose := filepath.Join(apps.AppsRoot, appmanifest.BitcoinCoreID, appmanifest.BitcoinCoreComposeFile)
	mustStorageSpace(t, os.MkdirAll(filepath.Dir(compose), 0750))
	mustStorageSpace(t, os.WriteFile(compose, []byte("installed"), 0600))
	expectCode(ensure(newDir, true), ErrorCodeBitcoinStorageRebindBlocked)
	mustStorageSpace(t, os.Remove(compose))
	expectCode(ensure(newMount+"-not-mounted/bitcoin", true), "bitcoin_storage_failed")
	runner.hook = func(_ string, args []string) (string, error, bool) {
		return "container-present", nil, true
	}
	expectCode(ensure(newDir, true), ErrorCodeBitcoinStorageRebindBlocked)
	runner.hook = func(_ string, args []string) (string, error, bool) {
		return "", errors.New("docker unavailable"), true
	}
	expectCode(ensure(newDir, true), ErrorCodeBitcoinStorageRebindBlocked)
	runner.hook = nil
	if got := ensure(newDir, true); !got.OK {
		t.Fatalf("confirmed change failed: %+v", got.Error)
	}
	selected, err := readBitcoinCoreEnrollment(manager.storageRoot())
	mustStorageSpace(t, err)
	if selected.dataDir != newDir || selected.id == previous.id || !selected.rebound {
		t.Fatal("new disk was not separately enrolled")
	}
	mustStorageSpace(t, validateBitcoinCoreStorageMarker(newDir, selected.id, true))
	mustStorageSpace(t, validateBitcoinCoreStorageMarker(oldDir, previous.id, true))
	for path, value := range map[string]string{chain: "old chain", manager.legacyStorageIDPath(): string(legacy)} {
		raw, err := os.ReadFile(path)
		mustStorageSpace(t, err)
		if string(raw) != value {
			t.Fatalf("changed preserved file %s", path)
		}
	}
	if got := ensure(newDir, true); !got.OK {
		t.Fatalf("retry on the selected volume failed: %+v", got.Error)
	}
	retry, err := readBitcoinCoreEnrollment(manager.storageRoot())
	mustStorageSpace(t, err)
	if retry != selected {
		t.Fatal("retry rotated the active storage identity")
	}
	wrongID := strings.Repeat("b", 48)
	mustStorageSpace(t, writeBitcoinCoreStorageMarker(newDir, wrongID))
	expectCode(ensure(newDir, true), "bitcoin_storage_failed")
	mustStorageSpace(t, validateBitcoinCoreStorageMarker(newDir, wrongID, true))
	mustStorageSpace(t, writeBitcoinCoreStorageMarker(newDir, selected.id))
	snapshot, _, err := apps.createBitcoinCoreExecutionSnapshot(ctx, false, false)
	mustStorageSpace(t, err)
	raw, err := os.ReadFile(snapshot.composePath)
	mustStorageSpace(t, err)
	if !strings.Contains(string(raw), newDir+":/home/bitcoin/.bitcoin") ||
		!strings.Contains(string(raw), "/storage-enrollment:/lightningos-expected-storage-id:ro") {
		t.Fatal("start does not bind the selected disk and its atomic enrollment")
	}
}
