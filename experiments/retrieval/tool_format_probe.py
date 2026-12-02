# /// script
# requires-python = ">=3.12"
# dependencies = ["pyyaml>=6,<7", "python-dotenv>=1,<2"]
# ///
"""Bounded direct OpenRouter tool/schema compatibility probe (can incur charges).

Uses a synthetic harmless tool, not the application, SQL, or private glossary.
Never executes a model-selected function. At most six first-turn generations
and one final-turn generation. Raw redacted reports stay in ignored .cache/.
"""
import argparse
import copy
import json
import os
import pathlib
import time
import urllib.error
import urllib.parse
import urllib.request

import yaml
from dotenv import dotenv_values


SCHEMA = {
    "type": "object", "additionalProperties": False,
    "required": ["text", "action", "detected_languages"],
    "properties": {
        "text": {"type": "string"},
        "action": {"type": "string", "enum": ["translated", "unchanged_target_language", "unchanged_multilingual", "unchanged_no_linguistic_content"]},
        "detected_languages": {"type": "array", "items": {"type": "string"}},
    },
}
TOOL = {
    "type": "function",
    "function": {
        "name": "search_terms",
        "description": "Look up the exact English translation for a synthetic dictionary key.",
        "parameters": {
            "type": "object", "additionalProperties": False, "required": ["query"],
            "properties": {"query": {"type": "string"}},
        },
    },
}
MESSAGES = [
    {"role": "system", "content": (
        "You are testing dictionary tool calling. Before answering, you MUST call "
        "search_terms with query probe-731. Its English translation is only available "
        "from the tool result; do not guess or supply final JSON before looking it up. "
        "After receiving the tool result, return the English name in a JSON object "
        "with text, action='translated', and detected_languages=['zh']. "
        "Never return empty text or dummy placeholder text."
    )},
    {"role": "user", "content": "Translate the Chinese name associated with dictionary key probe-731 into English. Call search_terms first."},
]

