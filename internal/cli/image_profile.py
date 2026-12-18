"""Offline app-v1 image preflight. Never import, extract or launch image contents."""
import hashlib
import json
import os
import re
import stat
import struct
import sys
import tarfile
import zlib

LIMIT = 64 << 20
META = 1 << 20
PACKET_MAGIC = b"nan-app-v1\x00"
MAX_PACKET = LIMIT + (128 << 10)
MAX_APPLICATION_COMPONENTS = 8
APPLICATION_COMPONENT_RE = re.compile(r"[A-Za-z0-9_][A-Za-z0-9._+-]{0,95}\Z")
DIGEST_RE = re.compile(r"sha256:([0-9a-f]{64})\Z")
MANIFEST_MEDIA_TYPE = "application/vnd.oci.image.manifest.v1+json"
CONFIG_MEDIA_TYPE = "application/vnd.oci.image.config.v1+json"
MEDIA_TYPES = {
    MANIFEST_MEDIA_TYPE: (
        CONFIG_MEDIA_TYPE,
        {
            "application/vnd.oci.image.layer.v1.tar": "raw",
            "application/vnd.oci.image.layer.v1.tar+gzip": "gzip",
        },
    ),
    "application/vnd.docker.distribution.manifest.v2+json": (
        "application/vnd.docker.container.image.v1+json",
        {"application/vnd.docker.image.rootfs.diff.tar.gzip": "gzip"},
    ),
}


class Rejected(Exception):
    pass


def _digest_hex(value):
    match = DIGEST_RE.fullmatch(value) if isinstance(value, str) else None
    if match is None:
        raise Rejected()
    return match.group(1)


def _unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise Rejected()
        result[key] = value
    return result


def _reject_constant(_value):
    raise Rejected()


def _parse_json(data):
    try:
        parsed = json.loads(
            data.decode("utf-8"),
            object_pairs_hook=_unique_object,
            parse_constant=_reject_constant,
        )
    except (UnicodeDecodeError, ValueError, RecursionError):
        raise Rejected() from None
    if not isinstance(parsed, dict):
        raise Rejected()
    return parsed


def _open_blob(root, digest_hex):
    # Pin each directory through an open descriptor. Never follow a blob link
    # or block opening a FIFO in place of a regular file.
    flags = os.O_DIRECTORY | os.O_NOFOLLOW | os.O_RDONLY
    directory = os.open(root, flags)
    try:
        for component in ("blobs", "sha256"):
            child = os.open(component, flags, dir_fd=directory)
            os.close(directory)
            directory = child
        info = os.stat(digest_hex, dir_fd=directory, follow_symlinks=False)
        if not stat.S_ISREG(info.st_mode):
            raise Rejected()
        fd = os.open(
            digest_hex, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=directory
        )
    finally:
        os.close(directory)
    with_open = os.fdopen(fd, "rb")
    try:
        if not os.path.samestat(info, os.fstat(fd)):
            raise Rejected()
        return with_open
    except BaseException:
        with_open.close()
        raise


def _metadata(handle, expected_size, expected_hex):
    data = handle.read(META + 1)
    if len(data) > META or (
        expected_size is not None and len(data) != expected_size
    ):
        raise Rejected()
    if hashlib.sha256(data).hexdigest() != expected_hex:
        raise Rejected()
    return _parse_json(data)


class _Application:
    """Validate a single application tree across all layers."""

    def __init__(self):
        self.job = False
        self.files = {}
        self._seen = {}
        self._implied = set()
        self._entries = 0

    def add_member(self, info, is_dir, path, parts):
        self._entries += 1
        if self._entries > 128:
            raise Rejected()
        if len(parts) > MAX_APPLICATION_COMPONENTS:
            raise Rejected()
        if path == "app":
            if not is_dir:
                raise Rejected()
        elif parts[0] != "app" or len(parts) < 2:
            raise Rejected()
        for part in parts:
            if APPLICATION_COMPONENT_RE.fullmatch(part) is None:
                raise Rejected()
        if path in self._seen or (not is_dir and path in self._implied):
            raise Rejected()
        self._seen[path] = is_dir
        for index in range(1, len(parts)):
            parent = "/".join(parts[:index])
            if self._seen.get(parent) is False:
                raise Rejected()
            self._implied.add(parent)
        if is_dir:
            return
        if path in ("app/job", "app/ld.so") and (
            info.size <= 0 or not (info.mode & 0o111)
        ):
            raise Rejected()
        if path == "app/job":
            self.job = True

    def add_content(self, path, data):
        self.files[path] = bytes(data)


