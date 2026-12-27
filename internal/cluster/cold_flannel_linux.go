//go:build linux

package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const coldFlannelKey = "nixnetes.io/cold-flannel"
const coldFlannelMarker = ".cold-flannel-evidence"

type coldSubnet struct {
	podCIDR string
}

// Strict data-only parser for the exact pinned IPv4 host-gw profile. The
// watcher observes the private file and interface, not a fabricated lease.
func parseColdFlannel(raw []byte, nonce string) (coldSubnet, error) {
	bad := errors.New("invalid current private flannel metadata")
	if len(raw) > 1100 || !validToken.MatchString(nonce) || !bytes.HasSuffix(raw, []byte("\n")) {
		return coldSubnet{}, bad
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 6 {
		return coldSubnet{}, bad
	}
	values := map[string]string{}
	for _, line := range lines {
		k, v, ok := strings.Cut(line, "=")
		if !ok || v == "" || values[k] != "" {
			return coldSubnet{}, bad
		}
		switch k {
		case "nonce", "interface_mtu", "FLANNEL_NETWORK", "FLANNEL_SUBNET", "FLANNEL_MTU", "FLANNEL_IPMASQ":
		default:
			return coldSubnet{}, bad
		}
		values[k] = v
	}
	if values["nonce"] != nonce || values["FLANNEL_NETWORK"] != "10.42.0.0/16" || values["FLANNEL_IPMASQ"] != "true" {
		return coldSubnet{}, bad
	}
	mtu, e := strconv.Atoi(values["FLANNEL_MTU"])
	if e != nil || mtu < 1280 || mtu > 65535 || strconv.Itoa(mtu) != values["FLANNEL_MTU"] ||
		values["interface_mtu"] != values["FLANNEL_MTU"] {
		return coldSubnet{}, bad
	}
	p, e := netip.ParsePrefix(values["FLANNEL_SUBNET"])
	if e != nil || !p.Addr().Is4() || p.Bits() != 24 || p.String() != values["FLANNEL_SUBNET"] ||
		!netip.MustParsePrefix("10.42.0.0/16").Contains(p.Addr()) || p.Addr() != p.Masked().Addr().Next() {
		return coldSubnet{}, bad
	}
	return coldSubnet{p.Masked().String()}, nil
}

type coldNode struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name, UID, ResourceVersion string
	} `json:"metadata"`
	Spec struct {
		PodCIDR  string            `json:"podCIDR"`
		PodCIDRs []string          `json:"podCIDRs"`
		Taints   []json.RawMessage `json:"taints"`
	} `json:"spec"`
}

type coldNodeList struct {
	APIVersion string     `json:"apiVersion"`
	Kind       string     `json:"kind"`
	Items      []coldNode `json:"items"`
	Metadata   struct {
		Continue string `json:"continue"`
	} `json:"metadata"`
}

type coldTaint struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Effect string `json:"effect"`
}

type coldPatchOp struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value,omitempty"`
}

var coldUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var coldResourceVersion = regexp.MustCompile(`^[0-9]{1,32}$`)

// Node GET deliberately does not wait Ready; flannel itself needs only
// registration/PodCIDR. Build a CAS patch against exactly the fresh node,
// resourceVersion and complete taint tuple, preserving every other entry.
func coldFlannelPatch(raw []byte, name, nonce string, subnet coldSubnet) ([]byte, string, bool, error) {
	bad := errors.New("cold gate node identity or registration taint mismatch")
	var list coldNodeList
	if json.Unmarshal(raw, &list) != nil || list.Kind != "NodeList" || list.APIVersion != "v1" || list.Items == nil || list.Metadata.Continue != "" {
		return nil, "", false, bad
	}
	if len(list.Items) == 0 {
		return nil, "", false, nil
	}
	if len(list.Items) != 1 {
		return nil, "", false, bad
	}
	node := list.Items[0]
	if node.Metadata.Name != name || !coldUID.MatchString(node.Metadata.UID) || !coldResourceVersion.MatchString(node.Metadata.ResourceVersion) || !validToken.MatchString(nonce) {
		return nil, "", false, bad
	}
	idx := -1
	for i, v := range node.Spec.Taints {
		var t coldTaint
		if json.Unmarshal(v, &t) != nil || t.Key == "" || t.Effect == "" {
			return nil, "", false, bad
		}
		if t.Key != coldFlannelKey {
			continue
		}
		// Initial-registration taint contains exactly these three fields.
		var shape map[string]json.RawMessage
		if idx >= 0 || t != (coldTaint{coldFlannelKey, nonce, "NoSchedule"}) ||
			json.Unmarshal(v, &shape) != nil || len(shape) != 3 {
			return nil, "", false, bad
		}
		idx = i
	}
	if idx < 0 {
		return nil, "", false, bad
	}
	if node.Spec.PodCIDR == "" && len(node.Spec.PodCIDRs) == 0 {
		return nil, "", false, nil
	}
	if node.Spec.PodCIDR != subnet.podCIDR || len(node.Spec.PodCIDRs) != 1 || node.Spec.PodCIDRs[0] != subnet.podCIDR {
		return nil, "", false, bad
	}
	path := "/spec/taints/" + strconv.Itoa(idx)
	ops := []coldPatchOp{
		{"test", "/metadata/uid", node.Metadata.UID},
		{"test", "/metadata/resourceVersion", node.Metadata.ResourceVersion},
		{"test", "/spec/podCIDR", subnet.podCIDR},
		{"test", path, node.Spec.Taints[idx]},
		{"remove", path, nil},
	}
	patch, e := json.Marshal(ops)
	return patch, node.Metadata.UID, e == nil, e
}

