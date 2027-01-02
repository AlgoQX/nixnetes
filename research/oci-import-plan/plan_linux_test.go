//go:build linux

package ociplan

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type member struct {
	name string
	data []byte
	kind byte
	link string
	pax  bool
}

func archive(t *testing.T, entries []member) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, m := range entries {
		k := m.kind
		if k == 0 {
			k = tar.TypeReg
		}
		h := &tar.Header{Name: m.name, Typeflag: k, Mode: 0644, Size: int64(len(m.data)), Linkname: m.link, Format: tar.FormatUSTAR}
		if m.pax {
			h.Format = tar.FormatPAX
			h.PAXRecords = map[string]string{"comment": "extra"}
		}
		if k != tar.TypeReg {
			h.Size = 0
		}
		if e := w.WriteHeader(h); e != nil {
			t.Fatal(e)
		}
		if k == tar.TypeReg {
			if _, e := w.Write(m.data); e != nil {
				t.Fatal(e)
			}
		}
	}
	if e := w.Close(); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}
func marshal(t *testing.T, v any) []byte {
	t.Helper()
	b, e := json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}
	return b
}

type fixtures struct {
	arch, manifestDigest string
	entries              []member
}

func fixture(t *testing.T, mode string) fixtures {
	t.Helper()
	layer := archive(t, []member{{name: "hello", data: []byte("synthetic")}})
	if mode == "layer-traversal" {
		layer = archive(t, []member{{name: "../../outside", data: []byte("no")}})
	}
	if mode == "layer-device" {
		layer = archive(t, []member{{name: "device", kind: tar.TypeChar}})
	}
	if mode == "layer-trailing" {
		layer = append(append(layer, []byte("hidden")...), make([]byte, 506+1024)...)
	}
	if mode == "layer-malformed" {
		layer = bytes.Repeat([]byte("x"), 2048)
	}
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	if _, e := gz.Write(layer); e != nil {
		t.Fatal(e)
	}
	if e := gz.Close(); e != nil {
		t.Fatal(e)
	}
	gzipLayer := b.Bytes()
	if mode == "gzip-trailing" {
		gzipLayer = append(append([]byte(nil), gzipLayer...), []byte("hidden")...)
	}
	layerDigest := "sha256:" + sha(gzipLayer)
	diff := "sha256:" + sha(layer)
	if mode == "diffid" {
		diff = "sha256:" + strings.Repeat("a", 64)
	}
	arch := "amd64"
	if mode == "arch" {
		arch = "arm64"
	}
	cfg := marshal(t, map[string]any{"architecture": arch, "os": "linux", "rootfs": map[string]any{"type": "layers", "diff_ids": []string{diff}}, "config": map[string]any{"Cmd": []string{"/hello"}}})
	if mode == "duplicate-json" {
		cfg = []byte(strings.Replace(string(cfg), `"architecture":"amd64"`, `"architecture":"amd64","Architecture":"arm64"`, 1))
	}
	cfgDigest := "sha256:" + sha(cfg)
	ld := map[string]any{"mediaType": mediaGzip, "digest": layerDigest, "size": len(gzipLayer)}
	if mode == "remote" {
		ld["urls"] = []string{"https://example.invalid/layer"}
	}
	if mode == "size" {
		ld["size"] = len(gzipLayer) + 1
	}
	if mode == "layer-type" {
		ld["mediaType"] = "application/vnd.oci.image.layer.nondistributable.v1.tar+gzip"
	}
	m := marshal(t, map[string]any{"schemaVersion": 2, "mediaType": mediaManifest, "config": map[string]any{"mediaType": mediaConfig, "digest": cfgDigest, "size": len(cfg)}, "layers": []any{ld}})
	d := "sha256:" + sha(m)
	tag := "sha256-" + strings.TrimPrefix(d, "sha256:")
	ref := "nixnetes.local/workloads/demo:" + tag
	if mode == "alias" {
		ref = "docker.io/library/postgres:latest"
	}
	desc := map[string]any{"mediaType": mediaManifest, "digest": d, "size": len(m), "platform": map[string]any{"os": "linux", "architecture": "amd64"}, "annotations": map[string]string{"io.containerd.image.name": ref, "org.opencontainers.image.ref.name": tag}}
	manifests := []any{desc}
	if mode == "multiple" {
		manifests = append(manifests, desc)
	}
	idx := marshal(t, map[string]any{"schemaVersion": 2, "mediaType": mediaIndex, "manifests": manifests})
	entries := []member{{name: "oci-layout", data: []byte(`{"imageLayoutVersion":"1.0.0"}`)}, {name: "index.json", data: idx}, {name: "blobs/sha256/" + sha(m), data: m}, {name: "blobs/sha256/" + sha(cfg), data: cfg}, {name: "blobs/sha256/" + sha(gzipLayer), data: gzipLayer}}
	switch mode {
	case "missing":
		entries = entries[:len(entries)-1]
	case "unreferenced":
		x := []byte("unrelated")
		entries = append(entries, member{name: "blobs/sha256/" + sha(x), data: x})
	case "digest-mismatch":
		entries[len(entries)-1].data = []byte("altered")
	case "duplicate":
		entries = append(entries, entries[0])
	case "traversal":
		entries = append(entries, member{name: "../../outside", data: []byte("no")})
	case "link":
		entries = append(entries, member{name: "blobs/sha256/" + strings.Repeat("a", 64), kind: tar.TypeSymlink, link: "/outside"})
	case "hardlink":
		entries = append(entries, member{name: "blobs/sha256/" + strings.Repeat("a", 64), kind: tar.TypeLink, link: "/outside"})
	case "pax":
		entries[0].pax = true
	case "docker-manifest":
		entries = append(entries, member{name: "manifest.json", data: []byte("[]")})
	}
	return fixtures{arch: arch, manifestDigest: d, entries: entries}
}
func planCase(t *testing.T, f fixtures, mode string, mut func(*Options), lim limits) (Plan, error) {
	t.Helper()
	a := archive(t, f.entries)
	if mode == "trailing" {
		a = append(append(a, []byte("hidden")...), make([]byte, 506+1024)...)
	}
	path := filepath.Join(t.TempDir(), "reviewed.tar")
	if e := os.WriteFile(path, a, 0600); e != nil {
		t.Fatal(e)
	}
	o := Options{Name: "demo", ArchiveSHA256: sha(a), ManifestDigest: f.manifestDigest, Reviewed: true}
	if mut != nil {
		mut(&o)
	}
	h, e := openArchive(path)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = h.Close() }()
	p, e := inspect(context.Background(), h, o, lim)
	after, readErr := os.ReadFile(path)
	if readErr != nil || !bytes.Equal(after, a) {
		t.Fatal("plan changed input archive")
	}
	return p, e
}

