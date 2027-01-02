//go:build linux

// Package ociplan is a disconnected, read-only planning prototype. It never
// writes an archive, extracts a layer, contacts containerd or makes a network
// request. Integrity checks do not make an untrusted image safe to execute.
package ociplan

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/AlgoQX/nixnetes/internal/volumeguard"
)

const (
	mediaIndex    = "application/vnd.oci.image.index.v1+json"
	mediaManifest = "application/vnd.oci.image.manifest.v1+json"
	mediaConfig   = "application/vnd.oci.image.config.v1+json"
	mediaTar      = "application/vnd.oci.image.layer.v1.tar"
	mediaGzip     = "application/vnd.oci.image.layer.v1.tar+gzip"
	maxJSON       = int64(1 << 20)
)

type limits struct {
	archive, layer, expanded int64
	members, layers          int
}

var productionLimits = limits{1 << 30, 1 << 30, 4 << 30, 256, 64}

type Options struct {
	Name           string
	ArchiveSHA256  string // independently reviewed raw archive hash, lowercase hex
	ManifestDigest string // expected sha256 digest, not an image tag
	Reviewed       bool   // explicit operator trust assertion, not provenance verification
}

type Plan struct {
	ArchiveSHA256      string `json:"archive_sha256"`
	ManifestDigest     string `json:"manifest_digest"`
	ConfigDigest       string `json:"config_digest"`
	ImageReference     string `json:"image_reference"`
	StagedBasename     string `json:"staged_basename"`
	ArchiveBytes       int64  `json:"archive_bytes"`
	LayerBytes         int64  `json:"layer_bytes"`
	ExpandedLayerBytes int64  `json:"expanded_layer_bytes"`
	Layers             int    `json:"layers"`
}

var localName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
var digestHex = regexp.MustCompile(`^[0-9a-f]{64}$`)

func sha(raw []byte) string { h := sha256.Sum256(raw); return hex.EncodeToString(h[:]) }
func digestOK(s string) bool {
	return strings.HasPrefix(s, "sha256:") && digestHex.MatchString(strings.TrimPrefix(s, "sha256:"))
}
func optionRef(o Options) (string, error) {
	if !o.Reviewed || !localName.MatchString(o.Name) || !digestHex.MatchString(o.ArchiveSHA256) || !digestOK(o.ManifestDigest) {
		return "", errors.New("explicit reviewed archive, local name and independent SHA256/manifest digest required")
	}
	return "nixnetes.local/workloads/" + o.Name + ":sha256-" + strings.TrimPrefix(o.ManifestDigest, "sha256:"), nil
}

// Open only a real private local file. A plan does not authorize staging
// these pathname bytes later: the staged copy must be verified independently.
func openArchive(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, errors.New("archive must be a canonical absolute path")
	}
	d, e := os.Open("/")
	if e != nil {
		return nil, e
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for _, part := range parts[:len(parts)-1] {
		next, e := volumeguard.OpenChild(d, part)
		_ = d.Close()
		if e != nil {
			return nil, errors.New("archive parent refused")
		}
		d = next
	}
	defer func() { _ = d.Close() }()
	fd, e := syscall.Openat(int(d.Fd()), parts[len(parts)-1], syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if e != nil {
		return nil, errors.New("archive file refused")
	}
	f := os.NewFile(uintptr(fd), "reviewed-oci-archive")
	return f, nil
}

func fileIdentity(f *os.File, lim limits) (syscall.Stat_t, error) {
	st, e := volumeguard.Identity(f)
	if e != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Uid != uint32(os.Getuid()) || st.Nlink != 1 || st.Mode&07022 != 0 || st.Size < 1024 || st.Size%512 != 0 || st.Size > lim.archive {
		return syscall.Stat_t{}, errors.New("archive ownership, type or bounded size refused")
	}
	return st, nil
}

type boundedReader struct {
	ctx context.Context
	r   io.Reader
	n   int64
}

func (r *boundedReader) Read(p []byte) (int, error) {
	if e := r.ctx.Err(); e != nil {
		return 0, e
	}
	n, e := r.r.Read(p)
	r.n += int64(n)
	return n, e
}
func hashStream(ctx context.Context, r io.Reader, max int64) (string, int64, error) {
	h := sha256.New()
	n, e := io.Copy(h, io.LimitReader(&boundedReader{ctx: ctx, r: r}, max+1))
	if e != nil || n > max {
		return "", 0, errors.New("archive/blob expanded byte budget exceeded or read refused")
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

type blob struct{ offset, size int64 }
type descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Annotations map[string]string `json:"annotations,omitempty"`
	Platform    *platform         `json:"platform,omitempty"`
}
type platform struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	Variant      string `json:"variant,omitempty"`
}
type index struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType,omitempty"`
	Manifests     []descriptor `json:"manifests"`
}
type manifest struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType,omitempty"`
	Config        descriptor   `json:"config"`
	Layers        []descriptor `json:"layers"`
}
type config struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	Variant      string `json:"variant"`
	RootFS       struct {
		Type    string   `json:"type"`
		DiffIDs []string `json:"diff_ids"`
	} `json:"rootfs"`
}