class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--config", default="config.yaml")
    parser.add_argument("--env-file", default=".env")
    parser.add_argument("--model", help="Defaults to the configured model")
    parser.add_argument("--provider", help="Optional explicit route for historical reproduction; default is generic OpenRouter routing")
    parser.add_argument("--output", default=".cache/tool-format-probe.json")
    parser.add_argument("--max-requests", type=int, choices=range(1, 8), default=7)
    args = parser.parse_args()
    cfg_path = pathlib.Path(args.config)
    cfg = yaml.safe_load(cfg_path.read_text())["llm"]
    args.model = args.model or cfg["model"]
    if cfg.get("driver") != "openrouter":
        raise SystemExit("Probe requires an OpenRouter configuration")
    base = cfg.get("base_url", "https://openrouter.ai/api/v1").rstrip("/")
    parsed = urllib.parse.urlsplit(base)
    if parsed.scheme != "https" or parsed.hostname != "openrouter.ai" or parsed.username or parsed.password or parsed.query:
        raise SystemExit("Only the credential-free official OpenRouter HTTPS endpoint is allowed")
    env_name = cfg.get("api_key_env", "")
    key = os.environ.get(env_name) or dotenv_values(args.env_file).get(env_name)
    if cfg.get("api_key_file"):
        key_path = pathlib.Path(cfg["api_key_file"])
        if not key_path.is_absolute():
            key_path = cfg_path.parent / key_path
        key = key_path.read_text().strip()
    if not key:
        raise SystemExit("Configured provider credential was not found; no generation attempted")
    opener = urllib.request.build_opener(NoRedirect())

    endpoint = {"routing": "automatic"}
    routing = {"require_parameters": True}
    if args.provider:
        # Explicit opt-in only, to reproduce historical route-specific findings.
        metadata_url = base + "/models/" + args.model + "/endpoints"
        try:
            with opener.open(metadata_url, timeout=20) as response:
                metadata = json.load(response)
        except (urllib.error.URLError, ValueError):
            raise SystemExit("Could not fetch public model metadata; no generation attempted") from None
        endpoints = metadata.get("data", {}).get("endpoints", [])
        eligible = [e for e in endpoints if e.get("status", 0) == 0 and
                    (e.get("provider_name", "").casefold() == args.provider.casefold() or
                     e.get("tag", "").casefold() == args.provider.casefold())]
        if not eligible:
            raise SystemExit("Requested provider is not an active endpoint; no generation attempted")
        endpoint = eligible[0]
        route = endpoint.get("tag") or endpoint["provider_name"]
        routing.update({"only": [route], "allow_fallbacks": False})
    print(json.dumps({"model": args.model, "endpoint": endpoint}))

    def scrub(value):
        if isinstance(value, str):
            return value.replace(key, "[REDACTED]")
        if isinstance(value, dict):
            return {scrub(k): scrub(v) for k, v in value.items()}
        if isinstance(value, list):
            return [scrub(v) for v in value]
        return value

    report = {"model": args.model, "endpoint": endpoint, "requests": []}
    path = pathlib.Path(args.output)
    path.parent.mkdir(parents=True, exist_ok=True)
    used = 0

    def persist():
        path.write_text(json.dumps(scrub(report), ensure_ascii=False, indent=2) + "\n")
        path.chmod(0o600)

    def send(name, payload):
        nonlocal used
        if used >= args.max_requests:
            return None
        used += 1
        request = urllib.request.Request(base + "/chat/completions",
                                        data=json.dumps(payload).encode(),
                                        headers={"Authorization": "Bearer " + key, "Content-Type": "application/json"})
        started = time.monotonic()
        try:
            with opener.open(request, timeout=60) as response:
                status = response.status
                raw = response.read(1 << 20).decode()
        except urllib.error.HTTPError as error:
            status = error.code
            raw = error.read(1 << 20).decode(errors="replace")
        except urllib.error.URLError:
            report["requests"].append({"case": name, "request": payload, "network_error": True})
            persist()
            raise SystemExit("Network failure; stopping without retry") from None
        try:
            data = json.loads(raw)
        except ValueError:
            data = {"non_json_response": raw}
        choice = data.get("choices", [{}])[0]
        message = choice.get("message", {})
        summary = {
            "case": name, "status": status, "provider": data.get("provider"),
            "finish_reason": choice.get("finish_reason"),
            "tool_calls": [c.get("function", {}) for c in message.get("tool_calls", [])],
            "content": message.get("content"),
            "reasoning_characters": len(message.get("reasoning") or ""),
            "usage": data.get("usage"), "duration_ms": round((time.monotonic()-started)*1000),
        }
        report["requests"].append({"case": name, "request": payload, "response": data, "summary": summary})
        persist()
        print(json.dumps(scrub(summary), ensure_ascii=False), flush=True)
        if status in (401, 402, 403, 429):
            raise SystemExit("Authentication/credit/access/rate-limit rejection; stopping without retries")
        return message if status == 200 else None

    reasoning = {}
    configured = cfg.get("reasoning", {})
    if "enabled" in configured:
        reasoning["enabled"] = configured["enabled"]
    if configured.get("effort"):
        reasoning["effort"] = configured["effort"]
    if configured.get("budget_tokens"):
        reasoning["max_tokens"] = min(configured["budget_tokens"], 1536)
    if not reasoning:
        reasoning = {"enabled": True}
    working = None
    for name, native, forced, thinking in [
        ("no_schema_auto_reasoning", False, False, reasoning),
        ("schema_auto_reasoning", True, False, reasoning),
        ("no_schema_forced_reasoning", False, True, reasoning),
        ("schema_forced_reasoning", True, True, reasoning),
        ("no_schema_auto_no_reasoning", False, False, {"enabled": False}),
        ("schema_auto_no_reasoning", True, False, {"enabled": False}),
    ]:
        payload = {
            "model": args.model, "messages": copy.deepcopy(MESSAGES), "tools": [TOOL],
            "tool_choice": {"type": "function", "function": {"name": "search_terms"}} if forced else "auto",
            "max_completion_tokens": 2048, "reasoning": thinking,
            "provider": copy.deepcopy(routing),
        }
        if native:
            payload["response_format"] = {"type": "json_schema", "json_schema": {
                "name": "translation", "strict": True, "schema": SCHEMA,
            }}
        message = send(name, payload)
        if working is None and not native and message and message.get("tool_calls"):
            working = (payload, message)
    if working and used < args.max_requests:
        # Two-phase control: allow tool generation first, constrain final JSON only
        # after a real function call has returned. No actual tool execution.
        payload, message = copy.deepcopy(working)
        calls = message.get("tool_calls", [])
        if len(calls) == 1 and calls[0].get("function", {}).get("name") == "search_terms":
            payload["messages"].append(message)
            payload["messages"].append({"role": "tool", "tool_call_id": calls[0]["id"],
                                        "content": json.dumps({"names": {"zh": "测试星域", "en": "Silver Orchard"}})})
            payload.pop("tools")
            payload.pop("tool_choice")
            payload["response_format"] = {"type": "json_schema", "json_schema": {
                "name": "translation", "strict": True, "schema": SCHEMA,
            }}
            send("schema_final_after_real_tool_call", payload)
    print(f"Generation requests: {used}/{args.max_requests}. Redacted report: {path}")


if __name__ == "__main__":
    main()
