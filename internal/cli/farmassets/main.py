"""One detached NaN Machines rental for a subset of a Blender animation."""
import json
import os
from pathlib import Path
import subprocess
import time
import zipfile


def render_seconds(spec, project):
    # Match the medium-v1 collection, staging and launch allowances. Leave
    # another 20 seconds to collect completed frames even on a timeout.
    sizes = ((project / name).stat().st_size for name in
             ("main.py", "range.json", "render.py", "scene.blend"))
    packed = 1024 + sum(512 + (n + 511) // 512 * 512 for n in sizes)
    parts = (packed + (8 << 20) - 1) // (8 << 20)
    return spec["minutes"] * 60 - 1908 - 180 - 30 - 8 * parts - 20


def publish(root, name, frames, manifest, status):
    tmp = root / "publishing.tmp"
    with zipfile.ZipFile(tmp, "w", compression=zipfile.ZIP_STORED) as archive:
        archive.writestr("manifest.json", manifest)
        archive.writestr("render.log", status)
        for path in frames:
            archive.write(path, path.name)
    if tmp.stat().st_size > 256 << 20:
        raise ValueError("Checkpoint is too large")
    tmp.replace(root / name)


def run(project, root):
    manifest = (project / "range.json").read_bytes()
    spec = json.loads(manifest)
    limit = (3 * spec["width"] + 1) * spec["height"] + (128 << 10)
    paths = [root / f"frame-{n:06d}.png" for n in spec["frames"]]

    def ready():
        return [p for p in paths if not p.is_symlink() and p.is_file()
                and 0 < p.stat().st_size <= limit]

    args = ["/opt/blender/blender", "--background", "--factory-startup",
            "--disable-autoexec", "--offline-mode", "-noaudio", "--threads", "4",
            "--python-exit-code", "1", "--python", str(project / "render.py")]
    env = {"HOME": str(root), "PATH": "/usr/bin:/bin", "TMPDIR": str(root),
           "OMP_NUM_THREADS": "4", "PYTHONNOUSERSITE": "1"}
    deadline = time.monotonic() + render_seconds(spec, project)
    saved = 0
    status = "Blender failed. Check CUDA, packed assets and scene compatibility."
    try:
        # Keep raw Blender diagnostics private. They may include paths, file
        # contents or extension data from the project.
        with subprocess.Popen(args, cwd=project, env=env, stdin=subprocess.DEVNULL,
                              stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL) as child:
            while True:
                left = deadline - time.monotonic()
                if left <= 0:
                    child.kill()
                    child.wait()
                    status = "Time limit reached. Resume missing frames in a new plan."
                    break
                try:
                    code = child.wait(timeout=min(60, left))
                except subprocess.TimeoutExpired:
                    frames = ready()
                    if len(frames) > saved:
                        publish(root, "checkpoint.bin", frames, manifest, "Rendering")
                        saved = len(frames)
                    continue
                if code == 0:
                    status = "Complete" if len(ready()) == len(paths) else "Missing frames"
                break
    except OSError:
        status = "Could not run Blender or write a checkpoint."
    frames = ready()
    publish(root, "output.bin", frames, manifest, status)
    if len(frames) > saved:
        publish(root, "checkpoint.bin", frames, manifest, status)


if __name__ == "__main__":
    os.umask(0o077)
    run(Path.cwd(), Path("/tmp"))
