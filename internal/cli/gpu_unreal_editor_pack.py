"""Private Movie Render Queue shots. Run only inside a GPU Machine."""

import hashlib
import json
import os
from pathlib import Path
import re
import selectors
import signal
import stat
import struct
import subprocess
import tempfile
import time
import zipfile
import zlib


class CaptureError(Exception):
    """Only fixed, non-sensitive diagnostic strings may reach the result."""


def check(condition, message):
    if not condition:
        raise CaptureError(message)


def png(data, width, height):
    """Check CRCs, dimensions and the bounded RGB(A)8 scanline stream."""
    bad = "Invalid PNG. Save non-interlaced RGB or RGBA 8-bit frames."
    check(data.startswith(b"\x89PNG\r\n\x1a\n"), bad)
    pos = 8
    compressed = bytearray()
    while pos + 12 <= len(data):
        size, kind = struct.unpack_from(">I4s", data, pos)
        end = pos + 12 + size
        check(end <= len(data), bad)
        check(zlib.crc32(data[pos+4:end-4]) == int.from_bytes(data[end-4:end], "big"), bad)
        if pos == 8:
            check(kind == b"IHDR" and size == 13, bad)
            w, h, depth, color, method, filt, interlace = struct.unpack_from(">IIBBBBB", data, pos+8)
            check((width, height) == (w, h), "Frame size differs from the declared dimensions.")
            check(depth == 8 and color in (2, 6) and not (method or filt or interlace), bad)
            stride = 1 + width * (3 if color == 2 else 4)
        elif kind == b"IDAT":
            compressed.extend(data[pos+8:end-4])
        elif kind == b"IEND":
            check(size == 0 and end == len(data), bad)
            decoder = zlib.decompressobj()
            raw = decoder.decompress(compressed, height * stride + 1)
            check(decoder.eof and not decoder.unused_data and len(raw) == height * stride, bad)
            check(max(raw[::stride]) <= 4, bad)
            return
        else:
            check(kind != b"IHDR", bad)
        pos = end
    raise CaptureError(bad)


def collect(folder, cfg, count, archive, hashes, budget):
    check(folder.is_dir() and not folder.is_symlink() and not folder.parent.is_symlink(),
          "Missing output. Save PNG frames in {project_dir}/Saved/Renders.")
    files = {}
    prefix = None
    for path in folder.iterdir():
        match = re.fullmatch(r"(.*?)([0-9]{1,10})\.png", path.name)
        check(match and not path.is_symlink(), "Expected only numbered PNG files in Saved/Renders.")
        index = int(match[2])
        if prefix is None:
            prefix = match[1]
        check(prefix == match[1] and index < count and index not in files,
              "Expected one PNG sequence numbered consecutively from zero.")
        files[index] = path
    check(len(files) == count, "Frame count differs from the declared count.")
    unique = set()
    for index in range(count):
        path = files[index]
        info = path.lstat()
        check(stat.S_ISREG(info.st_mode) and info.st_nlink == 1
              and 0 < info.st_size <= min(40 << 20, budget),
              "Missing, linked or oversized PNG. Reduce the frame count or resolution.")
        with path.open("rb") as frame:
            data = frame.read(info.st_size + 1)
        check(len(data) == info.st_size, "Frame changed during collection.")
        budget -= len(data)
        png(data, cfg["width"], cfg["height"])
        digest = hashlib.sha256(data).hexdigest()
        check(digest not in unique, "Repeated frame. Check the sequence and camera cuts.")
        unique.add(digest)
        archive.writestr(f"frames/{len(hashes):08d}.png", data)
        hashes.append(digest)
    return budget


def diagnostic(tail):
    """Only predefined hints may leave the host, never lines from Unreal."""
    data = tail.lower()
    markers = (
        ("Memory exhausted", (b"out of memory", b"out of video memory", b"vk_error_out_of")),
        ("Disk full", (b"no space left on device", b"disk full")),
        ("Vulkan failure", (b"vk_error_", b"logvulkanrhi: error", b"failed to initialize vulkan")),
        ("Shader compilation failed", (b"logshadercompilers: error", b"failed to compile shader")),
        ("Derived data cache unavailable", (b"logderiveddatacache: error", b"no writable nodes")),
        ("Plugin failed to load", (b"logpluginmanager: error", b"failed to load plugin")),
        ("Missing project asset", (b"can't find file", b"failed to load package", b"couldn't find file")),
        ("Movie Render Queue output failed", (b"logmovierenderpipelineio: error",)),
        ("Check sequence and preset", (b"logmovierenderpipeline: error", b"logmoviepipeline: error")),
    )
    return "".join(" " + label + "." for label, keys in markers if any(key in data for key in keys))


