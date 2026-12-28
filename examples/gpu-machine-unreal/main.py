"""Offscreen stills or frame batches from an authorized Linux build inside GPU Machines."""

import binascii
from collections import deque
import hashlib
import json
import os
from pathlib import Path
import shutil
import stat
import struct
import subprocess
import signal
import tempfile
import time
import zipfile

MAX_BUILD = 3584 << 20
MAX_FRAME = 40 << 20


def unpack(archive, dest):
    """Check all entries before writing any file. Ignore archived permissions."""
    with zipfile.ZipFile(archive) as z:
        entries = z.infolist()
        if len(entries) > 32768 or sum(i.file_size for i in entries) > MAX_BUILD:
            raise ValueError("build exceeds extraction budget")
        paths = set()
        for item in entries:
            name = item.filename.removesuffix("/")
            kind = stat.S_IFMT(item.external_attr >> 16)
            if (
                not name
                or len(name) > 1024
                or "\\" in name
                or any(p in ("", ".", "..") for p in name.split("/"))
                or item.flag_bits & 1
                or name in paths
                or kind not in (0, stat.S_IFREG, stat.S_IFDIR)
            ):
                raise ValueError("unsupported archive entry")
            paths.add(name)
        for item in entries:
            if item.is_dir():
                continue
            path = dest / item.filename
            path.parent.mkdir(parents=True, exist_ok=True)
            with z.open(item) as source, path.open("xb") as target:
                shutil.copyfileobj(source, target, 1 << 20)


def executable(dest):
    candidates = []
    for path in dest.glob("**/Binaries/Linux/*"):
        project = path.parents[2].name
        if project == "Engine" or not path.is_file():
            continue
        if path.name not in (
            project,
            project + "-Linux-Shipping",
            project + "-Linux-Development",
        ):
            continue
        with path.open("rb") as f:
            header = f.read(20)
        if header[:6] == b"\x7fELF\x02\x01" and header[18:20] == b"\x3e\x00":
            candidates.append(path)
    if len(candidates) != 1:
        raise ValueError("expected one packaged Linux x86-64 project")
    candidates[0].chmod(0o700)
    return candidates[0]


def complete_png(data):
    """Reject partial writes and corrupt chunks, including a truncated IEND."""
    if not data.startswith(b"\x89PNG\r\n\x1a\n") or len(data) > MAX_FRAME:
        return False
    pos = 8
    pixels = False
    while pos + 12 <= len(data):
        size, kind = struct.unpack_from(">I4s", data, pos)
        end = pos + 12 + size
        if end > len(data) or (pos == 8 and (kind != b"IHDR" or size != 13)):
            return False
        if (
            binascii.crc32(data[pos + 4 : end - 4])
            != struct.unpack_from(">I", data, end - 4)[0]
        ):
            return False
        if kind == b"IEND":
            return pixels and not size and end == len(data)
        pixels |= kind == b"IDAT" and size > 0
        pos = end
    return False


