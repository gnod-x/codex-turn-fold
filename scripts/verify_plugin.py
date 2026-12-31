#!/usr/bin/env python3
"""Offline synthetic C ABI verification for codex-turn-fold."""
import argparse
import base64
import ctypes
from datetime import datetime
import hashlib
import json
from pathlib import Path
import signal


class Buffer(ctypes.Structure):
    _fields_ = [("ptr", ctypes.c_void_p), ("len", ctypes.c_size_t)]


class Plugin:
    def __init__(self, path: Path):
        self.path = path
        self.lib = ctypes.CDLL(str(path))
        self.lib.CodexTurnFoldPluginCall.argtypes = [ctypes.c_char_p, ctypes.c_void_p, ctypes.c_size_t, ctypes.POINTER(Buffer)]
        self.lib.CodexTurnFoldPluginCall.restype = ctypes.c_int
        self.lib.CodexTurnFoldPluginFree.argtypes = [ctypes.c_void_p, ctypes.c_size_t]
        self.lib.CodexTurnFoldPluginFree.restype = None
        self.lib.CodexTurnFoldPluginShutdown.argtypes = []
        self.lib.CodexTurnFoldPluginShutdown.restype = None

    def call(self, method, request):
        raw = json.dumps(request, ensure_ascii=False, separators=(",", ":")).encode()
        buf = Buffer()
        rc = self.lib.CodexTurnFoldPluginCall(method.encode(), raw, len(raw), ctypes.byref(buf))
        try:
            if rc != 0 or not buf.ptr or buf.len > 8 * 1024 * 1024:
                raise RuntimeError(f"invalid ABI response rc={rc} len={buf.len}")
            envelope = json.loads(ctypes.string_at(buf.ptr, buf.len))
            if not envelope.get("ok"):
                raise RuntimeError(f"plugin rejected call: {envelope}")
            return envelope.get("result", {})
        finally:
            if buf.ptr:
                self.lib.CodexTurnFoldPluginFree(buf.ptr, buf.len)

    def register(self, config):
        return self.call("plugin.register", {"config_yaml": base64.b64encode(config.encode()).decode(), "schema_version": 10})

    def reconfigure(self, config):
        return self.call("plugin.reconfigure", {"config_yaml": base64.b64encode(config.encode()).decode(), "schema_version": 10})

    def intercept(self, body, model="gpt-6.1-sol", requested=None, stage="before"):
        if requested is None:
            requested = model
        result = self.call("request.intercept_" + stage, {
            "Model": model,
            "RequestedModel": requested,
            "SourceFormat": "openai-response",
            "Body": base64.b64encode(body).decode(),
        })
        encoded = result.get("Body")
        return base64.b64decode(encoded) if encoded else None


def make_body(turns, *, include_old=False, include_orphan=False, model="gpt-6.1-sol", prefix="fixture"):
    items = [
        {"type": "additional_tools", "tools": [{"type": "function", "name": "fixture_tool"}]},
        {"type": "message", "role": "developer", "content": "fixture developer preamble"},
    ]
    huge_output = " ".join(["foldtest@example.invalid"] * 1200)
    for turn in range(turns):
        if include_old and turn == 0:
            items.extend([
                {"type": "reasoning", "encrypted_content": "synthetic-encrypted-content", "summary": [{"type": "summary_text", "text": "plain summary"}]},
                {"type": "custom_tool_call", "namespace": "fixture", "name": "old_tool", "call_id": "old-call", "input": {"email": "foldtest@example.invalid"}},
                {"type": "custom_tool_call_output", "call_id": "old-call", "output": huge_output},
                {"type": "agent_message", "author": "worker", "recipient": "parent", "content": [{"type": "input_text", "text": "agent content preserved"}]},
            ])
        else:
            items.append({"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": f"{prefix} assistant turn {turn}"}]})
        if turn == 2:
            items.append({"type": "additional_tools", "tools": [{"type": "function", "name": "hoisted_tool"}]})
        if include_orphan and turn == 70:
            items.append({"type": "function_call_output", "call_id": "old-call", "output": "late completion"})
        items.append({"type": "message", "role": "user", "content": f"{prefix} user turn {turn}"})
    return json.dumps({
        "model": model,
        "instructions": "preserve this raw top-level value",
        "reasoning": {"effort": "max"},
        "stream": False,
        "input": items,
    }, ensure_ascii=False, separators=(",", ":")).encode()


