package install

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Limits on a plugin archive (ADR-0084), so a wrong URL or a hostile archive
// cannot fill the disk: what is downloaded, what it unpacks to in all, and
// how many entries it may have.
const (
	DefaultMaxArchive  = 256 << 20 // 256 MiB downloaded
	DefaultMaxUnpacked = 1 << 30   // 1 GiB unpacked
	DefaultMaxEntries  = 20000
)

// treeLimits bound one unpacking.
type treeLimits struct {
	Bytes   int64
	Entries int
}

func (l treeLimits) withDefaults() treeLimits {
	if l.Bytes <= 0 {
		l.Bytes = DefaultMaxUnpacked
	}
	if l.Entries <= 0 {
		l.Entries = DefaultMaxEntries
	}
	return l
}

// unpacked says what an unpacking left out.
type unpacked struct {
	// Links counts links that stayed inside the archive's folder. They are
	// never made: like a plugin copied from a folder (copyTree), a plugin
	// from an archive gets regular files and folders only.
	Links int
}

// errUnsafe marks an archive refused for what is in it, not for a read
// error.
var errUnsafe = errors.New("the archive was refused")

func unsafeEntry(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errUnsafe, fmt.Sprintf(format, args...))
}

// extractTree unpacks a whole .tar.gz or .zip into dest, which must not
// exist yet. It is all or nothing: an entry with an absolute path, a ".."
// part, a backslash or a drive name, a link that leads out of the archive's
// folder, a hard link to outside it, a device, a pipe or any other special
// file, an entry that appears twice, or more than the limits allow refuse
// the whole archive, and dest is removed. Links that stay inside are left
// out (and counted), never created, so no later entry can be written
// through one. Folders are 0700, files 0600, or 0700 when the archive marks
// them executable; no other mode bit is kept.
func extractTree(archive, format, dest string, lim treeLimits) (unpacked, error) {
	lim = lim.withDefaults()
	if err := os.Mkdir(dest, 0o700); err != nil {
		return unpacked{}, err
	}
	var res unpacked
	var err error
	switch format {
	case "tar.gz":
		res, err = extractTarTree(archive, dest, lim)
	case "zip":
		res, err = extractZipTree(archive, dest, lim)
	default:
		err = fmt.Errorf("unknown archive format %q (want .tar.gz or .zip)", format)
	}
	if err != nil {
		_ = os.RemoveAll(dest)
		return unpacked{}, err
	}
	return res, nil
}

