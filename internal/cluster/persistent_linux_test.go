//go:build linux

package cluster

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func persistentFixture(t *testing.T) (*location, *State) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "root")
	if e := os.Mkdir(root, 0700); e != nil {
		t.Fatal(e)
	}
	l, e := openLocation(root, "pgtest", true)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(l.close)
	limits := defaultPIDLimits
	swap := 0
	s := &State{Schema: persistentSchema, Persistent: true, Name: "pgtest", Runtime: "1.36.6+k3s1", Client: "/nix/store/fixture/bin/kubectl", Launcher: "/nix/store/fixture/launcher", Backend: "outer-stock-experimental", APIPort: 16443, DemoPort: 18080, Memory: 4096, Cores: 4, SwapMiB: &swap, PIDLimits: &limits, Token: strings.Repeat("a", 32)}
	if e = recordData(l, s, "fixture"); e != nil {
		t.Fatal(e)
	}
	setFixturePersistentMapping(t, l, s)
	return l, s
}

func TestPersistentVolumeRecordReuseAndSubstitution(t *testing.T) {
	l, s := persistentFixture(t)
	if e := preparePersistent(l, s); e != nil {
		t.Fatal(e)
	}
	if s.PersistentInode == 0 || s.PersistentDev != s.DataDev {
		t.Fatal("identity missing")
	}
	if e := verifyPersistentVolume(l, s); e != nil {
		t.Fatal(e)
	}
	prior := s.PersistentInode
	if e := preparePersistent(l, s); e != nil || s.PersistentInode != prior {
		t.Fatal("reuse changed identity")
	}
	v := l.path("data/persistent/postgres")
	if e := os.Rename(v, v+"-original"); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(v, 0700); e != nil {
		t.Fatal(e)
	}
	if verifyPersistentVolume(l, s) == nil || preparePersistent(l, s) == nil {
		t.Fatal("adopted replacement")
	}
}

func TestPersistentRefusesUnrecordedPath(t *testing.T) {
	l, s := persistentFixture(t)
	if e := os.Mkdir(l.path("data/persistent"), 0700); e != nil {
		t.Fatal(e)
	}
	if preparePersistent(l, s) == nil || verifyPersistentVolume(l, s) == nil {
		t.Fatal("adopted unrecorded directory")
	}
}

func TestPersistentModeAndManifests(t *testing.T) {
	_, _, e := parse("up", []string{"--state-dir", "/home/fixture/state", "--experimental-persistent", "--experimental-learner"}, bytes.NewBuffer(nil))
	if e == nil {
		t.Fatal("combined modes accepted")
	}
	_, _, e = parse("up", []string{"--state-dir", "/var/lib/fixture", "--experimental-persistent"}, bytes.NewBuffer(nil))
	if e == nil {
		t.Fatal("masked path accepted")
	}
	o, _, e := parse("up", []string{"--state-dir", "/home/fixture/state", "--experimental-persistent"}, bytes.NewBuffer(nil))
	if e != nil || !o.persistent {
		t.Fatal(e)
	}
	l, s := persistentFixture(t)
	if e := preparePersistent(l, s); e != nil {
		t.Fatal(e)
	}
	a, b, e := persistentManifests(s)
	if e != nil {
		t.Fatal(e)
	}
	if !json.Valid(a) || !json.Valid(b) || !bytes.Contains(a, []byte("WaitForFirstConsumer")) || !bytes.Contains(a, []byte("kubernetes.io/no-provisioner")) || !bytes.Contains(b, []byte("Retain")) || !bytes.Contains(b, []byte(persistentMount)) || !bytes.Contains(b, []byte("nn-aaaaaaaaaaaa")) || bytes.Contains(b, []byte("hostPath")) {
		t.Fatal("unsafe static manifests")
	}
	args := serverArgs(l, s, "/private/rk")
	if len(args) != 13 || args[9] != "persistent" || args[12] != s.PersistentMapDigest {
		t.Fatalf("unexpected mode args: %d", len(args))
	}
	if e := os.Mkdir(l.path("data/k3s"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(l.path("data/k3s/server"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(l.path("data/k3s/server/manifests"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := stagePersistentManifests(l, s); e != nil {
		t.Fatal(e)
	}
	if e := stagePersistentManifests(l, s); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(l.path("data/k3s/server/manifests/nixnetes-static-pv.yaml"), []byte("tampered"), 0600); e != nil {
		t.Fatal(e)
	}
	if stagePersistentManifests(l, s) == nil {
		t.Fatal("changed PV declaration overwritten")
	}
	s.Learner = true
	if _, _, e = persistentManifests(s); e == nil {
		t.Fatal("learner storage declaration accepted")
	}
}

func TestPersistentDeclarationReadback(t *testing.T) {
	_, s := persistentFixture(t)
	class, pv, e := persistentManifests(s)
	if e != nil {
		t.Fatal(e)
	}
	for _, v := range []struct {
		body []byte
		pv   bool
	}{{class, false}, {pv, true}} {
		var m map[string]any
		if e = json.Unmarshal(v.body, &m); e != nil {
			t.Fatal(e)
		}
		meta := m["metadata"].(map[string]any)
		meta["uid"] = "fixture"
		if v.pv {
			m["spec"].(map[string]any)["claimRef"] = map[string]any{"name": "pg", "namespace": "default", "uid": "fixture-claim"}
		}
		raw, _ := json.Marshal(m)
		if !validatePersistentDeclaration(raw, v.body, v.pv) {
			t.Fatal("expected exact declaration declined")
		}
		if v.pv {
			m["spec"].(map[string]any)["local"].(map[string]any)["path"] = "/host/other"
		} else {
			meta["annotations"] = map[string]any{"storageclass.kubernetes.io/is-default-class": "true"}
		}
		raw, _ = json.Marshal(m)
		if validatePersistentDeclaration(raw, v.body, v.pv) {
			t.Fatal("changed declaration accepted")
		}
	}
}
