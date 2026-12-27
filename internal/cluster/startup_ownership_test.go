//go:build linux

package cluster

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExistingUpLocalFailureDoesNotStop(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	l, e := openLocation(root, "trial", true)
	if e != nil {
		t.Fatal(e)
	}
	defer l.close()
	s := fixtureState(t, "trial")
	// Actual ephemeral localhost listening sockets, no service or API
	// protocol. Client validation fails before any connection is made.
	api, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer api.Close()
	demo, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer demo.Close()
	s.APIPort = api.Addr().(*net.TCPAddr).Port
	s.DemoPort = demo.Addr().(*net.TCPAddr).Port
	if e = recordData(l, s, "fixture-mapping"); e != nil {
		t.Fatal(e)
	}
	if e = writePrivate(l.path("data/kubeconfig"), fixture(t, 6443)); e != nil {
		t.Fatal(e)
	}
	if _, e = clientEnvironment(l, s); e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink("missing", l.path("data/client-home/cache/unsafe")); e != nil {
		t.Fatal(e)
	}
	if e = l.save(s); e != nil {
		t.Fatal(e)
	}
	m, stop := fakeBusyManager(t, s)
	m.cgroupRoot = t.TempDir()
	cg := filepath.Join(m.cgroupRoot, s.ServerCGroup)
	if e = os.MkdirAll(cg, 0700); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(cg, "memory.swap.max"), []byte("0\n"), 0600); e != nil {
		t.Fatal(e)
	}
	o := options{name: s.Name, api: s.APIPort, demo: s.DemoPort, memory: s.Memory, cores: s.Cores, swapMiB: *s.SwapMiB, timeout: 2 * time.Second}
	r := runtimeConfig{version: s.Runtime, client: s.Client, launcher: s.Launcher}
	before, e := os.ReadFile(l.path("state.json"))
	if e != nil {
		t.Fatal(e)
	}
	start := time.Now()
	e = up(m, l, o, r, "", io.Discard)
	var local *localReadinessFailure
	if !errors.As(e, &local) || !strings.Contains(e.Error(), "existing cluster not stopped") || time.Since(start) > time.Second {
		t.Fatalf("existing health check did not promptly refuse safely: %v", e)
	}
	if _, e = os.Stat(stop); !os.IsNotExist(e) {
		t.Fatal("existing unit was stopped")
	}
	after, e := os.ReadFile(l.path("state.json"))
	if e != nil || string(before) != string(after) {
		t.Fatal("existing identity changed")
	}
}

func TestReadinessCleanupOnlyNewInvocation(t *testing.T) {
	for _, newlyLaunched := range []bool{false, true} {
		for _, cancelFirst := range []bool{false, true} {
			name := "existing"
			if newlyLaunched {
				name = "new"
			}
			if cancelFirst {
				name += "-canceled"
			}
			t.Run(name, func(t *testing.T) {
				l, e := openLocation(filepath.Join(t.TempDir(), "state"), "trial", true)
				if e != nil {
					t.Fatal(e)
				}
				defer l.close()
				s := fixtureState(t, "trial")
				m, stop := fakeBusyManager(t, s)
				gate, _ := newReadinessGate(context.Background(), time.Second)
				defer gate.cancel()
				if cancelFirst {
					gate.requestCancel()
				}
				closed := false
				e = finishCheckFailure(m, l, s, gate, func() { closed = true }, &localReadinessFailure{"synthetic local failure"}, true, newlyLaunched)
				if e == nil || !closed {
					t.Fatal("missing terminal failure")
				}
				if cancelFirst && !strings.Contains(e.Error(), "canceled") {
					t.Fatal("cancellation lost", e)
				}
				_, err := os.Stat(stop)
				if newlyLaunched && err != nil || !newlyLaunched && !os.IsNotExist(err) {
					t.Fatal("incorrect stop scope", err)
				}
			})
		}
	}
}

func TestLaunchRefusesNewlyObservedActiveUnit(t *testing.T) {
	l, e := openLocation(filepath.Join(t.TempDir(), "state"), "trial", true)
	if e != nil {
		t.Fatal(e)
	}
	defer l.close()
	s := fixtureState(t, "trial")
	m, stop := fakeBusyManager(t, s)
	s.ServerInvocation = ""
	s.ServerCGroup = ""
	if inv, e := m.launch(l, s, nil, ""); e == nil || inv != "" {
		t.Fatal("adopted previously unrecorded active unit")
	}
	if _, e = os.Stat(stop); !os.IsNotExist(e) {
		t.Fatal("unexpected stop")
	}
}
