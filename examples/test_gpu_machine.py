"""Offline recovery test. Run with python -B examples/test_gpu_machine.py."""

import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).parent / "gpu-machine"))
from main import solve


class Recovery(unittest.TestCase):
    def test_recover_on_another_disk(self):
        with tempfile.TemporaryDirectory() as root:
            a = Path(root) / "first"
            b = Path(root) / "second"
            a.mkdir()
            b.mkdir()
            import main
            real = main.count_rows

            def interrupt(start, *args):
                if start >= 8:
                    raise RuntimeError("interrupted")
                return real(start, *args)

            with patch.object(main, "count_rows", side_effect=interrupt):
                with self.assertRaises(RuntimeError):
                    solve(a, "cpu", grid=32, rows=8)
            checkpoint = (a / "checkpoint.bin").read_bytes()
            self.assertEqual(json.loads(checkpoint)["next_row"], 8)
            self.assertFalse((a / "output.bin").exists())
            (b / "resume.bin").write_bytes(checkpoint)
            with patch.object(main, "count_rows", wraps=real) as calls:
                solve(b, "cpu", grid=32, rows=8)
                self.assertEqual(calls.call_args_list[0].args[0], 8)
            solve(a, "cpu", grid=32, rows=8)
            self.assertEqual((a / "output.bin").read_bytes(), (b / "output.bin").read_bytes())
            expected = sum((2*x+1)**2 + (2*y+1)**2 <= 64**2 for x in range(32) for y in range(32))
            self.assertEqual(json.loads((b / "output.bin").read_bytes())["inside"], expected)
            with self.assertRaises(ValueError):
                solve(b, "cpu", grid=64, rows=8)


if __name__ == "__main__":
    unittest.main()