def render(args, root, log, profile, sequence=None, movie=False):
    args = [*args, "-UserDir=" + str(profile)]
    existing = set(root.rglob("*.png"))
    with subprocess.Popen(
        args,
        cwd=root,
        start_new_session=True,
        bufsize=0,
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
    ) as proc:
        # Never wait for EOF. A crash reporter can inherit the pipe after
        # the engine exits. Limit each pass even when a child floods stdout.
        def drain():
            for _ in range(32):
                chunk = proc.stdout.read(4096)
                if not chunk:
                    break
                log.append(chunk)

        def stop_group(sig):
            try:
                os.killpg(proc.pid, sig)
            except (ProcessLookupError, PermissionError):
                pass

        deadline = time.monotonic() + (8 * 3600 if sequence else 300)
        if sequence:
            folder, index, stop = sequence
            progress = time.monotonic()
            captured = []
        try:
            os.set_blocking(proc.stdout.fileno(), False)
            while time.monotonic() < deadline:
                ended = proc.poll() is not None
                drain()
                if sequence:
                    while index < stop:
                        path = folder/f"{index:08d}.png"
                        if movie:
                            pattern = f"Saved/Screenshots/*/MovieFrame{index:05d}.png"
                            source = next(profile.glob(pattern), None)
                            if source is None or not complete_png(read_frame(source)):
                                break
                            # Unreal can reuse a missing number. Keep the original
                            # names until the whole process group has exited.
                            captured.append((source, path))
                        elif not path.exists() or not complete_png(read_frame(path)):
                            break
                        progress = time.monotonic()
                        index += 1
                    if index == stop:
                        return captured
                    if movie and time.monotonic() - progress > 300:
                        raise TimeoutError("movie capture stalled")
                    if ended:
                        raise RuntimeError("exited without a complete batch")
                    time.sleep(0.1)
                    continue
                for path in (
                    p for folder in (root, profile) for p in folder.rglob("*.png")
                ):
                    if path in existing or "Screenshots" not in path.parts:
                        continue
                    if path.is_symlink() or not path.is_file():
                        continue
                    with path.open("rb") as f:
                        frame = f.read(MAX_FRAME + 1)
                    if complete_png(frame):
                        return frame
                if ended:
                    raise RuntimeError("exited without a frame")
                time.sleep(0.1)
            raise TimeoutError("no screenshot")
        finally:
            stop_group(signal.SIGTERM)
            try:
                proc.wait(timeout=3)
            except subprocess.TimeoutExpired:
                pass
            finally:
                # The leader may already have exited while helpers remain.
                stop_group(signal.SIGKILL)
                proc.wait()
                drain()


def digest(path):
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def read_frame(path):
    if path.is_symlink() or not path.is_file():
        raise ValueError("invalid frame path")
    with path.open("rb") as f:
        return f.read(MAX_FRAME + 1)


def frame_digest(data, cfg):
    if not complete_png(data) or struct.unpack_from(">II", data, 16) != (cfg["width"], cfg["height"]):
        raise ValueError("missing, incomplete or wrong-sized frame")
    return hashlib.sha256(data).hexdigest()


def next_frame(path, plan, cfg):
    if not path.exists():
        return 0
    with zipfile.ZipFile(path) as z:
        info = z.getinfo("result.json")
        if info.file_size > 1 << 20 or info.compress_type != zipfile.ZIP_STORED:
            raise ValueError("invalid resume metadata")
        state = json.loads(z.read(info))
        start, end = state["start"], state["next"]
        if (cfg["mode"] != "sequence" or state["plan"] != plan or state["captured"] is not True
                or state["version"] != 1 or state["mode"] != "sequence"
                or type(start) is not int or type(end) is not int
                or not 0 <= start < end < cfg["total"]
                or start % cfg["batch"] or end - start != cfg["batch"]
                or len(state["frames"]) != end - start):
            raise ValueError("mismatched or finished batch")
        for index in range(start, end):
            item = z.getinfo(f"frames/{index:08d}.png")
            if item.compress_type != zipfile.ZIP_STORED or item.file_size > MAX_FRAME:
                raise ValueError("invalid checkpoint frame")
            if frame_digest(z.read(item), cfg) != state["frames"][index - start]:
                raise ValueError("damaged checkpoint")
        return end


