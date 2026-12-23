"""Offline preflight. Tokenizer data is never imported as model code."""
import json
import math
import sys
import hashlib

FORMATS = {
    "chatml": ("", "<|im_start|>", "\n", "<|im_end|>"),
    "llama3": ("<|begin_of_text|>", "<|start_header_id|>", "<|end_header_id|>\n\n", "<|eot_id|>"),
    "gemma": ("<bos>", "<start_of_turn>", "\n", "<end_of_turn>"),
}


def unique(pairs):
    obj = dict(pairs)
    if len(obj) != len(pairs):
        raise ValueError()
    return obj


def render(line, fmt, split):
    row = json.loads(line.decode("utf8"), object_pairs_hook=unique)
    if type(row) is not dict or set(row) != {"messages"}:
        raise ValueError()
    messages = row["messages"]
    if type(messages) is not list or not 2 <= len(messages) <= 129:
        raise ValueError()
    empty_think = fmt == "chatml-empty-think"
    if empty_think:
        fmt = "chatml"
    text, prefix, middle, suffix = FORMATS[fmt]
    spans = []
    expected = "user"
    for i, msg in enumerate(messages):
        if type(msg) is not dict or set(msg) != {"role", "content"}:
            raise ValueError()
        role, value = msg["role"], msg["content"]
        if not isinstance(value, str) or not value.strip() or "\0" in value or any(tag.strip() in value for tag in FORMATS[fmt] if tag.strip()):
            raise ValueError()
        if role == "system" and fmt != "gemma" and (
            not i or (fmt == "chatml" and messages[i - 1]["role"] == "system")
        ):
            pass
        elif role == expected:
            expected = "assistant" if role == "user" else "user"
        else:
            raise ValueError()
        name = "model" if role == "assistant" and fmt == "gemma" else role
        text += prefix + name + middle
        if role == "assistant":
            if empty_think:
                if "<think>" in value or "</think>" in value:
                    raise ValueError()
                text += "<think></think>"
            spans.append((len(text), len(text) + len(value)))
        text += value + suffix + ("" if fmt == "llama3" else "\n")
    if expected != "user" or not spans:
        raise ValueError()
    return dict(text=text, assistant_spans=spans, split=split)


def mask(row, encoded):
    offsets = encoded.offsets
    previous = 0
    for start, end in offsets:
        if not previous <= start < end <= len(row["text"]):
            raise ValueError()
        previous = start
    first, count = None, 0
    for left, right in row["assistant_spans"]:
        covered = left
        for i, (start, end) in enumerate(offsets):
            if end <= left or start >= right:
                continue
            if not i or start < left or end > right or row["text"][covered:start].strip():
                raise ValueError()
            first = first if first is not None else i
            count += 1
            covered = max(covered, end)
        if row["text"][covered:right].strip():
            raise ValueError()
    if not count:
        raise ValueError()
    return first, count


def run():
    from tokenizers import Tokenizer
    stream = sys.stdin.buffer
    fmt, limit, n, train, valid = json.loads(stream.readline())
    tokenizer = Tokenizer.from_str(stream.read(n).decode("utf8"))
    tokenizer.no_padding()
    tokenizer.no_truncation()
    markers = (FORMATS["chatml"] + ("<think>", "</think>")
               if fmt == "chatml-empty-think" else FORMATS[fmt])
    for tag in markers:
        if tag.strip() and tokenizer.token_to_id(tag.strip()) is None:
            print("template")
            return
    seen, prompts, lengths = set(), set(), []
    labels = rows = 0
    out = bytearray()
    for split, size, cap in [("train", train, 10000), ("validation", valid, 16)]:
        if not size:
            continue
        lines = stream.read(size).split(b"\n")
        if lines[-1] == b"":
            lines.pop()
        if not 1 <= len(lines) <= cap:
            print("rows")
            return
        for i, line in enumerate(lines, 1):
            why = "messages"
            try:
                if len(line) > 65536:
                    raise ValueError()
                row = render(line, fmt, split)
                text = row["text"]
                encoded = tokenizer.encode(text, add_special_tokens=False)
                ids = encoded.ids
                why = "length"
                if encoded.overflowing or not 2 <= len(ids) <= limit:
                    raise ValueError()
                why = "mask"
                first, supervised = mask(row, encoded)
                why = "duplicate"
                key = hashlib.sha256(str(ids).encode()).digest()
                if key in seen:
                    raise ValueError()
                seen.add(key)
                prompt = hashlib.sha256(str(ids[:first]).encode()).digest()
                if split == "train":
                    prompts.add(prompt)
                    rows += 1
                elif prompt in prompts:
                    why = "overlap"
                    raise ValueError()
                why = "size"
                data = json.dumps(row, ensure_ascii=False, separators=(",", ":")).encode() + b"\n"
                if len(data) > 65536 or len(out) + len(data) > 8 << 20:
                    raise ValueError()
                out.extend(data)
                labels += supervised
                lengths.append(len(ids))
            except Exception:
                print(why, split, i)
                return
    lengths.sort()
    report = dict(train_rows=rows, validation_rows=len(lengths)-rows, supervised_tokens=labels,
                  p50_tokens=lengths[math.ceil(.5*len(lengths))-1],
                  p95_tokens=lengths[math.ceil(.95*len(lengths))-1], max_tokens=lengths[-1])
    sys.stdout.buffer.write(json.dumps(report).encode()+b"\n"+out)


if __name__ == "__main__":
    try:
        run()
    except Exception:
        print("tokenizer")