// Reject duplicate JSON keys and ambiguous key case in typed records; the
// JSON parser must not silently pick a different digest than the importer.
// Bound recursive depth and total tokens before decoding the typed record.
func checkJSON(raw []byte) error {
	if int64(len(raw)) > maxJSON {
		return errors.New("OCI metadata size refused")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	remaining := 30000
	var scan func(int) error
	scan = func(depth int) error {
		if depth > 48 || remaining <= 0 {
			return errors.New("OCI metadata complexity refused")
		}
		remaining--
		t, e := d.Token()
		if e != nil {
			return e
		}
		x, ok := t.(json.Delim)
		if !ok {
			return nil
		}
		switch x {
		case '{':
			seen := map[string]bool{}
			for d.More() {
				k, e := d.Token()
				if e != nil {
					return e
				}
				key, ok := k.(string)
				if !ok {
					return errors.New("OCI metadata object refused")
				}
				folded := strings.ToLower(key)
				if seen[folded] {
					return errors.New("OCI metadata duplicate or ambiguous key")
				}
				seen[folded] = true
				if e = scan(depth + 1); e != nil {
					return e
				}
			}
		case '[':
			for d.More() {
				if e = scan(depth + 1); e != nil {
					return e
				}
			}
		default:
			return errors.New("OCI metadata delimiter refused")
		}
		_, e = d.Token()
		return e
	}
	if e := scan(0); e != nil {
		return errors.New("OCI metadata malformed or ambiguous")
	}
	if _, e := d.Token(); e != io.EOF {
		return errors.New("OCI metadata trailing content refused")
	}
	return nil
}
func decodeStrict(raw []byte, dst any) error {
	if e := checkJSON(raw); e != nil {
		return e
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if e := d.Decode(dst); e != nil {
		return errors.New("OCI descriptor or metadata unsupported")
	}
	return nil
}

func matchBlob(d descriptor, b map[string]blob, media string) (blob, error) {
	if d.MediaType != media || !digestOK(d.Digest) || d.Size <= 0 || d.Platform != nil || len(d.Annotations) != 0 {
		return blob{}, errors.New("OCI blob descriptor refused")
	}
	v, ok := b[d.Digest]
	if !ok || v.size != d.Size {
		return blob{}, errors.New("OCI blob missing or size mismatch")
	}
	return v, nil
}
func metadata(f *os.File, v blob) ([]byte, error) {
	if v.size <= 0 || v.size > maxJSON {
		return nil, errors.New("OCI metadata size refused")
	}
	raw, e := io.ReadAll(io.NewSectionReader(f, v.offset, v.size))
	if e != nil || int64(len(raw)) != v.size {
		return nil, errors.New("OCI metadata unavailable")
	}
	return raw, nil
}

// PlanReviewedArchive is read-only. It neither stages the file nor checks a
// native runtime. A later installer must verify the private staging copy,
// exact owned stopped cluster and import/readback independently.
func PlanReviewedArchive(ctx context.Context, path string, o Options) (Plan, error) {
	if os.Getuid() == 0 || os.Geteuid() != os.Getuid() || os.Getegid() != os.Getgid() {
		return Plan{}, errors.New("reviewed local image planning requires the invoking unprivileged user")
	}
	if _, e := optionRef(o); e != nil {
		return Plan{}, e
	}
	f, e := openArchive(path)
	if e != nil {
		return Plan{}, e
	}
	defer func() { _ = f.Close() }()
	return inspect(ctx, f, o, productionLimits)
}
func inspect(ctx context.Context, f *os.File, o Options, lim limits) (Plan, error) {
	ref, e := optionRef(o)
	if e != nil {
		return Plan{}, e
	}
	st, e := fileIdentity(f, lim)
	if e != nil {
		return Plan{}, e
	}
	rawHash, n, e := hashStream(ctx, io.NewSectionReader(f, 0, st.Size), st.Size)
	if e != nil || n != st.Size || rawHash != o.ArchiveSHA256 {
		return Plan{}, errors.New("archive SHA256 mismatch")
	}
	// Require a complete terminator, and reject bytes hidden behind it.
	end := make([]byte, 1024)
	if _, e = f.ReadAt(end, st.Size-1024); e != nil || !allZero(end) {
		return Plan{}, errors.New("archive lacks canonical zero terminator")
	}
	r := &boundedReader{ctx: ctx, r: io.NewSectionReader(f, 0, st.Size)}
	tr := tar.NewReader(r)
	seen := map[string]bool{}
	blobs := map[string]blob{}
	var idx, layout []byte
	for {
		h, e := tr.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return Plan{}, errors.New("OCI archive malformed")
		}
		name := h.Name
		if h.Format != tar.FormatUSTAR || len(h.PAXRecords) != 0 || len(h.Xattrs) != 0 || h.Linkname != "" || h.Size < 0 || seen[name] || len(seen) >= lim.members { //nolint:staticcheck // deliberate: rejects GNU/SCHILY extended attributes on untrusted archives
			return Plan{}, errors.New("OCI archive header refused")
		}
		seen[name] = true
		if h.Typeflag == tar.TypeDir {
			if h.Size != 0 || (name != "blobs/" && name != "blobs/sha256/") {
				return Plan{}, errors.New("OCI directory entry refused")
			}
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size == 0 || h.Size > lim.archive {
			return Plan{}, errors.New("OCI regular entry required")
		}
		offset := r.n
		switch name {
		case "index.json", "oci-layout":
			if h.Size > maxJSON {
				return Plan{}, errors.New("OCI metadata size refused")
			}
			raw, e := io.ReadAll(tr)
			if e != nil || int64(len(raw)) != h.Size {
				return Plan{}, errors.New("OCI metadata incomplete")
			}
			if name == "index.json" {
				idx = raw
			} else {
				layout = raw
			}
		default:
			const prefix = "blobs/sha256/"
			if !strings.HasPrefix(name, prefix) || !digestHex.MatchString(strings.TrimPrefix(name, prefix)) {
				return Plan{}, errors.New("OCI archive entry refused")
			}
			digest := strings.TrimPrefix(name, prefix)
			got, n, e := hashStream(ctx, tr, h.Size)
			if e != nil || n != h.Size || got != digest {
				return Plan{}, errors.New("OCI blob digest mismatch")
			}
			blobs["sha256:"+digest] = blob{offset: offset, size: h.Size}
		}
	}
	// tar.Reader stops at the first complete end marker.
	var slack [32768]byte
	for {
		n, e := r.Read(slack[:])
		if n > 0 && !allZero(slack[:n]) {
			return Plan{}, errors.New("OCI archive hidden trailing data refused")
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			return Plan{}, errors.New("OCI archive trailing read refused")
		}
	}
	var l struct {
		Version string `json:"imageLayoutVersion"`
	}
	if decodeStrict(layout, &l) != nil || l.Version != "1.0.0" {
		return Plan{}, errors.New("OCI layout version refused")
	}
	var i index
	if decodeStrict(idx, &i) != nil || i.SchemaVersion != 2 || (i.MediaType != "" && i.MediaType != mediaIndex) || len(i.Manifests) != 1 {
		return Plan{}, errors.New("single OCI image manifest required")
	}
	top := i.Manifests[0]
	if top.Digest != o.ManifestDigest || top.MediaType != mediaManifest || top.Size <= 0 ||
		top.Platform == nil || top.Platform.OS != "linux" || top.Platform.Architecture != "amd64" || (top.Platform.Variant != "" && top.Platform.Variant != "v1") ||
		len(top.Annotations) != 2 || top.Annotations["io.containerd.image.name"] != ref || top.Annotations["org.opencontainers.image.ref.name"] != "sha256-"+strings.TrimPrefix(o.ManifestDigest, "sha256:") {
		return Plan{}, errors.New("OCI manifest identity, platform or immutable local alias refused")
	}
	mb, ok := blobs[top.Digest]
	if !ok || mb.size != top.Size {
		return Plan{}, errors.New("OCI manifest missing")
	}
	raw, e := metadata(f, mb)
	if e != nil {
		return Plan{}, e
	}
	var m manifest
	if decodeStrict(raw, &m) != nil || m.SchemaVersion != 2 || (m.MediaType != "" && m.MediaType != mediaManifest) || len(m.Layers) == 0 || len(m.Layers) > lim.layers {
		return Plan{}, errors.New("OCI manifest closure refused")
	}
	cb, e := matchBlob(m.Config, blobs, mediaConfig)
	if e != nil {
		return Plan{}, e
	}
	craw, e := metadata(f, cb)
	if e != nil {
		return Plan{}, e
	}
	var c config
	if checkJSON(craw) != nil || json.Unmarshal(craw, &c) != nil || c.OS != "linux" || c.Architecture != "amd64" || (c.Variant != "" && c.Variant != "v1") || c.RootFS.Type != "layers" || len(c.RootFS.DiffIDs) != len(m.Layers) {
		return Plan{}, errors.New("OCI image config/platform refused")
	}
	used := map[string]bool{top.Digest: true, m.Config.Digest: true}
	var compressed, expanded int64
	for j, d := range m.Layers {
		if d.MediaType != mediaTar && d.MediaType != mediaGzip {
			return Plan{}, errors.New("OCI layer media unsupported")
		}
		v, e := matchBlob(d, blobs, d.MediaType)
		if e != nil {
			return Plan{}, e
		}
		// Repeated identical layers are allowed but counted again for
		// expanded-byte budgeting; typed metadata cannot alias a layer.
		if d.Digest == top.Digest || d.Digest == m.Config.Digest {
			return Plan{}, errors.New("OCI object type alias refused")
		}
		used[d.Digest] = true
		if v.size > lim.archive-compressed {
			return Plan{}, errors.New("OCI compressed layer budget refused")
		}
		compressed += v.size
		left := min(lim.layer, lim.expanded-expanded)
		if left <= 0 {
			return Plan{}, errors.New("OCI expanded layer budget refused")
		}
		reader := io.NewSectionReader(f, v.offset, v.size)
		var hash string
		var n int64
		if d.MediaType == mediaGzip {
			br := bufio.NewReader(&boundedReader{ctx: ctx, r: reader})
			gz, e := gzip.NewReader(br)
			if e != nil {
				return Plan{}, errors.New("OCI gzip layer invalid")
			}
			gz.Multistream(false)
			hash, n, e = hashLayer(ctx, gz, left)
			ce := gz.Close()
			if e != nil || ce != nil {
				return Plan{}, errors.New("OCI expanded layer refused")
			}
			if _, e = br.Peek(1); e != io.EOF {
				return Plan{}, errors.New("OCI concatenated/trailing gzip refused")
			}
		} else {
			hash, n, e = hashLayer(ctx, reader, left)
			if e != nil {
				return Plan{}, e
			}
		}
		if n < 1024 || n%512 != 0 || !digestOK(c.RootFS.DiffIDs[j]) || c.RootFS.DiffIDs[j] != "sha256:"+hash {
			return Plan{}, errors.New("OCI layer diffID or uncompressed tar size refused")
		}
		expanded += n
	}
	if len(used) != len(blobs) {
		return Plan{}, errors.New("OCI unrelated blob refused")
	}
	after, e := fileIdentity(f, lim)
	if e != nil || after.Dev != st.Dev || after.Ino != st.Ino || after.Size != st.Size || after.Mtim != st.Mtim || after.Ctim != st.Ctim {
		return Plan{}, errors.New("archive changed during planning")
	}
	again, n, e := hashStream(ctx, io.NewSectionReader(f, 0, after.Size), after.Size)
	if e != nil || n != after.Size || again != rawHash {
		return Plan{}, errors.New("archive changed during validation")
	}
	return Plan{ArchiveSHA256: rawHash, ManifestDigest: top.Digest, ConfigDigest: m.Config.Digest, ImageReference: ref, StagedBasename: fmt.Sprintf("nixnetes-local-%s.tar", rawHash), ArchiveBytes: st.Size, LayerBytes: compressed, ExpandedLayerBytes: expanded, Layers: len(m.Layers)}, nil
}

// Hash the complete uncompressed tar stream and inspect metadata without
// extracting any member. A trusted image is still mandatory: symlink,
// hardlink, whiteout and archive-implementation semantics are not hostile
// input sandbox guarantees. Absolute/relative symlink targets can be valid
// image-root filesystem semantics and are never traversed here.
type tailHash struct {
	hash.Hash
	tail [1024]byte
}

func (h *tailHash) Write(p []byte) (int, error) {
	if len(p) >= len(h.tail) {
		copy(h.tail[:], p[len(p)-len(h.tail):])
	} else {
		copy(h.tail[:], h.tail[len(p):])
		copy(h.tail[len(h.tail)-len(p):], p)
	}
	return h.Hash.Write(p)
}
func memberPath(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.ContainsRune(name, 0) || strings.ContainsRune(name, '\\') {
		return false
	}
	name = strings.TrimPrefix(name, "./")
	name = strings.TrimSuffix(name, "/")
	if name == "." || name == "" {
		return true
	}
	if name != path.Clean(name) || name == ".." || strings.HasPrefix(name, "../") {
		return false
	}
	return true
}
func hashLayer(ctx context.Context, reader io.Reader, max int64) (string, int64, error) {
	bound := &boundedReader{ctx: ctx, r: &io.LimitedReader{R: reader, N: max + 1}}
	h := &tailHash{Hash: sha256.New()}
	stream := io.TeeReader(bound, h)
	tr := tar.NewReader(stream)
	members := 0
	for {
		head, e := tr.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return "", 0, errors.New("OCI layer tar invalid")
		}
		members++
		if members > 100000 || head.Size < 0 || head.Size > max || !memberPath(head.Name) {
			return "", 0, errors.New("OCI layer header bounds/path refused")
		}
		for k := range head.PAXRecords {
			if strings.HasPrefix(k, "GNU.sparse") {
				return "", 0, errors.New("OCI sparse layer entries unsupported")
			}
		}
		if (head.Name == "." || head.Name == "./") && head.Typeflag != tar.TypeDir {
			return "", 0, errors.New("OCI layer root member must be a directory")
		}
		switch head.Typeflag {
		case tar.TypeReg:
		case tar.TypeDir:
			if head.Size != 0 {
				return "", 0, errors.New("OCI layer dir payload refused")
			}
		case tar.TypeSymlink:
			if head.Size != 0 || head.Linkname == "" || strings.ContainsRune(head.Linkname, 0) {
				return "", 0, errors.New("OCI layer symlink metadata refused")
			}
		case tar.TypeLink:
			if head.Size != 0 || !memberPath(head.Linkname) {
				return "", 0, errors.New("OCI layer hardlink metadata refused")
			}
		default:
			return "", 0, errors.New("OCI layer special member refused")
		}
		if _, e = io.Copy(io.Discard, tr); e != nil {
			return "", 0, errors.New("OCI layer member read refused")
		}
	}
	var slack [32768]byte
	for {
		n, e := stream.Read(slack[:])
		if n > 0 && !allZero(slack[:n]) {
			return "", 0, errors.New("OCI hidden layer trailing data refused")
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			return "", 0, errors.New("OCI layer stream read refused")
		}
	}
	if bound.n > max || bound.n < 1024 || bound.n%512 != 0 || !allZero(h.tail[:]) {
		return "", 0, errors.New("OCI layer budget or terminator refused")
	}
	return hex.EncodeToString(h.Sum(nil)), bound.n, nil
}

func allZero(b []byte) bool {
	for _, x := range b {
		if x != 0 {
			return false
		}
	}
	return true
}
