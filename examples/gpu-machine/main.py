"""Deterministic GPU example. Resume on the first row not yet counted."""

import json
from pathlib import Path

from geometry import count_rows


def publish(path, state):
    temporary = path.with_suffix(".tmp")
    temporary.write_text(json.dumps(state), encoding="utf-8")
    temporary.replace(path)


def solve(work, device, grid=32768, rows=512):
    resume = work / "resume.bin"
    start = inside = 0
    if resume.exists():
        state = json.loads(resume.read_text(encoding="utf-8"))
        start, inside = state["next_row"], state["inside"]
        if (state["grid"] != grid or type(start) is not int or type(inside) is not int
                or not 0 <= start <= grid or not 0 <= inside <= start * grid):
            raise ValueError("Incompatible checkpoint")

    for first in range(start, grid, rows):
        stop = min(first + rows, grid)
        inside += count_rows(first, stop, grid, device)
        publish(work / "checkpoint.bin", {"grid": grid, "next_row": stop, "inside": inside})

    publish(work / "output.bin", {"grid": grid, "inside": inside, "pi": 4 * inside / grid**2})


if __name__ == "__main__":
    solve(Path("/tmp"), "cuda")
