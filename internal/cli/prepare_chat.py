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


def segment_mask(row, ids, tokenizer, plain_words, added, end_id):
    # tokenizers 1.x has no offsets. Accept a split only if encoding every
    # segment independently reproduces the full sequence, including markers.
    text = row["text"]
    parts = []
    first, count, previous = None, 0, 0
    for left, right in row["assistant_spans"]:
        parts.extend(tokenizer.encode(text[previous:left], add_special_tokens=False).ids)
        answer = text[left:right]
        labels = tokenizer.encode(answer, add_special_tokens=False).ids
        if not parts or not labels:
            raise ValueError()
        # Equal IDs do not prove equal offsets when an added token
        # consumes whitespace on the other side of a span boundary.
        for pos, index in ((left, len(parts)), (right, len(parts) + len(labels))):
            if not 0 < index < len(ids):
                raise ValueError()
            before, after = added.get(ids[index - 1]), added.get(ids[index])
            if ((before is not None and before.rstrip and text[pos].isspace())
                    or (after is not None and after.lstrip and text[pos - 1].isspace())):
                raise ValueError()
        # A normalizer or pre-tokenizer could silently discard answer text.
        # Plain WordLevel maps even unknown words to one token per word.
        if plain_words:
            if len(labels) != len(answer.split()):
                raise ValueError()
        else:
            decoded = tokenizer.decode(labels, skip_special_tokens=False)
            if "".join(decoded.split()) != "".join(answer.split()):
                raise ValueError()
        if first is None:
            first = len(parts)
        parts.extend(labels)
        if end_id is not None:
            marker = added.get(end_id)
            if marker is None or marker.rstrip or ids[len(parts)] != end_id:
                raise ValueError()
        count += len(labels)
        previous = right
    parts.extend(tokenizer.encode(text[previous:], add_special_tokens=False).ids)
    if parts != ids:
        raise ValueError()
    return first, count


def run():
    from tokenizers import Tokenizer
    stream = sys.stdin.buffer
    fmt, limit, n, train, valid, include_eos = json.loads(stream.readline())
    tokenizer = Tokenizer.from_str(stream.read(n).decode("utf8"))
    compiled = hasattr(tokenizer, "compile")
    if compiled:
        from tokenizers import models, pre_tokenizers
        tokenizer.padding = None
        tokenizer.truncation = None
        plain_words = (isinstance(tokenizer.model, models.WordLevel)
                       and isinstance(tokenizer.pre_tokenizer, pre_tokenizers.WhitespaceSplit)
                       and tokenizer.normalizer is None and tokenizer.piece_normalizer is None)
        tokenizer = tokenizer.compile()
        added = tokenizer.added_tokens
    else:
        tokenizer.no_padding()
        tokenizer.no_truncation()
    markers = (FORMATS["chatml"] + ("<think>", "</think>")
               if fmt == "chatml-empty-think" else FORMATS[fmt])
    for tag in markers:
        if tag.strip() and tokenizer.token_to_id(tag.strip()) is None:
            print("template")
            return
    suffix = FORMATS["chatml" if fmt == "chatml-empty-think" else fmt][-1]
    end_id = None
    if include_eos:
        end_id = tokenizer.token_to_id(suffix)
        if list(tokenizer.encode(suffix, add_special_tokens=False).ids) != [end_id]:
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
                if not 2 <= len(ids) <= limit or (not compiled and encoded.overflowing):
                    raise ValueError()
                why = "mask"
                if compiled:
                    first, supervised = segment_mask(row, ids, tokenizer, plain_words, added, end_id)
                else:
                    first, supervised = mask(row, encoded)
                if include_eos:
                    # Keep the existing answer-only boundary checks. Extend the
                    # spans only after verifying the exact turn marker in situ.
                    if not compiled:
                        offsets = set(zip(encoded.offsets, ids))
                    extended = []
                    for left, right in row["assistant_spans"]:
                        end = right + len(suffix)
                        if not compiled and ((right, end), end_id) not in offsets:
                            raise ValueError()
                        extended.append((left, end))
                    row["assistant_spans"] = extended
                    supervised += len(extended)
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
    report = dict(include_eos=include_eos, train_rows=rows, validation_rows=len(lengths)-rows, supervised_tokens=labels,
                  p50_tokens=lengths[math.ceil(.5*len(lengths))-1],
                  p95_tokens=lengths[math.ceil(.95*len(lengths))-1], max_tokens=lengths[-1])
    sys.stdout.buffer.write(json.dumps(report).encode()+b"\n"+out)


if __name__ == "__main__":
    try:
        run()
    except Exception:
        print("tokenizer")
