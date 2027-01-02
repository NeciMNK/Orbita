package edgeproxy

// This file reads the archives of decoy sites. The panel checks an archive with the same code that
// unpacks it on a node, so that an archive which was accepted can also be deployed.
//
// An archive comes from an owner, but ends up in the file system of every node. Names are therefore
// checked against an allowlist of shapes, and only directories and regular files exist at all:
// without links, no name can lead out of the target directory.

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxDecoyArchive is the largest accepted archive in bytes.
	MaxDecoyArchive = 20 << 20

	// The limits below stop archives that are small but unpack to something enormous.
	maxDecoyContent = 200 << 20
	maxDecoyEntries = 10_000
	maxDecoyPath    = 512
	maxDecoyDepth   = 32

	// decoyMarker is the file in the deployed directory with the SHA-256 of its archive.
	decoyMarker = ".orbita-decoy.sha256"
)

// ErrDecoyArchive means that an archive was refused. The message says why.
var ErrDecoyArchive = errors.New("invalid decoy archive")

func badDecoy(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrDecoyArchive, fmt.Sprintf(format, args...))
}

// CheckDecoyArchive reads a .tar.gz or .zip archive completely and reports whether it can be
// deployed. Errors wrap ErrDecoyArchive.
func CheckDecoyArchive(data []byte) error {
	return walkDecoy(data, func(e decoyEntry) error {
		if e.dir {
			return nil
		}
		_, err := io.Copy(io.Discard, e.content) // also verifies the checksums
		return err
	})
}

// extractDecoy unpacks an archive into dir, which must be a new and empty directory.
func extractDecoy(data []byte, dir string) error {
	return walkDecoy(data, func(e decoyEntry) error {
		// The name is safe already. Localize also refuses what only this system treats specially.
		local, err := filepath.Localize(e.name)
		if err != nil {
			return badDecoy("%q is no valid file name on this system", e.name)
		}
		target := filepath.Join(dir, local)
		if e.dir {
			return os.MkdirAll(target, 0o755)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		// The modes in the archive are ignored: Nginx runs as another user and must be able to read.
		f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, e.content)
		return errors.Join(err, f.Close())
	})
}

// decoyEntry is a directory or regular file. name is a clean relative path with slashes.
type decoyEntry struct {
	name    string
	dir     bool
	content io.Reader // nil for directories
}

// decoyWalk passes the checked entries of one archive to visit.
type decoyWalk struct {
	visit   func(decoyEntry) error
	entries int
	files   int
	content int64           // bytes that files may still unpack to
	dirs    map[string]bool // all paths so far; true for directories
}

func walkDecoy(data []byte, visit func(decoyEntry) error) error {
	if len(data) > MaxDecoyArchive {
		return badDecoy("the archive is larger than %d MiB", MaxDecoyArchive>>20)
	}
	w := &decoyWalk{visit: visit, content: maxDecoyContent, dirs: make(map[string]bool)}
	var err error
	// The content decides, because a file name proves nothing.
	switch {
	case bytes.HasPrefix(data, []byte{0x1f, 0x8b}):
		err = w.tarGzip(data)
	case bytes.HasPrefix(data, []byte("PK")):
		err = w.zip(data)
	default:
		return badDecoy("the file is neither a .tar.gz nor a .zip archive")
	}
	if err == nil && w.files == 0 {
		return badDecoy("the archive contains no files")
	}
	return err
}

func (w *decoyWalk) tarGzip(data []byte) error {
	unzipped, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return badDecoy("%v", err)
	}
	// Limited apart from the files, because headers and padding can be a bomb as well.
	left := int64(maxDecoyContent + maxDecoyEntries*4096)
	stream := &decoyReader{r: unzipped, left: &left}
	archive := tar.NewReader(stream)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return archiveError(err)
		}
		switch header.Typeflag {
		case tar.TypeReg, tar.TypeDir:
		case tar.TypeXGlobalHeader: // a comment that "git archive" writes
			continue
		default:
			return badDecoy("%q is a link or a special file", header.Name)
		}
		if err := w.entry(header.Name, header.Typeflag == tar.TypeDir, archive); err != nil {
			return err
		}
	}
	// The checksum of gzip follows after the end of the tar archive.
	_, err = io.Copy(io.Discard, stream)
	return err
}

