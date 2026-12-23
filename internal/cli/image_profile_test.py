"""Generate disposable image layouts, never pulling, extracting or running a layer."""
import gzip
import hashlib
import io
import json
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import unittest


def digest(data):
    return "sha256:" + hashlib.sha256(data).hexdigest()


def fixture(root, *, docker=False, platform="amd64", executable=True, entry="/app/job",
            name="app/job", link=False, external=False, duplicate=False, exposed=False,
            corrupt=False, extra=False, compressed=True, payload_size=None):
    def save(raw, media):
        key = digest(raw)
        path = root / "blobs" / "sha256" / key[7:]
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(raw)
        return {"mediaType": media, "size": len(raw), "digest": key}

    out = io.BytesIO()
    with tarfile.open(fileobj=out, mode="w", format=tarfile.USTAR_FORMAT) as tar:
        f = tarfile.TarInfo(name)
        f.mode = 0o755 if executable else 0o644
        payload = b"#!/bin/sh\ntouch executed\n"
        if payload_size is not None:
            payload = b'x' * payload_size
        if link:
            f.type, f.linkname, payload = tarfile.SYMTYPE, "private", b""
        f.size = len(payload)
        tar.addfile(f, io.BytesIO(payload))
    tar = out.getvalue()
    if docker:
        media = "application/vnd.docker.distribution.manifest.v2+json"
        cfg = "application/vnd.docker.container.image.v1+json"
        layer = "application/vnd.docker.image.rootfs.diff.tar.gzip"
    else:
        media = "application/vnd.oci.image.manifest.v1+json"
        cfg = "application/vnd.oci.image.config.v1+json"
        layer = "application/vnd.oci.image.layer.v1.tar" + ("+gzip" if compressed else "")
    config = {"os": "linux", "architecture": platform, "config": {"Entrypoint": [entry]},
              "rootfs": {"type": "layers", "diff_ids": [digest(tar if not corrupt else b"x")]}}
    if exposed:
        config["config"]["ExposedPorts"] = {"80/tcp": {}}
    raw = gzip.compress(tar, mtime=0) if compressed else tar
    desc = save(raw + (b"x" if extra else b""), layer)
    if external:
        desc["urls"] = ["https://example.invalid/private"]
    manifest = {"schemaVersion": 2, "mediaType": media, "config": save(json.dumps(config).encode(), cfg),
                "layers": [desc]}
    metadata = json.dumps(manifest).encode()
    if duplicate:
        metadata = b'{"schemaVersion":2,' + metadata[1:]
    return save(metadata, "")["digest"]


class OfflineImage(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name) / "private"
        self.checker = Path(__file__).with_name("image_profile.py").resolve()

    def check(self, key, accepted=False):
        result = subprocess.run([sys.executable, "-I", "-S", "-B", str(self.checker)],
                                input=json.dumps([str(self.root), key]).encode(),
                                cwd=self.root, capture_output=True, timeout=10)
        self.assertFalse((self.root / "executed").exists())
        self.assertEqual(result.stderr, b"")
        self.assertEqual(result.returncode, 0 if accepted else 1)
        if accepted:
            self.assertEqual(result.stdout.strip(), b"verified")
        else:
            self.assertIn(result.stdout.strip(), (b"layout", b"platform", b"profile", b"layer"))

    def test_formats(self):
        for opts in ({}, {"docker": True}, {"compressed": False}):
            self.check(fixture(self.root, **opts), True)

    def test_rejections(self):
        for opts in ({"platform": "arm64"}, {"entry": "/other"}, {"exposed": True},
                     {"external": True}, {"duplicate": True}, {"corrupt": True},
                     {"extra": True}, {"link": True}, {"name": "../x"},
                     {"name": "app/../x"}, {"name": "other/job"}, {"executable": False}):
            with self.subTest(opts=opts):
                self.check(fixture(self.root, **opts))

    def test_digest_and_file_boundary(self):
        key = fixture(self.root)
        self.check("sha256:" + "0" * 64)
        self.check("../../private")
        blob = self.root / "blobs" / "sha256" / key[7:]
        backup = blob.rename(self.root / "other")
        blob.symlink_to(backup)
        self.check(key)
        blob.unlink()
        blob.write_bytes(backup.read_bytes() + b" ")
        self.check(key)


if __name__ == "__main__":
    unittest.main()
