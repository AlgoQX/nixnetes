package cluster

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The production script is exercised in a synthetic directory tree; its only
// kernel-facing paths and commands are redirected/mocked. Never run RootlessKit,
// mount, ip or the real K3s binary from this test.
func TestInnerPrivateRancherAndServerHome(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}
	readlink, err := exec.LookPath("readlink")
	if err != nil {
		t.Skip("readlink unavailable")
	}
	source, err := os.ReadFile("../../scripts/inner.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"symlink", "dangling", "absent", "empty", "file", "nonempty", "mounted", "nested-mount", "bad-parent", "mixed-mount", "unowned", "home-nonempty", "home-dangling"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			root, err := filepath.EvalSymlinks(root)
			if err != nil {
				t.Fatal(err)
			}
			host := filepath.Join(root, "outside")
			safe := filepath.Join(root, "sandbox")
			bin := filepath.Join(root, "bin")
			data := filepath.Join(root, "data")
			mutation := filepath.Join(root, "mutation")
			executed := filepath.Join(root, "executed")
			leaf := filepath.Join(safe, "var/lib/rancher")
			home := filepath.Join(safe, "run/nixnetes-home")
			asset := filepath.Join(host, "k3s/data/fallback/bin/k3s")
			foreignHome := filepath.Join(host, "home")
			for _, d := range []string{filepath.Join(safe, "etc"), filepath.Join(safe, "run"), filepath.Join(safe, "var/lib"), filepath.Join(safe, "var/log"), filepath.Join(safe, "dev"), filepath.Join(safe, "proc/sys/net/ipv4"), filepath.Dir(asset), foreignHome, bin, data} {
				if err := os.MkdirAll(d, 0700); err != nil {
					t.Fatal(err)
				}
			}
			put := func(path, body string, perm os.FileMode) {
				t.Helper()
				if err := os.WriteFile(path, []byte(body), perm); err != nil {
					t.Fatal(err)
				}
			}
			put(asset, "host asset must remain untouched\n", 0700)
			put(filepath.Join(foreignHome, "sentinel"), "host home must remain untouched\n", 0600)
			put(filepath.Join(safe, "dev/kmsg"), "", 0600)
			put(filepath.Join(safe, "proc/sys/net/ipv4/ip_forward"), "0\n", 0600)
			if err := os.Symlink(foreignHome, home); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "symlink":
				if err := os.Symlink(host, leaf); err != nil {
					t.Fatal(err)
				}
			case "dangling":
				if err := os.Symlink(filepath.Join(host, "missing"), leaf); err != nil {
					t.Fatal(err)
				}
			case "absent":
			case "empty", "mounted", "nested-mount", "bad-parent", "mixed-mount", "unowned":
				if err := os.Mkdir(leaf, 0700); err != nil {
					t.Fatal(err)
				}
			case "file":
				put(leaf, "foreign file\n", 0600)
			case "nonempty":
				if err := os.Mkdir(leaf, 0700); err != nil {
					t.Fatal(err)
				}
				put(filepath.Join(leaf, "sentinel"), "foreign directory\n", 0600)
			case "home-nonempty":
				if err := os.Symlink(host, leaf); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(home); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(home, 0700); err != nil {
					t.Fatal(err)
				}
				put(filepath.Join(home, "sentinel"), "foreign home directory\n", 0600)
			case "home-dangling":
				if err := os.Remove(home); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(host, "missing-home"), home); err != nil {
					t.Fatal(err)
				}
			}
			mock := func(name, body string) { put(filepath.Join(bin, name), "#!"+bash+"\n"+body+"\n", 0700) }
			mock("id", "printf '0\\n'")
			mock("readlink", `case "$*" in
/proc/self/ns/net) echo 'net:[101]';;
/proc/self/ns/mnt) echo 'mnt:[102]';;
/proc/self/ns/user) echo 'user:[103]';;
/proc/self/ns/pid) echo 'pid:[104]';;
*) exec "$REAL_READLINK" "$@";;
esac`)
			mock("stat", `case "$2" in
%a:%u) echo 700:0;;
%u) if [[ "$MOCK_MODE" = unowned && "${@: -1}" = "$LEAF" ]]; then echo 123; else echo 0; fi;;
*) exit 1;;
esac`)
			mock("findmnt", `arg="${@: -1}"
case "$3" in
PROPAGATION) echo private;;
TARGET)
 printf '%s\n' / "$SAFE/etc" "$SAFE/run" "$SAFE/var/lib" "$SAFE/var/log"
 case "$MOCK_MODE" in mounted) printf '%s\n' "$LEAF";; nested-mount) printf '%s\n' "$LEAF/k3s";; esac
 ;;
TARGET,FSTYPE,PROPAGATION)
 for parent in "$SAFE/etc" "$SAFE/run" "$SAFE/var/lib" "$SAFE/var/log"; do
  if [[ "$arg" = "$parent" || "$arg" = "$parent"/* ]]; then
   if [[ "$MOCK_MODE" = bad-parent && "$parent" = "$SAFE/var/lib" ]]; then printf '%s tmpfs shared\n' "$parent"
   else printf '%s tmpfs private\n' "$parent"
    if [[ "$MOCK_MODE" = mixed-mount && "$parent" = "$SAFE/var/lib" ]]; then printf '%s ext4 private\n' "$parent"; fi
   fi
   exit
  fi
 done
 exit 1;;
*) exit 1;;
esac`)
			mock("ip", `if [[ "$*" = "-o link show" ]]; then printf '1: lo: <LOOPBACK>\n'; exit; fi
if [[ "$*" = "-4 route show default" || "$*" = "-6 route show default" ]]; then exit; fi
printf 'ip mutation\n' >> "$MUTATION"`)
			mock("mount", `printf 'mount mutation\n' >> "$MUTATION"`)
			// The stand-in confirms the child server inherits no host home/cache
			// lookup, and that the host fallback is absent at its normal path.
			mock("k3s", `set -eu
[[ ! -L "$LEAF" && -d "$LEAF" && ! -e "$LEAF/k3s" ]]
[[ "$HOME" = "$SAFE/run/nixnetes-home" && -d "$HOME" && ! -L "$HOME" ]]
[[ "$XDG_CONFIG_HOME" = "$HOME/config" && "$XDG_CACHE_HOME" = "$HOME/cache" && "$XDG_STATE_HOME" = "$HOME/state" && "$XDG_DATA_HOME" = "$HOME/data" ]]
[[ "$XDG_CONFIG_DIRS" = "$HOME/config" && "$XDG_DATA_DIRS" = "$HOME/data" && ! -v XDG_RUNTIME_DIR ]]
mkdir -p "$HOME/.kube"
ln -s "$DATA/kubeconfig" "$HOME/.kube/config"
printf 'server invoked\n' > "$EXECUTED"`)
			// Rewrite only kernel/host path literals, preserving production
			// guards and ordering. All writes are confined to the fixture.
			script := string(source)
			for _, prefix := range []string{"/var/lib", "/var/log", "/etc", "/run", "/dev/kmsg", "/proc/sys/net/ipv4/ip_forward"} {
				script = strings.ReplaceAll(script, prefix, safe+prefix)
			}
			testScript := filepath.Join(root, "inner.sh")
			put(testScript, script, 0700)
			cmd := exec.Command(bash, testScript, data, "nn-0123456789ab", "net:[1]", "mnt:[2]", "user:[3]", "pid:[4]")
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "REAL_READLINK="+readlink, "MOCK_MODE="+mode, "LEAF="+leaf, "SAFE="+safe, "DATA="+data, "MUTATION="+mutation, "EXECUTED="+executed, "NIXNETES_K3S="+filepath.Join(bin, "k3s"), "HOME="+foreignHome, "XDG_RUNTIME_DIR="+foreignHome, "XDG_CONFIG_HOME="+foreignHome, "XDG_CACHE_HOME="+foreignHome, "XDG_STATE_HOME="+foreignHome, "XDG_DATA_HOME="+foreignHome, "XDG_CONFIG_DIRS="+foreignHome, "XDG_DATA_DIRS="+foreignHome)
			out, err := cmd.CombinedOutput()
			success := mode == "symlink" || mode == "dangling" || mode == "absent" || mode == "empty" || mode == "home-dangling"
			if success {
				if err != nil {
					t.Fatalf("private replacement failed: %v %s", err, out)
				}
				if _, err := os.Stat(executed); err != nil {
					t.Fatal(err)
				}
				if target, err := os.Readlink(filepath.Join(home, ".kube/config")); err != nil || target != filepath.Join(data, "kubeconfig") {
					t.Fatalf("compatibility symlink not private: %q %v", target, err)
				}
			} else {
				if err == nil || !strings.Contains(string(out), "nixnetes inner:") {
					t.Fatalf("unexpected guard result: %v %s", err, out)
				}
				for _, f := range []string{mutation, executed} {
					if _, err := os.Lstat(f); !os.IsNotExist(err) {
						t.Fatalf("mutation before rejection: %s %v", f, err)
					}
				}
				if got, err := os.ReadFile(filepath.Join(safe, "proc/sys/net/ipv4/ip_forward")); err != nil || string(got) != "0\n" {
					t.Fatalf("sysctl fixture changed: %q %v", got, err)
				}
				if mode == "file" {
					if got, err := os.ReadFile(leaf); err != nil || string(got) != "foreign file\n" {
						t.Fatalf("unexpected file changed: %q %v", got, err)
					}
				}
				if mode == "home-nonempty" {
					if got, err := os.Readlink(leaf); err != nil || got != host {
						t.Fatalf("earlier symlink modified before later preflight failure: %q %v", got, err)
					}
					if got, err := os.ReadFile(filepath.Join(home, "sentinel")); err != nil || string(got) != "foreign home directory\n" {
						t.Fatalf("unexpected home changed: %q %v", got, err)
					}
				}
				if mode == "nonempty" {
					if got, err := os.ReadFile(filepath.Join(leaf, "sentinel")); err != nil || string(got) != "foreign directory\n" {
						t.Fatalf("unexpected directory changed: %q %v", got, err)
					}
				}
			}
			for filename, expected := range map[string]string{asset: "host asset must remain untouched\n", filepath.Join(foreignHome, "sentinel"): "host home must remain untouched\n"} {
				got, err := os.ReadFile(filename)
				if err != nil || !bytes.Equal(got, []byte(expected)) {
					t.Fatalf("outside sentinel changed: %s %q %v", filename, got, err)
				}
			}
			if _, err := os.Lstat(filepath.Join(foreignHome, ".kube")); !os.IsNotExist(err) {
				t.Fatalf("outside home mutated: %v", err)
			}
		})
	}
}
