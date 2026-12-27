import hashlib
import io
import json
from pathlib import Path
import tarfile
import tempfile
import unittest
from unittest.mock import patch

from split_oci import (
    Archive, BASE_KIT, CONFIG_TYPES, DISTRIBUTION_SOURCE, EXPECTED, IMAGE_NAME, INDEX_TYPES,
    MANIFEST_TYPES, OCI_INDEX, REF_NAME, SOURCE_HASH, build_kit, encode, copy_bounded, decode, scan_ustar,
)

OCI_MANIFEST="application/vnd.oci.image.manifest.v1+json"
OCI_CONFIG="application/vnd.oci.image.config.v1+json"
OCI_LAYER="application/vnd.oci.image.layer.v1.tar"
DOCKER_MANIFEST="application/vnd.docker.distribution.manifest.v2+json"
DOCKER_CONFIG="application/vnd.docker.container.image.v1+json"


def fixture(mode="valid"):
    """Tiny synthetic containerd-like OCI exports, not official archives."""
    blobs={}
    def blob(raw,mt):
        if not isinstance(raw,bytes):raw=encode(raw)
        h=hashlib.sha256(raw).hexdigest()
        blobs["blobs/sha256/"+h]=raw
        return {"mediaType":mt,"digest":"sha256:"+h,"size":len(raw)}
    roots=[];compatible=[]
    pause=BASE_KIT[0][1]
    for name in sorted(EXPECTED):
        layer_raw=io.BytesIO()
        with tarfile.open(fileobj=layer_raw,mode="w") as tar:
            b=name.encode();info=tarfile.TarInfo("fixture");info.size=len(b);tar.addfile(info,io.BytesIO(b))
        layer=blob(layer_raw.getvalue(),OCI_LAYER)
        use_docker=name==BASE_KIT[1][1]
        mt=DOCKER_MANIFEST if use_docker else OCI_MANIFEST
        cfgmt=DOCKER_CONFIG if use_docker else OCI_CONFIG
        config=blob({"architecture":"arm64" if mode=="wrong-config-arch" and name==pause else "amd64","os":"linux","rootfs":{"type":"layers","diff_ids":[layer["digest"]] if mode!="bad-diffids" else []}},cfgmt)
        if mode=="external-descriptor" and name==pause:layer["urls"]=["https://example.invalid/blob"]
        if mode=="wrong-layer-size" and name==pause:layer["size"]+=1
        manifest_doc={"schemaVersion":2,"mediaType":mt,"config":config,"layers":[layer]}
        if name==pause and mode=="manifest-subject":manifest_doc["subject"]=None
        if name==pause and mode=="manifest-artifact":manifest_doc["artifactType"]=""
        manifest=blob(manifest_doc,mt)
        root=dict(manifest)
        if name==pause:
            amd=dict(manifest,platform={"os":"linux","architecture":"amd64"})
            # Typical platform-filtered export: off-platform digest
            # present in original index but its content not exported.
            arm=dict(manifest,digest="sha256:"+"f"*64,platform={"os":"linux","architecture":"arm64"})
            children=[amd,arm]
            if mode=="wrong-platform":children=[arm]
            if mode=="ambiguous-platform":children=[amd,dict(amd)]
            index_doc={"schemaVersion":2,"mediaType":OCI_INDEX,"manifests":children}
            if mode=="nested-subject":index_doc["subject"]=None
            if mode=="nested-unknown":index_doc["extra"]=False
            root=blob(index_doc,OCI_INDEX)
        root["annotations"]={IMAGE_NAME:name,REF_NAME:name.rsplit(":",1)[1],DISTRIBUTION_SOURCE:name.removeprefix("docker.io/").rsplit(":",1)[0]}
        if name==pause:
            if mode=="missing-source-label":root["annotations"].pop(DISTRIBUTION_SOURCE)
            if mode=="wrong-source-label":root["annotations"][DISTRIBUTION_SOURCE]="rancher/wrong"
            if mode=="multi-source-label":root["annotations"][DISTRIBUTION_SOURCE]+=",rancher/wrong"
            if mode=="prefixed-source-label":root["annotations"][DISTRIBUTION_SOURCE]="docker.io/"+root["annotations"][DISTRIBUTION_SOURCE]
        if mode=="wrong-alias" and name==pause:root["annotations"][REF_NAME]="other-tag"
        if mode=="extra-root-annotation" and name==pause:root["annotations"]["annotation.example"]="x"
        roots.append(root)
        compatible.append({"Config":"blobs/sha256/"+config["digest"][7:],"RepoTags":[name.removeprefix("docker.io/")],"Layers":["blobs/sha256/"+layer["digest"][7:]]})
        if mode=="missing-layer" and name==pause:blobs.pop("blobs/sha256/"+layer["digest"][7:])
        if mode=="corrupt-blob" and name==pause:blobs["blobs/sha256/"+layer["digest"][7:]]=b"wrong bytes"
    if mode=="missing-image":roots.pop()
    if mode=="extra-image":roots.append(dict(roots[0]))
    if mode=="duplicate-name":roots[-1]=dict(roots[0])
    if mode=="unexpected-image":roots[-1]["annotations"]={IMAGE_NAME:"docker.io/rancher/not-approved:latest",REF_NAME:"latest",DISTRIBUTION_SOURCE:"rancher/not-approved"}
    if mode=="extra-blob":blob(b"unreferenced",OCI_LAYER)
    if mode=="wrong-docker-alias":compatible[0]["RepoTags"]=["rancher/not-approved:latest"]
    if mode=="wrong-docker-layers":compatible[0]["Layers"]=[]
    top={"schemaVersion":2,"mediaType":OCI_INDEX,"manifests":roots}
    if mode=="top-subject":top["subject"]=None
    if mode=="top-artifact":top["artifactType"]=""
    if mode=="top-unknown":top["unknown"]=False
    if mode=="top-annotations":top["annotations"]={"x":True}
    files={"oci-layout":encode({"imageLayoutVersion":"1.0.0"}),"index.json":encode(top),"manifest.json":encode(compatible),**blobs}
    if mode=="extra-path":files["outside/unknown"]=b"x"
    if mode=="duplicate-json":files["oci-layout"]=b'{"imageLayoutVersion":"1.0.0","imageLayoutVersion":"1.0.0"}'
    return files


