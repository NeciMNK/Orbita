package updater

// This file installs a release. The order of the steps matters: everything that can fail for an
// ordinary reason, i.e. permissions, downloads, checksums and unpacking, happens before the first
// file of the installation is touched. What remains are renames, which are undone on failure.

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Names of the release assets, a contract with .github/workflows/release.yml.
const (
	checksumsAsset = "SHA256SUMS"
	frontendAsset  = "frontend-dist.tar.gz"
)

// Limits that a real release stays far below. They keep a wrong file from filling the disk.
const (
	maxChecksumBytes = 64 << 10
	maxBinaryBytes   = 256 << 20
	maxFrontendBytes = 64 << 20
	maxUnpackedBytes = 256 << 20
	maxUnpackedFiles = 10_000
)

// StatusApplied is the Result.Status of a successful installation.
const StatusApplied = "applied_restart_required"

// backupSuffix marks the version that an update has replaced.
const backupSuffix = ".prev"

// Result is the SystemUpdateResult schema of api/openapi.yaml, except for the restart.
type Result struct {
	Status          string `json:"status"`
	PreviousVersion string `json:"previous_version"`
	Version         string `json:"version"`
}

func binaryAsset() string { return "orbita-panel-linux-" + runtime.GOARCH }

// Apply installs the latest release if it is newer than the running version. The running process
// keeps using the old one until it is restarted. After an error the installation is unchanged.
func (m *Manager) Apply(ctx context.Context) (Result, error) {
	if !m.applyMu.TryLock() {
		return Result{}, ErrBusy
	}
	defer m.applyMu.Unlock()
	if m.Status().RestartRequired {
		// Another round would replace the backup of the running version by the new one.
		return Result{}, ErrRestartRequired
	}
	if m.goos != "linux" {
		return Result{}, ErrUnsupported
	}
	if err := m.checkWritable(); err != nil {
		return Result{}, err
	}
	// Asks again instead of using the cached release, which may have been replaced since.
	found, status, err := m.check(ctx)
	if err != nil {
		return Result{}, err
	}
	if !status.UpdateAvailable {
		return Result{}, ErrNoUpdate
	}

	tmp := filepath.Join(m.opts.DataDir, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return Result{}, err
	}
	work, err := os.MkdirTemp(tmp, "update-*")
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = os.RemoveAll(work) }()

	binary, frontend, err := m.download(ctx, found, work)
	if err != nil {
		return Result{}, err
	}
	if err := m.install(ctx, binary, frontend); err != nil {
		return Result{}, err
	}

	m.mu.Lock()
	m.status.RestartRequired = true
	m.mu.Unlock()
	m.opts.Logger.Info("update installed, restart required", "from", m.opts.CurrentVersion, "to", found.TagName)
	return Result{Status: StatusApplied, PreviousVersion: m.opts.CurrentVersion, Version: found.TagName}, nil
}

// checkWritable tries what install needs: creating files next to the targets.
func (m *Manager) checkWritable() error {
	dirs := []string{filepath.Dir(m.opts.BinaryPath)}
	if m.opts.StaticDir != "" {
		dirs = append(dirs, filepath.Dir(m.opts.StaticDir))
	}
	for _, dir := range dirs {
		probe, err := os.CreateTemp(dir, ".orbita-probe-*")
		if err != nil {
			m.opts.Logger.Warn("the panel cannot update itself", "dir", dir, "error", err)
			return ErrNotWritable
		}
		_ = probe.Close()
		_ = os.Remove(probe.Name())
	}
	return nil
}

