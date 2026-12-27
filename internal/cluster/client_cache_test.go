//go:build linux

package cluster

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestExpectedCacheNormalizationAndHostileEntries(t *testing.T) {
	for _, mode := range []string{"legitimate-discovery", "legitimate-http", "wrong-endpoint", "other-path", "non-cache", "world-write", "wrong-mode", "special-mode", "symlink", "hardlink", "directory-write"} {
		t.Run(mode, func(t *testing.T) {
			l, e := openLocation(filepath.Join(t.TempDir(), "state"), "trial", true)
			if e != nil {
				t.Fatal(e)
			}
			defer l.close()
			s := &State{Token: "0123456789abcdef0123456789abcdef", Client: "/nix/store/fixture/bin/kubectl", APIPort: 16443}
			if e = recordData(l, s, "fixture-mapping"); e != nil {
				t.Fatal(e)
			}
			if _, e = clientEnvironment(l, s); e != nil {
				t.Fatal(e)
			}
			rel := "cache/discovery/127.0.0.1_16443/apps/v1/serverresources.json"
			switch mode {
			case "legitimate-http":
				rel = "cache/http/" + strings.Repeat("a", 64)
			case "wrong-endpoint":
				rel = "cache/discovery/127.0.0.1_16444/servergroups.json"
			case "other-path":
				rel = "cache/discovery/127.0.0.1_16443/arbitrary"
			case "non-cache":
				rel = "config/servergroups.json"
			}
			path := l.path("data/client-home/" + rel)
			if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
				t.Fatal(e)
			}
			outside := filepath.Join(t.TempDir(), "fixture")
			if e = os.WriteFile(outside, []byte("outside"), 0600); e != nil {
				t.Fatal(e)
			}
			switch mode {
			case "symlink":
				if e = os.Symlink(outside, path); e != nil {
					t.Fatal(e)
				}
			case "hardlink":
				if e = os.Link(outside, path); e != nil {
					t.Fatal(e)
				}
				if e = os.Chmod(outside, 0660); e != nil {
					t.Fatal(e)
				}
			case "directory-write":
				if e = os.Mkdir(path, 0700); e != nil {
					t.Fatal(e)
				}
				if e = os.Chmod(path, 0770); e != nil {
					t.Fatal(e)
				}
			default:
				if e = os.WriteFile(path, []byte("generated"), 0600); e != nil {
					t.Fatal(e)
				}
				chmod := os.FileMode(0660)
				if mode == "world-write" {
					chmod = 0666
				}
				if mode == "wrong-mode" {
					chmod = 0640
				}
				if mode == "special-mode" {
					chmod = 0660 | os.ModeSetgid
				}
				if e = os.Chmod(path, chmod); e != nil {
					t.Fatal(e)
				}
			}
			before, e := os.Lstat(path)
			if e != nil {
				t.Fatal(e)
			}
			_, e = clientEnvironment(l, s)
			st, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(mode, "legitimate") {
				if e != nil || st.Mode().Perm() != 0600 {
					t.Fatal("expected cache not normalized", e, st.Mode())
				}
			} else if e == nil || st.Mode() != before.Mode() {
				t.Fatal("hostile cache accepted or changed", mode, e, st.Mode(), before.Mode())
			}
			b, e := os.ReadFile(outside)
			if e != nil || string(b) != "outside" {
				t.Fatal("outside sentinel changed", e)
			}
			if mode == "hardlink" {
				st, e = os.Stat(outside)
				if e != nil || st.Mode().Perm() != 0660 {
					t.Fatal("outside hardlink target chmoded")
				}
			}
		})
	}
}
func TestNormalizeCacheRejectsSubstitutedInodeAndGID(t *testing.T) {
	l, e := openLocation(filepath.Join(t.TempDir(), "state"), "trial", true)
	if e != nil {
		t.Fatal(e)
	}
	defer l.close()
	s := &State{Token: "0123456789abcdef0123456789abcdef", Client: "/nix/store/fixture/bin/kubectl", APIPort: 16443}
	if e = recordData(l, s, "fixture-mapping"); e != nil {
		t.Fatal(e)
	}
	if _, e = clientEnvironment(l, s); e != nil {
		t.Fatal(e)
	}
	home, e := openPrivateDirectory(l.path("data/client-home"))
	if e != nil {
		t.Fatal(e)
	}
	defer home.Close()
	rel := "cache/http/" + strings.Repeat("b", 64)
	path := l.path("data/client-home/" + rel)
	if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, []byte("observed"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(path, 0660); e != nil {
		t.Fatal(e)
	}
	st, e := os.Lstat(path)
	if e != nil {
		t.Fatal(e)
	}
	observed := *st.Sys().(*syscall.Stat_t)
	wrong := observed
	wrong.Gid++
	if sameCacheFile(observed, wrong, 0660) {
		t.Fatal("wrong group accepted")
	}
	wrong = observed
	wrong.Uid++
	if sameCacheFile(observed, wrong, 0660) {
		t.Fatal("wrong owner accepted")
	}
	if e = os.Rename(path, path+".old"); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, []byte("replacement"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(path, 0660); e != nil {
		t.Fatal(e)
	}
	if e = normalizeKubectlCacheFile(home, rel, s.APIPort, observed); e == nil {
		t.Fatal("substituted inode accepted")
	}
	st, e = os.Stat(path)
	if e != nil || st.Mode().Perm() != 0660 {
		t.Fatal("substituted inode changed", e)
	}
}
