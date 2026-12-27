#!/usr/bin/env python3
"""Research-only deterministic OCI kit from an already hash-pinned archive.

No network, extraction, registry lookup, container runtime, or image execution.
The Nix recipe verifies the compressed official input before decompression.
"""
import argparse
import hashlib
import io
import json
import math
import os
from pathlib import Path
import re
import stat
import sys
import tarfile
import tempfile

SOURCE_HASH = {
    "1.35.10+k3s1": "c10a9f07c357cfc41488f29c15872621ac8664c9864b3d1148a10155c9a1c2ff",
    "1.36.6+k3s1": "b3029b1a682b8597587e89f5b1c48493e579a6ea1d0ec6a9aac718a8c356e5be",
}
EXPECTED = frozenset("docker.io/rancher/" + s for s in (
    "klipper-helm:v0.13.3-build20261021", "klipper-lb:v0.4.17",
    "local-path-provisioner:v0.0.37", "mirrored-coredns-coredns:1.14.7",
    "mirrored-library-busybox:1.37.0", "mirrored-library-traefik:3.7.15",
    "mirrored-metrics-server:v0.9.0", "mirrored-pause:3.10.2",
))
BASE_KIT = (
    ("00-pause.tar", "docker.io/rancher/mirrored-pause:3.10.2"),
    ("10-coredns.tar", "docker.io/rancher/mirrored-coredns-coredns:1.14.7"),
)
PROBE = ("15-busybox-lab.tar", "docker.io/rancher/mirrored-library-busybox:1.37.0")
IMAGE_NAME = "io.containerd.image.name"
REF_NAME = "org.opencontainers.image.ref.name"
DISTRIBUTION_SOURCE = "containerd.io/distribution.source.docker.io"
OCI_INDEX = "application/vnd.oci.image.index.v1+json"
INDEX_TYPES = {OCI_INDEX, "application/vnd.docker.distribution.manifest.list.v2+json"}
MANIFEST_TYPES = {
    "application/vnd.oci.image.manifest.v1+json",
    "application/vnd.docker.distribution.manifest.v2+json",
}
CONFIG_TYPES = {
    "application/vnd.oci.image.config.v1+json",
    "application/vnd.docker.container.image.v1+json",
}
LAYER_TYPES = {
    "application/vnd.oci.image.layer.v1.tar",
    "application/vnd.oci.image.layer.v1.tar+gzip",
    "application/vnd.oci.image.layer.v1.tar+zstd",
    "application/vnd.docker.image.rootfs.diff.tar",
    "application/vnd.docker.image.rootfs.diff.tar.gzip",
}
BLOB = re.compile(r"blobs/sha256/[0-9a-f]{64}\Z")
DIGEST = re.compile(r"sha256:[0-9a-f]{64}\Z")
MAX_JSON = 8 * 1024 * 1024
MAX_ENTRIES = 4096
MAX_BYTES = 4 * 1024**3
# Cap complete decompressed stream, not just member payloads.
MAX_TAR_BYTES = MAX_BYTES + 8 * 1024**2


def require(condition, message):
    if not condition:
        raise ValueError(message)


def unique_keys(pairs):
    obj = {}
    for key, value in pairs:
        require(key not in obj, "duplicate JSON key")
        obj[key] = value
    return obj


def decode(raw):
    require(len(raw) <= MAX_JSON, "metadata too large")
    def invalid_constant(_):
        raise ValueError("nonfinite JSON number")
    def finite_float(value):
        result = float(value)
        require(math.isfinite(result), "nonfinite JSON number")
        return result
    return json.loads(raw, object_pairs_hook=unique_keys, parse_constant=invalid_constant, parse_float=finite_float)


def encode(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=True, allow_nan=False).encode()


def digest_stream(source):
    h = hashlib.sha256()
    size = 0
    while chunk := source.read(1024 * 1024):
        h.update(chunk)
        size += len(chunk)
    return h.hexdigest(), size


def copy_bounded(source, destination, limit=MAX_TAR_BYTES):
    """Write only a bounded complete stream into an exclusive private file."""
    remaining = limit
    with open(destination, "xb") as out:
        try:
            while chunk := source.read(min(1024 * 1024, remaining + 1)):
                require(len(chunk) <= remaining, "decompressed stream cap exceeded")
                out.write(chunk)
                remaining -= len(chunk)
        except BaseException:
            out.close()
            os.unlink(destination)
            raise


