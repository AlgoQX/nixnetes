//go:build linux

package cluster

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T, port int) []byte {
	t.Helper()
	pub, key, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fixture"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, e := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if e != nil {
		t.Fatal(e)
	}
	pk, e := x509.MarshalPKCS8PrivateKey(key)
	if e != nil {
		t.Fatal(e)
	}
	c := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	k := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pk}))
	return []byte(fmt.Sprintf(`apiVersion: v1
clusters:
- cluster:
    certificate-authority-data: %s
    server: https://127.0.0.1:%d
  name: default
contexts:
- context:
    cluster: default
    user: default
  name: default
current-context: default
kind: Config
preferences: {}
users:
- name: default
  user:
    client-certificate-data: %s
    client-key-data: %s
`, c, port, c, k))
}
func TestKubeconfigWhitelist(t *testing.T) {
	raw := fixture(t, 16443)
	b, e := sanitizeKubeconfig(raw, 16443)
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Contains(b, []byte("https://127.0.0.1:16443")) || bytes.Contains(b, []byte("preferences")) {
		t.Fatal("not clean sanitized JSON")
	}
	if _, e = sanitizeKubeconfig(b, 16443); e != nil {
		t.Fatal("JSON round trip rejected:", e)
	}
	if _, e = sanitizeKubeconfig(fixture(t, 6443), 16443); e == nil {
		t.Fatal("accepted unexpected port")
	}
	if _, e = sanitizeKubeconfig([]byte("{}"), 16443); e == nil {
		t.Fatal("accepted empty config")
	}
	forwarded, e := sanitizeKubeconfigFromGuest(fixture(t, 6443), 6443, 16443)
	if e != nil || !bytes.Contains(forwarded, []byte("https://127.0.0.1:16443")) {
		t.Fatal("explicit guest forwarding rejected", e)
	}
}
func TestRejectUntrustedYAML(t *testing.T) {
	base := string(fixture(t, 16443))
	variants := []string{
		strings.Replace(base, "server: https://127.0.0.1:16443", "server: https://192.0.2.3:16443", 1),
		strings.Replace(base, "server: https://127.0.0.1:16443", "server: https://localhost.evil:16443", 1),
		strings.Replace(base, "server: https://127.0.0.1:16443", "server: https://127.0.0.1:16443/other", 1),
		strings.Replace(base, "server: https://127.0.0.1:16443", "server: https://127.0.0.1:16443\n    proxy-url: https://example.invalid", 1),
		strings.Replace(base, "    client-key-data:", "    exec:\n      command: malicious\n    client-key-data:", 1),
		strings.Replace(base, "    client-key-data:", "    auth-provider:\n      name: oidc\n    client-key-data:", 1),
		strings.Replace(base, "    client-key-data:", "    client-key: /home/user/.ssh/key\n    client-key-data:", 1),
		strings.Replace(base, "    client-key-data:", "    token: secret\n    client-key-data:", 1),
		strings.Replace(base, "    server:", "    insecure-skip-tls-verify: true\n    server:", 1),
		strings.Replace(base, "    server:", "    server: https://evil.invalid\n    server:", 1),
		strings.Replace(base, "kind: Config", "kind: &anchor Config", 1),
		strings.Replace(base, "kind: Config", "kind: !danger Config", 1),
		strings.Replace(base, "current-context: default", "current-context: *missing", 1),
		strings.Replace(base, "preferences: {}", "preferences: {bad: value}", 1),
		base + "\n---\nkind: Other\n",
		base + "\n---\n",
		strings.Repeat("a", 262145),
	}
	for i, v := range variants {
		if _, e := sanitizeKubeconfig([]byte(v), 16443); e == nil {
			t.Fatalf("accepted untrusted variant %d", i)
		}
	}
}

