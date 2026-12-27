//go:build linux

package cluster

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

const minimalProfile = "minimal-experimental"
const minimalLabProfile = "minimal-lab-experimental"

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// The official compressed archive hashes match the independently reviewed
// Nix recipe. The inventory additionally binds the actual derived archives.
var officialImageHashes = map[string]string{
	"1.35.10+k3s1": "c10a9f07c357cfc41488f29c15872621ac8664c9864b3d1148a10155c9a1c2ff",
	"1.36.6+k3s1":  "b3029b1a682b8597587e89f5b1c48493e579a6ea1d0ec6a9aac718a8c356e5be",
}

type archiveLink struct{ name, source string }
type kitImage struct {
	Name                   string   `json:"name"`
	Filename               string   `json:"filename"`
	SourceRootDigest       string   `json:"source_root_digest"`
	PlatformManifestDigest string   `json:"platform_manifest_digest"`
	ArchiveSHA256          string   `json:"archive_sha256"`
	Bytes                  int64    `json:"bytes"`
	Blobs                  []string `json:"blobs"`
}
type kitInventory struct {
	Version      string     `json:"version"`
	Platform     string     `json:"platform"`
	OfficialHash string     `json:"expected_official_compressed_sha256"`
	InputHash    string     `json:"input_tar_sha256"`
	InputBytes   int64      `json:"input_tar_bytes"`
	Images       []kitImage `json:"images"`
}
type expectedImage struct{ filename, name string }

func expectedKit(profile string) []expectedImage {
	out := []expectedImage{
		{"00-pause.tar", "docker.io/rancher/mirrored-pause:3.10.2"},
		{"10-coredns.tar", "docker.io/rancher/mirrored-coredns-coredns:1.14.7"},
	}
	if profile == minimalLabProfile {
		return append(out, expectedImage{"15-busybox-lab.tar", "docker.io/rancher/mirrored-library-busybox:1.37.0"})
	}
	if profile == minimalProfile {
		return out
	}
	return nil
}