def launch(args, env, deadline, tail):
    """Drain both streams, retaining only the last 64 KiB in memory."""
    check(time.monotonic() < deadline, "Editor timed out. Check --timeout and rental duration.")
    with selectors.DefaultSelector() as selector:
        proc = subprocess.Popen(args, cwd=args[0].parent, env=env, stdin=subprocess.DEVNULL,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, start_new_session=True)
        try:
            stream = proc.stdout
            os.set_blocking(stream.fileno(), False)
            selector.register(stream, selectors.EVENT_READ)
            while proc.poll() is None:
                remaining = deadline - time.monotonic()
                check(remaining > 0, "Editor timed out. Check --timeout and rental duration.")
                if selector.select(min(remaining, 0.1)):
                    chunk = os.read(stream.fileno(), 65536)
                    if not chunk:
                        selector.unregister(stream)
                    tail.extend(chunk)
                    del tail[:-65536]
            # A descendant may still own the write end. Never wait for EOF.
            for _ in range(16):
                try:
                    chunk = os.read(stream.fileno(), 65536)
                except BlockingIOError:
                    break
                if not chunk:
                    break
                tail.extend(chunk)
                del tail[:-65536]
            check(proc.returncode == 0, "Editor failed. Check the Linux installation and project.")
        finally:
            proc.stdout.close()
            # A successful editor can leave workers writing into the next shot.
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            if proc.returncode is None:
                try:
                    proc.wait(timeout=1)
                except subprocess.TimeoutExpired:
                    pass


def run(editor):
    root = Path.cwd()
    output = root.parent/"output.bin"
    staging = root.parent/"capture.tmp"
    check(not os.path.lexists(output) and not os.path.lexists(staging), "Output already exists.")
    tail = bytearray()
    shot_label = ""
    try:
        raw = (root/"render.json").read_bytes()
        plan = hashlib.sha256(raw).hexdigest()
        cfg = json.loads(raw)
        folder = root/"Saved"/"Renders"
        check(not os.path.lexists(root/"Saved"), "Use a fresh project without Saved.")
        check(editor.is_file() and os.access(editor, os.X_OK), "Select the licensed Linux editor runtime.")
        # Keep the writable file-system DDC local and avoid an external cache.
        cache = Path("/opt/unreal/DerivedDataCache") if root == Path("/tmp/project") else root.parent/"ddc"
        cache.mkdir(mode=0o700, exist_ok=True)
        env = {k: os.environ[k] for k in ("PATH", "LD_LIBRARY_PATH", "VK_ICD_FILENAMES",
               "SDL_AUDIODRIVER", "XDG_CACHE_HOME", "UE-SharedDataCachePath",
               "NVIDIA_VISIBLE_DEVICES", "NVIDIA_DRIVER_CAPABILITIES", "OMP_NUM_THREADS") if k in os.environ}
        env.update(HOME=str(root.parent), TMPDIR=str(root.parent), LANG="C.UTF-8")
        env["UE-LocalDataCachePath"] = str(cache)
        shots = cfg.get("shots") or [{"arguments": cfg["arguments"], "frames": cfg["total"]}]
        timeout = cfg.get("timeout_seconds")
        check(type(timeout) is int and 1 <= timeout <= 21600, "Invalid editor timeout.")
        deadline = time.monotonic() + timeout
        result = {k: cfg[k] for k in ("mode", "width", "height", "fps", "total")}
        result.update(version=1, captured=True, plan=plan, start=0, next=cfg["total"], frames=[])
        budget = (4 << 30) - (2 << 20)
        notes = ["Validated PNG frames. FPS comes from the declared plan."]
        install = os.environ.get("NAN_EDITOR_INSTALL_MS", "")
        if re.fullmatch(r"[0-9]{1,8}", install) and int(install) <= 28800000:
            notes.append(f"Editor installation {int(install)} ms.")
        with zipfile.ZipFile(staging, "x") as archive:
            for number, shot in enumerate(shots, 1):
                shot_label = f"Shot {number} of {len(shots)}. " if "shots" in cfg else ""
                tail.clear()
                check(not os.path.lexists(folder), "Expected an empty render destination.")
                started = time.monotonic()
                launch([editor, root/cfg["project"], *shot["arguments"]], env, deadline, tail)
                elapsed = round((time.monotonic() - started) * 1000)
                budget = collect(folder, cfg, shot["frames"], archive, result["frames"], budget)
                notes.append(f"{shot_label}Editor runtime {elapsed} ms.")
                if number < len(shots):
                    # Preserve every render and let the next preset number from
                    # zero. Never delete existing project directories.
                    saved = Path(tempfile.mkdtemp(dir=root.parent, prefix="mrq-"))
                    folder.rename(saved/"frames")
            check(len(result["frames"]) == cfg["total"], "Incomplete capture.")
            archive.writestr("engine.log", "\n".join(notes)+"\n")
            archive.writestr("result.json", json.dumps(result))
    except (OSError, ValueError, zlib.error, CaptureError) as err:
        # Never publish project logs or exception text from untrusted files.
        message = str(err) if isinstance(err, CaptureError) else "Editor launch or PNG collection failed."
        message = shot_label + message + diagnostic(tail)
        staging.unlink(missing_ok=True)
        with zipfile.ZipFile(staging, "x") as archive:
            archive.writestr("engine.log", message+"\n")
            archive.writestr("result.json", json.dumps({"captured": False, "error": message}))
    staging.replace(output)


if __name__ == "__main__":
    if Path.cwd() != Path("/tmp/project"):
        raise SystemExit("Use the Unreal Editor GPU Machines runtime")
    run(Path("/opt/unreal/Engine/Binaries/Linux/UnrealEditor"))
