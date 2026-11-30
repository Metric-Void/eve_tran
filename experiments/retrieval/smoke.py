# /// script
# requires-python = ">=3.12"
# ///
"""Bounded live check through the actual debug API and configured translator.

EVE_TRAN_CLIENT_KEY=... uv run experiments/retrieval/smoke.py --max-cases 3
No config/environment dump. Detailed private traces stay only in ignored .cache.
"""
import argparse
import json
import os
import pathlib
import urllib.error
import urllib.parse
import urllib.request


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", default="http://127.0.0.1:8081")
    parser.add_argument("--max-cases", type=int, choices=range(1, 4), default=1)
    parser.add_argument("--case", help="Run only the named reference case")
    parser.add_argument("--instructions", default="", help="Optional request-local translation guidance")
    parser.add_argument("--output", default=".cache/dictionary-live.json")
    args = parser.parse_args()
    key = os.environ.get("EVE_TRAN_CLIENT_KEY")
    if not key:
        raise SystemExit("EVE_TRAN_CLIENT_KEY must contain a client key, not a provider key")
    cases = json.loads(pathlib.Path(__file__).with_name("termbase_cases.json").read_text())["reference_cases"]
    if args.case:
        cases = [case for case in cases if case["id"] == args.case]
        if not cases:
            parser.error("unknown reference case")
    output = []
    for case in cases[:args.max_cases]:
        form = urllib.parse.urlencode({
            "api_key": key, "text": case["text"], "target_language": "en", "format": "json",
            "instructions": args.instructions,
        }).encode()
        request = urllib.request.Request(args.base + "/run", data=form, headers={
            "Content-Type": "application/x-www-form-urlencoded"
        })
        try:
            with urllib.request.urlopen(request, timeout=180) as response:
                data = json.load(response)
        except urllib.error.HTTPError as error:
            raise SystemExit(f"Debug API rejected request: HTTP {error.code}") from None
        body = data.get("response", {})
        events = data.get("events", [])
        matches = [event["data"]["result"] for event in events if event["kind"] == "dictionary.matches"]
        summary = {
            "case": case["id"], "http_status": data.get("status"),
            "grounding": data.get("bootstrap", {}).get("grounding"),
            "response": body, "mention_groups": len(matches[0]["mentions"]) if matches else None,
            "query_embedding_calls": sum(event["kind"] == "embedding.request" for event in events),
            "model_requests": sum(event["kind"] == "llm.request" for event in events),
            "duration_ms": data.get("duration_ms"),
        }
        print(json.dumps(summary, ensure_ascii=False))
        output.append({"summary": summary, "trace": data})
        if data.get("status") != 200:
            break
    path = pathlib.Path(args.output)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(output, ensure_ascii=False, indent=2) + "\n")


if __name__ == "__main__":
    main()
