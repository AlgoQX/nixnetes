//go:build linux

package cluster

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const gateNonce = "0123456789abcdef0123456789abcdef"
const gateUID = "01234567-89ab-cdef-0123-456789abcdef"
const gateNode = "nn-0123456789ab"

func gateText() string {
	return "nonce=" + gateNonce + "\ninterface_mtu=1500\nFLANNEL_NETWORK=10.42.0.0/16\nFLANNEL_SUBNET=10.42.1.1/24\nFLANNEL_MTU=1500\nFLANNEL_IPMASQ=true\n"
}
func TestColdFlannelStrictMetadata(t *testing.T) {
	want, e := parseColdFlannel([]byte(gateText()), gateNonce)
	if e != nil || want.podCIDR != "10.42.1.0/24" {
		t.Fatal(want, e)
	}
	for _, tc := range []struct{ from, to string }{
		{gateNonce, strings.Repeat("f", 32)}, {"10.42.0.0/16", "10.43.0.0/16"}, {"10.42.1.1/24", "10.42.1.0/24"},
		{"10.42.1.1/24", "10.42.1.2/24"}, {"10.42.1.1/24", "10.43.1.1/24"}, {"10.42.1.1/24", "10.42.1.1/16"},
		{"interface_mtu=1500", "interface_mtu=1400"}, {"FLANNEL_MTU=1500", "FLANNEL_MTU=1"},
		{"FLANNEL_MTU=1500", "FLANNEL_MTU=01500"}, {"FLANNEL_IPMASQ=true", "FLANNEL_IPMASQ=false"},
		{"FLANNEL_IPMASQ=true", "FLANNEL_UNKNOWN=true"}, {"FLANNEL_IPMASQ=true", "FLANNEL_MTU=1500"},
		{"FLANNEL_SUBNET=10.42.1.1/24", "FLANNEL_SUBNET=$(touch no)"},
		{"FLANNEL_IPMASQ=true\n", "FLANNEL_IPMASQ=true"}, {"FLANNEL_IPMASQ=true\n", "FLANNEL_IPMASQ=true\nextra=1\n"},
	} {
		bad := strings.Replace(gateText(), tc.from, tc.to, 1)
		if _, e := parseColdFlannel([]byte(bad), gateNonce); e == nil {
			t.Fatalf("accepted %q", tc.to)
		}
	}
}
func gateNodeJSON() string {
	return `{"apiVersion":"v1","kind":"Node","metadata":{"name":"` + gateNode + `","uid":"` + gateUID + `","resourceVersion":"12"},"spec":{"podCIDR":"10.42.1.0/24","podCIDRs":["10.42.1.0/24"],"taints":[{"key":"node.kubernetes.io/not-ready","effect":"NoSchedule"},{"key":"` + coldFlannelKey + `","value":"` + gateNonce + `","effect":"NoSchedule"},{"key":"other.example/test","value":"keep","effect":"NoExecute"}]},"status":{"conditions":[{"type":"Ready","status":"False"}]}}`
}
func gateListJSON(node string) []byte {
	return []byte(`{"apiVersion":"v1","kind":"NodeList","items":[` + node + `]}`)
}
func TestColdFlannelCASOnlyOwnTaint(t *testing.T) {
	subnet := coldSubnet{"10.42.1.0/24"}
	patch, uid, ready, e := coldFlannelPatch(gateListJSON(gateNodeJSON()), gateNode, gateNonce, subnet)
	if e != nil || !ready || uid != gateUID {
		t.Fatal(ready, uid, e)
	}
	var ops []map[string]any
	if e = json.Unmarshal(patch, &ops); e != nil || len(ops) != 5 {
		t.Fatal(string(patch), e)
	}
	want := []string{"/metadata/uid", "/metadata/resourceVersion", "/spec/podCIDR", "/spec/taints/1", "/spec/taints/1"}
	for i, path := range want {
		op := "test"
		if i == 4 {
			op = "remove"
		}
		if ops[i]["path"] != path || ops[i]["op"] != op {
			t.Fatal(ops)
		}
	}
	if ops[0]["value"] != gateUID || ops[1]["value"] != "12" || ops[2]["value"] != subnet.podCIDR {
		t.Fatal(ops)
	}
	if got := ops[3]["value"].(map[string]any); got["key"] != coldFlannelKey || got["value"] != gateNonce || got["effect"] != "NoSchedule" || len(got) != 3 {
		t.Fatal(got)
	}
	if _, exists := ops[4]["value"]; exists {
		t.Fatal("remove must not replace taints")
	}
	// Other taints remain, and readiness remains false until normal checks.
	after := strings.Replace(gateNodeJSON(), `{"key":"`+coldFlannelKey+`","value":"`+gateNonce+`","effect":"NoSchedule"},`, "", 1)
	if !coldFlannelPatchConfirmed([]byte(after), gateNode, gateUID, subnet) || coldFlannelPatchConfirmed([]byte(gateNodeJSON()), gateNode, gateUID, subnet) {
		t.Fatal("incorrect response confirmation")
	}
	if coldFlannelPatchConfirmed([]byte(strings.Replace(after, gateUID, strings.Repeat("a", 36), 1)), gateNode, gateUID, subnet) {
		t.Fatal("foreign UID accepted")
	}
	for _, tc := range []struct{ from, to string }{
		{gateNonce, strings.Repeat("f", 32)}, {gateNode, "foreign"},
		{gateUID, "baduid"}, {`"resourceVersion":"12"`, `"resourceVersion":""`},
		{`"podCIDR":"10.42.1.0/24"`, `"podCIDR":"10.42.2.0/24"`},
		{`"podCIDRs":["10.42.1.0/24"]`, `"podCIDRs":["10.42.1.0/24","2001:db8::/64"]`},
		{coldFlannelKey, "other.example/gate"}, {`"value":"` + gateNonce + `","effect":"NoSchedule"`, `"value":"` + gateNonce + `","effect":"NoExecute"`},
		{`"value":"` + gateNonce + `","effect":"NoSchedule"`, `"value":"` + gateNonce + `","effect":"NoSchedule","timeAdded":"2026-12-20T00:00:00Z"`},
	} {
		if _, _, ready, e := coldFlannelPatch(gateListJSON(strings.Replace(gateNodeJSON(), tc.from, tc.to, 1)), gateNode, gateNonce, subnet); e == nil || ready {
			t.Fatalf("accepted %q", tc.to)
		}
	}
	if _, _, ready, e := coldFlannelPatch(gateListJSON(gateNodeJSON()+","+gateNodeJSON()), gateNode, gateNonce, subnet); e == nil || ready {
		t.Fatal("multiple nodes accepted")
	}
	if _, _, ready, e := coldFlannelPatch(gateListJSON(""), gateNode, gateNonce, subnet); e != nil || ready {
		t.Fatal("empty node list should wait", ready, e)
	}
}

