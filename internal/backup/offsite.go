package backup

// This file copies snapshots to another machine. Both uploaders start an external program,
// which keeps an SSH implementation and its dependencies out of the panel.
//
// Snapshots contain credentials in clear text. Whoever can read the target can use them, so
// the target must be trusted, or a command must encrypt them first.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/NeciMNK/orbita/internal/protocol"
)

// uploadTimeout ends an upload that hangs, for which nobody waits.
const uploadTimeout = 15 * time.Minute

// OffsiteUploader copies the files of one snapshot to another place. Errors are logged, so
// they must not contain credentials. Implementations must stop when ctx ends.
type OffsiteUploader interface {
	Upload(ctx context.Context, files []string) error
}

// UploaderConfig selects an uploader. At most one of Command and SFTPURL may be set. The
// whole config stays inside the panel: no API response contains any part of it.
type UploaderConfig struct {
	// Command is a program and its arguments, separated by spaces. The paths of the snapshot
	// and of its checksum file are appended.
	Command string
	// SFTPURL is the target directory, such as sftp://user@backup.example.com:22/srv/orbita.
	// It must not contain a password, for which the sftp program has no safe way in.
	SFTPURL string
	// SFTPKeyFile is the private key for SFTPURL. If empty, sftp uses its own defaults.
	SFTPKeyFile string
	// SFTPKnownHosts is the file with the host key of the target; empty means the default.
	SFTPKnownHosts string
}

// NewUploader returns the configured uploader, or nil if there is none. Errors do not quote
// the config, which may contain credentials.
func NewUploader(c UploaderConfig) (OffsiteUploader, error) {
	command := strings.Fields(c.Command)
	switch {
	case len(command) > 0 && c.SFTPURL != "":
		return nil, errors.New("backup: choose either a command or an SFTP target")
	case len(command) > 0:
		return CommandUploader{Args: command}, nil
	case c.SFTPURL != "":
		return newSFTPUploader(c)
	}
	return nil, nil
}

// CommandUploader runs a program without a shell.
type CommandUploader struct {
	Args []string // program and arguments
}

// Upload implements OffsiteUploader.
func (u CommandUploader) Upload(ctx context.Context, files []string) error {
	return run(ctx, "", u.Args[0], append(slices.Clone(u.Args[1:]), files...)...)
}

// SFTPUploader uses the sftp program of OpenSSH, without a password prompt and with a strict
// check of the host key.
type SFTPUploader struct {
	target string // user@host
	dir    string // remote directory
	args   []string
}

var (
	sftpUserPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`)
	// sftpDirPattern contains no character with a meaning in an sftp batch file.
	sftpDirPattern = regexp.MustCompile(`^/[A-Za-z0-9._/-]*$`)
)

func newSFTPUploader(c UploaderConfig) (*SFTPUploader, error) {
	u, err := url.Parse(c.SFTPURL)
	if err != nil || u.Scheme != "sftp" || u.User == nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("backup: the SFTP target must look like sftp://user@host:port/directory")
	}
	if _, ok := u.User.Password(); ok {
		return nil, errors.New("backup: the SFTP target must not contain a password, use a key file")
	}
	host := u.Hostname()
	addr, addrErr := netip.ParseAddr(host)
	// The strict forms also keep a leading dash out, which sftp would take for an option.
	if !sftpUserPattern.MatchString(u.User.Username()) || addrErr != nil && !protocol.IsFQDN(host) ||
		!sftpDirPattern.MatchString(u.Path) {
		return nil, errors.New("backup: the SFTP target has an invalid user, host or directory")
	}
	if addrErr == nil && addr.Is6() {
		host = "[" + host + "]"
	}
	out := &SFTPUploader{target: u.User.Username() + "@" + host, dir: u.Path, args: []string{
		"-b", "-", // stops at the first error and never asks anything
		"-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "ConnectTimeout=30",
	}}
	if port := u.Port(); port != "" {
		if _, err := net.LookupPort("tcp", port); err != nil {
			return nil, errors.New("backup: the SFTP target has an invalid port")
		}
		out.args = append(out.args, "-P", port)
	}
	if c.SFTPKeyFile != "" {
		out.args = append(out.args, "-i", c.SFTPKeyFile, "-o", "IdentitiesOnly=yes")
	}
	if c.SFTPKnownHosts != "" {
		if strings.ContainsAny(c.SFTPKnownHosts, "\"\r\n") {
			return nil, errors.New("backup: the path of the known hosts file is invalid")
		}
		// Quoted, because this option takes a list separated by spaces.
		out.args = append(out.args, "-o", `UserKnownHostsFile="`+filepath.ToSlash(c.SFTPKnownHosts)+`"`)
	}
	return out, nil
}

// Upload implements OffsiteUploader.
func (u *SFTPUploader) Upload(ctx context.Context, files []string) error {
	batch, err := u.batch(files)
	if err != nil {
		return err
	}
	return run(ctx, batch, "sftp", append(slices.Clone(u.args), u.target)...)
}

// batch returns the sftp commands. Files get their final name only when they are complete, so
// that a broken connection leaves nothing that looks like a backup.
func (u *SFTPUploader) batch(files []string) (string, error) {
	var b strings.Builder
	for _, file := range files {
		if strings.ContainsAny(file, "\"\r\n") {
			return "", errors.New("the path of the backup directory cannot be used with sftp")
		}
		remote := path.Join(u.dir, filepath.Base(file))
		fmt.Fprintf(&b, "put \"%s\" \"%s.part\"\nrename \"%s.part\" \"%s\"\n", filepath.ToSlash(file), remote, remote, remote)
	}
	return b.String(), nil
}

// run starts a program. The error contains neither arguments nor output, as either may
// include credentials.
func run(ctx context.Context, stdin, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = uploadEnv(os.Environ())
	cmd.WaitDelay = 5 * time.Second // for children that keep running after a cancellation
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("the upload was stopped: %w", ctx.Err())
	case errors.As(err, &exit):
		return fmt.Errorf("the upload program ended with status %d", exit.ExitCode())
	}
	return errors.New("the upload program could not be started")
}

// uploadEnv removes the settings of the panel from the environment. They include the admin
// password and API tokens, which an upload program does not need.
func uploadEnv(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
		name := strings.ToUpper(entry)
		return strings.HasPrefix(name, "ORBITA_") || strings.HasPrefix(name, "DATABASE_URL=")
	})
}

// startUpload copies a snapshot in the background, if an uploader is configured.
func (m *Manager) startUpload(id string) {
	if m.opts.Uploader == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	st := m.status[id]
	st.offsite = OffsitePending
	m.status[id] = st
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.upload.Lock()
		defer m.upload.Unlock()
		ctx, cancel := context.WithTimeout(m.ctx, uploadTimeout)
		defer cancel()
		result := OffsiteUploaded
		if err := m.opts.Uploader.Upload(ctx, []string{m.path(id), m.path(id) + checksumSuffix}); err != nil {
			m.opts.Logger.Error("off-site backup failed", "id", id, "error", err)
			result = OffsiteFailed
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if st, ok := m.status[id]; ok { // not if it was removed in the meantime
			st.offsite = result
			m.status[id] = st
		}
	}()
}