// download fetches and verifies the assets and returns their paths below dir. The path of the
// web UI is empty if the panel serves none.
func (m *Manager) download(ctx context.Context, from release, dir string) (binary, frontend string, err error) {
	url, err := from.assetURL(checksumsAsset)
	if err != nil {
		return "", "", err
	}
	body, err := m.get(ctx, url, "application/octet-stream")
	if err != nil {
		return "", "", fmt.Errorf("download %s: %w", checksumsAsset, err)
	}
	sums, err := readLimited(body, maxChecksumBytes)
	_ = body.Close()
	if err != nil {
		return "", "", fmt.Errorf("download %s: %w", checksumsAsset, err)
	}

	fetch := func(name string, limit int64) (string, error) {
		// Before the download, which would be useless without a checksum.
		want, err := checksumOf(sums, name)
		if err != nil {
			return "", err
		}
		url, err := from.assetURL(name)
		if err != nil {
			return "", err
		}
		path := filepath.Join(dir, name)
		got, err := m.fetchFile(ctx, url, path, limit)
		if err != nil {
			return "", fmt.Errorf("download %s: %w", name, err)
		}
		if got != want {
			return "", fmt.Errorf("%w: %s does not match %s", ErrChecksum, name, checksumsAsset)
		}
		return path, nil
	}
	if binary, err = fetch(binaryAsset(), maxBinaryBytes); err != nil {
		return "", "", err
	}
	if m.opts.StaticDir != "" {
		if frontend, err = fetch(frontendAsset, maxFrontendBytes); err != nil {
			return "", "", err
		}
	}
	return binary, frontend, nil
}

// fetchFile stores a download and returns its SHA-256.
func (m *Manager) fetchFile(ctx context.Context, url, path string, limit int64) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	body, err := m.get(ctx, url, "application/octet-stream")
	if err != nil {
		return sum, err
	}
	defer func() { _ = body.Close() }()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return sum, err
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(body, limit+1))
	if err == nil && n > limit {
		err = fmt.Errorf("larger than %d bytes", limit)
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return sum, err
	}
	copy(sum[:], hash.Sum(nil))
	return sum, nil
}

// checksumOf finds a file in the output of sha256sum, whose lines are the digest, a space, a
// space or an asterisk, and the name.
func checksumOf(sums []byte, name string) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	found := false
	lines := bufio.NewScanner(bytes.NewReader(sums))
	for lines.Scan() {
		digest, file, ok := strings.Cut(lines.Text(), " ")
		if !ok || len(file) < 2 || file[1:] != name {
			continue
		}
		data, err := hex.DecodeString(digest)
		// Two entries leave open which one is right.
		if err != nil || len(data) != len(sum) || found {
			return sum, fmt.Errorf("%w: %s has no usable entry for %s", ErrChecksum, checksumsAsset, name)
		}
		copy(sum[:], data)
		found = true
	}
	if err := lines.Err(); err != nil || !found {
		return sum, fmt.Errorf("%w: %s has no usable entry for %s", ErrChecksum, checksumsAsset, name)
	}
	return sum, nil
}

// install stages both parts next to their targets, because a rename is atomic only within one file
// system and the data directory may be on another one. Then it swaps them.
func (m *Manager) install(ctx context.Context, binary, frontend string) error {
	stagedBinary, err := stageBinary(binary, filepath.Dir(m.opts.BinaryPath))
	if err != nil {
		return fmt.Errorf("prepare the binary: %w", err)
	}
	defer func() { _ = os.Remove(stagedBinary) }() // does nothing after the swap
	stagedStatic := ""
	if frontend != "" {
		if stagedStatic, err = os.MkdirTemp(filepath.Dir(m.opts.StaticDir), ".orbita-ui-*"); err != nil {
			return fmt.Errorf("prepare the web UI: %w", err)
		}
		defer func() { _ = os.RemoveAll(stagedStatic) }()
		if err := unpack(frontend, stagedStatic); err != nil {
			return fmt.Errorf("prepare the web UI: %w", err)
		}
	}
	// The last chance to stop. The renames below must not be interrupted halfway.
	if err := ctx.Err(); err != nil {
		return err
	}

	// The binary comes last, since its rename completes the update: a crash before it leaves the
	// old binary, which starts with either web UI.
	undo := func() error { return nil }
	if stagedStatic != "" {
		if undo, err = swapDir(stagedStatic, m.opts.StaticDir); err != nil {
			return fmt.Errorf("replace the web UI: %w", err)
		}
	}
	if err := swapFile(stagedBinary, m.opts.BinaryPath); err != nil {
		return errors.Join(fmt.Errorf("replace the binary: %w", err), undo())
	}
	return nil
}