def batch(exe, output, cfg, plan, log):
    start = next_frame(output.parent/"resume.bin", plan, cfg)
    end = min(start + cfg["batch"], cfg["total"])
    args = launch_args(exe, cfg["width"], cfg["height"])
    if cfg.get("no_ray_tracing"):
        args.append("-noraytracing")
    state = {k: cfg[k] for k in ("mode", "width", "height", "fps", "total")}
    state.update(version=1, captured=True, plan=plan, start=start, next=end, frames=[])
    with tempfile.TemporaryDirectory(dir=output.parent) as tmp:
        profile = Path(tmp)
        folder = profile/"frames"
        folder.mkdir()
        if cfg["mode"] == "still":
            args.append(f"-ExecCmds=HighResShot {cfg['width']}x{cfg['height']}")
            still = render(args, exe.parents[3], log, profile)
        elif cfg["mode"] == "movie":
            if start != 0 or end != cfg["total"]:
                raise ValueError("movie requires one pass")
            args.extend(["-dumpmovie", "-benchmark", f"-fps={cfg['fps']}"])
            frames = render(args, exe.parents[3], log, profile, (folder, start, end), movie=True)
            for source, target in frames:
                source.replace(target)
        else:
            args.extend([f"-NaNStartFrame={start}", f"-NaNFrameCount={end-start}",
                         f"-NaNFPS={cfg['fps']}", f"-NaNSeed={cfg['seed']}",
                         f"-NaNOutputDir={folder}", "-benchmark", f"-fps={cfg['fps']}"])
            render(args, exe.parents[3], log, profile,
                   sequence=(folder, start, end))
        staging = profile/"batch.tmp"
        budget = (256 if cfg["storage"] == "medium-v1" else 1024) << 20
        if cfg["mode"] != "sequence":
            budget *= 4
        with zipfile.ZipFile(staging, "x") as z:
            size = 2 << 20
            for index in range(start, end):
                if cfg["mode"] == "still":
                    name, data = "frame.png", still
                else:
                    name = f"frames/{index:08d}.png"
                    data = read_frame(profile/name)
                size += len(data)
                if size > budget:
                    raise ValueError("batch too large")
                state["frames"].append(frame_digest(data, cfg))
                z.writestr(name, data)
            z.writestr("engine.log", b"".join(log)[-131072:])
            z.writestr("result.json", json.dumps(state))
        if end < cfg["total"]:
            # The previous batch is always recoverable as a standalone ZIP.
            # Do not publish a cursor without the corresponding frames.
            checkpoint = output.parent/"checkpoint.tmp"
            shutil.copyfile(staging, checkpoint)
            checkpoint.replace(output.parent/"checkpoint.bin")
        staging.replace(output)


def launch_args(exe, width, height):
    return [str(exe), exe.parents[2].name, "-RenderOffscreen", "-vulkan",
            "-unattended", "-nosound", "-nosplash", "-NoCrashDialog", "-stdout",
            "-FullStdOutLogOutput", "-windowed", "-ForceRes",
            f"-ResX={width}", f"-ResY={height}"]


def run(archive, dest, output):
    log = deque(maxlen=32)
    frame = None
    status = {}
    try:
        unpack(archive, dest)
        exe = executable(dest)
        config = archive.parent/"render.json"
        if config.exists():
            cfg = json.loads(config.read_bytes())
            if cfg["build"] != digest(archive) or cfg["launcher"] != digest(Path(__file__)):
                raise ValueError("unexpected build or launcher")
            batch(exe, output, cfg, digest(config), log)
            return
        args = launch_args(exe, 1920, 1080) + ["-ExecCmds=HighResShot 1920x1080"]
        with tempfile.TemporaryDirectory(dir=output.parent) as profile:
            frame = render(args, exe.parents[3], log, Path(profile))
    except Exception as error:
        # Return diagnostics through the private artifact channel. The VM
        # deliberately drops stdout, and a nonzero exit loses the artifact.
        status["error"] = type(error).__name__
    status["captured"] = frame is not None
    with zipfile.ZipFile(output, "x") as z:
        z.writestr("result.json", json.dumps(status))
        z.writestr("engine.log", b"".join(log)[-131072:])
        if frame is not None:
            z.writestr("frame.png", frame)


if __name__ == "__main__":
    if (
        os.getuid() != 65534
        or os.environ.get("VK_ICD_FILENAMES") != "/opt/nan/nvidia_icd.json"
    ):
        raise SystemExit("Use the Unreal GPU Machines runtime")
    run(Path("build.zip"), Path("/opt/unreal"), Path("/tmp/output.bin"))