// entryPath checks an archive entry's name and returns it as a clean
// relative slash path ("" for the archive's top folder itself).
func entryPath(name string) (string, error) {
	switch {
	case name == "":
		return "", unsafeEntry("an entry has no name")
	case strings.HasPrefix(name, "/") || filepath.IsAbs(name) || filepath.VolumeName(name) != "":
		return "", unsafeEntry("%q is an absolute path", name)
	case strings.Contains(name, `\`):
		return "", unsafeEntry("%q has a backslash", name)
	case strings.Contains(name, "\x00"):
		return "", unsafeEntry("%q has a NUL byte", name)
	}
	if len(name) >= 2 && name[1] == ':' {
		return "", unsafeEntry("%q starts with a drive name", name)
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return "", unsafeEntry("%q has a \"..\" part", name)
		}
	}
	clean := path.Clean(name)
	if clean == "." {
		return "", nil
	}
	return clean, nil
}

// linkInside reports whether a symbolic link at rel (a clean relative path)
// pointing at target stays inside the archive's folder.
func linkInside(rel, target string) bool {
	if target == "" || strings.HasPrefix(target, "/") || strings.Contains(target, `\`) || filepath.IsAbs(target) {
		return false
	}
	joined := path.Join(path.Dir(rel), target)
	return joined != ".." && !strings.HasPrefix(joined, "../")
}

// tree writes the entries of one archive under dest and keeps count.
type tree struct {
	dest    string
	lim     treeLimits
	entries int
	written int64
	res     unpacked
}

func (t *tree) count() error {
	t.entries++
	if t.entries > t.lim.Entries {
		return unsafeEntry("it has more than %d entries", t.lim.Entries)
	}
	return nil
}

func (t *tree) dir(rel string) error {
	if rel == "" {
		return nil
	}
	return os.MkdirAll(filepath.Join(t.dest, filepath.FromSlash(rel)), 0o700)
}

// file writes one regular file from r. A header's size can lie, so what is
// written is counted against the total as it comes.
func (t *tree) file(rel string, r io.Reader, exec bool) error {
	if rel == "" {
		return unsafeEntry("a file has no name")
	}
	target := filepath.Join(t.dest, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	mode := os.FileMode(0o600)
	if exec {
		mode = 0o700
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode)
	if errors.Is(err, fs.ErrExist) {
		return unsafeEntry("%q appears twice", rel)
	}
	if err != nil {
		return err
	}
	left := t.lim.Bytes - t.written
	n, err := io.Copy(out, io.LimitReader(r, left+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	t.written += n
	if err != nil {
		return fmt.Errorf("unpack %s: %w", rel, err)
	}
	if t.written > t.lim.Bytes {
		return unsafeEntry("it unpacks to more than the %d bytes allowed", t.lim.Bytes)
	}
	return nil
}

func extractTarTree(archive, dest string, lim treeLimits) (unpacked, error) {
	f, err := os.Open(archive)
	if err != nil {
		return unpacked{}, err
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return unpacked{}, fmt.Errorf("not a .tar.gz archive: %w", err)
	}
	tr := tar.NewReader(zr)
	t := &tree{dest: dest, lim: lim}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return unpacked{}, fmt.Errorf("read archive: %w", err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue // pax metadata, such as the commit `git archive` notes
		}
		if err := t.count(); err != nil {
			return unpacked{}, err
		}
		rel, err := entryPath(h.Name)
		if err != nil {
			return unpacked{}, err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = t.dir(rel)
		case tar.TypeReg:
			if h.Size > lim.Bytes-t.written {
				return unpacked{}, unsafeEntry("%q is %d bytes, more than the archive may unpack to", h.Name, h.Size)
			}
			err = t.file(rel, tr, h.Mode&0o111 != 0)
		case tar.TypeSymlink:
			if !linkInside(rel, h.Linkname) {
				return unpacked{}, unsafeEntry("%q is a link to %q, outside the plugin's folder", h.Name, h.Linkname)
			}
			t.res.Links++
		case tar.TypeLink:
			if _, lerr := entryPath(h.Linkname); lerr != nil || h.Linkname == "" {
				return unpacked{}, unsafeEntry("%q is a hard link to %q, outside the plugin's folder", h.Name, h.Linkname)
			}
			t.res.Links++
		case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
			return unpacked{}, unsafeEntry("%q is a device or a pipe", h.Name)
		default:
			return unpacked{}, unsafeEntry("%q is a kind of entry Footman does not unpack (type %q)", h.Name, h.Typeflag)
		}
		if err != nil {
			return unpacked{}, err
		}
	}
	return t.res, nil
}

func extractZipTree(archive, dest string, lim treeLimits) (unpacked, error) {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return unpacked{}, fmt.Errorf("not a .zip archive: %w", err)
	}
	defer func() { _ = zr.Close() }()
	if len(zr.File) > lim.Entries {
		return unpacked{}, unsafeEntry("it has more than %d entries", lim.Entries)
	}
	t := &tree{dest: dest, lim: lim}
	for _, e := range zr.File {
		if err := t.count(); err != nil {
			return unpacked{}, err
		}
		rel, err := entryPath(e.Name)
		if err != nil {
			return unpacked{}, err
		}
		mode := e.Mode()
		switch {
		case mode.IsDir():
			err = t.dir(rel)
		case mode&fs.ModeSymlink != 0:
			target, rerr := readZipLink(e)
			if rerr != nil {
				return unpacked{}, rerr
			}
			if !linkInside(rel, target) {
				return unpacked{}, unsafeEntry("%q is a link to %q, outside the plugin's folder", e.Name, target)
			}
			t.res.Links++
		case mode.IsRegular():
			if e.UncompressedSize64 > uint64(lim.Bytes-t.written) {
				return unpacked{}, unsafeEntry("%q is %d bytes, more than the archive may unpack to", e.Name, e.UncompressedSize64)
			}
			rc, oerr := e.Open()
			if oerr != nil {
				return unpacked{}, fmt.Errorf("read archive: %w", oerr)
			}
			err = t.file(rel, rc, mode&0o111 != 0)
			_ = rc.Close()
		default:
			return unpacked{}, unsafeEntry("%q is a device, a pipe or another special file", e.Name)
		}
		if err != nil {
			return unpacked{}, err
		}
	}
	return t.res, nil
}

// readZipLink reads a link's target, which a zip keeps as the entry's
// content.
func readZipLink(e *zip.File) (string, error) {
	rc, err := e.Open()
	if err != nil {
		return "", fmt.Errorf("read archive: %w", err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(io.LimitReader(rc, 4097))
	if err != nil {
		return "", fmt.Errorf("read archive: %w", err)
	}
	if len(b) > 4096 {
		return "", unsafeEntry("%q is a link with a target longer than 4096 bytes", e.Name)
	}
	return string(b), nil
}

// pluginRoot finds footman.toml in an unpacked tree: at its top, or in its
// one top folder (the usual shape of a release archive or `git archive`
// with a prefix).
func pluginRoot(dir string) (string, error) {
	if _, err := os.Stat(filepath.Join(dir, "footman.toml")); err == nil {
		return dir, nil
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	if len(ents) == 1 && ents[0].IsDir() {
		sub := filepath.Join(dir, ents[0].Name())
		if _, err := os.Stat(filepath.Join(sub, "footman.toml")); err == nil {
			return sub, nil
		}
	}
	return "", errors.New("it has no footman.toml at its top, or in its one top folder, so it is not a Footman plugin")
}
