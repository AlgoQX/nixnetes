#!/usr/bin/env python3
"""Build-only research: run the pinned binary's own cold asset extraction.

Never invoke a server/agent here. No runtime integration. Exact observed
binary + archive tree pins intentionally reject even a legitimate rebuild
until its independent inventory has been reviewed.
"""
from __future__ import annotations

import argparse
from contextlib import ExitStack
import ctypes
import hashlib
import json
import os
import re
from pathlib import Path
import shutil
import stat
import subprocess
import tempfile
import threading

STORE_ROOT = Path("/nix/store")
TRUSTED_UID = 0

# Linux reserves this namespace inode for the initial user namespace
# (PROC_USER_INIT_INO, subsequently USER_NS_INIT_INO in the UAPI).
INITIAL_USERNS = "user:[4026531837]"
FULL_ID_MAP = re.compile(rb"[ 	]*0[ 	]+0[ 	]+4294967295[ 	]*\n")
PROC_SUPER_MAGIC = 0x9FA0
# x86_64 Linux only, matching the research flake's supported system.
SYS_OPENAT2 = 437
RESOLVE_NO_XDEV = 0x01
RESOLVE_NO_SYMLINKS = 0x04  # also implies NO_MAGICLINKS
RESOLVE_BENEATH = 0x08

CNI_ALIASES = ("bandwidth", "bridge", "firewall", "flannel", "host-local", "loopback", "portmap")
K3S_ALIASES = ("containerd", "crictl", "ctr", "k3s-agent", "k3s-certificate", "k3s-completion",
              "k3s-etcd-snapshot", "k3s-secrets-encrypt", "k3s-server", "k3s-token", "kubectl")
CHECK = "6bcb732ad5185b8e6589d38b2d21a67c677b45336e418dddba027283ebfea5d4"
CNI = "8d1b09b44d023060fda168da00e58cab0a82ebf6508e8ffb344bbbed93ebefa2"
PINS = {
    "1.35.10+k3s1": {
        "runtime_path": "/nix/store/fczr2jvsz4jfjmlfdkwkbwqawr4ig1za-k3s-1.35.10+k3s1",
        "wrapper": (16264, "accd2b663ab4856766fa6aa2bf96cfbbf04444dbb8cdc0ff366c09f77dd928f7"),
        "asset": "8c448c5782b6d648274a9cc16af4e1ba507ec8d0ebba87d3eaf66a8bee4140cc",
        "outer": "b36d68770d5c1e7b2f372b6a7f78177dbe1f5f5b18e0579039caf02323d97117",
        "k3s": (320964328, "5a8fa32faee8e5e4a4c3c52ae25a413aedd897b806f2924772faaad574442835"),
        "links": (470, "2ee320187e5403731acc808fcedf57f157a3f6fc08d981a24b2bc5193acec426"),
        "sums": "7253bf1df58acd80cc9768aaf657f1ca8eddc459685e9ce0fcf7655b09174127",
        "shim": "b0f2f936277527dbb65a89ebb85a91571a611abf87b20f07cd0cfd03cd92a8b9",
    },
    "1.36.6+k3s1": {
        "runtime_path": "/nix/store/a2y6xy1y8jyi0gypyrqs5b4jmjhkd54d-k3s-1.36.6+k3s1",
        "wrapper": (16264, "e98a3a9131f3e200a19715183395eb162a38456c464ac4a02d3008a679751414"),
        "asset": "880d831b7dc85216c2a39ddbd96db6480e27a3a200fd3ff71a38728d07e08ea6",
        "outer": "f6cfea94a8e0c4dfad6784683226708845623aac3adfeee960ac99ea48dcf10f",
        "k3s": (325975688, "c71452cb1212c5a1ddedb37e04c2b205b4a9f5323491d1c1e580435128fcf966"),
        "links": (472, "3f3fb73017613b6757363a0a62db37268f5ce1f735434434db6de9c48976fac0"),
        "sums": "78964e6cb243a730f81ebec84682100b2b321e1bb5649642a9222ee855660fa9",
        "shim": "25a69373b5296c2033e8f11a576c0a5a08d43c59c22bc4ac381cfd45db0e65b0",
    },
}


