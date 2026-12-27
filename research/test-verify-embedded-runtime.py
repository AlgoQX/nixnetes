"""Synthetic inventory and staging tests; no binary invocation or Nix build."""
from pathlib import Path
import hashlib
import importlib.util
import os
import stat
import tempfile
import unittest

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

    def test_report_pins_have_expected_shape(self):
        self.assertEqual(set(mod.PINS), {"1.35.10+k3s1", "1.36.6+k3s1"})
        for pin in mod.PINS.values():
            for digest in [pin["asset"], pin["outer"], pin["k3s"][1], pin["links"][1], pin["shim"], pin["sums"], mod.CHECK, mod.CNI]:
                self.assertEqual(len(digest), 64)
                int(digest, 16)
            dirs, files, links = mod.inventory(pin, Path("/nix/store/cni"), Path("/nix/store/shim"))
            self.assertEqual(len(dirs) + len(files) + len(links), 27)


if __name__ == "__main__":
    unittest.main()