func TestColdFlannelExistingStateNoReuse(t *testing.T) {
	for _, mode := range []string{"flag-on-existing", "existing-gate", "released-gate"} {
		t.Run(mode, func(t *testing.T) {
			l, e := openLocation(filepath.Join(t.TempDir(), "state"), "trial", true)
			if e != nil {
				t.Fatal(e)
			}
			defer l.close()
			s := fixtureState(t, "trial")
			o := options{name: s.Name, pidLimits: *s.PIDLimits, timeout: time.Second, coldFlannelGate: mode == "flag-on-existing"}
			if mode != "flag-on-existing" {
				s.ColdFlannelNonce = gateNonce
				s.ColdFlannelReleased = mode == "released-gate"
			}
			if e = l.save(s); e != nil {
				t.Fatal(e)
			}
			before, e := os.ReadFile(l.path("state.json"))
			if e != nil {
				t.Fatal(e)
			}
			if e = up(context.Background(), manager{}, l, o, runtimeConfig{}, "", io.Discard); e == nil || !strings.Contains(e.Error(), "forbids existing state") {
				t.Fatal(e)
			}
			after, e := os.ReadFile(l.path("state.json"))
			if e != nil || string(before) != string(after) {
				t.Fatal("existing state modified", e)
			}
		})
	}
}
func TestColdFlannelDefaultAndOptInArguments(t *testing.T) {
	l := &location{dir: "/tmp/private-state"}
	s := State{Token: gateNonce, Launcher: "/nix/store/launcher", APIPort: 16443, DemoPort: 18080, PIDLimits: &defaultPIDLimits}
	original := serverArgs(l, &s, "/tmp/private-state/data/rk-run")
	s.ColdFlannelNonce = gateNonce
	opted := serverArgs(l, &s, "/tmp/private-state/data/rk-run")
	if len(original) != 9 || len(opted) != 10 || strings.Join(opted[:9], "|") != strings.Join(original, "|") || opted[9] != gateNonce {
		t.Fatal(original, opted)
	}
}