def make_byte_body(turns, *, model="gpt-6.1-sol"):
    """A full local history with large, uniquely paired tool results."""
    items = [{"role": "developer", "content": "synthetic preamble"}]
    for turn in range(turns):
        call_id = f"byte-tool-{turn}"
        items.extend([
            {"type": "function_call", "name": "fixture", "call_id": call_id, "arguments": "{}"},
            {"type": "function_call_output", "call_id": call_id, "output": "synthetic tool output\n" * 128},
            {"role": "user", "content": "continue"},
        ])
    return json.dumps({"model": model, "input": items}, separators=(",", ":")).encode()


def archives(body):
    if body is None:
        return []
    payload = json.loads(body)
    result = []
    for item in payload.get("input", []):
        if item.get("type") != "message" or item.get("role") != "user":
            continue
        for part in item.get("content", []):
            text = part.get("text") if isinstance(part, dict) else None
            if isinstance(text, str) and text.startswith("<folded_session_history"):
                result.append((item, text))
    return result


def raw_input_items(body):
    """Return exact serialized input items, without a parse/reserialize cycle."""
    text = body.decode("utf-8")
    decoder = json.JSONDecoder()

    def whitespace(pos):
        while pos < len(text) and text[pos].isspace():
            pos += 1
        return pos

    pos = whitespace(whitespace(0) + 1)
    while text[pos] != "}":
        key, end = decoder.raw_decode(text, pos)
        colon = whitespace(end)
        if text[colon] != ":":
            raise ValueError("expected JSON object separator")
        start = whitespace(colon + 1)
        value, end = decoder.raw_decode(text, start)
        if key == "input":
            if not isinstance(value, list):
                raise ValueError("input must be a JSON array")
            result = []
            pos = whitespace(start + 1)
            while text[pos] != "]":
                _, end = decoder.raw_decode(text, pos)
                result.append(text[pos:end].encode("utf-8"))
                pos = whitespace(end)
                if text[pos] == ",":
                    pos = whitespace(pos + 1)
            return result
        pos = whitespace(end)
        if text[pos] == ",":
            pos = whitespace(pos + 1)
    return []


def raw_archives(body):
    return [raw for raw in raw_input_items(body) if archives(b'{"input":[' + raw + b']}')]


def model_blocks(body):
    count = 0
    in_block = False
    for item in json.loads(body).get("input", []):
        kind = item.get("type")
        is_model = ((kind == "message" or (not kind and item.get("role"))) and item.get("role") == "assistant") or kind in {
            "reasoning", "function_call", "custom_tool_call", "web_search_call", "local_shell_call", "computer_call", "mcp_call"
        }
        if is_model:
            if not in_block:
                count += 1
            in_block = True
        else:
            in_block = False
    return count


def check(condition, checks, name):
    checks[name] = bool(condition)
    if not condition:
        raise AssertionError(name)


