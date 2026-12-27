//go:build linux

package cluster

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func hashFixture(raw []byte) string { h := sha256.Sum256(raw); return hex.EncodeToString(h[:]) }

// Tiny synthetic fixture exercises runtime inventory binding, not OCI
// authenticity/import. Actual derivation and splitter are reviewed separately.
func fakeKit(t *testing.T, version, profile string) (string, map[string]any) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "images"), 0700); err != nil {
		t.Fatal(err)
	}
	root := strings.Repeat("a", 64)
	manifest := strings.Repeat("b", 64)
	images := []any{}
	for _, w := range expectedKit(profile) {
		raw := []byte("synthetic archive " + w.name)
		if err := os.WriteFile(filepath.Join(dir, "images", w.filename), raw, 0600); err != nil {
			t.Fatal(err)
		}
		images = append(images, map[string]any{"name": w.name, "filename": w.filename,
			"source_root_digest": "sha256:" + root, "platform_manifest_digest": "sha256:" + manifest,
			"archive_sha256": hashFixture(raw), "bytes": len(raw), "blobs": []string{root, manifest}})
	}
	inv := map[string]any{"version": version, "platform": "linux/amd64", "expected_official_compressed_sha256": officialImageHashes[version],
		"input_tar_sha256": strings.Repeat("c", 64), "input_tar_bytes": 1234, "images": images}
	saveKitInventory(t, dir, inv)
	return dir, inv
}
func saveKitInventory(t *testing.T, dir string, inv map[string]any) {
	t.Helper()
	raw, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "inventory.json"), append(raw, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
}
func TestExperimentalImageKitExactPinsAndProfiles(t *testing.T) {
	for version := range officialImageHashes {
		for _, profile := range []string{minimalProfile, minimalLabProfile} {
			t.Run(version+"/"+profile, func(t *testing.T) {
				dir, _ := fakeKit(t, version, profile)
				links, digest, err := verifyImageKit(dir, version, profile)
				if err != nil || len(links) != len(expectedKit(profile)) || !hex64.MatchString(digest) {
					t.Fatalf("verify: %v %v", links, err)
				}
				for i, w := range expectedKit(profile) {
					if links[i].name != w.filename || links[i].source != filepath.Join(dir, "images", w.filename) {
						t.Fatal("wrong archive link")
					}
				}
				if _, _, err = verifyImageKit(dir, "unknown", profile); err == nil {
					t.Fatal("unknown K3s pin accepted")
				}
				other := minimalProfile
				if profile == minimalProfile {
					other = minimalLabProfile
				}
				if _, _, err = verifyImageKit(dir, version, other); err == nil {
					t.Fatal("lab and normal profiles interchangeable")
				}
			})
		}
	}
}
func TestExperimentalImageKitRejectsTamper(t *testing.T) {
	for _, mode := range []string{"version", "platform", "official-hash", "wrong-name", "archive-hash", "archive-content", "archive-size", "extra-file", "symlink", "root-closure", "duplicate-key", "unknown-field", "unexpected-dir"} {
		t.Run(mode, func(t *testing.T) {
			version := "1.35.10+k3s1"
			dir, inv := fakeKit(t, version, minimalProfile)
			img := inv["images"].([]any)[0].(map[string]any)
			archive := filepath.Join(dir, "images", img["filename"].(string))
			switch mode {
			case "version":
				inv["version"] = "1.36.6+k3s1"
			case "platform":
				inv["platform"] = "linux/arm64"
			case "official-hash":
				inv["expected_official_compressed_sha256"] = strings.Repeat("f", 64)
			case "wrong-name":
				img["name"] = "untrusted:latest"
			case "archive-hash":
				img["archive_sha256"] = strings.Repeat("f", 64)
			case "archive-content":
				if err := os.WriteFile(archive, []byte(strings.Repeat("x", int(img["bytes"].(int)))), 0600); err != nil {
					t.Fatal(err)
				}
			case "archive-size":
				img["bytes"] = 1
			case "extra-file":
				if err := os.WriteFile(filepath.Join(dir, "images", "full.tar.zst"), []byte("x"), 0600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				other := filepath.Join(t.TempDir(), "archive")
				raw, err := os.ReadFile(archive)
				if err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(other, raw, 0600); err != nil {
					t.Fatal(err)
				}
				if err = os.Remove(archive); err != nil {
					t.Fatal(err)
				}
				if err = os.Symlink(other, archive); err != nil {
					t.Fatal(err)
				}
			case "root-closure":
				img["blobs"] = []string{strings.Repeat("b", 64)}
			case "unknown-field":
				inv["unknown"] = "x"
			case "unexpected-dir":
				if err := os.Mkdir(filepath.Join(dir, "unknown"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			saveKitInventory(t, dir, inv)
			if mode == "duplicate-key" {
				path := filepath.Join(dir, "inventory.json")
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				raw = []byte(strings.Replace(string(raw), `"platform":"linux/amd64"`, `"platform":"linux/amd64","platform":"linux/amd64"`, 1))
				if err = os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := verifyImageKit(dir, version, minimalProfile); err == nil {
				t.Fatal("accepted tampered kit")
			}
		})
	}
}
func TestExperimentalProfileStateBinding(t *testing.T) {
	hash := strings.Repeat("a", 64)
	full := runtimeConfig{imageProfile: "full"}
	if !sameImageProfile(&State{}, full) || !sameImageProfile(&State{ImageProfile: "full"}, full) {
		t.Fatal("legacy full profile rejected")
	}
	minimal := runtimeConfig{imageProfile: minimalProfile, imageKitIdentity: hash}
	if sameImageProfile(&State{}, minimal) || sameImageProfile(&State{ImageProfile: minimalLabProfile, ImageKitIdentity: hash}, minimal) ||
		sameImageProfile(&State{ImageProfile: minimalProfile, ImageKitIdentity: strings.Repeat("b", 64)}, minimal) {
		t.Fatal("profile/kit changed")
	}
	if !sameImageProfile(&State{ImageProfile: minimalProfile, ImageKitIdentity: hash}, minimal) {
		t.Fatal("same kit profile rejected")
	}
	if validImageProfile(minimalProfile, "") || validImageProfile("full", hash) || validImageProfile("unknown", hash) {
		t.Fatal("invalid state accepted")
	}
	if kitIdentity("/nix/store/kit", "/nix/store/hello", hash) == kitIdentity("/nix/store/kit", "/nix/store/other", hash) {
		t.Fatal("Hello not bound")
	}
}
func TestExperimentalImportDirectoryRefusesExistingUnexpectedState(t *testing.T) {
	dir := t.TempDir()
	links := []archiveLink{{"00-pause.tar", "/nix/store/synthetic-kit/00-pause.tar"}, {"10-coredns.tar", "/nix/store/synthetic-kit/10-coredns.tar"}, {"20-hello.tar.gz", "/nix/store/synthetic-hello"}}
	if err := preflightKitLinks(dir, links); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(links[0].source, filepath.Join(dir, links[0].name)); err != nil {
		t.Fatal(err)
	}
	if err := preflightKitLinks(dir, links); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(dir, ".cache.json")
	if err := os.WriteFile(sentinel, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := preflightKitLinks(dir, links); err == nil {
		t.Fatal("cache accepted")
	}
	raw, err := os.ReadFile(sentinel)
	if err != nil || string(raw) != "untouched" {
		t.Fatal("cache mutated")
	}
	if err = os.Remove(sentinel); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink("/nix/store/other", filepath.Join(dir, links[1].name)); err != nil {
		t.Fatal(err)
	}
	if err = preflightKitLinks(dir, links); err == nil {
		t.Fatal("wrong target accepted")
	}
	links[0].name = "arbitrary.tar"
	if err = preflightKitLinks(t.TempDir(), links); err == nil {
		t.Fatal("unexpected archive name accepted")
	}
}

func TestExperimentalImageProfileMismatchDoesNotAdoptOrStop(t *testing.T) {
	for _, mode := range []string{"full-to-minimal", "minimal-to-full", "normal-to-lab", "different-kit"} {
		t.Run(mode, func(t *testing.T) {
			l, err := openLocation(filepath.Join(t.TempDir(), "state"), "trial", true)
			if err != nil {
				t.Fatal(err)
			}
			defer l.close()
			s := fixtureState(t, "trial")
			h := strings.Repeat("a", 64)
			r := runtimeConfig{version: s.Runtime, client: s.Client, launcher: s.Launcher, imageProfile: "full"}
			switch mode {
			case "full-to-minimal":
				r.imageProfile = minimalProfile
				r.imageKitIdentity = h
			case "minimal-to-full":
				s.ImageProfile = minimalProfile
				s.ImageKitIdentity = h
			case "normal-to-lab":
				s.ImageProfile = minimalProfile
				s.ImageKitIdentity = h
				r.imageProfile = minimalLabProfile
				r.imageKitIdentity = h
			case "different-kit":
				s.ImageProfile = minimalProfile
				s.ImageKitIdentity = h
				r.imageProfile = minimalProfile
				r.imageKitIdentity = strings.Repeat("b", 64)
			}
			if err = l.save(s); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(l.path("state.json"))
			if err != nil {
				t.Fatal(err)
			}
			m, stopped := fakeBusyManager(t, s)
			o := options{name: s.Name, api: s.APIPort, demo: s.DemoPort, memory: s.Memory, cores: s.Cores, swapMiB: *s.SwapMiB, pidLimits: *s.PIDLimits, timeout: time.Second}
			err = up(context.Background(), m, l, o, r, "", io.Discard)
			if err == nil || !strings.Contains(err.Error(), "reuse same profile/resources") {
				t.Fatalf("incorrect refusal: %v", err)
			}
			after, err := os.ReadFile(l.path("state.json"))
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("existing state changed")
			}
			if _, err = os.Stat(stopped); !os.IsNotExist(err) {
				t.Fatal("existing unit stopped")
			}
		})
	}
}
