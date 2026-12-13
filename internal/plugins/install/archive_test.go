package install

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// entry is one archive entry for a fixture.
type tentry struct {
	name   string
	body   string
	mode   int64
	kind   byte   // a tar type flag; 0 is a regular file
	link   string // a link's target
	size   int64  // a header size that differs from the body (a lying header)
	zipMod fs.FileMode
}

func file(name, body string) tentry { return tentry{name: name, body: body, mode: 0o644} }

func makeTreeTarGz(t *testing.T, entries ...tentry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: e.mode, Typeflag: e.kind, Linkname: e.link, Format: tar.FormatPAX}
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(e.body))
			if e.size != 0 {
				h.Size = e.size
			}
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTreeZip(t *testing.T, entries ...tentry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		mode := e.zipMod
		if mode == 0 {
			mode = 0o644
		}
		h.SetMode(mode)
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		body := e.body
		if mode&fs.ModeSymlink != 0 {
			body = e.link
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// unpack writes the archive and unpacks it into a new folder inside a
// parent folder, so a test can check that nothing landed beside it.
func unpack(t *testing.T, format string, archive []byte, lim treeLimits) (parent, dest string, res unpacked, err error) {
	t.Helper()
	parent = t.TempDir()
	src := filepath.Join(t.TempDir(), "plugin."+format)
	if err := os.WriteFile(src, archive, 0o600); err != nil {
		t.Fatal(err)
	}
	dest = filepath.Join(parent, "tree")
	res, err = extractTree(src, format, dest, lim)
	return parent, dest, res, err
}

func TestExtractTreeUnpacksAPlugin(t *testing.T) {
	for _, format := range []string{"tar.gz", "zip"} {
		t.Run(format, func(t *testing.T) {
			entries := []tentry{
				{name: "plug-1.0/", kind: tar.TypeDir, zipMod: fs.ModeDir | 0o755},
				file("plug-1.0/footman.toml", "[plugin]\n"),
				{name: "plug-1.0/bin/plug", body: "#!/bin/sh\n", mode: 0o755, zipMod: 0o755},
				{name: "plug-1.0/bin/setuid", body: "x", mode: 0o4755, zipMod: 0o755 | fs.ModeSetuid},
				file("plug-1.0/./docs/README.md", "docs"),
			}
			archive := makeTreeTarGz(t, entries...)
			if format == "zip" {
				archive = makeTreeZip(t, entries...)
			}
			_, dest, _, err := unpack(t, format, archive, treeLimits{})
			if err != nil {
				t.Fatal(err)
			}
			root, err := pluginRoot(dest)
			if err != nil || filepath.Base(root) != "plug-1.0" {
				t.Fatalf("pluginRoot = %q, %v", root, err)
			}
			for rel, want := range map[string]os.FileMode{
				"footman.toml": 0o600, "bin/plug": 0o700, "bin/setuid": 0o700, "docs/README.md": 0o600,
			} {
				st, err := os.Stat(filepath.Join(root, rel))
				if err != nil {
					t.Fatal(err)
				}
				if st.Mode() != want {
					t.Errorf("%s: mode %v, want %v", rel, st.Mode(), want)
				}
			}
		})
	}
}

func TestExtractTreeRefusesAttacks(t *testing.T) {
	big := strings.Repeat("0", 64<<10)
	cases := []struct {
		name    string
		format  string
		archive func(t *testing.T) []byte
		lim     treeLimits
		want    string
	}{
		{"parent part", "tar.gz", func(t *testing.T) []byte { return makeTreeTarGz(t, file("ok", "x"), file("../evil", "x")) }, treeLimits{}, `".." part`},
		{"parent part inside", "tar.gz", func(t *testing.T) []byte { return makeTreeTarGz(t, file("a/../../evil", "x")) }, treeLimits{}, `".." part`},
		{"absolute", "tar.gz", func(t *testing.T) []byte { return makeTreeTarGz(t, file("/tmp/evil", "x")) }, treeLimits{}, "absolute"},
		{"backslash", "tar.gz", func(t *testing.T) []byte { return makeTreeTarGz(t, file(`..\evil`, "x")) }, treeLimits{}, "backslash"},
		{"drive", "zip", func(t *testing.T) []byte { return makeTreeZip(t, file("C:/evil", "x")) }, treeLimits{}, "drive"},
		{"zip parent part", "zip", func(t *testing.T) []byte { return makeTreeZip(t, file("../../evil", "x")) }, treeLimits{}, `".." part`},
		{"zip absolute", "zip", func(t *testing.T) []byte { return makeTreeZip(t, file("/evil", "x")) }, treeLimits{}, "absolute"},
		{"link out", "tar.gz", func(t *testing.T) []byte {
			return makeTreeTarGz(t, tentry{name: "a/link", kind: tar.TypeSymlink, link: "../../etc"})
		}, treeLimits{}, "outside the plugin's folder"},
		{"link absolute", "tar.gz", func(t *testing.T) []byte {
			return makeTreeTarGz(t, tentry{name: "link", kind: tar.TypeSymlink, link: "/etc/passwd"})
		}, treeLimits{}, "outside the plugin's folder"},
		{"link then write through it", "tar.gz", func(t *testing.T) []byte {
			return makeTreeTarGz(t, tentry{name: "dir", kind: tar.TypeSymlink, link: "/tmp"}, file("dir/evil", "x"))
		}, treeLimits{}, "outside the plugin's folder"},
		{"zip link out", "zip", func(t *testing.T) []byte {
			return makeTreeZip(t, tentry{name: "link", link: "../../../home", zipMod: fs.ModeSymlink | 0o777})
		}, treeLimits{}, "outside the plugin's folder"},
		{"hard link out", "tar.gz", func(t *testing.T) []byte {
			return makeTreeTarGz(t, tentry{name: "hard", kind: tar.TypeLink, link: "../../etc/shadow"})
		}, treeLimits{}, "hard link"},
		{"hard link absolute", "tar.gz", func(t *testing.T) []byte {
			return makeTreeTarGz(t, tentry{name: "hard", kind: tar.TypeLink, link: "/etc/shadow"})
		}, treeLimits{}, "hard link"},
		{"char device", "tar.gz", func(t *testing.T) []byte {
			return makeTreeTarGz(t, tentry{name: "null", kind: tar.TypeChar})
		}, treeLimits{}, "device"},
		{"block device", "tar.gz", func(t *testing.T) []byte {
			return makeTreeTarGz(t, tentry{name: "sda", kind: tar.TypeBlock})
		}, treeLimits{}, "device"},
		{"fifo", "tar.gz", func(t *testing.T) []byte {
			return makeTreeTarGz(t, tentry{name: "pipe", kind: tar.TypeFifo})
		}, treeLimits{}, "pipe"},
		{"zip device", "zip", func(t *testing.T) []byte {
			return makeTreeZip(t, tentry{name: "null", zipMod: fs.ModeDevice | fs.ModeCharDevice | 0o666})
		}, treeLimits{}, "special file"},
		{"twice", "tar.gz", func(t *testing.T) []byte { return makeTreeTarGz(t, file("a", "1"), file("a", "2")) }, treeLimits{}, "appears twice"},
		{"zip twice", "zip", func(t *testing.T) []byte { return makeTreeZip(t, file("a", "1"), file("./a", "2")) }, treeLimits{}, "appears twice"},
		{"too big in all", "tar.gz", func(t *testing.T) []byte {
			return makeTreeTarGz(t, file("a", big), file("b", big))
		}, treeLimits{Bytes: 100 << 10}, "more than"},
		{"one file too big", "tar.gz", func(t *testing.T) []byte {
			return makeTreeTarGz(t, file("a", big))
		}, treeLimits{Bytes: 1 << 10}, "more than"},
		{"zip bomb", "zip", func(t *testing.T) []byte {
			// 4 MiB of zeros compress to a few KiB.
			return makeTreeZip(t, file("bomb", strings.Repeat("\x00", 4<<20)))
		}, treeLimits{Bytes: 1 << 20}, "more than"},
		{"too many entries", "tar.gz", func(t *testing.T) []byte {
			return makeTreeTarGz(t, file("a", ""), file("b", ""), file("c", ""))
		}, treeLimits{Entries: 2}, "more than 2 entries"},
		{"zip too many entries", "zip", func(t *testing.T) []byte {
			return makeTreeZip(t, file("a", ""), file("b", ""), file("c", ""))
		}, treeLimits{Entries: 2}, "more than 2 entries"},
		{"not gzip", "tar.gz", func(*testing.T) []byte { return []byte("plain text") }, treeLimits{}, "not a .tar.gz"},
		{"not zip", "zip", func(*testing.T) []byte { return []byte("plain text") }, treeLimits{}, "not a .zip"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			parent, dest, _, err := unpack(t, c.format, c.archive(t), c.lim)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want one saying %q", err, c.want)
			}
			if _, serr := os.Lstat(dest); !errors.Is(serr, fs.ErrNotExist) {
				t.Errorf("the half-unpacked folder was left behind: %v", serr)
			}
			ents, rerr := os.ReadDir(parent)
			if rerr != nil {
				t.Fatal(rerr)
			}
			if len(ents) != 0 {
				t.Errorf("something was written beside the folder: %v", ents)
			}
		})
	}
}

