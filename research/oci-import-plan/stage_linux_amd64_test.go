//go:build linux && amd64

package ociplan

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/AlgoQX/nixnetes/internal/volumeguard"
)

func TestPrivateStagingPrimitive(t *testing.T) {
	for _, name := range []string{"success", "source-text", "source-system-pin", "source-hardlink", "source-symlink", "collision", "text-pull", "system-pin", "pending-crash", "cancel-before-publish", "lifecycle-refusal", "source-replacement", "source-mutation", "pending-replacement", "pending-hardlink", "pending-symlink", "directory-replacement", "directory-symlink", "wrong-mode"} {
		t.Run(name, func(t *testing.T) {
			f := fixture(t, "ok")
			raw := archive(t, f.entries)
			p := t.TempDir()
			if e := os.Chmod(p, 0700); e != nil {
				t.Fatal(e)
			}
			d := filepath.Join(p, stagingChild)
			if e := os.Mkdir(d, 0700); e != nil {
				t.Fatal(e)
			}
			parent, e := os.Open(p)
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = parent.Close() }()
			child, e := volumeguard.OpenChild(parent, stagingChild)
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = child.Close() }()
			srcName := "source.tar"
			switch name {
			case "source-text":
				srcName = "images.txt"
			case "source-system-pin":
				srcName = "k3s-airgap.tar"
			}
			src := filepath.Join(t.TempDir(), srcName)
			if e = os.WriteFile(src, raw, 0600); e != nil {
				t.Fatal(e)
			}
			if name == "source-hardlink" {
				if e = os.Link(src, src+".hard"); e != nil {
					t.Fatal(e)
				}
			}
			if name == "source-symlink" {
				if e = os.Rename(src, src+".real"); e != nil {
					t.Fatal(e)
				}
				if e = os.Symlink(src+".real", src); e != nil {
					t.Fatal(e)
				}
			}
			o := Options{Name: "demo", ArchiveSHA256: sha(raw), ManifestDigest: f.manifestDigest, Reviewed: true}
			final := "nixnetes-local-" + o.ArchiveSHA256 + ".tar"
			pending := ".pending-" + o.ArchiveSHA256
			preserve := ""
			switch name {
			case "collision":
				preserve = final
			case "text-pull":
				preserve = "images.txt"
			case "system-pin":
				preserve = "k3s-airgap.tar.zst"
			case "pending-crash":
				preserve = pending
			case "wrong-mode":
				if e = os.Chmod(d, 0755); e != nil {
					t.Fatal(e)
				}
			}
			if preserve != "" {
				if e = os.WriteFile(filepath.Join(d, preserve), []byte("never overwrite"), 0600); e != nil {
					t.Fatal(e)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			called := false
			hook := func() error {
				called = true
				switch name {
				case "cancel-before-publish":
					cancel()
				case "lifecycle-refusal":
					return errors.New("not stopped")
				case "source-replacement":
					if e := os.Rename(src, src+".old"); e != nil {
						return e
					}
					return os.WriteFile(src, raw, 0600)
				case "source-mutation":
					return os.WriteFile(src, bytes.Repeat([]byte("x"), len(raw)), 0600)
				case "pending-replacement":
					a := filepath.Join(d, pending)
					if e := os.Rename(a, a+".old"); e != nil {
						return e
					}
					return os.WriteFile(a, raw, 0600)
				case "pending-hardlink":
					return os.Link(filepath.Join(d, pending), filepath.Join(d, "extra"))
				case "pending-symlink":
					a := filepath.Join(d, pending)
					if e := os.Rename(a, a+".old"); e != nil {
						return e
					}
					return os.Symlink(src, a)
				case "directory-replacement":
					if e := os.Rename(d, d+".old"); e != nil {
						return e
					}
					return os.Mkdir(d, 0700)
				case "directory-symlink":
					if e := os.Rename(d, d+".old"); e != nil {
						return e
					}
					return os.Symlink(d+".old", d)
				}
				return nil
			}
			got, e := stageReviewed(ctx, parent, child, src, o, hook)
			if name == "success" {
				if e != nil || got.ArchiveSHA256 != o.ArchiveSHA256 {
					t.Fatalf("stage: %v", e)
				}
				b, e := os.ReadFile(filepath.Join(d, final))
				if e != nil || !bytes.Equal(b, raw) {
					t.Fatal("staged bytes differ")
				}
				st, e := os.Stat(filepath.Join(d, final))
				if e != nil || st.Mode().Perm() != 0600 {
					t.Fatal("bad mode")
				}
				if _, e = os.Stat(filepath.Join(d, pending)); !os.IsNotExist(e) {
					t.Fatal("pending survived success")
				}
				if _, e = stageReviewed(ctx, parent, child, src, o, hook); e == nil {
					t.Fatal("repeated publication accepted")
				}
				return
			}
			if name != "collision" && name != "text-pull" && name != "system-pin" && name != "pending-crash" && name != "wrong-mode" && name != "source-text" && name != "source-system-pin" && name != "source-hardlink" && name != "source-symlink" && !called {
				t.Fatalf("hook never reached: %v", e)
			}
			if e == nil {
				t.Fatal("unsafe staging accepted")
			}
			if preserve != "" {
				b, e := os.ReadFile(filepath.Join(d, preserve))
				if e != nil || string(b) != "never overwrite" {
					t.Fatal("existing entry overwritten")
				}
			}
			if name != "collision" {
				if _, e = os.Lstat(filepath.Join(d, final)); !os.IsNotExist(e) {
					t.Fatalf("unexpected final %v", e)
				}
			}
			if name == "lifecycle-refusal" || name == "cancel-before-publish" {
				b, e := os.ReadFile(filepath.Join(d, pending))
				if e != nil || !bytes.Equal(b, raw) {
					t.Fatal("pending not retained")
				}
			}
		})
	}
}

type cancelDuringRead struct {
	cancel context.CancelFunc
	done   bool
}

func (r *cancelDuringRead) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	r.done = true
	n := copy(p, []byte("partial"))
	r.cancel()
	return n, nil
}
func TestInterruptedCopyRetainsPartialPrivateFile(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := filepath.Join(t.TempDir(), ".pending-fixture")
	f, e := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		t.Fatal(e)
	}
	e = copyExact(ctx, f, &cancelDuringRead{cancel: cancel}, 100, sha(bytes.Repeat([]byte("x"), 100)))
	_ = f.Close()
	if e == nil {
		t.Fatal("cancelled copy accepted")
	}
	b, e := os.ReadFile(p)
	if e != nil || string(b) != "partial" {
		t.Fatal("partial pending bytes not retained")
	}
}