def scan_ustar(source, size):
    """Reject hidden extension records and nonzero trailing blocks up front."""
    require(0 < size <= MAX_TAR_BYTES and size % 512 == 0, "invalid complete tar size")
    source.seek(0)
    entries = 0
    zero = bytes(512)
    while source.tell() < size:
        header = source.read(512)
        if header == zero:
            require(source.read(512) == zero, "missing second tar terminator")
            while chunk := source.read(1024 * 1024):
                require(not any(chunk), "nonzero trailing tar data")
            source.seek(0)
            return
        require(header[257:265] == b"ustar\x0000", "non-POSIX USTAR header")
        require(header[156:157] in (b"0", b"\x00", b"5"), "unsupported raw tar record")
        # POSIX USTAR numeric fields are octal, not GNU base-256.
        for start, end in ((100,108),(108,116),(116,124),(124,136),(136,148),(148,156)):
            require(re.fullmatch(rb"[0-7]+", header[start:end].strip(b" \0")), "invalid octal header field")
        try:
            member = tarfile.TarInfo.frombuf(header, "utf-8", "strict")
        except (tarfile.HeaderError, UnicodeError) as exc:
            raise ValueError("invalid raw tar header") from exc
        entries += 1
        require(entries <= MAX_ENTRIES, "archive entry cap exceeded")
        require(0 <= member.size <= MAX_BYTES, "invalid archive size")
        padding = (-member.size) % 512
        require(source.tell() + member.size + padding <= size, "truncated tar member")
        source.seek(member.size, os.SEEK_CUR)
        require(source.read(padding) == bytes(padding), "nonzero member padding")
    raise ValueError("missing tar terminator")


def fd_identity(source):
    st = os.fstat(source.fileno())
    require(stat.S_ISREG(st.st_mode), "source must be a regular file")
    return (st.st_dev, st.st_ino, st.st_size, st.st_mtime_ns, st.st_ctime_ns)


def string_annotations(value):
    return isinstance(value, dict) and all(isinstance(v, str) for v in value.values())


def schema2(doc, media, payload_keys):
    return (isinstance(doc, dict) and type(doc.get("schemaVersion")) is int
            and doc["schemaVersion"] == 2 and doc.get("mediaType") in (None, media)
            and set(doc) <= {"schemaVersion", "mediaType", "annotations", *payload_keys}
            and ("annotations" not in doc or string_annotations(doc["annotations"])))


def desc_path(desc):
    require(isinstance(desc, dict), "bad descriptor")
    dgst = desc.get("digest")
    size = desc.get("size")
    require(isinstance(dgst, str) and DIGEST.fullmatch(dgst), "unsupported descriptor digest")
    require(type(size) is int and 0 < size <= MAX_BYTES, "invalid descriptor size")
    require(set(desc) <= {"mediaType", "digest", "size", "annotations", "platform"}, "unsupported descriptor field")
    require(isinstance(desc.get("mediaType"), str), "invalid descriptor media type")
    if "annotations" in desc:
        require(string_annotations(desc["annotations"]), "invalid descriptor annotations")
    return "blobs/sha256/" + dgst[7:]


def platform_ok(p):
    return isinstance(p, dict) and p.get("os") == "linux" and p.get("architecture") == "amd64" and p.get("variant", "") in ("", "v1") and not p.get("os.features") and not p.get("os.version") and not p.get("features")


