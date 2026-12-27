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

func TestPreflightProcessClassification(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		timeout      time.Duration
		cancel       bool
		want         error
	}{
		{"fast", "exit 0", time.Second, false, nil},
		{"delayed-success", "exec sleep 0.05", time.Second, false, nil},
		{"deadline", "exec sleep 10", 30 * time.Millisecond, false, context.DeadlineExceeded},
		{"cancel", "exec sleep 10", time.Second, true, context.Canceled},
		{"failed", "printf secret-token; exit 1", time.Second, false, errors.New("failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel {
				timer := time.AfterFunc(30*time.Millisecond, cancel)
				defer timer.Stop()
			}
			start := time.Now()
			raw, e := runPreflight(ctx, tc.timeout, []string{"PATH=/usr/bin:/bin"}, "/bin/sh", "-c", tc.script)
			if tc.want == nil {
				if e != nil {
					t.Fatal(e)
				}
				return
			}
			if e == nil {
				t.Fatal("false success")
			}
			if tc.want == context.Canceled || tc.want == context.DeadlineExceeded {
				if !errors.Is(e, tc.want) {
					t.Fatal(e)
				}
			}
			if time.Since(start) > 2*time.Second {
				t.Fatal("probe unbounded")
			}
			d := delegationFailure(raw, e)
			if strings.Contains(d.Error(), "secret-token") || strings.Contains(d.Error(), "unsupported host") {
				t.Fatal("raw or false unsupported diagnostic", d)
			}
		})
	}
}
func TestPreflightFixedDiagnostics(t *testing.T) {
	e := errors.New("failure")
	for _, d := range []string{"missing delegated controller: cpu", "missing delegated controller: memory", "missing delegated controller: pids", "missing delegated controller: cpuset", "delegated memory.swap.max=0 not verified", "delegated pids.max=64 not verified"} {
		msg := delegationFailure("private-stderr\n"+d+"\nprivate-token", e).Error()
		if !strings.Contains(msg, "unsupported host: "+d) || strings.Contains(msg, "private-") {
			t.Fatal(msg)
		}
		for _, c := range []error{context.Canceled, context.DeadlineExceeded} {
			if x := delegationFailure(d, c); !errors.Is(x, c) || strings.Contains(x.Error(), "unsupported host") {
				t.Fatal(x)
			}
		}
	}
	var b probeOutput
	n, e := b.Write(make([]byte, 10000))
	if e != nil || n != 10000 || len(b.String()) != 4096 {
		t.Fatal("unbounded output")
	}
}
func TestPreflightCleanupOwnedOnly(t *testing.T) {
	unit := "nixnetes-preflight-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.service"
	desc := "Nixnetes delegated preflight aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, mode := range []string{"owned", "wrong-owner", "wrong-group", "not-found", "stop-fail", "still-active", "empty-fail"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			script := filepath.Join(dir, "ctl")
			log := filepath.Join(dir, "stopped")
			group := "/user.slice/user-1000.slice/user@1000.service/app.slice/" + unit
			observed := desc
			if mode == "wrong-owner" {
				observed = "foreign"
			}
			observedGroup := group
			if mode == "wrong-group" {
				observedGroup = "/user.slice/wrong.service"
			}
			active := "printf '%s\\n' 'LoadState=loaded' 'ActiveState=active' 'Description=" + observed + "' 'InvocationID=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' 'ControlGroup=" + observedGroup + "'"
			inactive := "printf '%s\\n' 'LoadState=not-found' 'ActiveState=inactive'"
			if mode == "not-found" {
				active = inactive
			}
			if mode == "still-active" {
				inactive = active
			}
			stop := "touch '" + log + "'; exit 0"
			if mode == "stop-fail" {
				stop = "exit 1"
			}
			src := "#!/bin/sh\ncase \"$2\" in\nshow) if test -e '" + log + "'; then " + inactive + "; else " + active + "; fi;;\nstop) " + stop + ";;\nesac\n"
			if e := os.WriteFile(script, []byte(src), 0700); e != nil {
				t.Fatal(e)
			}
			checked := false
			e := (manager{ctl: script}).cleanupPreflightChecked(unit, desc, func(s string) error {
				checked = true
				if mode == "empty-fail" {
					return errors.New("not empty")
				}
				return nil
			})
			if mode == "owned" {
				if e != nil || !checked {
					t.Fatal(e)
				}
			} else if e == nil {
				t.Fatal("unsafe cleanup confirmed")
			}
			_, err := os.Stat(log)
			if mode == "wrong-owner" || mode == "wrong-group" || mode == "not-found" {
				if !os.IsNotExist(err) {
					t.Fatal("foreign/absent unit stopped")
				}
			}
		})
	}
}
func TestPreflightDelegationArgumentsAndInterruptedCleanup(t *testing.T) {
	for _, mode := range []string{"success", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			ctl := filepath.Join(dir, "ctl")
			run := filepath.Join(dir, "run")
			log := filepath.Join(dir, "args")
			script := "#!/bin/sh\nif test \"$3\" = --property=Version; then exit 0; fi\nprintf '%s\\n' 'LoadState=not-found' 'ActiveState=inactive'\n"
			if e := os.WriteFile(ctl, []byte(script), 0700); e != nil {
				t.Fatal(e)
			}
			script = "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + log + "'\n"
			if mode == "cancel" {
				script += "exec sleep 10\n"
			} else {
				script += "exit 0\n"
			}
			if e := os.WriteFile(run, []byte(script), 0700); e != nil {
				t.Fatal(e)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "cancel" {
				timer := time.AfterFunc(150*time.Millisecond, cancel)
				defer timer.Stop()
			}
			e := (manager{ctl: ctl, run: run, probe: "synthetic-test-probe"}).ensureBus(ctx)
			if mode == "success" && e != nil {
				t.Fatal(e)
			}
			if mode == "cancel" && (!errors.Is(e, context.Canceled) || strings.Contains(e.Error(), "unsupported")) {
				t.Fatal(e)
			}
			b, e := os.ReadFile(log)
			if e != nil {
				t.Fatal(e)
			}
			for _, want := range []string{"--unit=nixnetes-preflight-", "--description=Nixnetes delegated preflight ", "--collect", "--wait", "--pipe", "--property=Delegate=yes", "--property=MemoryMax=64M", "--property=MemorySwapMax=0", "--property=CPUQuota=25%", "--property=TasksMax=64", "--property=TimeoutStartSec=30s", "--property=RuntimeMaxSec=30s", "--property=TimeoutStopSec=2s", "--property=KillMode=control-group", "synthetic-test-probe"} {
				if !strings.Contains(string(b), want) {
					t.Fatal("missing argument", want)
				}
			}
		})
	}
}
