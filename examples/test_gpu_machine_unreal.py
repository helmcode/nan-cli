"""Offline launcher checks. Never execute archive contents on the host."""

import binascii
import importlib.util
import json
from pathlib import Path
import stat
import sys
import time
import struct
import tempfile
import unittest
from unittest.mock import patch
import zipfile
import zlib

spec = importlib.util.spec_from_file_location(
    "unreal", Path(__file__).parent / "gpu-machine-unreal/main.py"
)
ue = importlib.util.module_from_spec(spec)
spec.loader.exec_module(ue)


def png():
    def chunk(name, data):
        return (
            struct.pack(">I", len(data))
            + name
            + data
            + struct.pack(">I", binascii.crc32(name + data))
        )

    return (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", struct.pack(">IIBBBBB", 1, 1, 8, 2, 0, 0, 0))
        + chunk(b"IDAT", zlib.compress(b"\x00\x01\x02\x03"))
        + chunk(b"IEND", b"")
    )


class Unreal(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.build = self.root / "build.zip"
        self.dest = self.root / "opt"
        self.dest.mkdir()
        self.output = self.root / "output.bin"
        self.exe = "LinuxNoEditor/Studio/Binaries/Linux/Studio"

    def archive(self, name):
        with zipfile.ZipFile(self.build, "w") as f:
            f.writestr(name, b"\x7fELF" + bytes([2, 1]) + bytes(12) + b"\x3e\x00")
            f.writestr("LinuxNoEditor/Studio/Content/Paks/Studio.pak", b"assets")

    def test_bad_paths_types_and_limits(self):
        for name in ("../escape", "/absolute", "a/../b", "win\\escape", "a//b"):
            self.archive(name)
            with self.assertRaises(ValueError):
                ue.unpack(self.build, self.dest)
        link = zipfile.ZipInfo("link")
        link.external_attr = (stat.S_IFLNK | 0o777) << 16
        self.archive(link)
        with self.assertRaises(ValueError):
            ue.unpack(self.build, self.dest)
        self.archive(self.exe)
        with patch.object(ue, "MAX_BUILD", 16), self.assertRaises(ValueError):
            ue.unpack(self.build, self.dest)
        self.assertEqual(list(self.dest.iterdir()), [])

    def test_offscreen_and_receipt(self):
        self.archive(self.exe)

        def render(args, root, log, profile):
            self.assertIn("-RenderOffscreen", args)
            self.assertIn("-vulkan", args)
            self.assertEqual(args[0], str(self.dest / self.exe))
            self.assertTrue(Path(args[0]).stat().st_mode & 0o100)
            return png()

        with patch.object(ue, "render", side_effect=render):
            ue.run(self.build, self.dest, self.output)
        with zipfile.ZipFile(self.output) as z:
            self.assertTrue(json.loads(z.read("result.json"))["captured"])
            self.assertEqual(z.read("frame.png"), png())

    def test_render_ignores_stale_and_partial_frames(self):
        old = self.dest / "Saved/Screenshots/old.png"
        old.parent.mkdir(parents=True)
        old.write_bytes(png())
        profile = self.root / "profile"
        fresh = profile / "Saved/Screenshots/Linux/frame.png"
        log = []

        def write_partial(*args, **kwargs):
            fresh.parent.mkdir(parents=True)
            fresh.write_bytes(png()[:-1])
            return proc

        with (
            patch.object(ue.subprocess, "Popen") as start,
            patch.object(ue.time, "sleep") as pause,
            patch.object(ue.os, "killpg") as kill,
            tempfile.TemporaryFile() as output,
        ):
            proc = start.return_value.__enter__.return_value
            start.return_value.__enter__.side_effect = write_partial
            output.write(b"engine started")
            output.seek(0)
            # macOS can return EPERM for the last signal to an exiting child.
            kill.side_effect = [None, PermissionError()]
            proc.stdout = output
            proc.poll.side_effect = [None, 0, 0]
            pause.side_effect = lambda _: fresh.write_bytes(png())
            self.assertEqual(ue.render(["build"], self.dest, log, profile), png())
            pause.assert_called_once()
            self.assertTrue(start.call_args.kwargs["start_new_session"])
            kill.assert_called_with(proc.pid, ue.signal.SIGKILL)
            self.assertIn("-UserDir=" + str(profile), start.call_args.args[0])
            self.assertEqual(log, [b"engine started"])

    def test_crash_reporter_cannot_hold_stdout_open(self):
        # This local fixture is independent of the build archive. Its process
        # exits immediately, leaving a child that inherits the same pipe.
        child = "import time; time.sleep(8)"
        parent = (
            "import subprocess,sys;"
            f"subprocess.Popen([sys.executable,'-c',{child!r}]);"
            "print('crash report',flush=True);sys.exit(1)"
        )
        log = []
        start = time.monotonic()
        with self.assertRaises(RuntimeError):
            ue.render([sys.executable, "-c", parent], self.dest, log, self.root)
        self.assertIn(b"crash report", b"".join(log))
        self.assertLess(time.monotonic() - start, 6)

    def test_incomplete_or_stale_image_cannot_pass(self):
        self.assertFalse(ue.complete_png(png()[:-1]))
        self.assertFalse(ue.complete_png(b"not an image"))
        self.assertTrue(ue.complete_png(png()))
        self.archive(self.exe)
        with zipfile.ZipFile(self.build, "a") as z:
            z.writestr("LinuxNoEditor/Studio/Saved/Screenshots/Linux/old.png", png())
        with patch.object(ue, "render", side_effect=TimeoutError):
            ue.run(self.build, self.dest, self.output)
        with zipfile.ZipFile(self.output) as z:
            self.assertFalse(json.loads(z.read("result.json"))["captured"])
            self.assertNotIn("frame.png", z.namelist())


if __name__ == "__main__":
    unittest.main()