class Archive:
    def __init__(self, tar):
        self.tar = tar
        self.members = {}
        total = 0
        for idx, m in enumerate(tar):
            require(idx < MAX_ENTRIES, "archive entry cap exceeded")
            name = m.name
            require(name not in self.members, "duplicate archive member")
            require(not m.pax_headers and not m.issparse(), "unsupported tar extension")
            if m.isdir():
                require(name in ("blobs", "blobs/sha256"), "unexpected archive directory")
                require(m.size == 0, "nonempty directory entry")
            else:
                require(m.isfile() and (name in ("oci-layout", "index.json", "manifest.json") or BLOB.fullmatch(name)), "unexpected archive member")
                require(m.size >= 0, "invalid archive size")
                total += m.size
                require(total <= MAX_BYTES, "archive content cap exceeded")
            self.members[name] = m
        require(self.read_json("oci-layout") == {"imageLayoutVersion": "1.0.0"}, "unsupported OCI layout")
        # All present blobs, including unselected images, must match their
        # content address. No tar extraction or large in-memory layer reads.
        for name, member in self.members.items():
            if BLOB.fullmatch(name):
                with self.tar.extractfile(member) as f:
                    h, size = digest_stream(f)
                require(h == name.rsplit("/", 1)[1] and size == member.size, "blob digest/size mismatch")
        index = self.read_json("index.json")
        require(schema2(index, OCI_INDEX, {"manifests"}), "invalid root index")
        manifests = index.get("manifests")
        require(isinstance(manifests, list) and len(manifests) == len(EXPECTED), "unexpected image inventory size")
        self.images = {}
        for d in manifests:
            desc_path(d)
            annotations = d.get("annotations")
            require(string_annotations(annotations) and set(annotations) == {IMAGE_NAME, REF_NAME, DISTRIBUTION_SOURCE}, "unexpected root image annotations")
            name = annotations.get(IMAGE_NAME)
            require(isinstance(name,str) and name in EXPECTED and name not in self.images, "unexpected/duplicate image name")
            # Containerd's full image-name annotation is authoritative;
            # ref-name must not name a different image/tag. OCI exporter may
            # shorten it to a tag or omit docker.io/.
            ref = annotations.get(REF_NAME)
            require(ref in (name, name.removeprefix("docker.io/"), name.rsplit(":",1)[1]), "unexpected image alias")
            # Exact pinned export evidence: one Docker Hub repository label,
            # not a comma-separated origin list or another repository.
            repository = name.removeprefix("docker.io/").rsplit(":", 1)[0]
            require(annotations[DISTRIBUTION_SOURCE] == repository, "unexpected distribution source repository")
            self.images[name] = d
        require(set(self.images) == EXPECTED, "missing named image")

    def read_json(self, name):
        m = self.members.get(name)
        require(m is not None and m.isfile() and 0 < m.size <= MAX_JSON, "missing/oversize metadata")
        with self.tar.extractfile(m) as f:
            raw = f.read(MAX_JSON + 1)
        require(len(raw) == m.size, "short metadata read")
        return decode(raw)

    def require_blob(self, desc, allowed_types):
        name = desc_path(desc)
        require(desc.get("mediaType") in allowed_types, "unsupported OCI media type")
        m = self.members.get(name)
        require(m is not None and m.isfile() and m.size == desc["size"], "missing/wrong-size descriptor blob")
        return name

    def plan(self, name):
        root = self.images[name]
        closure = set()
        current = root
        media = current.get("mediaType")
        if "platform" in current:
            require(platform_ok(current["platform"]), "wrong root platform")
        if media in INDEX_TYPES:
            path = self.require_blob(current, INDEX_TYPES)
            closure.add(path)
            index = self.read_json(path)
            require(schema2(index, media, {"manifests"}), "invalid platform index")
            manifests = index.get("manifests")
            require(isinstance(manifests, list) and 0 < len(manifests) <= 128, "invalid platform descriptors")
            matches = []
            for desc in manifests:
                desc_path(desc)
                require(desc.get("mediaType") in MANIFEST_TYPES, "unsupported nested platform descriptor")
                require(isinstance(desc.get("platform"), dict), "ambiguous missing platform")
                if platform_ok(desc.get("platform")):
                    matches.append(desc)
            require(len(matches) == 1, "missing/ambiguous linux/amd64 platform")
            current = matches[0]
        path = self.require_blob(current, MANIFEST_TYPES)
        closure.add(path)
        manifest = self.read_json(path)
        require(schema2(manifest, current["mediaType"], {"config", "layers"}), "invalid image manifest")
        config = manifest.get("config")
        cfgpath = self.require_blob(config, CONFIG_TYPES)
        closure.add(cfgpath)
        config_doc = self.read_json(cfgpath)
        require(platform_ok(config_doc), "config platform mismatch")
        layers = manifest.get("layers")
        require(isinstance(layers, list) and 0 < len(layers) <= 512, "invalid image layers")
        layer_paths = [self.require_blob(layer,LAYER_TYPES) for layer in layers]
        closure.update(layer_paths)
        rootfs = config_doc.get("rootfs")
        require(isinstance(rootfs,dict) and rootfs.get("type")=="layers", "invalid image rootfs")
        diff_ids = rootfs.get("diff_ids")
        require(isinstance(diff_ids,list) and len(diff_ids)==len(layer_paths) and all(isinstance(d,str) and DIGEST.fullmatch(d) for d in diff_ids), "invalid rootfs diff ID inventory")
        return {"root": root, "platform_manifest": current["digest"], "closure": sorted(closure), "config":cfgpath,"layers":layer_paths}

    def verify_inventory(self, plans):
        # The source is a platform-filtered export. Unexpected extra blobs
        # or referrer layout require explicit review; no arbitrary copying.
        expected_blobs = {blob for plan in plans.values() for blob in plan["closure"]}
        present_blobs = {name for name in self.members if BLOB.fullmatch(name)}
        require(present_blobs==expected_blobs,"unexpected/unreferenced source blobs")
        if "manifest.json" not in self.members:
            return
        manifests = self.read_json("manifest.json")
        require(isinstance(manifests,list) and 0<len(manifests)<=len(EXPECTED),"invalid compatibility manifest")
        names=set()
        for item in manifests:
            require(isinstance(item,dict),"invalid compatibility entry")
            tags=item.get("RepoTags")
            require(isinstance(tags,list) and bool(tags),"missing compatibility tags")
            for tag in tags:
                require(isinstance(tag,str),"invalid compatibility tag")
                name=tag if tag.startswith("docker.io/") else "docker.io/"+tag
                require(name in plans and name not in names,"unexpected/duplicate compatibility tag")
                plan=plans[name]
                require(item.get("Config")==plan["config"] and item.get("Layers")==plan["layers"],"compatibility manifest disagrees with OCI platform")
                names.add(name)
        require(names==EXPECTED,"missing compatibility image")

    def write_kit(self, path, plan):
        with tarfile.open(path, mode="w", format=tarfile.USTAR_FORMAT) as out:
            def add_bytes(name, data):
                info = tarfile.TarInfo(name)
                info.size = len(data)
                info.mode = 0o444
                out.addfile(info, io.BytesIO(data))
            add_bytes("oci-layout", encode({"imageLayoutVersion": "1.0.0"}))
            # Preserve original named descriptor and multiarch index bytes
            # (even if other platforms' blobs are omitted as in source export).
            add_bytes("index.json", encode({"schemaVersion": 2, "mediaType": OCI_INDEX, "manifests": [plan["root"]]}))
            for name in plan["closure"]:
                src = self.members[name]
                info = tarfile.TarInfo(name)
                info.size = src.size
                info.mode = 0o444
                with self.tar.extractfile(src) as f:
                    out.addfile(info, f)


