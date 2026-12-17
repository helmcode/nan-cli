"""Private, create-only publication helper embedded in the Go CLI."""

import hashlib
import json
import math
import os
import re
import shutil
import stat
import sys
from contextlib import ExitStack, redirect_stdout


def check(value):
    if not value:
        raise ValueError()


def unique(items):
    result = dict(items)
    check(len(result) == len(items))
    return result


def metadata(file):
    file.seek(0)
    value = json.load(file, object_pairs_hook=unique)
    check(isinstance(value, dict))
    return value


def tensors(file):
    file.seek(0)
    size = int.from_bytes(file.read(8), "little")
    check(0 < size <= 100_000_000 and size % 8 == 0)
    header = json.loads(file.read(size), object_pairs_hook=unique)
    check(header.pop("__metadata__", {}) in ({}, {"format": "pt"}))
    check(header and len(header) <= 100_000)
    widths = {
        "F32": 4,
        "F16": 2,
        "BF16": 2,
        "F64": 8,
        "I64": 8,
        "I32": 4,
        "I16": 2,
        "I8": 1,
        "U8": 1,
        "BOOL": 1,
        "F8_E4M3": 1,
    }
    offset = 0
    for tensor in sorted(header.values(), key=lambda t: t["data_offsets"]):
        check(set(tensor) == {"data_offsets", "shape", "dtype"})
        start, end = tensor["data_offsets"]
        check(type(start) is int and type(end) is int)
        shape = tensor["shape"]
        check(
            len(shape) <= 16 and all(type(n) is int and 0 <= n < 2**40 for n in shape)
        )
        check(
            start == offset
            and end == start + math.prod(shape) * widths[tensor["dtype"]]
        )
        offset = end
    check(offset > 0 and offset + size + 8 == os.fstat(file.fileno()).st_size)
    return header, offset


def validate_weights(files, stem):
    single = stem + ".safetensors"
    if single in files:
        tensors(files[single])
        return {single}
    index = single + ".index.json"
    payload = metadata(files[index])
    check(set(payload) == {"metadata", "weight_map"})
    manifest = payload["weight_map"]
    check(isinstance(manifest, dict) and 0 < len(manifest) <= 100_000)
    count = len(set(manifest.values()))
    check(1 < count <= 256)
    by_name = {}
    total = 0
    shards = {f"{stem}-{i:05d}-of-{count:05d}.safetensors" for i in range(1, count + 1)}
    for shard in shards:
        names, size = tensors(files[shard])
        total += size
        for name in names:
            check(name not in by_name)
            by_name[name] = shard
    check(manifest == by_name and payload["metadata"] == {"total_size": total})
    return shards | {index}