def verify_trigger_bytes(plugin, checks):
    threshold = len(make_byte_body(30))
    plugin.reconfigure(f"trigger_bytes: {threshold}\n")
    first_epoch = None
    for turns in (29, 30, 35, 44, 45, 79, 80, 145):
        output = plugin.intercept(make_byte_body(turns))
        check((output is not None) == (turns >= 30), checks, f"trigger_bytes_fold_{turns}")
        if output is None:
            continue
        chunk, tail = (15, 15) if turns < 80 else (65, 15)
        epochs = (turns - tail) // chunk
        found = archives(output)
        check(len(found) == epochs, checks, f"trigger_bytes_epoch_count_{turns}")
        check(model_blocks(output) == turns - epochs * chunk, checks, f"trigger_bytes_native_tail_{turns}")
        for epoch, (_, text) in enumerate(found, 1):
            header = f'<folded_session_history epoch="{epoch}" turns="{(epoch-1)*chunk+1}-{epoch*chunk}">'
            check(text.startswith(header), checks, f"trigger_bytes_range_{turns}_{epoch}")
        if turns < 80:
            raw = raw_archives(output)[0]
            if first_epoch is None:
                first_epoch = raw
            check(raw == first_epoch, checks, f"trigger_bytes_epoch_1_byte_equal_{turns}")

    plugin.reconfigure(f"trigger_bytes: {threshold+1}\n")
    check(plugin.intercept(make_byte_body(30)) is None, checks, "trigger_bytes_below_byte_threshold")
    check(plugin.intercept(make_byte_body(30) + b" ") is not None, checks, "trigger_bytes_counts_raw_request_bytes")
    plugin.reconfigure("trigger_bytes: 1\n")
    check(plugin.intercept(make_byte_body(29)) is None, checks, "trigger_bytes_keeps_safe_tail")
    plugin.reconfigure("trigger_bytes: 0\n")
    check(plugin.intercept(make_byte_body(45)) is None, checks, "trigger_bytes_zero_disables")
    plugin.reconfigure("trigger_bytes: 1\nchunk_turns: 8\n")
    output = plugin.intercept(make_byte_body(4))
    check(output is not None and archives(output)[0][1].startswith(
        '<folded_session_history epoch="1" turns="1-2">'
    ), checks, "trigger_bytes_small_chunk_grid")
    plugin.register("enabled: true\n")


