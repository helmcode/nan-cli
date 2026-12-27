"""One offscreen screenshot from an authorized Linux build inside GPU Machines."""

import binascii
from collections import deque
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
MAX_FRAME = 32 << 20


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


def render(args, root, log, profile):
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

        deadline = time.monotonic() + 180
        try:
            os.set_blocking(proc.stdout.fileno(), False)
            while time.monotonic() < deadline:
                ended = proc.poll() is not None
                drain()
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


def run(archive, dest, output):
    log = deque(maxlen=32)
    frame = None
    status = {}
    try:
        unpack(archive, dest)
        exe = executable(dest)
        project = exe.parents[2]
        args = [
            str(exe),
            project.name,
            "-RenderOffscreen",
            "-vulkan",
            "-unattended",
            "-nosound",
            "-nosplash",
            "-NoCrashDialog",
            "-stdout",
            "-FullStdOutLogOutput",
            "-ResX=1920",
            "-ResY=1080",
            "-ExecCmds=HighResShot 1",
        ]
        with tempfile.TemporaryDirectory(dir=output.parent) as profile:
            frame = render(args, project.parent, log, Path(profile))
    except Exception as error:
        # Return diagnostics through the private artifact channel. The VM
        # deliberately drops stdout, and a nonzero exit loses the artifact.
        status["error"] = type(error).__name__
    status["captured"] = frame is not None
    with zipfile.ZipFile(output, "x") as z:
        z.writestr("result.json", json.dumps(status))
        z.writestr("engine.log", b"".join(log))
        if frame is not None:
            z.writestr("frame.png", frame)


if __name__ == "__main__":
    if (
        os.getuid() != 65534
        or os.environ.get("VK_ICD_FILENAMES") != "/opt/nan/nvidia_icd.json"
    ):
        raise SystemExit("Use the Unreal GPU Machines runtime")
    run(Path("build.zip"), Path("/opt/unreal"), Path("/tmp/output.bin"))