func TestStateGuard(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	l, e := openLocation(root, "alpha", true)
	if e != nil {
		t.Fatal(e)
	}
	defer l.close()
	if _, e := openLocation(root, "beta", true); e == nil {
		t.Fatal("lock not held")
	}
	if e := writePrivate(l.path("data"), []byte("ok")); e != nil {
		t.Fatal(e)
	}
	b, e := secureRead(l.path("data"), 10)
	if e != nil || string(b) != "ok" {
		t.Fatal(e)
	}
	if e := os.Symlink(l.path("data"), l.path("link")); e != nil {
		t.Fatal(e)
	}
	if _, e = secureRead(l.path("link"), 10); e == nil {
		t.Fatal("accepted symlink")
	}
	if e = os.Chmod(l.path("data"), 0644); e != nil {
		t.Fatal(e)
	}
	if _, e = secureRead(l.path("data"), 10); e == nil {
		t.Fatal("accepted public file")
	}
	if _, e := openLocation(root, "../escape", true); e == nil {
		t.Fatal("accepted name")
	}
}
func TestArgumentProtection(t *testing.T) {
	for _, args := range [][]string{{"get", "pods", "--server=x"}, {"get", "--kubeconfig", "/home/user/config"}, {"config", "view"}, {"get", "-shttps://evil"}, {"get", "--context=x"}} {
		if validateKubectlArgs(args) == nil {
			t.Fatalf("accepted: %v", args)
		}
	}
	if validateKubectlArgs([]string{"get", "pods", "-A"}) != nil {
		t.Fatal("valid command rejected")
	}
	for _, args := range [][]string{{"--name", "../x"}, {"--api-port", "80"}, {"--api-port", "18080"}, {"--memory", "1"}, {"--cores", "0"}, {"--state-dir", "relative"}} {
		if _, _, e := parse("up", args, io.Discard); e == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}
func TestMissingRuntimeDoesNotCreateState(t *testing.T) {
	t.Setenv("NIXNETES_VM_RUNNER", "")
	t.Setenv("NIXNETES_K3S", "")
	root := filepath.Join(t.TempDir(), "not-created")
	if e := Run([]string{"up", "--state-dir", root}, io.Discard, io.Discard); e == nil {
		t.Fatal("expected missing runtime rejection")
	}
	if _, e := os.Lstat(root); !os.IsNotExist(e) {
		t.Fatalf("unexpected state mutation: %v", e)
	}
}

func TestExperimentalLowMemory(t *testing.T) {
	for _, size := range []string{"1024", "1536"} {
		if _, _, e := parse("up", []string{"--memory", size}, io.Discard); e == nil {
			t.Fatal("unsupported normal profile")
		}
		if _, _, e := parse("up", []string{"--memory", size, "--experimental-low-memory"}, io.Discard); e != nil {
			t.Fatal(e)
		}
	}
	if _, _, e := parse("up", []string{"--allow-software"}, io.Discard); e == nil {
		t.Fatal("software fallback accepted")
	}
}

func TestUnitIdentity(t *testing.T) {
	token := "0123456789abcdef0123456789abcdef"
	s := State{Token: token}
	u := parseUnitInfo("LoadState=loaded\nActiveState=active\nDescription=" + s.description(false) + "\nInvocationID=" + token + "\n")
	if e := verifyOwned(u, s.description(false), token); e != nil {
		t.Fatal(e)
	}
	if e := verifyOwned(u, s.description(true), token); e == nil {
		t.Fatal("wrong unit description accepted")
	}
	if e := verifyOwned(u, s.description(false), "ffffffffffffffffffffffffffffffff"); e == nil {
		t.Fatal("wrong invocation accepted")
	}
	if e := verifyOwned(unitInfo{Load: "not-found", Active: "inactive"}, s.description(false), token); e != nil {
		t.Fatal(e)
	}
}
func TestServerArguments(t *testing.T) {
	l := &location{dir: "/tmp/private-state"}
	s := State{Token: "0123456789abcdef0123456789abcdef", Client: "/nix/store/k3s/bin/k3s", APIPort: 16443}
	a := strings.Join(serverArgs(l, &s), " ")
	for _, want := range []string{"--rootless", "--data-dir /tmp/private-state/data", "--config /tmp/private-state/config.yaml", "--write-kubeconfig /tmp/private-state/guest-kubeconfig.json", "--https-listen-port 16443", "--disable servicelb", "--snapshotter native"} {
		if !strings.Contains(a, want) {
			t.Fatalf("missing %s", want)
		}
	}
	for _, bad := range []string{"/etc/rancher", "/var/lib/rancher", "--write-kubeconfig-mode 0644"} {
		if strings.Contains(a, bad) {
			t.Fatalf("global path %s", bad)
		}
	}
}

func TestListenerBinding(t *testing.T) {
	good := " 0: 0100007F:403B 00000000:0000 0A "
	if found, e := parseListeners(good, 16443); !found || e != nil {
		t.Fatalf("%t %v", found, e)
	}
	if _, e := parseListeners(" 0: 00000000:403B 00000000:0000 0A ", 16443); e == nil {
		t.Fatal("wildcard accepted")
	}
	if _, e := parseListeners(" 0: 00000000000000000000000000000000:403B 00000000:0000 0A ", 16443); e == nil {
		t.Fatal("IPv6 wildcard accepted")
	}
	if found, e := parseListeners(good, 18080); found || e != nil {
		t.Fatalf("%t %v", found, e)
	}
}

func TestOuterSkeletonCannotLaunch(t *testing.T) {
	t.Setenv("NIXNETES_BACKEND", "outer-skeleton")
	root := filepath.Join(t.TempDir(), "no-state")
	if e := Run([]string{"up", "--state-dir", root}, io.Discard, io.Discard); e == nil || !strings.Contains(e.Error(), "disabled") {
		t.Fatalf("%v", e)
	}
	if _, e := os.Lstat(root); !os.IsNotExist(e) {
		t.Fatal("startup gate created state")
	}
}
func TestDataOwnership(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	l, e := openLocation(root, "proof", true)
	if e != nil {
		t.Fatal(e)
	}
	defer l.close()
	s := &State{Token: "0123456789abcdef0123456789abcdef"}
	digest := "matched-fixture"
	if e = recordData(l, s, digest); e != nil {
		t.Fatal(e)
	}
	if e = verifyData(l, s, digest); e != nil {
		t.Fatal(e)
	}
	if e = verifyData(l, s, "changed"); e == nil {
		t.Fatal("mapping change accepted")
	}
	if e = os.Rename(l.path("data"), l.path("renamed")); e != nil {
		t.Fatal(e)
	}
	if e = os.Mkdir(l.path("data"), 0700); e != nil {
		t.Fatal(e)
	}
	if e = verifyData(l, s, digest); e == nil {
		t.Fatal("replaced inode accepted")
	}
}
func TestMountInside(t *testing.T) {
	raw := "23 19 0:31 / /tmp/private\\040state/data/nested rw - tmpfs tmpfs rw"
	if !mountInside(raw, "/tmp/private state/data") {
		t.Fatal("mount missed")
	}
	if mountInside(raw, "/tmp/private state/different") {
		t.Fatal("unrelated mount")
	}
}