def build_kit(source, output, version, lab_probe=False):
    require(version in SOURCE_HASH, "unsupported pinned runtime")
    output = Path(output)
    require(not os.path.lexists(output), "output already exists")
    # This output directory is a Nix builder/private test destination,
    # never an existing managed state or host cache.
    # All validation and copying use one stable no-follow regular fd. This
    # still assumes a trusted build-private directory with no concurrent writer.
    fd = os.open(source, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as source_file:
        identity = fd_identity(source_file)
        scan_ustar(source_file, identity[2])
        input_hash,input_size = digest_stream(source_file)
        source_file.seek(0)
        with tarfile.open(fileobj=source_file, mode="r:") as tar:
            archive = Archive(tar)
            plans = {name: archive.plan(name) for name in sorted(EXPECTED)}
            archive.verify_inventory(plans)
            selected = BASE_KIT + ((PROBE,) if lab_probe else ())
            with tempfile.TemporaryDirectory(prefix="kit-", dir=output.parent) as tmp:
                candidate = Path(tmp) / "out"
                images = candidate / "images"
                images.mkdir(parents=True)
                inventory = {"version": version, "platform": "linux/amd64",
                             "expected_official_compressed_sha256": SOURCE_HASH[version], "input_tar_sha256":input_hash,"input_tar_bytes":input_size,"images": []}
                for filename, name in selected:
                    plan = plans[name]
                    path = images / filename
                    archive.write_kit(path, plan)
                    with path.open("rb") as f:
                        kit_hash, size = digest_stream(f)
                    inventory["images"].append({"name": name, "filename": filename,
                        "source_root_digest": plan["root"]["digest"],
                        "platform_manifest_digest": plan["platform_manifest"],
                        "archive_sha256": kit_hash, "bytes": size,
                        "blobs": [n.rsplit("/",1)[1] for n in plan["closure"]]})
                (candidate/"inventory.json").write_bytes(encode(inventory)+b"\n")
                source_file.seek(0)
                require(digest_stream(source_file) == (input_hash,input_size) and fd_identity(source_file) == identity, "source changed during verification")
                require(not os.path.lexists(output), "output appeared")
                os.rename(candidate,output)

def main():
    if len(sys.argv) == 3 and sys.argv[1] == "--copy-bounded":
        copy_bounded(sys.stdin.buffer, sys.argv[2])
        return
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--source", required=True, help="uncompressed OCI archive already authenticated by Nix recipe")
    p.add_argument("--output", required=True)
    p.add_argument("--version", required=True, choices=SOURCE_HASH)
    p.add_argument("--lab-probe", action="store_true")
    a = p.parse_args()
    build_kit(a.source,a.output,a.version,a.lab_probe)


if __name__ == "__main__":
    main()
