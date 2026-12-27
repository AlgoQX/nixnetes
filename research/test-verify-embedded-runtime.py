"""Synthetic inventory and staging tests; no binary invocation or Nix build."""
from pathlib import Path
import hashlib
import importlib.util
import os
import stat
import tempfile
import unittest
from unittest.mock import patch
from contextlib import ExitStack
from types import SimpleNamespace

spec = importlib.util.spec_from_file_location("embedded", Path(__file__).with_name("verify-embedded-runtime.py"))
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)


def sha(data: bytes):
    return hashlib.sha256(data).hexdigest()


class EmbeddedTests(unittest.TestCase):
    def setUp(self):
        self.work = tempfile.TemporaryDirectory()
        self.base = Path(self.work.name).resolve()
        self.stage = self.base / "stage"
        self.tree = self.stage / "data" / ("a" * 64)
        for name in ("bin/aux", "etc"):
            (self.tree / name).mkdir(parents=True)
        self.dirs = {"bin": 0o755, "bin/aux": 0o755, "etc": 0o755}
        self.links = {f"bin/{name}": "cni" for name in mod.CNI_ALIASES}
        self.links.update({f"bin/{name}": "k3s" for name in mod.K3S_ALIASES})
        self.links.update({"bin/cni": "/nix/store/synthetic-cni/bin/cni",
                           "bin/containerd-shim-runc-v2": "/nix/store/synthetic-shim/bin/containerd-shim-runc-v2"})
        blobs = {"bin/check-config": b"synthetic check", "bin/k3s": b"synthetic k3s"}
        blobs["bin/.sha256sums"] = "".join(f"{sha(blobs[name])}  {Path(name).name}\n"
                                              for name in ("bin/check-config", "bin/k3s")).encode()
        blobs["bin/.links"] = "".join(f"{Path(name).name} {self.links[name]}\n" for name in sorted(self.links)).encode()
        modes = {"bin/check-config": 0o755, "bin/k3s": 0o555, "bin/.sha256sums": 0o644, "bin/.links": 0o644}
        self.files = {name: (modes[name], len(payload), sha(payload)) for name, payload in blobs.items()}
        for name, payload in blobs.items():
            path = self.tree / name
            path.write_bytes(payload)
            path.chmod(modes[name])
        for name, target in self.links.items():
            (self.tree / name).symlink_to(target)
        for name, mode in self.dirs.items():
            (self.tree / name).chmod(mode)
        data = self.stage / "data"
        (data / "current").symlink_to(self.tree)
        (data / ".lock").touch(mode=0o600)
        cni = data / "cni"
        cni.mkdir()
        for name in ("cni", *mod.CNI_ALIASES):
            (cni / name).symlink_to(self.tree / "bin/cni")
        self.output = self.base / "out"

    def tearDown(self):
        if self.output.exists():
            self.output.chmod(0o755)
            out_tree = self.output / self.tree.name
            if out_tree.exists():
                out_tree.chmod(0o755)
                for name in self.dirs:
                    (out_tree / name).chmod(0o755)
        self.work.cleanup()

    def verify(self):
        mod.verify_tree(self.tree, self.dirs, self.files, self.links)

    def test_exact_inventory_and_immutable_output(self):
        self.assertEqual(mod.verify_extraction(self.stage, self.tree.name), self.tree)
        self.verify()
        mod.stage_output(self.tree, self.output, self.dirs, self.files, self.links, {"fixture": True})
        self.assertEqual({p.name for p in self.output.iterdir()}, {self.tree.name, "provenance.json"})
        self.assertEqual(stat.S_IMODE(self.output.stat().st_mode), 0o555)
        dest = self.output / self.tree.name
        mod.verify_tree(dest, self.dirs, self.files, self.links, immutable=True)
        self.assertEqual(os.readlink(dest / "bin/cni"), self.links["bin/cni"])
        self.assertEqual(stat.S_IMODE((dest / "bin/k3s").stat().st_mode), 0o555)
        self.assertEqual(stat.S_IMODE((dest / "bin/.links").stat().st_mode), 0o444)

    def test_extra_entry(self):
        (self.tree / "etc/unknown").touch()
        with self.assertRaises(ValueError):
            self.verify()

    def test_link_target(self):
        path = self.tree / "bin/bridge"
        path.unlink()
        path.symlink_to("/etc/passwd")
        with self.assertRaises(ValueError):
            self.verify()

    def test_leaf_file_replaced_by_link(self):
        path = self.tree / "bin/k3s"
        path.unlink()
        path.symlink_to("/etc/passwd")
        with self.assertRaises(ValueError):
            self.verify()

    def test_changed_file_and_hardlink(self):
        path = self.tree / "bin/check-config"
        path.write_bytes(b"synthetic fake!")
        with self.assertRaises(ValueError):
            self.verify()
        path.write_bytes(b"synthetic check")
        os.link(path, self.base / "hardlink")
        with self.assertRaises(ValueError):
            self.verify()

    def test_mode_mismatch(self):
        (self.tree / "bin/check-config").chmod(0o644)
        with self.assertRaises(ValueError):
            self.verify()

    def test_manifest_incomplete_even_if_digest_matches(self):
        name = "bin/.links"
        path = self.tree / name
        content = path.read_bytes().replace(b"bridge cni\n", b"")
        path.write_bytes(content)
        self.files[name] = (0o644, len(content), sha(content))
        with self.assertRaisesRegex(ValueError, "complete lists"):
            self.verify()

    def test_stage_no_mutable_state(self):
        (self.stage / "server").mkdir()
        with self.assertRaises(ValueError):
            mod.verify_extraction(self.stage, self.tree.name)

    def test_missing_and_wrong_current_cni_links(self):
        current = self.stage / "data/current"
        current.unlink()
        current.symlink_to("/var/lib/rancher/k3s")
        with self.assertRaises(ValueError):
            mod.verify_extraction(self.stage, self.tree.name)
        current.unlink()
        current.symlink_to(self.tree)
        cni = self.stage / "data/cni/bridge"
        cni.unlink()
        cni.symlink_to("cni")
        with self.assertRaises(ValueError):
            mod.verify_extraction(self.stage, self.tree.name)

    def test_initial_namespace_requires_both_full_maps_and_reserved_identity(self):
        full = b"         0          0 4294967295\n"
        with patch.object(mod, "read_userns_identity",
                          return_value=(mod.INITIAL_USERNS, full, full)):
            mod.require_initial_user_namespace()
        scenarios = (
            ("nested-full-map", "user:[4026539999]", full, full),
            ("root-remap", "user:[4026539999]", b"0 1000 1\n", b"0 100 1\n"),
            ("uid-remap", mod.INITIAL_USERNS, b"0 1000 1\n", full),
            ("gid-remap", mod.INITIAL_USERNS, full, b"0 100 1\n"),
            ("partial-identity", mod.INITIAL_USERNS, b"0 0 65536\n", full),
            ("multi-range", mod.INITIAL_USERNS, full + b"1 1 1\n", full),
            ("empty", mod.INITIAL_USERNS, b"", full),
            ("truncated", mod.INITIAL_USERNS, full, b"0 0 4294967295"),
            ("malformed", mod.INITIAL_USERNS, b"0 0 4294967295 x\n", full),
            ("other-link", "mnt:[4026531837]", full, full),
        )
        for label, identity, uid, gid in scenarios:
            with self.subTest(label=label), patch.object(
                    mod, "read_userns_identity", return_value=(identity, uid, gid)):
                with self.assertRaisesRegex(ValueError, "initial user namespace"):
                    mod.require_initial_user_namespace()

    def test_finished_namespace_failure_precedes_store_access(self):
        for failure in (OSError("openat2 blocked"), AttributeError("unsupported libc")):
            with self.subTest(failure=type(failure).__name__), patch.object(
                    mod, "read_userns_identity", side_effect=failure), patch.object(
                    Path, "resolve", side_effect=AssertionError("store inspected before namespace gate")):
                with self.assertRaisesRegex(ValueError, "trusted initial user namespace"):
                    mod.verify_finished("1.35.10+k3s1", Path("/nix/store/runtime"),
                                        Path("/nix/store/cni"), Path("/nix/store/shim"),
                                        Path("/nix/store/fake"))
        with patch.object(mod, "read_userns_identity",
                          return_value=("user:[4026539999]", b"0 0 4294967295\n",
                                        b"0 0 4294967295\n")), patch.object(
                    Path, "resolve", side_effect=AssertionError("store inspected before namespace gate")):
            with self.assertRaisesRegex(ValueError, "initial user namespace"):
                mod.verify_finished("1.35.10+k3s1", Path("/nix/store/runtime"),
                                    Path("/nix/store/cni"), Path("/nix/store/shim"),
                                    Path("/nix/store/fake"))

    def finished_fixture(self, stack):
        # Fake store root only inside this synthetic test. Production path
        # remains /nix/store and pins must match genuine runtime packages.
        store = self.base / "fixture-store"
        store.mkdir()
        stack.enter_context(patch.object(mod, "STORE_ROOT", store))
        stack.enter_context(patch.object(mod, "TRUSTED_UID", os.getuid()))
        # Synthetic fixtures exercise ownership policy independently of the
        # running tool's real user namespace. The gate itself has separate
        # strict positive/negative tests and disposable real namespace runs.
        stack.enter_context(patch.object(mod, "read_userns_identity",
                                        return_value=(mod.INITIAL_USERNS,
                                                      b"0 0 4294967295\n",
                                                      b"0 0 4294967295\n")))
        # Synthetic ancestor ownership/mode only: our temp directory can be
        # under a sticky /tmp and tool UID mapping differs from a daemon host.
        # Real production checks root-owned /, /nix and /nix/store.
        unpatched_lstat = Path.lstat
        def fixture_lstat(path, *args, **kwargs):
            info = unpatched_lstat(path, *args, **kwargs)
            if path in self.base.parents:
                return SimpleNamespace(st_uid=os.getuid(), st_mode=stat.S_IFDIR | 0o755)
            return info
        stack.enter_context(patch.object(Path, "lstat", fixture_lstat))
        version = "1.35.10+k3s1"
        stack.enter_context(patch.dict(mod.PINS, {version: dict(mod.PINS[version], asset=self.tree.name)}))
        stack.enter_context(patch.object(mod, "inventory", return_value=(self.dirs, self.files, self.links)))
        pinned = stack.enter_context(patch.object(mod, "verify_pinned_runtime"))
        runtime, cni, shim = Path("/nix/store/runtime"), Path("/nix/store/cni"), Path("/nix/store/shim")
        self.output = store / ("a" * 32 + "-nixnetes-embedded-runtime-research-" + version)
        metadata = mod.expected_metadata(version, runtime, cni, shim, self.dirs, self.files, self.links)
        mod.stage_output(self.tree, self.output, self.dirs, self.files, self.links, metadata)
        args = (version, runtime, cni, shim, self.output)
        return args, pinned, self.output / self.tree.name

    def test_finished_store_dedup_only_in_explicit_scope(self):
        with ExitStack() as stack:
            args, pinned, out_tree = self.finished_fixture(stack)
            os.link(out_tree / "bin/k3s", self.base / "deduplicated-k3s")
            os.link(self.output / "provenance.json", self.base / "deduplicated-provenance")
            self.assertEqual((out_tree / "bin/k3s").stat().st_nlink, 2)
            mod.verify_finished(*args)
            pinned.assert_called_once_with(*args[:4], finished=True)
            # Even immutable-but-not-finished output must reject dedup.
            with self.assertRaises(ValueError):
                mod.verify_tree(out_tree, self.dirs, self.files, self.links, immutable=True)
            # Fresh mutable extraction stays singleton-only, even if file
            # is non-writable (the embedded ELF is 0555 from upstream).
            os.link(self.tree / "bin/k3s", self.base / "mutable-hardlink")
            with self.assertRaises(ValueError):
                self.verify()
            with self.assertRaises(ValueError):
                mod.verify_tree(self.tree, self.dirs, self.files, self.links, immutable=True, finished_store=True)

    def test_finished_store_rejects_writable_and_wrong_digest(self):
        with ExitStack() as stack:
            args, _, out_tree = self.finished_fixture(stack)
            file = out_tree / "bin/k3s"
            os.link(file, self.base / "deduplicated-k3s")
            file.chmod(0o755)
            with self.assertRaises(ValueError):
                mod.verify_finished(*args)
            file.write_bytes(b"synthetic BAD")
            file.chmod(0o555)
            self.assertEqual(file.stat().st_size, self.files["bin/k3s"][1])
            with self.assertRaisesRegex(ValueError, "digest mismatch"):
                mod.verify_finished(*args)

    def test_finished_store_rejects_provenance_and_symlink(self):
        with ExitStack() as stack:
            args, _, out_tree = self.finished_fixture(stack)
            manifest = self.output / "provenance.json"
            content = manifest.read_bytes()
            manifest.chmod(0o644)
            with self.assertRaises(ValueError):
                mod.verify_finished(*args)
            manifest.write_bytes(content.replace(b"immutable", b"Immutable"))
            manifest.chmod(0o444)
            with self.assertRaisesRegex(ValueError, "provenance mismatch"):
                mod.verify_finished(*args)
            manifest.chmod(0o644)
            manifest.write_bytes(content)
            manifest.chmod(0o444)
            bin_dir = out_tree / "bin"
            bin_dir.chmod(0o755)
            file = bin_dir / "k3s"
            file.unlink()
            file.symlink_to("/etc/passwd")
            bin_dir.chmod(0o555)
            with self.assertRaises(ValueError):
                mod.verify_finished(*args)

    def test_finished_store_rejects_alias_output_and_wrong_version(self):
        with ExitStack() as stack:
            args, _, out_tree = self.finished_fixture(stack)
            alias = self.output.with_name("b" * 32 + self.output.name[32:])
            alias.symlink_to(self.output)
            with self.assertRaises(ValueError):
                mod.verify_finished(*args[:-1], alias)
            with self.assertRaises(ValueError):
                mod.verify_finished("1.36.6+k3s1", *args[1:])

    def test_finished_store_owner_gate_and_sticky_parent(self):
        with ExitStack() as stack:
            args, _, out_tree = self.finished_fixture(stack)
            store = self.output.parent
            store.chmod(0o1775)
            mod.verify_finished(*args)
            store.chmod(0o775)
            with self.assertRaisesRegex(ValueError, "group/other-writable"):
                mod.verify_finished(*args)
            store.chmod(0o1775)
            # Non-root-owned 0555 looks immutable but owner can chmod.
            original = mod.entries
            def other_owned_entry(root):
                found = original(root)
                file = found["bin/k3s"]
                found["bin/k3s"] = SimpleNamespace(st_uid=mod.TRUSTED_UID + 1,
                                                  st_mode=file.st_mode, st_nlink=file.st_nlink)
                return found
            with patch.object(mod, "entries", side_effect=other_owned_entry):
                with self.assertRaisesRegex(ValueError, "non-root-owned"):
                    mod.verify_finished(*args)
            old_lstat = Path.lstat
            def other_owned_output(path, *args, **kwargs):
                info = old_lstat(path, *args, **kwargs)
                if path == self.output:
                    return SimpleNamespace(st_uid=mod.TRUSTED_UID + 1, st_mode=info.st_mode)
                return info
            with patch.object(Path, "lstat", other_owned_output):
                with self.assertRaisesRegex(ValueError, "root-owned"):
                    mod.verify_finished(*args)
            # Non-root store owner and group-writable /nix-equivalent parent.
            def other_store_owner(path, *args, **kwargs):
                info = old_lstat(path, *args, **kwargs)
                if path == store:
                    return SimpleNamespace(st_uid=mod.TRUSTED_UID + 1, st_mode=info.st_mode)
                return info
            with patch.object(Path, "lstat", other_store_owner):
                with self.assertRaisesRegex(ValueError, "root-owned"):
                    mod.verify_finished(*args)
            self.base.chmod(0o775)
            with self.assertRaisesRegex(ValueError, "group/other-writable"):
                mod.verify_finished(*args)
            self.base.chmod(0o700)
            store.chmod(0o755)

    def test_finished_store_target_requires_root_owned_immutable_ancestors(self):
        with ExitStack() as stack:
            args, _, _ = self.finished_fixture(stack)
            store = self.output.parent
            package = store / "dependency"
            bin_dir = package / "bin"
            bin_dir.mkdir(parents=True)
            target = bin_dir / "tool"
            target.write_bytes(b"synthetic")
            target.chmod(0o555)
            bin_dir.chmod(0o555)
            package.chmod(0o555)
            try:
                mod.require_finished_target(target)
                bin_dir.chmod(0o755)
                with self.assertRaisesRegex(ValueError, "exact immutable"):
                    mod.require_finished_target(target)
                bin_dir.chmod(0o555)
                old_lstat = Path.lstat
                def other_owned_target(path, *args, **kwargs):
                    info = old_lstat(path, *args, **kwargs)
                    if path == target:
                        return SimpleNamespace(st_uid=mod.TRUSTED_UID + 1, st_mode=info.st_mode)
                    return info
                with patch.object(Path, "lstat", other_owned_target):
                    with self.assertRaisesRegex(ValueError, "not trusted"):
                        mod.require_finished_target(target)
            finally:
                package.chmod(0o755)
                bin_dir.chmod(0o755)

    def test_finished_store_provenance_and_alias_owner_gate(self):
        with ExitStack() as stack:
            args, _, out_tree = self.finished_fixture(stack)
            old_lstat = Path.lstat
            def forged_manifest_owner(path, *args, **kwargs):
                info = old_lstat(path, *args, **kwargs)
                if path == self.output / "provenance.json":
                    return SimpleNamespace(st_uid=mod.TRUSTED_UID + 1, st_mode=info.st_mode, st_nlink=info.st_nlink)
                return info
            with patch.object(Path, "lstat", forged_manifest_owner):
                with self.assertRaisesRegex(ValueError, "provenance mode/type"):
                    mod.verify_finished(*args)
            original = mod.entries
            def forged_alias_owner(root):
                found = original(root)
                info = found["bin/cni"]
                found["bin/cni"] = SimpleNamespace(st_uid=mod.TRUSTED_UID + 1, st_mode=info.st_mode)
                return found
            with patch.object(mod, "entries", side_effect=forged_alias_owner):
                with self.assertRaisesRegex(ValueError, "non-root-owned"):
                    mod.verify_finished(*args)

    def test_wrapper_pin_is_enforced_in_build_and_finished_checks(self):
        store = self.base / "wrapper-test-store"
        runtime = store / "runtime"
        wrapper = runtime / "bin/k3s"
        outer = runtime / "bin/.k3s-wrapped"
        cni = store / "cni/bin/cni"
        shim = store / "shim/bin/containerd-shim-runc-v2"
        wrapper_bytes = b"#!/bin/sh\nexit 0\n"  # data only; never executed
        payloads = {wrapper: wrapper_bytes, outer: b"synthetic elf",
                    cni: b"synthetic cni", shim: b"synthetic shim"}
        for path, data in payloads.items():
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(data)
            path.chmod(0o555)
        os.link(wrapper, self.base / "deduplicated-wrapper")
        self.assertEqual(wrapper.stat().st_nlink, 2)
        dirs = [runtime, runtime / "bin", cni.parent.parent, cni.parent,
                shim.parent.parent, shim.parent]
        for path in dirs:
            path.chmod(0o555)
        version = "1.35.10+k3s1"
        pin = dict(mod.PINS[version], runtime_path=str(runtime),
                   wrapper=(len(wrapper_bytes), sha(wrapper_bytes)),
                   outer=sha(payloads[outer]), shim=sha(payloads[shim]))
        try:
            with ExitStack() as stack:
                stack.enter_context(patch.object(mod, "STORE_ROOT", store))
                stack.enter_context(patch.object(mod, "TRUSTED_UID", os.getuid()))
                stack.enter_context(patch.object(mod, "CNI", sha(payloads[cni])))
                stack.enter_context(patch.dict(mod.PINS, {version: pin}))
                with patch.object(mod.subprocess, "run",
                                  side_effect=AssertionError("verification executed wrapper")):
                    for finished in (False, True):
                        with self.subTest(finished=finished):
                            self.assertEqual(mod.verify_pinned_runtime(version, runtime, cni, shim,
                                                                      finished=finished), wrapper)
                            with self.assertRaisesRegex(ValueError, "runtime store output path mismatch"):
                                mod.verify_pinned_runtime(version, store / "different-runtime", cni, shim,
                                                          finished=finished)
                            # Same-size substitution would defeat mode/size-only trust.
                            wrapper.chmod(0o755)
                            wrapper.write_bytes(wrapper_bytes.replace(b"exit 0", b"exit 1"))
                            wrapper.chmod(0o555)
                            with self.assertRaisesRegex(ValueError, "digest mismatch"):
                                mod.verify_pinned_runtime(version, runtime, cni, shim, finished=finished)
                            wrapper.chmod(0o755)
                            wrapper.write_bytes(wrapper_bytes + b"#extra\n")
                            wrapper.chmod(0o555)
                            with self.assertRaisesRegex(ValueError, "file size"):
                                mod.verify_pinned_runtime(version, runtime, cni, shim, finished=finished)
                            wrapper.chmod(0o755)
                            wrapper.write_bytes(wrapper_bytes)
                            with self.assertRaises(ValueError):
                                mod.verify_pinned_runtime(version, runtime, cni, shim, finished=finished)
                            wrapper.chmod(0o555)
                            self.assertEqual(mod.verify_pinned_runtime(version, runtime, cni, shim,
                                                                      finished=finished), wrapper)
        finally:
            for path in dirs:
                path.chmod(0o755)

    def test_report_pins_have_expected_shape(self):
        self.assertEqual(set(mod.PINS), {"1.35.10+k3s1", "1.36.6+k3s1"})
        for version, pin in mod.PINS.items():
            self.assertRegex(pin["runtime_path"], r"^/nix/store/[0-9a-z]{32}-k3s-")
            self.assertTrue(pin["runtime_path"].endswith("-k3s-" + version))
            self.assertGreater(pin["wrapper"][0], 0)
            for digest in [pin["asset"], pin["outer"], pin["wrapper"][1], pin["k3s"][1], pin["links"][1], pin["shim"], pin["sums"], mod.CHECK, mod.CNI]:
                self.assertEqual(len(digest), 64)
                int(digest, 16)
            dirs, files, links = mod.inventory(pin, Path("/nix/store/cni"), Path("/nix/store/shim"))
            self.assertEqual(len(dirs) + len(files) + len(links), 27)


if __name__ == "__main__":
    unittest.main()