def fail(reason: str) -> None:
    raise ValueError(reason)


def digest(path: Path, expected_size: int | None = None, *, singleton: bool = False, finished_mode: int | None = None) -> str:
    # Only regular files. No symlink traversal at the leaf; filesystem is
    # owned by the isolated builder, not an arbitrary writable source tree.
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_CLOEXEC)
    with os.fdopen(fd, "rb") as stream:
        info = os.fstat(stream.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_nlink < 1 or (singleton and info.st_nlink != 1):
            fail("nonregular or hard-linked file")
        if finished_mode is not None and (info.st_uid != TRUSTED_UID or stat.S_IMODE(info.st_mode) != finished_mode):
            fail("finished store file is not trusted immutable ownership/mode")
        if not 0 < info.st_size <= 512 * 1024**2 or (expected_size is not None and info.st_size != expected_size):
            fail("unexpected file size")
        h = hashlib.sha256()
        count = 0
        while block := stream.read(1024 * 1024):
            count += len(block)
            if count > info.st_size:
                fail("file grew during verification")
            h.update(block)
        after = os.fstat(stream.fileno())
        if count != info.st_size or (after.st_size, after.st_mtime_ns, after.st_ino, after.st_dev) != (
                info.st_size, info.st_mtime_ns, info.st_ino, info.st_dev):
            fail("file changed during verification")
        if finished_mode is not None and (after.st_uid != TRUSTED_UID or stat.S_IMODE(after.st_mode) != finished_mode
                                          or after.st_nlink < 1):
            fail("finished store file ownership/mode changed")
        return h.hexdigest()


def store_regular(path: Path, expected_hash: str, *, expected_size: int | None = None,
                  finished: bool = False) -> None:
    if not path.is_absolute() or STORE_ROOT not in path.parents or path.resolve(strict=True) != path:
        fail("noncanonical pinned store executable")
    st = path.lstat()
    if not stat.S_ISREG(st.st_mode) or stat.S_IMODE(st.st_mode) != 0o555:
        fail("pinned store executable is not regular and immutable")
    # Every executable must have an independent expected digest. Never
    # treat a trusted-looking path or a self-reported kit hash as the pin.
    if not re.fullmatch(r"[0-9a-f]{64}", expected_hash) or digest(
            path, expected_size, finished_mode=0o555 if finished else None) != expected_hash:
        fail("pinned store executable digest mismatch")


def entries(root: Path) -> dict[str, os.stat_result]:
    if not stat.S_ISDIR(root.lstat().st_mode):
        fail("asset root is not a directory")
    found = {}
    def walk(directory: Path, prefix: str = ""):
        with os.scandir(directory) as scan:
            for ent in scan:
                name = prefix + ent.name
                info = ent.stat(follow_symlinks=False)
                found[name] = info
                if len(found) > 27:
                    fail("unexpected additional asset entries")
                if stat.S_ISDIR(info.st_mode):
                    walk(Path(ent.path), name + "/")
    walk(root)
    return found


def inventory(pin: dict, cni: Path, shim: Path) -> tuple[dict, dict, dict]:
    dirs = {"bin": 0o755, "bin/aux": 0o755, "etc": 0o755}
    files = {
        "bin/.links": (0o644, *pin["links"]),
        "bin/.sha256sums": (0o644, 149, pin["sums"]),
        "bin/check-config": (0o755, 14335, CHECK),
        "bin/k3s": (0o555, *pin["k3s"]),
    }
    links = {f"bin/{name}": "cni" for name in CNI_ALIASES}
    links.update({f"bin/{name}": "k3s" for name in K3S_ALIASES})
    links.update({"bin/cni": str(cni), "bin/containerd-shim-runc-v2": str(shim)})
    assert len(dirs) + len(files) + len(links) == 27
    return dirs, files, links


def verify_tree(root: Path, dirs: dict, files: dict, links: dict, *, immutable: bool = False,
                finished_store: bool = False) -> None:
    if finished_store:
        # Nix can deduplicate regular files only AFTER a successful build.
        # The explicit scope also checks the completed, canonical, immutable
        # output and asset path. Never accept this for private extraction.
        version = next((v for v, pin in PINS.items() if pin["asset"] == root.name), None)
        if not immutable or version is None:
            fail("finished store verification requires a known immutable asset")
        require_finished_root(root.parent, version)
        if root.resolve(strict=True) != root:
            fail("noncanonical finished store asset root")
        require_root_dir(root, exact=0o555)
    found = entries(root)
    if set(found) != set(dirs) | set(files) | set(links):
        fail("asset entry set mismatch")
    if finished_store and any(info.st_uid != TRUSTED_UID for info in found.values()):
        fail("finished store contains non-root-owned entries")
    for name, mode in dirs.items():
        info = found[name]
        if not stat.S_ISDIR(info.st_mode) or stat.S_IMODE(info.st_mode) != (mode & ~0o222 if immutable else mode):
            fail("asset directory mode/type mismatch: " + name)
    for name, (mode, size, sha) in files.items():
        info = found[name]
        if not stat.S_ISREG(info.st_mode) or (info.st_nlink < 1 if finished_store else info.st_nlink != 1) or stat.S_IMODE(info.st_mode) != (mode & ~0o222 if immutable else mode):
            fail("asset regular file mode/type/link mismatch: " + name)
        if digest(root / name, size, singleton=not finished_store,
                  finished_mode=(mode & ~0o222) if finished_store else None) != sha:
            fail("asset regular file digest mismatch: " + name)
    for name, expected in links.items():
        if not stat.S_ISLNK(found[name].st_mode) or os.readlink(root / name) != expected:
            fail("asset symlink mismatch: " + name)
    # Upstream Verify checks the listed file digests and link targets;
    # require exact complete canonical manifests as well, rejecting missing,
    # duplicate, traversing, or extra manifest entries.
    expected_sums = "".join(f"{files[name][2]}  {Path(name).name}\n"
                            for name in ("bin/check-config", "bin/k3s")).encode()
    expected_links = "".join(f"{Path(name).name} {links[name]}\n" for name in sorted(links)).encode()
    if (root / "bin/.sha256sums").read_bytes() != expected_sums or (root / "bin/.links").read_bytes() != expected_links:
        fail("asset manifests are not the exact complete lists")


def verify_extraction(stage: Path, asset: str) -> Path:
    if {p.name for p in stage.iterdir()} != {"data"}:
        fail("unexpected mutable state generated by version CLI")
    data = stage / "data"
    if not stat.S_ISDIR(data.lstat().st_mode) or {p.name for p in data.iterdir()} != {asset, ".lock", "current", "cni"}:
        fail("fresh extraction state is not exact")
    tree = data / asset
    if not stat.S_ISDIR(tree.lstat().st_mode):
        fail("asset is not a freshly extracted directory")
    lock = (data / ".lock").lstat()
    if not stat.S_ISREG(lock.st_mode) or lock.st_nlink != 1 or stat.S_IMODE(lock.st_mode) != 0o600:
        fail("unexpected upstream lock")
    current = data / "current"
    if not current.is_symlink() or os.readlink(current) != str(tree):
        fail("unexpected current link")
    cni = data / "cni"
    if not stat.S_ISDIR(cni.lstat().st_mode) or {p.name for p in cni.iterdir()} != {"cni", *CNI_ALIASES}:
        fail("stable CNI directory does not match upstream")
    for name in ("cni", *CNI_ALIASES):
        path = cni / name
        if not path.is_symlink() or os.readlink(path) != str(tree / "bin/cni"):
            fail("stable upstream CNI link mismatch")
    return tree


def stage_output(tree: Path, output: Path, dirs: dict, files: dict, links: dict, metadata: dict) -> None:
    # No mutable data, current, previous, lock or build-path CNI symlinks
    # cross the output boundary. It is a new store output, never a live tree.
    output.mkdir(mode=0o755)
    dest = output / tree.name
    shutil.copytree(tree, dest, symlinks=True)
    for name, (mode, _, _) in files.items():
        (dest / name).chmod(mode & ~0o222)
    for name, mode in sorted(dirs.items(), reverse=True):
        (dest / name).chmod(mode & ~0o222)
    dest.chmod(0o555)
    verify_tree(dest, dirs, files, links, immutable=True)
    manifest = output / "provenance.json"
    manifest.write_text(json.dumps(metadata, sort_keys=True, indent=2) + "\n", encoding="utf-8")
    manifest.chmod(0o444)
    output.chmod(0o555)


def store_output_path(output: Path, version: str) -> bool:
    return output.parent == STORE_ROOT and re.fullmatch(
        r"[0-9a-z]{32}-nixnetes-embedded-runtime-research-" + re.escape(version), output.name) is not None


def require_root_dir(path: Path, *, exact: int | None = None, store_parent: bool = False) -> None:
    info = path.lstat()
    mode = stat.S_IMODE(info.st_mode)
    if not stat.S_ISDIR(info.st_mode) or info.st_uid != TRUSTED_UID:
        fail("finished store requires root-owned directories")
    if exact is not None:
        if mode != exact:
            fail("finished store directory must have exact immutable mode")
    elif store_parent and mode == 0o1775:
        # Standard daemon store root:nixbld + sticky. Sticky prevents
        # an ordinary group member removing/renaming root-owned children.
        pass
    elif mode & 0o022:
        fail("finished store parent is group/other-writable")


class OpenHow(ctypes.Structure):
    _fields_ = [("flags", ctypes.c_uint64), ("mode", ctypes.c_uint64),
                ("resolve", ctypes.c_uint64)]


def proc_openat2(libc, directory: int, name: str, flags: int) -> int:
    how = OpenHow(flags | os.O_CLOEXEC, 0,
                  RESOLVE_NO_XDEV | RESOLVE_NO_SYMLINKS | RESOLVE_BENEATH)
    fd = libc.syscall(ctypes.c_long(SYS_OPENAT2), ctypes.c_int(directory),
                      ctypes.c_char_p(name.encode("ascii")), ctypes.byref(how),
                      ctypes.c_size_t(ctypes.sizeof(how)))
    if fd < 0:
        raise OSError(ctypes.get_errno(), "cannot resolve trusted procfs entry")
    return int(fd)


def read_userns_identity() -> tuple[str, bytes, bytes]:
    # A full UID/GID map does not prove this is the initial namespace.
    # Read the kernel's actual current thread, not PID 1 or a caller-
    # supplied namespace path. Refuse fake procfs and bind-mounted
    # substitutes for the maps or namespace link. No compatibility fallback
    # to ordinary path resolution if openat2 is missing or restricted.
    if os.uname().sysname != "Linux" or os.uname().machine != "x86_64":
        fail("finished verification requires x86_64 Linux procfs")
    libc = ctypes.CDLL(None, use_errno=True)
    libc.syscall.restype = ctypes.c_long
    libc.fstatfs.argtypes = [ctypes.c_int, ctypes.c_void_p]
    libc.fstatfs.restype = ctypes.c_int
    with ExitStack() as stack:
        def own(fd: int) -> int:
            stack.callback(os.close, fd)
            return fd

        proc = own(os.open("/proc", os.O_PATH | os.O_DIRECTORY |
                           os.O_NOFOLLOW | os.O_CLOEXEC))
        # fstatfs's first native long is f_type on x86_64. Allocate a
        # sufficiently large aligned buffer for the entire struct.
        fsinfo = (ctypes.c_long * 32)()
        if libc.fstatfs(proc, ctypes.byref(fsinfo)) != 0 or fsinfo[0] != PROC_SUPER_MAGIC:
            fail("finished verification requires actual procfs")

        task_name = f"{os.getpid()}/task/{threading.get_native_id()}"
        link = own(proc_openat2(libc, proc, "thread-self", os.O_PATH | os.O_NOFOLLOW))
        if not stat.S_ISLNK(os.fstat(link).st_mode) or os.readlink("", dir_fd=link) != task_name:
            fail("finished verification requires current procfs task identity")
        task = own(proc_openat2(libc, proc, task_name, os.O_PATH | os.O_DIRECTORY))
        ns = own(proc_openat2(libc, task, "ns/user", os.O_PATH | os.O_NOFOLLOW))
        if not stat.S_ISLNK(os.fstat(ns).st_mode):
            fail("finished verification requires kernel user namespace link")
        identity = os.readlink("", dir_fd=ns)

        def read_map(name: str) -> bytes:
            fd = proc_openat2(libc, task, name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
            with os.fdopen(fd, "rb") as stream:
                if not stat.S_ISREG(os.fstat(stream.fileno()).st_mode):
                    fail("finished verification requires kernel identity maps")
                data = stream.read(257)
                if len(data) > 256:
                    fail("finished verification identity map exceeds bound")
                return data

        return identity, read_map("uid_map"), read_map("gid_map")


def require_initial_user_namespace() -> None:
    try:
        identity, uid_map, gid_map = read_userns_identity()
    except (OSError, AttributeError) as exc:
        raise ValueError("cannot establish trusted initial user namespace") from exc
    if (identity != INITIAL_USERNS or FULL_ID_MAP.fullmatch(uid_map) is None
            or FULL_ID_MAP.fullmatch(gid_map) is None):
        fail("finished verification requires actual initial user namespace and full UID/GID maps")


def require_daemon_store() -> None:
    require_initial_user_namespace()
    if STORE_ROOT.resolve(strict=True) != STORE_ROOT:
        fail("finished store root must be canonical")
    for parent in reversed(STORE_ROOT.parents):
        require_root_dir(parent)
    require_root_dir(STORE_ROOT, store_parent=True)


def require_finished_root(output: Path, version: str) -> None:
    require_daemon_store()
    if not store_output_path(output, version) or output.resolve(strict=True) != output:
        fail("finished verification requires a canonical pinned store research output")
    require_root_dir(output, exact=0o555)


def require_finished_target(path: Path) -> None:
    if not path.is_absolute() or STORE_ROOT not in path.parents or path.resolve(strict=True) != path:
        fail("finished store dependency is noncanonical")
    for parent in reversed(path.parents):
        if STORE_ROOT in parent.parents:
            require_root_dir(parent, exact=0o555)
    info = path.lstat()
    if not stat.S_ISREG(info.st_mode) or info.st_uid != TRUSTED_UID or stat.S_IMODE(info.st_mode) != 0o555:
        fail("finished store dependency is not trusted and immutable")


def verify_pinned_runtime(version: str, runtime: Path, cni: Path, shim: Path, *, finished: bool = False) -> Path:
    pin = PINS[version]
    # wrapProgram embeds the exact runtime output path. Check that the
    # outer ELF being verified is the wrapper's actual fixed target, not a
    # same-byte copy of the wrapper in a different package.
    if runtime != Path(pin["runtime_path"]):
        fail("pinned runtime store output path mismatch")
    executable = runtime / "bin/k3s"
    outer = runtime / "bin/.k3s-wrapped"
    if finished:
        for path in (executable, outer, cni, shim):
            require_finished_target(path)
    # Wrapper is never executed in finished verification. The underlying
    # pinned binaries are checked through their trusted FDs.
    wrapper_size, wrapper_hash = pin["wrapper"]
    store_regular(executable, wrapper_hash, expected_size=wrapper_size, finished=finished)
    store_regular(outer, pin["outer"], finished=finished)
    store_regular(cni, CNI, finished=finished)
    store_regular(shim, pin["shim"], finished=finished)
    return executable


def expected_metadata(version: str, runtime: Path, cni: Path, shim: Path,
                      dirs: dict, files: dict, links: dict) -> dict:
    pin = PINS[version]
    return {"format": 1, "version": version, "asset_sha256": pin["asset"],
            "outer_sha256": pin["outer"], "runtime": str(runtime), "cni": str(cni),
            "cni_sha256": CNI, "shim": str(shim), "shim_sha256": pin["shim"],
            "files": files, "directories": dirs, "links": links,
            "scope": "immutable extracted runtime only; no server or agent boot"}


def verify_finished(version: str, runtime: Path, cni: Path, shim: Path, output: Path) -> None:
    require_finished_root(output, version)
    pin = PINS[version]
    verify_pinned_runtime(version, runtime, cni, shim, finished=True)
    if {p.name for p in output.iterdir()} != {pin["asset"], "provenance.json"}:
        fail("unexpected completed store output inventory")
    dirs, files, links = inventory(pin, cni, shim)
    metadata = expected_metadata(version, runtime, cni, shim, dirs, files, links)
    raw = (json.dumps(metadata, sort_keys=True, indent=2) + "\n").encode("utf-8")
    manifest = output / "provenance.json"
    info = manifest.lstat()
    if not stat.S_ISREG(info.st_mode) or info.st_uid != TRUSTED_UID or stat.S_IMODE(info.st_mode) != 0o444 or info.st_nlink < 1:
        fail("unexpected completed provenance mode/type")
    if digest(manifest, len(raw), finished_mode=0o444) != hashlib.sha256(raw).hexdigest():
        fail("completed provenance mismatch")
    verify_tree(output / pin["asset"], dirs, files, links, immutable=True, finished_store=True)


def prepare(version: str, runtime: Path, cni: Path, shim: Path, output: Path) -> None:
    pin = PINS[version]
    if not store_output_path(output, version):
        fail("prepare is restricted to a new store research output")
    if os.path.lexists(output):
        fail("output already exists")
    executable = verify_pinned_runtime(version, runtime, cni, shim)
    # extract() checks the global fallback before untarring. Never let
    # even an unintentionally unsandboxed Nix builder use it.
    if os.path.lexists("/var/lib/rancher/k3s"):
        fail("global K3s data path visible; require isolated Nix builder")
    dirs, files, links = inventory(pin, cni, shim)
    with tempfile.TemporaryDirectory(prefix="nn-embedded-") as scratch:
        work = Path(scratch).resolve()
        home, stage = work / "home", work / "stage"
        home.mkdir(mode=0o700)
        stage.mkdir(mode=0o700)
        config = work / "empty.yaml"
        config.write_text("{}\n", encoding="utf-8")
        env = {"PATH": "", "HOME": str(home), "TMPDIR": str(work), "LANG": "C", "LC_ALL": "C",
               "K3S_DATA_DIR": str(stage), "K3S_CONFIG_FILE": str(config), "KUBECONFIG": "/dev/null"}
        # Actual pinned upstream wrapper must extract and invoke Verify
        # before executing the bundled ctr --version. No preseeded files,
        # no offset guessing, no daemon and no server/agent command.
        subprocess.run([str(executable), "ctr", "--version"], cwd=work, env=env, check=True,
                       timeout=120, stdin=subprocess.DEVNULL)
        if {p.name for p in work.iterdir()} != {"home", "stage", "empty.yaml"} or list(home.iterdir()) or config.read_bytes() != b"{}\n":
            fail("unexpected version CLI writes outside its extraction tree")
        tree = verify_extraction(stage, pin["asset"])
        verify_tree(tree, dirs, files, links)
        metadata = expected_metadata(version, runtime, cni, shim, dirs, files, links)
        stage_output(tree, output, dirs, files, links, metadata)
        # TemporaryDirectory must remove the read-only k3s ELF using writable
        # parent dirs; no source permissions or host files are changed.


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--version", choices=PINS, required=True)
    for arg in ("runtime", "cni", "shim", "output"):
        parser.add_argument("--" + arg, type=Path, required=True)
    parser.add_argument("--verify-finished", action="store_true",
                        help="read-only verification of a finished store output (permits Nix deduplication)")
    args = parser.parse_args()
    action = verify_finished if args.verify_finished else prepare
    action(args.version, args.runtime, args.cni, args.shim, args.output)


if __name__ == "__main__":
    main()
