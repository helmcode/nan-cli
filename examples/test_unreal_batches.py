"""The launcher must not trust a stale checkpoint or partial frame."""
import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
import zipfile

from test_gpu_machine_unreal import png, ue


class Batches(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.config = dict(mode="sequence", width=1, height=1, total=3, batch=2,
                           fps=24, seed=7, storage="medium-v1")
        self.output = self.root / "output.bin"
        self.checkpoint = self.root / "checkpoint.bin"
        self.resume = self.root / "resume.bin"

    def capture(self, args, folder, log, profile, **kwargs):
        self.assertIn("-NaNSeed=7", args)
        self.assertIn("-NaNFPS=24", args)
        start = int(next(a.split("=")[1] for a in args if a.startswith("-NaNStartFrame=")))
        count = int(next(a.split("=")[1] for a in args if a.startswith("-NaNFrameCount=")))
        dest = Path(next(a.split("=")[1] for a in args if a.startswith("-NaNOutputDir=")))
        for i in range(start, start+count):
            (dest/f"{i:08d}.png").write_bytes(png())

    def batch(self, plan="a"*64, capture=None):
        with patch.object(ue, "render", side_effect=capture or self.capture):
            ue.batch(self.root/"Studio/Binaries/Linux/Studio", self.output, self.config, plan, [])
        with zipfile.ZipFile(self.output) as z:
            return json.loads(z.read("result.json")), z.namelist()

    def test_ray_tracing_is_explicit(self):
        for disable in (True, False):
            self.config["no_ray_tracing"] = disable
            def check(args, *rest, **kwargs):
                self.assertEqual("-noraytracing" in args, disable)
                return self.capture(args, *rest, **kwargs)
            self.batch(capture=check)
            self.output.unlink()
            self.checkpoint.unlink()

    def test_round_trip(self):
        meta, names = self.batch()
        self.assertEqual(meta["frames"], [hashlib.sha256(png()).hexdigest()]*2)
        self.assertIn("frames/00000001.png", names)
        self.assertEqual(self.checkpoint.read_bytes(), self.output.read_bytes())
        self.output.unlink()
        self.checkpoint.rename(self.resume)
        meta, names = self.batch()
        self.assertEqual((meta["start"],meta["next"]),(2,3))
        self.assertIn("frames/00000002.png", names)
        self.assertNotIn("frames/00000000.png",names)

    def test_resume_rejects_changes(self):
        self.batch()
        self.checkpoint.rename(self.resume)
        self.output.unlink()
        with self.assertRaises(ValueError):
            self.batch(plan="b"*64)
        self.resume.write_bytes(self.resume.read_bytes()[:18])
        with self.assertRaises(zipfile.BadZipFile):
            self.batch()

    def test_bad_frame(self):
        for body in (None, png()[:-4], png()):
            def bad(*args, **kwargs):
                path = Path(next(a.split("=")[1] for a in args[0] if a.startswith("-NaNOutputDir=")))
                if body:
                    (path/"00000000.png").write_bytes(body)
            with self.assertRaises((ValueError, FileNotFoundError)):
                self.batch(capture=bad)
            self.assertFalse(self.checkpoint.exists())
            self.output.unlink(missing_ok=True)

    def test_movie(self):
        import sys
        self.config.update(mode="movie", batch=3)
        exe = self.root/"Studio/Binaries/Linux/Studio"
        exe.parent.mkdir(parents=True)
        for indices in ([0, 2], [0, 1, 2]):
            exe.write_text(f"""#!{sys.executable}
import sys, time
from pathlib import Path
assert '-dumpmovie' in sys.argv and '-fps=24' in sys.argv
folder = Path(next(a.split('=',1)[1] for a in sys.argv if a.startswith('-UserDir=')))/'Saved/Screenshots/Linux'
folder.mkdir(parents=True)
for i in {indices!r}:
    if i == 1:
        time.sleep(0.35)
        assert (folder / "MovieFrame00000.png").exists()
    (folder/f'MovieFrame{{i:05d}}.png').write_bytes({png()!r})
""")
            exe.chmod(0o700)
            if len(indices) < 3:
                with self.assertRaises(RuntimeError):
                    ue.batch(exe, self.output, self.config, "b"*64, [])
                self.assertFalse(self.output.exists())
                continue
            ue.batch(exe, self.output, self.config, "b"*64, [])
            with zipfile.ZipFile(self.output) as z:
                self.assertEqual(z.read("frames/00000002.png"), png())
            self.assertFalse(self.checkpoint.exists())