func TestExactOCIArchivePlan(t *testing.T) {
	f := fixture(t, "ok")
	p, e := planCase(t, f, "", nil, productionLimits)
	if e != nil {
		t.Fatal(e)
	}
	if p.ManifestDigest != f.manifestDigest || p.ImageReference != "nixnetes.local/workloads/demo:sha256-"+strings.TrimPrefix(f.manifestDigest, "sha256:") ||
		p.StagedBasename != "nixnetes-local-"+p.ArchiveSHA256+".tar" || p.Layers != 1 || p.ExpandedLayerBytes < 1024 || p.LayerBytes <= 0 || p.ArchiveBytes <= p.LayerBytes {
		t.Fatal("unexpected plan", p)
	}
}
func TestOCIArchiveRefusals(t *testing.T) {
	for _, mode := range []string{"arch", "duplicate-json", "remote", "size", "layer-type", "alias", "multiple", "missing", "unreferenced", "digest-mismatch", "duplicate", "traversal", "link", "hardlink", "pax", "docker-manifest", "diffid", "gzip-trailing", "trailing", "layer-traversal", "layer-device", "layer-trailing", "layer-malformed"} {
		t.Run(mode, func(t *testing.T) {
			f := fixture(t, mode)
			p, e := planCase(t, f, mode, nil, productionLimits)
			if e == nil || p != (Plan{}) {
				t.Fatal("unsafe archive accepted")
			}
		})
	}
}
func TestOCIPlanExpectedIdentityAndLimits(t *testing.T) {
	f := fixture(t, "ok")
	for _, tc := range []struct {
		name   string
		change func(*Options)
		lim    limits
	}{
		{"not-reviewed", func(o *Options) { o.Reviewed = false }, productionLimits},
		{"bad-hash", func(o *Options) { o.ArchiveSHA256 = strings.Repeat("a", 64) }, productionLimits},
		{"bad-manifest", func(o *Options) { o.ManifestDigest = "sha256:" + strings.Repeat("a", 64) }, productionLimits},
		{"bad-name", func(o *Options) { o.Name = "docker.io/library/postgres" }, productionLimits},
		{"archive-size", nil, limits{1024, 1 << 20, 1 << 20, 256, 64}},
		{"expanded-layer-size", nil, limits{1 << 20, 1024, 1 << 20, 256, 64}},
		{"expanded-total", nil, limits{1 << 20, 1 << 20, 1024, 256, 64}},
		{"entry-count", nil, limits{1 << 20, 1 << 20, 1 << 20, 3, 64}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if p, e := planCase(t, f, "", tc.change, tc.lim); e == nil || p != (Plan{}) {
				t.Fatal("expected rejection")
			}
		})
	}
}
func TestOCIArchiveFileNoFollow(t *testing.T) {
	f := fixture(t, "ok")
	a := archive(t, f.entries)
	d := t.TempDir()
	p := filepath.Join(d, "a.tar")
	if e := os.WriteFile(p, a, 0600); e != nil {
		t.Fatal(e)
	}
	o := Options{Name: "demo", ArchiveSHA256: sha(a), ManifestDigest: f.manifestDigest, Reviewed: true}
	for _, mode := range []string{"link", "hardlink", "writable", "ancestor"} {
		t.Run(mode, func(t *testing.T) {
			target := p
			switch mode {
			case "link":
				target = filepath.Join(d, "symlink")
				if e := os.Symlink(p, target); e != nil {
					t.Fatal(e)
				}
			case "hardlink":
				target = filepath.Join(d, "hardlink")
				if e := os.Link(p, target); e != nil {
					t.Fatal(e)
				}
				defer func() { _ = os.Remove(target) }()
			case "writable":
				if e := os.Chmod(p, 0660); e != nil {
					t.Fatal(e)
				}
				defer func() { _ = os.Chmod(p, 0600) }()
			case "ancestor":
				q := filepath.Join(t.TempDir(), "alias")
				if e := os.Symlink(d, q); e != nil {
					t.Fatal(e)
				}
				target = filepath.Join(q, "a.tar")
			}
			if got, e := PlanReviewedArchive(context.Background(), target, o); e == nil || got != (Plan{}) {
				t.Fatal("unsafe local input accepted")
			}
		})
	}
	if _, e := PlanReviewedArchive(context.Background(), p, o); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := PlanReviewedArchive(ctx, p, o); e == nil {
		t.Fatal("canceled input parsed")
	}
}