func normalizedImageProfile(profile string) string {
	if profile == "" {
		return "full"
	} // old full-only state
	return profile
}
func validImageProfile(profile, identity string) bool {
	switch normalizedImageProfile(profile) {
	case "full":
		return identity == ""
	case minimalProfile, minimalLabProfile:
		return hex64.MatchString(identity)
	}
	return false
}
func sameImageProfile(s *State, r runtimeConfig) bool {
	return validImageProfile(s.ImageProfile, s.ImageKitIdentity) &&
		normalizedImageProfile(s.ImageProfile) == normalizedImageProfile(r.imageProfile) &&
		s.ImageKitIdentity == r.imageKitIdentity
}
func kitIdentity(root, hello, inventoryDigest string) string {
	// Bind both immutable derivation identities and inventory bytes. No
	// mutable containerd cache or previous cluster participates.
	x := sha256.Sum256([]byte(root + "\x00" + hello + "\x00" + inventoryDigest))
	return hex.EncodeToString(x[:])
}
func regularKitFile(path string, max int64) (*os.File, os.FileInfo, error) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() < 1 || st.Size() > max {
		return nil, nil, errors.New("invalid pinned kit file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	actual, err := f.Stat()
	if err != nil || !os.SameFile(st, actual) || actual.Size() != st.Size() {
		f.Close()
		return nil, nil, errors.New("pinned kit file identity changed")
	}
	return f, st, nil
}
func exactKitEntries(dir string, names []string) error {
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return errors.New("unsafe kit directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != len(names) {
		return errors.New("unexpected kit entries")
	}
	for i := range entries {
		if entries[i].Name() != names[i] {
			return errors.New("unexpected kit entry")
		}
	}
	return nil
}
func validDigest(s string) bool {
	return len(s) == 71 && s[:7] == "sha256:" && hex64.MatchString(s[7:])
}
func verifyImageKit(root, version, profile string) ([]archiveLink, string, error) {
	want := expectedKit(profile)
	official, ok := officialImageHashes[version]
	if !ok || len(want) == 0 {
		return nil, "", errors.New("unsupported minimal image pin/profile")
	}
	if err := exactKitEntries(root, []string{"images", "inventory.json"}); err != nil {
		return nil, "", err
	}
	f, invStat, err := regularKitFile(filepath.Join(root, "inventory.json"), 1<<20)
	if err != nil {
		return nil, "", err
	}
	raw, err := io.ReadAll(io.LimitReader(f, invStat.Size()+1))
	f.Close()
	if err != nil || int64(len(raw)) != invStat.Size() {
		return nil, "", errors.New("kit inventory read failed")
	}
	// The reviewed splitter emits canonical sorted compact ASCII JSON + LF.
	// Round-tripping a map also rejects duplicated keys or unexpected syntax.
	var generic any
	if json.Unmarshal(raw, &generic) != nil {
		return nil, "", errors.New("invalid kit inventory JSON")
	}
	canonical, err := json.Marshal(generic)
	if err != nil || !bytes.Equal(raw, append(canonical, '\n')) {
		return nil, "", errors.New("noncanonical kit inventory")
	}
	var inv kitInventory
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&inv); err != nil || inv.Version != version || inv.Platform != "linux/amd64" ||
		inv.OfficialHash != official || !hex64.MatchString(inv.InputHash) || inv.InputBytes < 1 ||
		inv.InputBytes > 4*(1<<30)+8*(1<<20) || len(inv.Images) != len(want) {
		return nil, "", errors.New("kit inventory pin or shape mismatch")
	}
	names := make([]string, len(want))
	for i, w := range want {
		names[i] = w.filename
	}
	dir := filepath.Join(root, "images")
	if err := exactKitEntries(dir, names); err != nil {
		return nil, "", err
	}
	links := make([]archiveLink, 0, len(want))
	var total int64
	for i, w := range want {
		img := inv.Images[i]
		if img.Name != w.name || img.Filename != w.filename || !validDigest(img.SourceRootDigest) ||
			!validDigest(img.PlatformManifestDigest) || !hex64.MatchString(img.ArchiveSHA256) ||
			img.Bytes < 1 || img.Bytes > 128*(1<<20) || len(img.Blobs) == 0 || len(img.Blobs) > 4096 {
			return nil, "", errors.New("kit image inventory mismatch")
		}
		rootFound, platformFound := false, false
		for j, b := range img.Blobs {
			if !hex64.MatchString(b) || (j > 0 && img.Blobs[j-1] >= b) {
				return nil, "", errors.New("invalid kit blob inventory")
			}
			rootFound = rootFound || b == img.SourceRootDigest[7:]
			platformFound = platformFound || b == img.PlatformManifestDigest[7:]
		}
		if !rootFound || !platformFound {
			return nil, "", errors.New("kit digest closure missing")
		}
		total += img.Bytes
		if total > 128*(1<<20) {
			return nil, "", errors.New("minimum kit exceeds byte budget")
		}
		path := filepath.Join(dir, w.filename)
		f, st, err := regularKitFile(path, img.Bytes)
		if err != nil {
			return nil, "", err
		}
		h := sha256.New()
		n, err := io.Copy(h, io.LimitReader(f, img.Bytes+1))
		f.Close()
		current, statErr := os.Lstat(path)
		if err != nil || n != img.Bytes || st.Size() != img.Bytes || statErr != nil ||
			!os.SameFile(st, current) || current.Size() != img.Bytes || hex.EncodeToString(h.Sum(nil)) != img.ArchiveSHA256 {
			return nil, "", errors.New("kit archive hash or identity mismatch")
		}
		links = append(links, archiveLink{w.filename, path})
	}
	digest := sha256.Sum256(raw)
	return links, hex.EncodeToString(digest[:]), nil
}

// Before any link is made, reject unexpected names/content in the private
// import directory. Never delete or rewrite existing files/cache.
func preflightKitLinks(dir string, links []archiveLink) error {
	if len(links) < 3 || len(links) > 4 {
		return errors.New("invalid image kit links")
	}
	want := []string{"00-pause.tar", "10-coredns.tar", "20-hello.tar.gz"}
	if len(links) == 4 {
		want = []string{"00-pause.tar", "10-coredns.tar", "15-busybox-lab.tar", "20-hello.tar.gz"}
	}
	expected := map[string]string{}
	for i, link := range links {
		if link.name != want[i] {
			return errors.New("unexpected experimental archive order")
		}
		if !isStorePath(link.source) || filepath.Base(link.name) != link.name || link.name == "" || expected[link.name] != "" {
			return errors.New("invalid pinned archive link")
		}
		expected[link.name] = link.source
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return errors.New("unsafe experimental import directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		target := expected[e.Name()]
		if target == "" || e.Type()&os.ModeSymlink == 0 {
			return fmt.Errorf("unexpected entry in experimental image import directory")
		}
		actual, err := os.Readlink(filepath.Join(dir, e.Name()))
		if err != nil || actual != target {
			return errors.New("existing experimental archive link differs")
		}
	}
	return nil
}
func prepareKitLinks(dir string, links []archiveLink) error {
	if err := preflightKitLinks(dir, links); err != nil {
		return err
	}
	for _, link := range links {
		if err := linkArchive(filepath.Join(dir, link.name), link.source); err != nil {
			return err
		}
	}
	return nil
}