// stageBinary copies the binary into dir, flushed to disk and executable.
func stageBinary(source, dir string) (string, error) {
	staged, err := os.CreateTemp(dir, ".orbita-panel-*")
	if err != nil {
		return "", err
	}
	if err := copyInto(staged, source, 0o755); err != nil {
		_ = os.Remove(staged.Name())
		return "", err
	}
	return staged.Name(), nil
}

// copyInto fills and closes target.
func copyInto(target *os.File, source string, perm fs.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return errors.Join(err, target.Close())
	}
	defer func() { _ = in.Close() }()
	_, err = io.Copy(target, in)
	if err == nil {
		err = target.Chmod(perm)
	}
	if err == nil {
		// Before the rename: otherwise a power failure could leave an empty binary.
		err = target.Sync()
	}
	return errors.Join(err, target.Close())
}

// swapFile renames staged over target and keeps the old content as a backup. The target exists at
// every moment, so that systemd can start the panel even after a crash in between.
func swapFile(staged, target string) error {
	backup := target + backupSuffix
	if err := os.Remove(backup); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// A second name for the same file. Some file systems have no hard links.
	if err := os.Link(target, backup); err != nil {
		file, err := os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
		if err != nil {
			return err
		}
		if err := copyInto(file, target, 0o755); err != nil {
			return err
		}
	}
	return os.Rename(staged, target)
}

// swapDir puts staged in the place of target and keeps the old directory as a backup. The returned
// function reverses that. Directories cannot be replaced in one step, so there is a short moment
// without the target; the running panel does not notice, because it keeps the old one open.
func swapDir(staged, target string) (undo func() error, err error) {
	backup := target + backupSuffix
	if err := os.RemoveAll(backup); err != nil {
		return nil, err
	}
	if err := os.Rename(target, backup); err != nil {
		return nil, err
	}
	if err := os.Rename(staged, target); err != nil {
		return nil, errors.Join(err, os.Rename(backup, target))
	}
	return func() error {
		return errors.Join(os.Rename(target, staged), os.Rename(backup, target))
	}, nil
}

// unpack extracts the web UI into the existing, empty directory dir. It accepts only directories
// and regular files with paths inside of dir. Without links in the archive, no path can lead out.
func unpack(archive, dir string) error {
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	// MkdirTemp creates private directories, but a web server may read the UI, too.
	if err := os.Chmod(dir, 0o755); err != nil {
		return err
	}
	remaining := int64(maxUnpackedBytes)
	entries := tar.NewReader(compressed)
	for count := 0; ; count++ {
		header, err := entries.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if count >= maxUnpackedFiles {
			return errors.New("the archive contains too many files")
		}
		name := filepath.FromSlash(header.Name)
		if !filepath.IsLocal(name) {
			return fmt.Errorf("the archive contains the unsafe path %q", header.Name)
		}
		path := filepath.Join(dir, name)
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(path, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if remaining -= header.Size; remaining < 0 {
				return errors.New("the archive is too large")
			}
			if err := unpackFile(entries, path); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the archive contains %q, which is neither a file nor a directory", header.Name)
		}
	}
	// The panel refuses to start without it.
	if info, err := os.Stat(filepath.Join(dir, "index.html")); err != nil || !info.Mode().IsRegular() {
		return errors.New("the archive contains no index.html")
	}
	return nil
}

func unpackFile(content io.Reader, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, content) // the tar reader ends at the size in the header
	return errors.Join(err, file.Close())
}