def model_files(job, files):
    kind, target = job["Kind"], job["Target"]
    report = metadata(files["report.json"])
    check(report["kind"] == kind)
    if kind == "quantize":
        check(report.get("quantization", "int8") == target)
    if target.startswith("gguf-"):
        file = files["model.gguf"]
        check(file.read(8) == b"GGUF\x03\x00\x00\x00")
        count = int.from_bytes(file.read(8), "little")
        fields = int.from_bytes(file.read(8), "little")
        size = os.fstat(file.fileno()).st_size
        check(
            0 < count <= 100_000 and 0 < fields and size > 24 + 24 * count + 12 * fields
        )
        check(report["gguf_bytes"] == size)
        types = report["tensor_types"]
        check(
            all(type(n) is int and n > 0 for n in types.values())
            and sum(types.values()) == count
        )
        matrices = sum(n for name, n in types.items() if name.startswith("Q"))
        check(matrices > 0 and report["quantized_matrices"] == matrices)
        return {"model.gguf"}
    if kind == "finetune" or job["Adapter"]:
        cfg = metadata(files["adapter_config.json"])
        check(cfg["peft_type"] == "LORA" and cfg["task_type"] == "CAUSAL_LM")
        check(cfg["base_model_name_or_path"] == job["Model"])
        check(cfg["inference_mode"] is True and cfg["bias"] == "none")
        check(
            type(cfg["r"]) is int
            and 0 < cfg["r"] <= 256
            and cfg["lora_alpha"] == cfg["r"]
        )
        targets = cfg["target_modules"]
        check(
            isinstance(targets, list)
            and targets
            and all(re.fullmatch(r"[a-zA-Z0-9_.]+", item) for item in targets)
        )
        check(re.fullmatch(r"[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+", job["Model"]))
        check(re.fullmatch("[0-9a-f]{40}", cfg["revision"]))
        check(
            set(cfg)
            <= {
                "peft_type",
                "task_type",
                "base_model_name_or_path",
                "revision",
                "target_modules",
                "r",
                "lora_alpha",
                "bias",
                "inference_mode",
            }
        )
        weights, _ = tensors(files["adapter_model.safetensors"])
        for name, tensor in weights.items():
            match = re.fullmatch(
                r"(base_model\.model\.[a-zA-Z0-9_.]+)\.lora_([AB])\.weight", name
            )
            check(match)
            # PEFT can select individual decoder layers to exclude the vision tower.
            module = match[1][len("base_model.model.") :]
            check(module in targets or module.rsplit(".", 1)[-1] in targets)
            check(
                tensor["dtype"] in {"F32", "BF16", "F16"} and len(tensor["shape"]) == 2
            )
            check(tensor["shape"][0 if match[2] == "A" else 1] == cfg["r"])
            other = "A" if match[2] == "B" else "B"
            check(f"{match[1]}.lora_{other}.weight" in weights)
        return {"adapter_model.safetensors", "adapter_config.json"}

    cfg = metadata(files["config.json"])
    check(re.fullmatch(r"[a-z0-9_]+", cfg["model_type"]))
    check(not cfg.get("_name_or_path") and not cfg.get("name_or_path"))
    check(
        not {
            "auto_map",
            "custom_pipelines",
            "kernel_config",
            "use_kernels",
            "code_revision",
            "trust_remote_code",
            "training_args",
            "dataset",
            "training_data",
            "data_id",
            "job_id",
            "resume_from",
            "report",
            "chat_template",
            "token",
            "hf_token",
            "api_key",
            "custom_objects",
            "generation_config",
            "text_config",
            "vision_config",
        }.intersection(cfg)
    )
    tokenizer = metadata(files["tokenizer.json"])
    check(
        set(tokenizer)
        <= {
            "version",
            "truncation",
            "padding",
            "added_tokens",
            "normalizer",
            "pre_tokenizer",
            "post_processor",
            "decoder",
            "model",
        }
    )
    check(isinstance(tokenizer["model"], dict))
    if target == "fp8":
        quant = cfg["quantization_config"]
        check(
            quant["quant_method"] == "fp8"
            and quant["fmt"] == "e4m3"
            and quant["weight_block_size"] == [128, 128]
        )
    elif target in {"awq", "gptq"}:
        quant = cfg["quantization_config"]
        weights = quant["config_groups"]["W4A16"]["weights"]
        check(
            quant["quant_method"] == "compressed-tensors"
            and quant["format"] == "pack-quantized"
            and weights["num_bits"] == 4
            and weights["group_size"] == 128
        )
    elif target == "nvfp4":
        quant = cfg["quantization_config"]
        check(
            quant["quant_algo"] == "W4A16_NVFP4" and quant["quant_method"] == "modelopt"
        )
    else:
        check("quantization_config" not in cfg)
    return {"config.json", "tokenizer.json"} | validate_weights(
        files, "int8" if target == "int8" else "model"
    )