func coldFlannelPatchConfirmed(raw []byte, name, uid string, subnet coldSubnet) bool {
	var node coldNode
	if json.Unmarshal(raw, &node) != nil || node.Kind != "Node" || node.APIVersion != "v1" ||
		node.Metadata.Name != name || node.Metadata.UID != uid || !coldResourceVersion.MatchString(node.Metadata.ResourceVersion) || node.Spec.PodCIDR != subnet.podCIDR ||
		len(node.Spec.PodCIDRs) != 1 || node.Spec.PodCIDRs[0] != subnet.podCIDR {
		return false
	}
	for _, v := range node.Spec.Taints {
		var t coldTaint
		if json.Unmarshal(v, &t) != nil || t.Key == "" || t.Key == coldFlannelKey {
			return false
		}
	}
	return true
}

// Do not embed Buffer: its promoted ReadFrom lets io.Copy bypass Write.
type coldCapture struct {
	buf      bytes.Buffer
	exceeded bool
}

func (c *coldCapture) Bytes() []byte { return c.buf.Bytes() }

func (c *coldCapture) Write(p []byte) (int, error) {
	if len(p) > 256*1024-c.buf.Len() {
		c.exceeded = true
		return 0, errors.New("cold gate response exceeds bound")
	}
	return c.buf.Write(p)
}

func coldKubectl(ctx context.Context, l *location, s *State, args ...string) ([]byte, error) {
	if contextExpired(ctx) {
		return nil, context.DeadlineExceeded
	}
	if err := verifyPinnedClient(s.Client, os.Getenv("NIXNETES_CLIENT")); err != nil {
		return nil, &localReadinessFailure{"cold gate pinned client identity unavailable"}
	}
	env, err := clientEnvironment(l, s)
	if err != nil {
		return nil, &localReadinessFailure{"cold gate private client state unavailable"}
	}
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.Client, l.clientArgs(s, args...)...)
	releaseThread := retainClientLock(cmd, l)
	defer releaseThread()
	cmd.Env = env
	var capture coldCapture
	cmd.Stdout, cmd.Stderr = &capture, io.Discard
	if err = cmd.Start(); err != nil {
		return nil, &localReadinessFailure{"cold gate pinned client cannot start"}
	}
	err = cmd.Wait()
	if capture.exceeded {
		return nil, &localReadinessFailure{"cold gate response exceeds bound"}
	}
	if err != nil {
		return nil, err
	}
	if contextExpired(ctx) {
		return nil, context.DeadlineExceeded
	}
	return capture.Bytes(), nil
}

// Called once per readiness iteration, only for this invocation's fresh
// cluster under the lifecycle lock. An ambiguous patch response is a failure;
// never retry mutation or untaint unexplained state.
func releaseColdFlannelGate(ctx context.Context, m manager, l *location, s *State) (bool, bool, error) {
	if !validToken.MatchString(s.ColdFlannelNonce) || !validToken.MatchString(s.ServerInvocation) {
		return false, false, errors.New("cold gate invocation unavailable")
	}
	cluster, data, e := l.credentialDirectories(s, false)
	if e != nil {
		return false, true, errors.New("cold gate private data identity unavailable")
	}
	raw, e := privateReadAt(data, coldFlannelMarker, 1100)
	cluster.Close()
	data.Close()
	if errors.Is(e, os.ErrNotExist) {
		return false, true, nil
	}
	if e != nil {
		return false, true, errors.New("cold gate metadata unavailable or unsafe")
	}
	subnet, e := parseColdFlannel(raw, s.ColdFlannelNonce)
	if e != nil {
		return false, true, e
	}
	if e = exportReadinessKubeconfig(ctx, func() error { return l.exportKubeconfig(s) }, 2*time.Second, 100*time.Millisecond); e != nil {
		if contextExpired(ctx) || errors.Is(e, errGuestKubeconfigPending) {
			return false, true, nil
		}
		return false, true, errors.New("cold gate kubeconfig validation failed")
	}
	b, e := coldKubectl(ctx, l, s, "get", "--raw=/api/v1/nodes")
	if e != nil {
		var refusal *localReadinessFailure
		if errors.As(e, &refusal) {
			return false, true, refusal
		}
		return false, true, nil
	}
	name := "nn-" + s.Token[:12]
	patch, uid, ready, e := coldFlannelPatch(b, name, s.ColdFlannelNonce, subnet)
	if e != nil || !ready {
		return false, true, e
	}
	allowStop, e := m.confirmReadyGeneration(ctx, s)
	if e != nil {
		return false, allowStop, e
	}
	b, e = coldKubectl(ctx, l, s, "patch", "node", name, "--type=json", "--patch", string(patch), "-o", "json")
	if e != nil || !coldFlannelPatchConfirmed(b, name, uid, subnet) {
		return false, true, errors.New("cold gate compare-and-remove was not confirmed")
	}
	allowStop, e = m.confirmReadyGeneration(ctx, s)
	if e != nil {
		return false, allowStop, e
	}
	s.ColdFlannelReleased = true
	if e = l.save(s); e != nil {
		return false, true, errors.New("cold gate confirmation could not be persisted")
	}
	return true, true, nil
}
