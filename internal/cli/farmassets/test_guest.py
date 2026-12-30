"""Offline checks for the two scripts embedded into each project."""
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch, Mock
import zipfile

import main
import render


class GuestTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.project = self.root / "project"
        self.project.mkdir()
        self.spec = dict(plan="a" * 32, index=2, frames=[1, 3], width=1440,
                         height=810, samples=96, minutes=90)
        self.manifest = json.dumps(self.spec).encode()
        (self.project / "range.json").write_bytes(self.manifest)
        for name in ("main.py", "render.py", "scene.blend"):
            (self.project / name).write_bytes(b"test")

    def read(self, name):
        with zipfile.ZipFile(self.root / name) as archive:
            self.assertFalse(archive.testzip())
            self.assertTrue(all(i.compress_type == zipfile.ZIP_STORED for i in archive.infolist()))
            self.assertEqual(archive.read("manifest.json"), self.manifest)
            self.assertLessEqual(len(archive.read("render.log")), 65536)
            return sorted(archive.namelist())

    def test_partial_checkpoint_and_final_output(self):
        def step(timeout):
            if not (self.root / "frame-000001.png").exists():
                (self.root / "frame-000001.png").write_bytes(b"one")
                (self.root / "pending.png").write_bytes(b"unfinished")
                (self.root / "frame-000002.png").write_bytes(b"unrequested")
                raise subprocess.TimeoutExpired("blender", timeout)
            self.assertEqual(self.read("checkpoint.bin"), ["frame-000001.png", "manifest.json", "render.log"])
            (self.root / "frame-000003.png").write_bytes(b"three")
            return 0
        with patch.object(subprocess, "Popen") as run:
            run.return_value.__enter__.return_value.wait.side_effect = step
            main.run(self.project, self.root)
            args = run.call_args.args[0]
            self.assertIn("--disable-autoexec", args)
            self.assertIn("--offline-mode", args)
            self.assertEqual(args[0], "/opt/blender/blender")
            self.assertNotIn("AWS_ACCESS_KEY_ID", run.call_args.kwargs["env"])
        frames = ["frame-000001.png", "frame-000003.png", "manifest.json", "render.log"]
        self.assertEqual(self.read("output.bin"), frames)
        self.assertEqual(self.read("checkpoint.bin"), frames)

    def test_timeout_preserves_partial(self):
        (self.root / "frame-000001.png").write_bytes(b"one")
        with patch.object(subprocess, "Popen") as run, patch.object(main.time, "monotonic", side_effect=[0, 9999]):
            child = run.return_value.__enter__.return_value
            main.run(self.project, self.root)
            child.kill.assert_called_once()
            child.wait.assert_called_once()
        self.assertEqual(self.read("output.bin"), ["frame-000001.png", "manifest.json", "render.log"])

    def test_fails_closed_on_missing_runtime(self):
        with patch.object(subprocess, "Popen", side_effect=FileNotFoundError("sensitive path")):
            main.run(self.project, self.root)
        self.assertEqual(self.read("output.bin"), ["manifest.json", "render.log"])
        with zipfile.ZipFile(self.root / "output.bin") as archive:
            self.assertNotIn(b"sensitive", archive.read("render.log"))

    def test_staging_budget(self):
        small = main.render_seconds(self.spec, self.project)
        self.assertLess(small, 90 * 60 - 1908 - 180 - 30 - 8)
        with (self.project / "scene.blend").open("wb") as stream:
            stream.truncate(8 << 20)
        self.assertEqual(main.render_seconds(self.spec, self.project), small - 8)

    def test_missing_dependencies(self):
        fake = Mock()
        fake.data.libraries = []
        fake.utils.blend_paths.return_value = ["//external.png"]
        with self.assertRaises(RuntimeError):
            render.configure(fake, self.spec)
        fake.utils.blend_paths.assert_called_once_with(packed=False)

    def test_cuda_only(self):
        fake = Mock()
        fake.data.libraries = []
        fake.utils.blend_paths.return_value = []
        dev = Mock(type="CPU", use=True)
        prefs = Mock(devices=[dev])
        fake.context.preferences.addons = {"cycles": Mock(preferences=prefs)}
        with self.assertRaises(RuntimeError):
            render.configure(fake, self.spec)
        cuda = Mock(type="CUDA", use=False)
        prefs.devices.append(cuda)
        fake.context.scene.use_nodes = False
        render.configure(fake, self.spec)
        self.assertTrue(cuda.use)
        self.assertFalse(dev.use)
        self.assertEqual(fake.context.scene.cycles.device, "GPU")
        self.assertEqual(fake.context.scene.render.image_settings.color_mode, "RGB")


if __name__ == "__main__":
    unittest.main()