func TestColdFlannelCaptureBound(t *testing.T) {
	var capture coldCapture
	// LimitedReader has no WriterTo; io.Copy would prefer a promoted
	// Buffer.ReadFrom on the old embedded destination and bypass Write.
	if _, promoted := any(&capture).(io.ReaderFrom); promoted {
		t.Fatal("capture exposes uncapped ReadFrom")
	}
	src := io.LimitReader(strings.NewReader(strings.Repeat("x", 300*1024)), 300*1024)
	if _, e := io.Copy(&capture, src); e == nil || !capture.exceeded || len(capture.Bytes()) > 256*1024 {
		t.Fatalf("capture bound not enforced: bytes=%d exceeded=%v err=%v", len(capture.Bytes()), capture.exceeded, e)
	}
	var exact coldCapture
	if n, e := io.Copy(&exact, io.LimitReader(strings.NewReader(strings.Repeat("x", 256*1024)), 256*1024)); e != nil || n != 256*1024 || exact.exceeded {
		t.Fatal(n, e)
	}
}

// Optional real pinned client, only against an ephemeral localhost TLS
// endpoint. This is a transport/CAS fixture, not a live K3s/Flannel proof.
func TestColdFlannelPinnedClientCAS(t *testing.T) {
	binary := os.Getenv("NIXNETES_TEST_PINNED_KUBECTL")
	if binary == "" {
		t.Skip("exact standalone kubectl fixture not provided")
	}
	if e := verifyPinnedClient(binary, binary); e != nil {
		t.Fatal(e)
	}
	t.Setenv("NIXNETES_CLIENT", binary)
	for _, mode := range []string{"success", "conflict", "missing-marker", "linked-marker", "stale-marker", "oversized-list"} {
		t.Run(mode, func(t *testing.T) {
			oldMask := syscall.Umask(0077)
			defer syscall.Umask(oldMask)
			var patchCalls atomic.Int32
			var nodeCalls atomic.Int32
			expectedPatch, _, _, e := coldFlannelPatch(gateListJSON(gateNodeJSON()), gateNode, gateNonce, coldSubnet{"10.42.1.0/24"})
			if e != nil {
				t.Fatal(e)
			}
			after := strings.Replace(gateNodeJSON(), `{"key":"`+coldFlannelKey+`","value":"`+gateNonce+`","effect":"NoSchedule"},`, "", 1)
			after = strings.Replace(after, `"resourceVersion":"12"`, `"resourceVersion":"13"`, 1)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodPatch {
					patchCalls.Add(1)
					got, e := io.ReadAll(io.LimitReader(r.Body, 4097))
					var wantOps, gotOps any
					if e != nil || json.Unmarshal(expectedPatch, &wantOps) != nil || json.Unmarshal(got, &gotOps) != nil || !reflect.DeepEqual(wantOps, gotOps) || r.URL.Path != "/api/v1/nodes/"+gateNode || r.Header.Get("Content-Type") != "application/json-patch+json" {
						t.Errorf("unexpected synthetic PATCH %s %s", r.URL.Path, r.Header.Get("Content-Type"))
						w.WriteHeader(400)
						return
					}
					if mode == "conflict" {
						w.WriteHeader(409)
						fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Conflict","code":409}`)
						return
					}
					fmt.Fprint(w, after)
					return
				}
				switch r.URL.Path {
				case "/api":
					fmt.Fprint(w, `{"kind":"APIVersions","apiVersion":"v1","versions":["v1"]}`)
				case "/apis":
					fmt.Fprint(w, `{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`)
				case "/api/v1":
					fmt.Fprint(w, `{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"v1","resources":[{"name":"nodes","singularName":"node","namespaced":false,"kind":"Node","verbs":["get","list","patch"]}]}`)
				case "/api/v1/nodes":
					nodeCalls.Add(1)
					if mode == "oversized-list" {
						fmt.Fprint(w, strings.Repeat("x", 300*1024))
						return
					}
					w.Write(gateListJSON(gateNodeJSON()))
				case "/api/v1/nodes/" + gateNode:
					fmt.Fprint(w, gateNodeJSON())
				default:
					w.WriteHeader(404)
					fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`)
				}
			}))
			defer srv.Close()
			u, _ := url.Parse(srv.URL)
			port, _ := strconv.Atoi(u.Port())
			l, e := openLocation(filepath.Join(t.TempDir(), "state"), "trial", true)
			if e != nil {
				t.Fatal(e)
			}
			defer l.close()
			s := fixtureState(t, "trial")
			s.Client = binary
			s.APIPort = port
			s.ColdFlannelNonce = gateNonce
			if e = recordData(l, s, "synthetic-cold-gate"); e != nil {
				t.Fatal(e)
			}
			cert := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
			raw := string(fixture(t, 6443))
			lines := strings.Split(raw, "\n")
			for i, line := range lines {
				if strings.HasPrefix(line, "    certificate-authority-data:") {
					lines[i] = "    certificate-authority-data: " + cert
				}
			}
			if e = writePrivate(l.path("data/kubeconfig"), []byte(strings.Join(lines, "\n"))); e != nil {
				t.Fatal(e)
			}
			m, _ := fakeBusyManager(t, s)
			m.cgroupRoot = t.TempDir()
			cg := filepath.Join(m.cgroupRoot, s.ServerCGroup)
			if e = os.MkdirAll(cg, 0700); e != nil {
				t.Fatal(e)
			}
			for k, v := range map[string]string{"memory.swap.max": "0\n", "pids.max": "2048\n"} {
				if e = os.WriteFile(filepath.Join(cg, k), []byte(v), 0600); e != nil {
					t.Fatal(e)
				}
			}
			if e = l.save(s); e != nil {
				t.Fatal(e)
			}
			marker := l.path("data/" + coldFlannelMarker)
			switch mode {
			case "missing-marker":
			case "linked-marker":
				if e = os.Symlink(l.path("data/kubeconfig"), marker); e != nil {
					t.Fatal(e)
				}
			case "stale-marker":
				if e = writePrivate(marker, []byte(strings.Replace(gateText(), gateNonce, strings.Repeat("f", 32), 1))); e != nil {
					t.Fatal(e)
				}
			default:
				if e = writePrivate(marker, []byte(gateText())); e != nil {
					t.Fatal(e)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			ok, allowStop, e := releaseColdFlannelGate(ctx, m, l, s)
			stored, se := l.read()
			if se != nil {
				t.Fatal(se)
			}
			if mode == "success" {
				if e != nil || !ok || !stored.ColdFlannelReleased || patchCalls.Load() != 1 || nodeCalls.Load() != 1 {
					t.Fatal("success not confirmed", ok, e, patchCalls.Load(), nodeCalls.Load())
				}
			} else {
				if ok || !allowStop || stored.ColdFlannelReleased {
					t.Fatal("failure incorrectly accepted", ok, allowStop, e)
				}
				if mode == "missing-marker" {
					if e != nil {
						t.Fatal(e)
					}
				} else if e == nil {
					t.Fatal("expected rejection")
				}
				if mode == "conflict" {
					if patchCalls.Load() != 1 {
						t.Fatal("CAS mutation not exactly once", patchCalls.Load())
					}
				} else if mode == "oversized-list" {
					if patchCalls.Load() != 0 || nodeCalls.Load() != 1 || !strings.Contains(e.Error(), "exceeds bound") {
						t.Fatal("oversized response failed differently", e, patchCalls.Load(), nodeCalls.Load())
					}
				} else if patchCalls.Load() != 0 || nodeCalls.Load() != 0 {
					t.Fatal("untrusted marker reached API")
				}
			}
		})
	}
}
