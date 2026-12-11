// Package pqsb provides the release-pinned signer without root installation.
package pqsb

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"embed"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"filippo.io/age"
)

//go:embed assets/* vault.py
var files embed.FS

func Available() bool {
	_, err := files.Open("assets/linux-" + runtime.GOARCH + ".tgz")
	return runtime.GOOS == "linux" && err == nil
}

// Encrypt is a private child-process entry point. Only a public recipient is
// passed as an argument. The plaintext flows through pipes, never argv.
func Encrypt(recipient string) error {
	var r age.Recipient
	var err error
	if strings.HasPrefix(recipient, "age1pq1") {
		r, err = age.ParseHybridRecipient(recipient)
	} else {
		r, err = age.ParseX25519Recipient(recipient)
	}
	if err != nil {
		return err
	}
	w, err := age.Encrypt(os.Stdout, r)
	if err != nil {
		return err
	}
	if _, err = io.Copy(w, os.Stdin); err != nil {
		return err
	}
	return w.Close()
}

func Run(ctx context.Context, root, action string, input []byte) error {
	if !Available() {
		return errors.New("bundled signer unavailable for this architecture")
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(root, "runtime-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	put := func(name string, mode os.FileMode, r io.Reader) error {
		if !filepath.IsLocal(name) {
			return errors.New("invalid signer asset")
		}
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, r)
		closeErr := f.Close()
		if err != nil {
			return err
		}
		return closeErr
	}
	src, err := files.ReadFile("assets/engine.zip")
	if err != nil {
		return err
	}
	z, err := zip.NewReader(bytes.NewReader(src), int64(len(src)))
	if err != nil {
		return err
	}
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			return err
		}
		err = put(f.Name, 0600, r)
		r.Close()
		if err != nil {
			return err
		}
	}
	native, err := files.ReadFile("assets/linux-" + runtime.GOARCH + ".tgz")
	if err != nil {
		return err
	}
	gz, err := gzip.NewReader(bytes.NewReader(native))
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	cpu, _ := os.ReadFile("/proc/cpuinfo")
	flags := " " + strings.Join(strings.Fields(string(cpu)), " ") + " "
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := "solver/" + h.Name
		switch h.Name {
		case "qsb_verify":
			name = "verifier/target/release/qsb_verify"
		case "search_cpu":
		case "search_armsha_cpu":
			if !strings.Contains(flags, " sha2 ") {
				continue
			}
		case "search_shani_cpu":
			if !strings.Contains(flags, " sha_ni ") {
				continue
			}
		default:
			return errors.New("unknown signer asset")
		}
		if err = put(name, 0700, tr); err != nil {
			return err
		}
	}
	adapter, err := files.ReadFile("vault.py")
	if err != nil {
		return err
	}
	if err = put("vault.py", 0600, bytes.NewReader(adapter)); err != nil {
		return err
	}
	manager, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/python3", "-I", filepath.Join(dir, "vault.py"), action)
	cmd.Env = append(os.Environ(), "LOS_PQSB_ENGINE="+dir, "LOS_PQSB_MANAGER="+manager)
	cmd.Stdin = bytes.NewReader(input)
	return cmd.Run()
}