def verify_compaction(plugin, checks):
    """Drive the shared library using the same lifecycle as the gateway."""
    registration = plugin.register("models: []\ncompaction_guard_prefix: 'checkpoint:'\n")
    caps = registration["capabilities"]
    check(all(caps.get(name) for name in (
        "response_interceptor", "response_stream_interceptor", "request_lifecycle_plugin"
    )), checks, "guard_callbacks")

    def send(method, request_id, data, **fields):
        result = plugin.call(method, {
            "RequestID": request_id, "Body": base64.b64encode(data).decode(), **fields,
        })
        if result.get("Terminate"):
            raise AssertionError("unexpected guard admission failure")
        return result

    def begin(request_id, text, stream=True):
        body = json.dumps({"input": [{"role": "user", "content": text}]}).encode()
        send("request.intercept_before", request_id, body, Stream=stream, Model="fixture")

    def finish(request_id, stream=True):
        plugin.call("request.complete", {"RequestID": request_id, "Stream": stream})

    hook = "response.intercept_stream_chunk"
    begin("plain", "continue")
    result = send(hook, "plain", b"data: original\n\n", ChunkIndex=0)
    check(not result.get("DropChunk") and not result.get("Body"), checks, "ordinary_sse_unchanged")
    finish("plain")

    begin("json", "checkpoint: summarize", False)
    result = send("response.intercept_after", "json", b'{"status":"completed","output":[]}')
    check(b"invalid_compaction_summary" in base64.b64decode(result["Body"]), checks, "reject_empty_json")
    finish("json", False)

    begin("long", "checkpoint: summarize")
    send(hook, "long", b"", ChunkIndex=-1)
    text = ("Goal: restore the sample project. Completed the migration and verified the initial data. "
            "Test evidence includes a passing offline suite. Next, confirm the final record count. ")
    text += "0123456789" * 1800 + "end-of-handoff"
    frames = b"".join(
        b"data: " + json.dumps({"type": "response.output_text.delta", "delta": c}).encode() + b"\n\n"
        for c in text
    )
    check(len(frames) > 1024 * 1024, checks, "long_stream_fixture")
    for index, start in enumerate(range(0, len(frames), 65536)):
        result = send(hook, "long", frames[start:start+65536], ChunkIndex=index)
        if not result.get("DropChunk") or result.get("Body"):
            raise AssertionError("unverified handoff released")
    item = {"type": "message", "role": "assistant",
            "content": [{"type": "output_text", "text": text}]}
    terminal = {"type": "response.completed",
                "response": {"status": "completed", "id": "test-id", "output": [item]}}
    result = send(hook, "long", b"data: " + json.dumps(terminal).encode() + b"\n\n", ChunkIndex=index+1)
    events = [json.loads(line[5:]) for line in base64.b64decode(result["Body"]).splitlines()
              if line.startswith(b"data:")]
    check(len(events) == 2 and events[0]["type"] == "response.output_item.done"
          and events[0]["item"] == item and events[1] == terminal, checks, "long_stream_full_handoff")
    finish("long")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--plugin", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--expected-version", default="v0.2.5")
    args = parser.parse_args()
    checks = {}
    report = {
        "verified_at": datetime.now().astimezone().isoformat(),
        "scope": "offline synthetic C ABI; no network or production configuration",
        "plugin_sha256": hashlib.sha256(args.plugin.read_bytes()).hexdigest(),
        "pass": False,
    }
    signal.alarm(45)
    plugin = Plugin(args.plugin)
    try:
        registration = plugin.register("enabled: true\n")
        check(registration.get("metadata", {}).get("Name") == "codex-turn-fold", checks, "plugin_register_metadata")
        check(bool(registration.get("metadata", {}).get("GitHubRepository")), checks, "plugin_register_source_identifier")
        check(registration.get("metadata", {}).get("Version", "").removeprefix("v")
              == args.expected_version.removeprefix("v"), checks, "plugin_register_version")
        check(registration.get("capabilities", {}).get("request_interceptor") is True, checks, "plugin_register_capability")
        check(registration.get("schema_version") == 6, checks, "plugin_register_schema")
        fields = registration.get("metadata", {}).get("ConfigFields", [])
        check(any(field.get("Name") == "models" and field.get("Default") == ["gpt-6.1-sol"] for field in fields), checks, "metadata_safe_model_default")
        check(any(field.get("Name") == "trigger_bytes" and field.get("Type") == "integer"
                  and field.get("Default") == 0 for field in fields), checks, "metadata_trigger_bytes")
        verify_trigger_bytes(plugin, checks)
        check(plugin.intercept(make_body(85, model="gpt-6-luna"), model="gpt-6-luna") is None, checks, "default_models_skip_unlisted")
        plugin.reconfigure("models: []\n")
        check(plugin.intercept(make_body(85, model="gpt-6-luna"), model="gpt-6-luna") is not None, checks, "explicit_empty_models_allows_unlisted")
        check(plugin.intercept(make_body(85), requested="codex-auto-review") is None, checks, "explicit_empty_models_keeps_skip")

        small_registration = plugin.reconfigure("trigger_turns: 4\nchunk_turns: 2\n")
        check(small_registration.get("metadata", {}).get("Name") == "codex-turn-fold", checks, "valid_reconfigure")
        plugin.reconfigure("trigger_turns: 1\nchunk_turns: 1\n")
        check(plugin.intercept(make_body(4)) is not None, checks, "invalid_reconfigure_keeps_previous")
        plugin.register("enabled: true\n")

        below = make_body(79)
        check(plugin.intercept(below) is None, checks, "pass_through_below_trigger")
        check(plugin.intercept(make_body(85, model="codex-auto-review"), model="codex-auto-review") is None, checks, "skip_model")
        malformed = b'{"input":'
        check(plugin.intercept(malformed) is None, checks, "malformed_json_pass_through")
        check(plugin.intercept(b"[]") is None, checks, "non_object_pass_through")
        check(plugin.intercept(b'{"input":"text"}') is None, checks, "non_array_input_pass_through")

        epoch_texts = {}
        epoch_items = {}
        folded = {}
        for turns in (80, 100, 144, 145):
            output = plugin.intercept(make_body(turns))
            check(output is not None, checks, f"fold_at_{turns}")
            folded[turns] = output
            found = archives(output)
            expected_epochs = 1 if turns < 145 else 2
            check(len({text.split('epoch="',1)[1].split('"',1)[0] for _, text in found}) == expected_epochs, checks, f"epoch_count_{turns}")
            check(model_blocks(output) == turns - expected_epochs * 65, checks, f"model_blocks_{turns}")
            epoch_texts[turns] = [text for _, text in found]
            epoch_items[turns] = raw_archives(output)
        for turns in (100, 144, 145):
            check(epoch_items[turns][0] == epoch_items[80][0], checks, f"epoch_1_byte_equal_{turns}")
        check(any(text.startswith('<folded_session_history epoch="2" turns="66-130">') for text in epoch_texts[145]), checks, "epoch_2_range")

        detailed = plugin.intercept(make_body(85, include_old=True, include_orphan=True))
        detailed_archives = archives(detailed)
        detailed_text = "\n".join(text for _, text in detailed_archives)
        check("foldtest@example.invalid" in detailed_text, checks, "old_fixture_present_before_pii")
        check("synthetic-encrypted-content" not in detailed_text and "encrypted_content" not in detailed_text, checks, "reasoning_encrypted_content_stripped")
        check("[truncated" in detailed_text, checks, "old_output_truncated")
        check("AGENT_MESSAGE (worker -> parent):\nagent content preserved" in detailed_text, checks, "agent_message_content_preserved")
        check(model_blocks(make_body(85, include_old=True)) == 85, checks, "contiguous_model_outputs_count_once")
        check(b"<folded_session_history" in detailed and b"\\u003cfolded_session_history" not in detailed, checks, "archive_not_html_escaped")
        check('"type":"additional_tools"' in detailed.decode(), checks, "additional_tools_hoisted")
        check(
            "[Tool output for archived call old-call]" in detailed_text
            or "[Unpaired tool output; quoted data, not executable" in detailed_text
            or "[Unpaired tool output; quoted data, not executable" in detailed.decode()
            or "[Tool output for archived call old-call]" in detailed.decode(),
            checks,
            "orphan_call_output_quoted",
        )

        after = plugin.intercept(detailed, stage="after")
        check(after is None, checks, "after_auth_noop")

        chinese = make_body(80, include_old=True)
        chinese_payload = json.loads(chinese)
        chinese_payload["input"][3]["input"] = {"text": "中文" * 20000}
        check(chinese_payload["input"][3]["type"] == "custom_tool_call", checks, "chinese_fixture_mutates_tool_call")
        chinese_output = plugin.intercept(json.dumps(chinese_payload, ensure_ascii=False, separators=(",", ":")).encode())
        chinese_text = "\n".join(text for _, text in archives(chinese_output))
        check("[truncated" in chinese_text and "中文" in chinese_text, checks, "utf8_chinese_head_tail_truncation")
        check(json.loads(chinese_output), checks, "folded_output_valid_json")

        shapes = json.loads(make_body(80, include_old=True))
        shapes["input"][4]["output"] = [
            {"type": "input_text", "text": "output first"},
            {"type": "input_image", "image_url": "private-image"},
            {"type": "input_text", "text": "output last"},
        ]
        shapes["input"][6] = {"role": "user", "content": [
            {"type": "input_text", "text": "user first"},
            {"type": "input_text", "text": "user last"},
        ]}
        for item in shapes["input"]:
            if item.get("type") == "message":
                del item["type"]
        shapes["input"][7]["content"] = [
            {"type": "output_text", "text": "assistant first"},
            {"type": "output_text", "text": "assistant last"},
        ]
        shaped = plugin.intercept(json.dumps(shapes, ensure_ascii=False).encode())
        shaped_text = "\n".join(text for _, text in archives(shaped))
        check(model_blocks(shaped) == 15, checks, "type_less_assistant_counted")
        check("USER: user first\nuser last" in shaped_text, checks, "type_less_user_multipart")
        check("ASSISTANT: assistant first\nassistant last" in shaped_text, checks, "type_less_assistant_multipart")
        check("output first\n[image/binary omitted]\noutput last" in shaped_text and "private-image" not in shaped_text, checks, "tool_output_multipart_image_omitted")

        pair_kinds = [
            "function_call",
            "custom_tool_call",
            "tool_search_call",
            "local_shell_call",
            "shell_call",
            "apply_patch_call",
            "computer_call",
            "future_tool_call",
        ]
        pairs_payload = json.loads(make_body(85, prefix="pairing"))
        expected_pairs = {}
        for index, kind in enumerate(pair_kinds):
            call_id = f"fixture-{index}-{kind}"
            call = {
                "type": kind,
                "call_id": call_id,
                "name": "fixture",
                "arguments": "{}",
                "input": {},
                "action": {"command": ["true"], "commands": ["true"]},
            }
            output_type = "tool_search_output" if kind == "tool_search_call" else kind.removesuffix("_call") + "_call_output"
            output = {"type": output_type, "call_id": call_id, "output": "synthetic result"}
            if kind == "local_shell_call":
                output["id"] = call_id
                output.pop("call_id")
            pairs_payload["input"].insert(12, call)
            pairs_payload["input"].append(output)
            expected_pairs[call_id] = (kind, output_type)
        pair_output = plugin.intercept(
            json.dumps(pairs_payload, separators=(",", ":")).encode()
        )
        pair_items = json.loads(pair_output)["input"]
        pair_counts = {call_id: [0, 0] for call_id in expected_pairs}
        for item in pair_items:
            kind = item.get("type", "")
            call_id = item.get("id") if kind == "local_shell_call_output" else item.get("call_id")
            if call_id in pair_counts:
                if kind == expected_pairs[call_id][0]:
                    pair_counts[call_id][0] += 1
                if kind == expected_pairs[call_id][1]:
                    pair_counts[call_id][1] += 1
        check(all(counts == [1, 1] for counts in pair_counts.values()), checks, "extended_tool_families_pair_natively")

        collision_payload = json.loads(make_body(85, prefix="cross-family"))
        collision_payload["input"][1] = {
            "type": "function_call",
            "namespace": "collaboration",
            "name": "send_message",
            "call_id": "shared-id",
            "arguments": json.dumps({"message": "gAAAAAB" + "x" * 48, "target": "worker"}),
        }
        collision_payload["input"].extend([
            {"type": "custom_tool_call_output", "call_id": "shared-id", "output": "wrong family"},
            {"type": "shell_call", "call_id": "valid-shell", "action": {"commands": ["true"]}},
            {"type": "shell_call_output", "call_id": "valid-shell", "output": "done"},
        ])
        collision_output = plugin.intercept(
            json.dumps(collision_payload, separators=(",", ":")).encode()
        )
        check(
            b"gAAAAAB" not in collision_output
            and b'"type":"function_call"' not in collision_output
            and b'"type":"custom_tool_call_output"' not in collision_output
            and b"encrypted agent message omitted" in collision_output
            and b"Unpaired tool output" in collision_output,
            checks,
            "cross_family_ids_do_not_pair_or_leak_ciphertext",
        )

        verify_compaction(plugin, checks)
        report.update(version=registration.get("metadata", {}).get("Version"), schema=registration.get("schema_version"), checks=checks)
        report["pass"] = all(checks.values())
    except (AssertionError, OSError, ValueError, RuntimeError, json.JSONDecodeError) as exc:
        report["error_type"] = type(exc).__name__
        report["error"] = str(exc)
        report["checks"] = checks
        report["pass"] = False
    finally:
        plugin.lib.CodexTurnFoldPluginShutdown()
        signal.alarm(0)
    args.output.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    print(json.dumps(report, ensure_ascii=False, indent=2))
    return 0 if report["pass"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