def _validate_application_config(config):
    container = config.get("config")
    if not isinstance(container, dict):
        raise Rejected()
    if container.get("Entrypoint") != ["/app/job"]:
        raise Rejected()
    cmd = container.get("Cmd")
    if cmd is not None and cmd != []:
        raise Rejected()
    for field in ("Volumes", "ExposedPorts"):
        value = container.get(field)
        if value is not None and (not isinstance(value, dict) or value):
            raise Rejected()
    for field in ("volumes", "exposedPorts", "Ports", "ports"):
        if container.get(field):
            raise Rejected()


_OCTAL_FIELDS = (
    (100, 108),  # mode
    (108, 116),  # uid
    (116, 124),  # gid
    (124, 136),  # size
    (136, 148),  # mtime
    (148, 156),  # checksum
    (329, 337),  # devmajor
    (337, 345),  # devminor
)
_OCTAL = re.compile(rb" *[0-7]*[ \x00]*")


def _field_string(field):
    end = field.find(b"\0")
    if end == -1:
        raw = field
    else:
        raw = field[:end]
        if any(field[end + 1 :]):
            raise ValueError
    try:
        return raw.decode("utf-8", "strict")
    except UnicodeDecodeError:
        raise ValueError from None


def _validate_header(block):
    if block[257:263] != b"ustar\0" or block[263:265] != b"00":
        raise ValueError
    if any(block[500:512]):
        raise ValueError
    for start, end in _OCTAL_FIELDS:
        if not _OCTAL.fullmatch(block[start:end]):
            raise ValueError
    if any(block[157:257]):
        raise ValueError
    raw_type = block[156:157]
    if raw_type == b"5":
        is_dir = True
    elif raw_type in (b"0", b"\0"):
        is_dir = False
    else:
        raise ValueError
    try:
        info = tarfile.TarInfo.frombuf(block, "utf-8", "strict")
    except Exception:
        raise ValueError from None
    if info.isdir() != is_dir or not (info.isreg() or info.isdir()):
        raise ValueError
    if info.mode < 0 or info.mode > 0o7777:
        raise ValueError
    if info.mode & 0o6000:
        raise ValueError
    if info.size < 0:
        raise ValueError
    if is_dir and info.size != 0:
        raise ValueError

    raw_name = _field_string(block[0:100])
    prefix = _field_string(block[345:500])
    if not raw_name:
        raise ValueError
    path_text = (prefix + "/" + raw_name) if prefix else raw_name
    if is_dir and path_text.endswith("/"):
        path_text = path_text[:-1]
    if path_text.startswith("/") or "\\" in path_text:
        raise ValueError
    parts = path_text.split("/")
    if len(parts) > 32:
        raise ValueError
    for part in parts:
        if not part or part in (".", "..") or part.startswith(".wh."):
            raise ValueError
        for char in part:
            code = ord(char)
            if code < 0x20 or code == 0x7F:
                raise ValueError
    path = "/".join(parts)
    return info, is_dir, path, parts


def descriptor(item, media):
    if (not isinstance(item, dict) or item.get("mediaType") not in media
            or "urls" in item or "data" in item):
        raise Rejected()
    size = item.get("size")
    if type(size) is not int or size <= 0:
        raise Rejected()
    return _digest_hex(item.get("digest")), size


def validate_tar(raw, app, collect=False):
    zero = bytes(512)
    offset = 0
    while offset < len(raw):
        header = raw[offset:offset+512]
        if header == zero:
            if len(raw) % 512 or len(raw) - offset < 1024 or any(memoryview(raw)[offset:]):
                raise Rejected()
            return
        if len(header) != 512:
            raise Rejected()
        info, is_dir, name, parts = _validate_header(header)
        app.add_member(info, is_dir, name, parts)
        start = offset + 512
        end = start + info.size
        offset = end + (-info.size % 512)
        if offset > len(raw) or any(raw[end:offset]):
            raise Rejected()
        if collect and not is_dir:
            app.add_content(name, raw[start:end])
    raise Rejected()