func (w *decoyWalk) zip(data []byte) error {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return badDecoy("%v", err)
	}
	for _, f := range archive.File {
		mode := f.Mode()
		switch {
		case !mode.IsDir() && !mode.IsRegular():
			return badDecoy("%q is a link or a special file", f.Name)
		case f.Flags&1 != 0:
			return badDecoy("%q is encrypted", f.Name)
		case mode.IsDir():
			if err := w.entry(f.Name, true, nil); err != nil {
				return err
			}
			continue
		}
		content, err := f.Open()
		if err != nil {
			return badDecoy("%q: %v", f.Name, err)
		}
		err = w.entry(f.Name, false, content)
		_ = content.Close() // only read from
		if err != nil {
			return err
		}
	}
	return nil
}

// entry checks one entry and visits it.
func (w *decoyWalk) entry(name string, dir bool, content io.Reader) error {
	if w.entries++; w.entries > maxDecoyEntries {
		return badDecoy("more than %d entries", maxDecoyEntries)
	}
	clean, err := decoyPath(name)
	if err != nil {
		return err
	}
	if clean == "." { // "tar -C site ." begins with the directory itself
		if dir {
			return nil
		}
		return badDecoy("%q is no file name", name)
	}
	for parent := path.Dir(clean); parent != "."; parent = path.Dir(parent) {
		if isDir, ok := w.dirs[parent]; ok && !isDir {
			return badDecoy("%q is both a file and a directory", parent)
		}
		w.dirs[parent] = true
	}
	// Refused here and not by the file system, or only the nodes would notice.
	if isDir, ok := w.dirs[clean]; ok && !(isDir && dir) {
		return badDecoy("%q occurs twice", clean)
	}
	w.dirs[clean] = dir
	if dir {
		return w.visit(decoyEntry{name: clean, dir: true})
	}
	w.files++
	return w.visit(decoyEntry{name: clean, content: &decoyReader{r: content, left: &w.content}})
}

// decoyPath returns the clean form of a name in an archive, or an error if the name could mean
// something outside of the directory on any system.
func decoyPath(name string) (string, error) {
	switch {
	case name == "" || len(name) > maxDecoyPath || !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl):
		return "", badDecoy("the name %.100q is empty, too long or not printable UTF-8", name)
	case strings.HasPrefix(name, "/"), strings.ContainsAny(name, `\:`): // also C:\ and \\server\share
		return "", badDecoy("%q is an absolute path or contains a backslash or colon", name)
	}
	parts := strings.Split(name, "/")
	if len(parts) > maxDecoyDepth {
		return "", badDecoy("%q is nested too deeply", name)
	}
	for _, part := range parts {
		// Also refused where it would stay inside, since no honest tool writes it.
		if part == ".." {
			return "", badDecoy("%q leads to a parent directory", name)
		}
	}
	clean := path.Clean(name)
	if strings.EqualFold(clean, decoyMarker) {
		return "", badDecoy("the name %q is reserved", decoyMarker)
	}
	return clean, nil
}

// decoyReader counts what is read and turns every problem into an ErrDecoyArchive.
type decoyReader struct {
	r    io.Reader
	left *int64
}

func (r *decoyReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if *r.left -= int64(n); *r.left < 0 {
		return 0, badDecoy("the archive unpacks to more than %d MiB", maxDecoyContent>>20)
	}
	if err != nil && !errors.Is(err, io.EOF) {
		err = archiveError(err)
	}
	return n, err
}

// archiveError marks an error of an archive reader, unless it is marked already.
func archiveError(err error) error {
	if errors.Is(err, ErrDecoyArchive) {
		return err
	}
	return badDecoy("%v", err)
}