func TestExtractTreeLeavesInsideLinksOut(t *testing.T) {
	for _, format := range []string{"tar.gz", "zip"} {
		t.Run(format, func(t *testing.T) {
			entries := []tentry{
				file("footman.toml", "[plugin]\n"),
				file("lib/real", "x"),
				{name: "lib/link", kind: tar.TypeSymlink, link: "real", zipMod: fs.ModeSymlink | 0o777},
				{name: "top", kind: tar.TypeSymlink, link: "lib/../lib/real", zipMod: fs.ModeSymlink | 0o777},
			}
			if format == "tar.gz" {
				entries = append(entries, tentry{name: "hard", kind: tar.TypeLink, link: "lib/real"})
			}
			archive := makeTreeTarGz(t, entries...)
			if format == "zip" {
				archive = makeTreeZip(t, entries...)
			}
			_, dest, res, err := unpack(t, format, archive, treeLimits{})
			if err != nil {
				t.Fatal(err)
			}
			want := 2
			if format == "tar.gz" {
				want = 3
			}
			if res.Links != want {
				t.Errorf("Links = %d, want %d", res.Links, want)
			}
			for _, rel := range []string{"lib/link", "top", "hard"} {
				if _, err := os.Lstat(filepath.Join(dest, rel)); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s was made: %v", rel, err)
				}
			}
		})
	}
}

func TestExtractTreeSkipsAGlobalHeader(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	// What `git archive` writes first: the commit, as a pax global header.
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": "0123"}, Format: tar.FormatPAX}); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "footman.toml", Mode: 0o644, Size: 2, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("x\n")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	_, dest, _, err := unpack(t, "tar.gz", buf.Bytes(), treeLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pluginRoot(dest); err != nil {
		t.Fatal(err)
	}
}

func TestPluginRootNeedsAManifestAtTheTop(t *testing.T) {
	_, dest, _, err := unpack(t, "tar.gz", makeTreeTarGz(t, file("a/b/footman.toml", "x"), file("c", "y")), treeLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pluginRoot(dest); err == nil || !strings.Contains(err.Error(), "no footman.toml") {
		t.Fatalf("err = %v", err)
	}
}