def read_layer(root, item, media, remaining, diff):
    key, size = descriptor(item, media)
    with _open_blob(root, key) as handle:
        raw = handle.read(size + 1)
    if len(raw) != size or hashlib.sha256(raw).hexdigest() != key:
        raise Rejected()
    if media[item["mediaType"]] == "gzip":
        decoder = zlib.decompressobj(16 + zlib.MAX_WBITS)
        raw = decoder.decompress(raw, remaining + 1)
        if not decoder.eof or decoder.unused_data or decoder.unconsumed_tail:
            raise Rejected()
    if len(raw) > remaining or hashlib.sha256(raw).hexdigest() != _digest_hex(diff):
        raise Rejected()
    return raw


def inspect(root, digest, collect=False):
    key = _digest_hex(digest)
    with _open_blob(root, key) as handle:
        manifest = _metadata(handle, None, key)
    if (type(manifest.get("schemaVersion")) is not int or manifest["schemaVersion"] != 2
            or any(k in manifest for k in ("artifactType", "urls", "data", "subject"))):
        raise Rejected()
    cfg_type, media = MEDIA_TYPES[manifest["mediaType"]]
    key, size = descriptor(manifest["config"], (cfg_type,))
    if size > META:
        raise Rejected()
    with _open_blob(root, key) as handle:
        config = _metadata(handle, size, key)
    if config.get("architecture") != "amd64" or config.get("os") != "linux":
        return "platform", None
    try:
        _validate_application_config(config)
    except Rejected:
        return "profile", None
    layers = manifest["layers"]
    tree = config["rootfs"]
    diffs = tree["diff_ids"]
    if (not isinstance(layers, list) or not 1 <= len(layers) <= 4
            or tree["type"] != "layers" or not isinstance(diffs, list)
            or len(diffs) != len(layers)
            or sum(descriptor(item, media)[1] for item in layers) > LIMIT):
        return "layer", None
    app = _Application()
    remaining = LIMIT
    try:
        for item, diff in zip(layers, diffs):
            raw = read_layer(root, item, media, remaining, diff)
            validate_tar(raw, app, collect)
            remaining -= len(raw)
            del raw
    except Exception:
        return "layer", None
    if not app.job:
        return "profile", None
    return "verified", app.files if collect else None


def verify(root, digest):
    status, _files = inspect(root, digest)
    return status


def encode_packet(manifest, files):
    digest = _digest_hex(manifest)
    if not files or not files.get("app/job"):
        raise ValueError
    packet = bytearray(PACKET_MAGIC)
    packet.extend(bytes.fromhex(digest))
    if len(files) > 0xFFFF:
        raise ValueError
    packet.extend(struct.pack(">H", len(files)))
    previous = None
    for path, data in sorted(files.items()):
        name = path.encode("ascii")
        if (not 1 <= len(name) <= 0xFFFF or not isinstance(data, bytes)
                or len(data) > 0xFFFFFFFF):
            raise ValueError
        if previous is not None and name <= previous:
            raise ValueError
        previous = name
        packet.extend(struct.pack(">HI", len(name), len(data)))
        packet.extend(name)
        packet.extend(data)
        if len(packet) > MAX_PACKET:
            raise ValueError
    return bytes(packet)


def pack(root, digest):
    status, files = inspect(root, digest, True)
    if status != "verified":
        return status, None
    return "verified", encode_packet(digest, files)


def main(argv=None):
    args = sys.argv[1:] if argv is None else list(argv)
    if sys.version_info < (3, 10) or os.name != "posix":
        return 2
    try:
        if args == ["--pack"]:
            try:
                directory, expected = json.loads(sys.stdin.buffer.read(32768))
                status, packet = pack(directory, expected)
            except Exception:
                status, packet = "layout", None
            if status == "verified":
                if sys.stdout.buffer.write(packet) != len(packet):
                    return 1
                sys.stdout.buffer.flush()
                return 0
            print(status)
            return 1
        if args:
            raise ValueError
        try:
            directory, expected = json.loads(sys.stdin.buffer.read(32768))
            status = verify(directory, expected)
        except Exception:
            status = "layout"
        print(status)
        return 0 if status == "verified" else 1
    except Exception:
        return 2


if __name__ == "__main__":
    sys.exit(main())