def archive(path,mode="valid"):
    with tarfile.open(path,"w",format=tarfile.USTAR_FORMAT) as tar:
        for name,raw in sorted(fixture(mode).items()):
            info=tarfile.TarInfo(name);info.size=len(raw)
            tar.addfile(info,io.BytesIO(raw))
        if mode=="duplicate-member":
            info=tarfile.TarInfo("index.json")
            tar.addfile(info,io.BytesIO())
        if mode=="symlink":
            info=tarfile.TarInfo("blobs/sha256/"+"a"*64);info.type=tarfile.SYMTYPE;info.linkname="/outside"
            tar.addfile(info)


class KitTests(unittest.TestCase):
    def test_deterministic_exact_kit(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp);src=root/"source.tar";archive(src)
            out1=root/"out1";out2=root/"out2"
            build_kit(src,out1,"1.35.10+k3s1")
            build_kit(src,out2,"1.35.10+k3s1")
            self.assertEqual(sorted(p.name for p in (out1/"images").iterdir()),[x[0] for x in BASE_KIT])
            inv=json.loads((out1/"inventory.json").read_bytes())
            self.assertEqual(inv["expected_official_compressed_sha256"],SOURCE_HASH["1.35.10+k3s1"])
            self.assertEqual(inv["input_tar_sha256"],hashlib.sha256(src.read_bytes()).hexdigest())
            self.assertEqual((out2/"inventory.json").read_bytes(),(out1/"inventory.json").read_bytes())
            for item,(filename,name) in zip(inv["images"],BASE_KIT):
                self.assertEqual(item["name"],name)
                path=out1/"images"/filename
                self.assertEqual(path.read_bytes(),(out2/"images"/filename).read_bytes())
                self.assertEqual(hashlib.sha256(path.read_bytes()).hexdigest(),item["archive_sha256"])
                with tarfile.open(path,"r:") as tar:
                    index=json.load(tar.extractfile("index.json"))
                    self.assertEqual(len(index["manifests"]),1)
                    descriptor=index["manifests"][0]
                    self.assertEqual(descriptor["annotations"][IMAGE_NAME],name)
                    self.assertEqual(descriptor["annotations"][DISTRIBUTION_SOURCE],name.removeprefix("docker.io/").rsplit(":",1)[0])
                    self.assertEqual(descriptor["digest"],item["source_root_digest"])
                    members=set(tar.getnames())
                    self.assertEqual(members,{"oci-layout","index.json",*["blobs/sha256/"+x for x in item["blobs"]]})
                    for blob in item["blobs"]:
                        self.assertEqual(hashlib.sha256(tar.extractfile("blobs/sha256/"+blob).read()).hexdigest(),blob)
            # Other platform descriptor retained in original index by digest,
            # but off-platform blob not copied; exact source root preserved.
            self.assertNotEqual(inv["images"][0]["source_root_digest"],inv["images"][0]["platform_manifest_digest"])
            self.assertEqual(inv["images"][1]["source_root_digest"],inv["images"][1]["platform_manifest_digest"])

    def test_optional_probe_and_both_pins(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp);src=root/"source.tar";archive(src)
            out=root/"out";build_kit(src,out,"1.36.6+k3s1",True)
            self.assertEqual(sorted(p.name for p in (out/"images").iterdir()),["00-pause.tar","10-coredns.tar","15-busybox-lab.tar"])
            self.assertEqual(json.loads((out/"inventory.json").read_bytes())["version"],"1.36.6+k3s1")

    def test_fail_closed(self):
        modes=("wrong-config-arch","bad-diffids","external-descriptor","wrong-layer-size","wrong-platform","ambiguous-platform","wrong-alias","missing-layer","corrupt-blob","missing-image","extra-image","duplicate-name","unexpected-image","extra-blob","wrong-docker-alias","wrong-docker-layers","extra-path","duplicate-json","duplicate-member","symlink","manifest-subject","manifest-artifact","nested-subject","nested-unknown","extra-root-annotation","top-subject","top-artifact","top-unknown","top-annotations","missing-source-label","wrong-source-label","multi-source-label","prefixed-source-label")
        for mode in modes:
            with self.subTest(mode=mode),tempfile.TemporaryDirectory() as tmp:
                root=Path(tmp);src=root/"source.tar";archive(src,mode);out=root/"out"
                with self.assertRaises(ValueError):build_kit(src,out,"1.35.10+k3s1")
                self.assertFalse(out.exists())

    def test_raw_tar_rejects_extensions_trailing_and_padding(self):
        for mode in ("pax", "gnu", "trailing", "one-zero", "padding", "no-terminator"):
            with self.subTest(mode=mode), tempfile.TemporaryDirectory() as tmp:
                root=Path(tmp); src=root/"source.tar"; out=root/"out"
                if mode in ("pax", "gnu"):
                    fmt=tarfile.PAX_FORMAT if mode=="pax" else tarfile.GNU_FORMAT
                    with tarfile.open(src,"w",format=fmt) as tar:
                        info=tarfile.TarInfo("x"*150); info.size=1
                        tar.addfile(info,io.BytesIO(b"x"))
                else:
                    archive(src)
                    raw=bytearray(src.read_bytes())
                    with tarfile.open(src,"r:") as tar:
                        members=tar.getmembers(); last=members[-1]
                        end=last.offset_data + ((last.size+511)//512)*512
                    if mode=="trailing":raw.extend(b"x"+bytes(511))
                    if mode=="one-zero":raw=raw[:end+512]
                    if mode=="no-terminator":raw=raw[:end]
                    if mode=="padding":
                        member=next(m for m in members if m.size%512)
                        raw[member.offset_data+member.size]=1
                    src.write_bytes(raw)
                with self.assertRaises(ValueError):build_kit(src,out,"1.35.10+k3s1")
                self.assertFalse(out.exists())

    def test_stream_cap_and_exclusive_output(self):
        with tempfile.TemporaryDirectory() as tmp:
            p=Path(tmp)/"src"
            with self.assertRaises(ValueError):copy_bounded(io.BytesIO(b"abcdef"),p,5)
            self.assertFalse(p.exists())
            copy_bounded(io.BytesIO(b"abcde"),p,5)
            self.assertEqual(p.read_bytes(),b"abcde")
            with self.assertRaises(FileExistsError):copy_bounded(io.BytesIO(b"x"),p,5)
            self.assertEqual(p.read_bytes(),b"abcde")

    def test_json_exact_schema_descriptor_and_constants(self):
        for value in (b"NaN",b"Infinity",b"-Infinity",b"1e400"):
            with self.subTest(value=value), self.assertRaises(ValueError):decode(value)
        for mode in ("float-schema", "unknown-descriptor"):
            with self.subTest(mode=mode),tempfile.TemporaryDirectory() as tmp:
                files=fixture(); index=json.loads(files["index.json"])
                if mode=="float-schema":index["schemaVersion"]=2.0
                else:index["manifests"][0]["unknown"]=False
                files["index.json"]=encode(index)
                src=Path(tmp)/"src";out=Path(tmp)/"out"
                with tarfile.open(src,"w",format=tarfile.USTAR_FORMAT) as tar:
                    for name, raw in files.items():
                        info=tarfile.TarInfo(name);info.size=len(raw);tar.addfile(info,io.BytesIO(raw))
                with self.assertRaises(ValueError):build_kit(src,out,"1.35.10+k3s1")
                self.assertFalse(out.exists())

    def test_final_rehash_refuses_source_mutation(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp);src=root/"src";archive(src);out=root/"out"
            original=Archive.write_kit
            def change_after_copy(self,path,plan):
                original(self,path,plan)
                with src.open("r+b") as f:
                    f.seek(-1,2);f.write(b"X")
            with patch.object(Archive,"write_kit",change_after_copy):
                with self.assertRaisesRegex(ValueError,"source changed"):
                    build_kit(src,out,"1.35.10+k3s1")
            self.assertFalse(out.exists())

    def test_source_symlink_refusal(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp);src=root/"src";archive(src)
            link=root/"link";link.symlink_to(src);out=root/"out"
            with self.assertRaises(OSError):build_kit(link,out,"1.35.10+k3s1")
            self.assertFalse(out.exists())

    def test_existing_output_unchanged(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp);src=root/"source.tar";archive(src)
            out=root/"out";out.mkdir();sentinel=out/"sentinel";sentinel.write_text("unchanged")
            with self.assertRaises(ValueError):build_kit(src,out,"1.35.10+k3s1")
            self.assertEqual(sentinel.read_text(),"unchanged")


if __name__=="__main__":
    unittest.main()