def inspect_repo(api, repo):
    info = api.model_info(repo_id=repo, files_metadata=True)
    check(
        info.id == repo
        and info.private is True
        and getattr(info, "visibility", "private") == "private"
    )
    check(re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", info.sha))
    files = {f.rfilename: f for f in info.siblings if f.rfilename != ".gitattributes"}
    return info.sha, files


def http_status(error):
    return getattr(getattr(error, "response", None), "status_code", None)


def hub_client(job):
    if sys.version_info < (3, 9):
        sys.exit(3)
    try:
        from huggingface_hub import CommitOperationAdd, HfApi

        api = HfApi(endpoint="https://huggingface.co", token=job["Token"])
        methods = (
            "whoami",
            "repo_exists",
            "create_repo",
            "model_info",
            "preupload_lfs_files",
            "create_commit",
        )
        if not all(callable(getattr(api, name, None)) for name in methods):
            sys.exit(3)
    except Exception:
        sys.exit(3)
    repo = job["Repo"]
    probe = job["CheckBytes"] > 0
    if probe and shutil.disk_usage(".").free < job["CheckBytes"]:
        sys.exit(6)
    try:
        user = api.whoami()
        if user.get("name") != repo.split("/")[0]:
            sys.exit(4)
        # Fine-grained creation rights can only be confirmed by create_repo.
        if user.get("auth", {}).get("accessToken", {}).get("role") == "read":
            sys.exit(4)
        if probe and api.repo_exists(repo_id=repo, repo_type="model"):
            sys.exit(5)
    except Exception as error:
        sys.exit(4 if http_status(error) in (401, 403) else 7)
    return api, CommitOperationAdd


def publish(job, handles, paths):
    api, CommitOperationAdd = hub_client(job)
    try:
        operations, expected = [], {}
        for name in sorted(paths):
            file = handles[name]
            file.seek(0)
            op = CommitOperationAdd(path_in_repo=name, path_or_fileobj=file)
            check(op.upload_info.sha256.hex() == job["Files"][name])
            expected[name] = op.upload_info
            operations.append(op)
    except Exception:
        sys.exit(2)

    repo = job["Repo"]
    # The read-only probe cannot reserve a name. Never reuse an existing repo.
    try:
        created = api.create_repo(
            repo_id=repo, private=True, repo_type="model", exist_ok=False
        )
    except Exception as error:
        status = http_status(error)
        if status == 409:
            sys.exit(5)
        if status in (401, 403):
            sys.exit(4)
        if status == 429:
            sys.exit(9)
        if isinstance(status, int) and 400 <= status < 500 and status != 408:
            sys.exit(8)
        raise
    check(created.repo_id == repo)
    base, existing = inspect_repo(api, repo)
    check(not existing)
    # Large objects can take minutes to transfer. Recheck before the
    # manifest becomes visible in Git. The owner still controls visibility.
    api.preupload_lfs_files(
        repo_id=repo,
        repo_type="model",
        additions=operations,
        revision="main",
        create_pr=False,
        free_memory=False,
    )
    check(inspect_repo(api, repo) == (base, {}))
    commit = api.create_commit(
        repo_id=repo,
        repo_type="model",
        operations=operations,
        revision="main",
        parent_commit=base,
        create_pr=False,
        commit_message="Add model weights",
    )
    sha, remote = inspect_repo(api, repo)
    check(sha == commit.oid and sha != base and remote.keys() == expected.keys())
    for name, info in remote.items():
        local = expected[name]
        check(info.size == local.size)
        if info.lfs is not None:
            check(info.lfs.sha256 == local.sha256.hex())
        else:
            # Regular Git objects use the SHA-1 of the blob header and bytes.
            file = handles[name]
            file.seek(0)
            algorithm = hashlib.sha256 if len(info.blob_id) == 64 else hashlib.sha1
            blob = algorithm(f"blob {local.size}\0".encode(), usedforsecurity=False)
            for block in iter(lambda: file.read(1024 * 1024), b""):
                blob.update(block)
            check(info.blob_id == blob.hexdigest())
    return sha


def run(job, stack):
    if job["CheckBytes"] > 0:
        hub_client(job)
        return "ready"
    try:
        handles = {}
        for name in job["Files"]:
            entry = os.lstat(name)
            check(stat.S_ISREG(entry.st_mode) and entry.st_nlink == 1)
            file = stack.enter_context(open(name, "rb"))
            check(os.path.samestat(entry, os.fstat(file.fileno())))
            handles[name] = file
        paths = model_files(job, handles)
        check(set(handles) - {"report.json", "README.md"} == paths)
    except Exception:
        sys.exit(2)
    return publish(job, handles, paths)


# Only the probe acknowledgement or verified SHA may reach the CLI.
with ExitStack() as stack:
    sink = stack.enter_context(open(os.devnull, "w"))
    stack.enter_context(redirect_stdout(sink))
    result = run(json.load(sys.stdin), stack)
sys.stdout.write(result)
