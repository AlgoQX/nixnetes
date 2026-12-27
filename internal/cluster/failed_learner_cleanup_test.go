//go:build linux

package cluster

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func failedLearnerFixture(t *testing.T) (*location, *State) {
	t.Helper()
	l, e := openLocation(filepath.Join(t.TempDir(), "state"), "trial", true)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(l.close)
	s := fixtureState(t, "trial")
	s.Learner = true
	s.Schema = learnerSchema
	if e = recordData(l, s, "fixture-mapping"); e != nil {
		t.Fatal(e)
	}
	for _, p := range []string{"data/kubeconfig", learnerCredentialName, ".learner-stage-0123456789abcdef0123456789abcdef", "kubeconfig.json", "server.log", "data/pki"} {
		if e = writePrivate(l.path(p), []byte("synthetic")); e != nil {
			t.Fatal(e)
		}
	}
	return l, s
}

func TestFailedLearnerCredentialCleanup(t *testing.T) {
	for _, tc := range []struct {
		name            string
		probeFailure    int
		listener        int
		rejectedPath    string
		unknownIdentity bool
	}{
		{name: "clear"},
		{name: "api-listener", listener: 1},
		{name: "demo-listener", listener: 2},
		{name: "api-ambiguous", probeFailure: 1},
		{name: "demo-ambiguous", probeFailure: 2},
		{name: "symlink", rejectedPath: "symlink"},
		{name: "hardlink", rejectedPath: "hardlink"},
		{name: "moved-data", rejectedPath: "moved"},
		{name: "unknown-identity", unknownIdentity: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, s := failedLearnerFixture(t)
			foreign := filepath.Join(t.TempDir(), "foreign")
			if e := os.WriteFile(foreign, []byte("foreign"), 0600); e != nil {
				t.Fatal(e)
			}
			if tc.rejectedPath == "moved" {
				if e := os.Rename(l.path("data"), l.path("old-data")); e != nil {
					t.Fatal(e)
				}
				if e := os.Mkdir(l.path("data"), 0700); e != nil {
					t.Fatal(e)
				}
			} else if tc.rejectedPath != "" {
				if e := os.Remove(l.path("data/kubeconfig")); e != nil {
					t.Fatal(e)
				}
				var e error
				if tc.rejectedPath == "symlink" {
					e = os.Symlink(foreign, l.path("data/kubeconfig"))
				} else {
					e = os.Link(foreign, l.path("data/kubeconfig"))
				}
				if e != nil {
					t.Fatal(e)
				}
			}
			if tc.unknownIdentity {
				s.ServerInvocation = ""
			}
			calls := 0
			e := failedLearnerCredentialCleanup(l, s, func(port int) (bool, error) {
				calls++
				if calls > 2 || port != []int{s.APIPort, s.DemoPort}[calls-1] {
					t.Fatalf("unexpected port probe %d", port)
				}
				if calls == tc.probeFailure {
					return false, errors.New("synthetic ambiguity")
				}
				return calls == tc.listener, nil
			})
			success := tc.name == "clear"
			if success != (e == nil) {
				t.Fatalf("cleanup outcome: %v", e)
			}
			for _, p := range []string{learnerCredentialName, ".learner-stage-0123456789abcdef0123456789abcdef", "kubeconfig.json"} {
				_, err := os.Lstat(l.path(p))
				if success && !os.IsNotExist(err) || !success && err != nil {
					t.Fatalf("credential %s: %v", p, err)
				}
			}
			if success {
				if _, err := os.Lstat(l.path("data/kubeconfig")); !os.IsNotExist(err) {
					t.Fatal("raw credential retained", err)
				}
			}
			for _, p := range []string{"state.json", ".nixnetes-data-owner", "server.log"} {
				if _, err := os.Stat(l.path(p)); err != nil {
					t.Fatal("lost retained state", p, err)
				}
			}
			pki := "data/pki"
			if tc.rejectedPath == "moved" {
				pki = "old-data/pki"
			}
			if b, err := os.ReadFile(l.path(pki)); err != nil || string(b) != "synthetic" {
				t.Fatal("changed retained PKI", err)
			}
			if b, err := os.ReadFile(foreign); err != nil || string(b) != "foreign" {
				t.Fatal("changed foreign target", err)
			}
		})
	}
}

func TestFailedLearnerReadinessCleanup(t *testing.T) {
	for _, tc := range []struct {
		name                                          string
		newlyLaunched, allowStop, cancel, badIdentity bool
	}{
		{name: "failure", newlyLaunched: true, allowStop: true},
		{name: "cancel", newlyLaunched: true, allowStop: true, cancel: true},
		{name: "not-new", allowStop: true},
		{name: "unsafe", newlyLaunched: true},
		{name: "stop-refused", newlyLaunched: true, allowStop: true, badIdentity: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, s := failedLearnerFixture(t)
			// Avoid assuming the test host's procfs conforms: verify the
			// same listener probe that production uses before asserting
			// successful removal on the real integration path.
			for _, p := range []int{s.APIPort, s.DemoPort} {
				if found, e := loopbackState(p); e != nil || found {
					t.Skipf("test host cannot establish a free selected port: %v", e)
				}
			}
			m, stop := fakeBusyManager(t, s)
			if tc.badIdentity {
				s.ServerInvocation = "00000000000000000000000000000000"
			}
			gate, _ := newReadinessGate(context.Background(), time.Second)
			defer gate.cancel()
			if tc.cancel {
				gate.requestCancel()
			}
			cause := errors.New("original failure")
			closed := false
			e := finishCheckFailure(m, l, s, gate, func() { closed = true }, cause, tc.allowStop, tc.newlyLaunched)
			if !closed || !errors.Is(e, cause) || tc.cancel && !strings.Contains(e.Error(), "canceled") {
				t.Fatal("lost terminal failure", e)
			}
			success := tc.newlyLaunched && tc.allowStop && !tc.badIdentity
			_, err := os.Stat(stop)
			if success && err != nil || !success && !os.IsNotExist(err) {
				t.Fatal("incorrect stop scope", err)
			}
			_, err = os.Stat(l.path(learnerCredentialName))
			if success && !os.IsNotExist(err) || !success && err != nil {
				t.Fatal("wrong cleanup outcome", e, err)
			}
			if success && !strings.Contains(e.Error(), "retained PKI not revoked") {
				t.Fatal("missing scoped disclosure", e)
			}
		})
	}
}
