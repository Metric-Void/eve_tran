# /// script
# requires-python = ">=3.12,<3.15"
# dependencies = ["pyahocorasick==2.2.0", "rapidfuzz==3.14.3", "numpy>=2,<3", "pyyaml>=6,<7"]
# ///
"""Read-only, dictionary-first experiment. No production code or DB writes.

uv run experiments/retrieval/termbase.py --output .cache/termbase.json
Pass --dense to compare the current local embedding index (local HTTP only).
--alias-ablation explicitly supplies example aliases; never treats them as inferred.
"""
from __future__ import annotations

import argparse
import collections
import csv
import io
import json
import math
import pathlib
import re
import subprocess
import time
import unicodedata
import urllib.parse
import urllib.request
from dataclasses import dataclass

import ahocorasick
import numpy as np
import yaml
from rapidfuzz.distance import Levenshtein

ROOT = pathlib.Path(__file__).resolve().parents[2]
CJK = re.compile(r"[\u3400-\u9fff]+")
LATIN = re.compile(r"[A-Za-z][A-Za-z0-9'-]*(?:[ \t]+[A-Za-z][A-Za-z0-9'-]*)*")


def normalized(value: str) -> str:
    return unicodedata.normalize("NFKC", value).casefold().strip()


def literal(value: str) -> str:
    return "'" + value.replace("'", "''") + "'"


def sql(query: str) -> list[dict]:
    command = ["docker", "compose", "--profile", "debug", "exec", "-T", "db-debug",
               "psql", "-X", "-v", "ON_ERROR_STOP=1", "-U", "eve_tran", "-d", "eve_tran",
               "--csv", "-c", query]
    output = subprocess.run(command, cwd=ROOT, check=True, capture_output=True, text=True).stdout
    return list(csv.DictReader(io.StringIO(output)))


@dataclass
class Entry:
    key: str
    table: str
    names: dict
    context: str
    slang: str = ""

    def label(self) -> str:
        return f"{self.table}:{self.names.get('en', '?')} / {self.names.get('zh', '?')}"


@dataclass(frozen=True)
class Name:
    text: str
    entry: int
    language: str
    provenance: str


def load_corpus(scope: str, preprocessing: str) -> tuple[list[Entry], dict]:
    indexes = sql(f"""SELECT i.index_id,i.profile,i.glossary_generation,i.sde_generation,
      p.model,p.dimensions,p.preprocessing FROM embedding_indexes i JOIN embedding_profiles p USING(profile)
      WHERE i.complete AND p.preprocessing={literal(preprocessing)}
      ORDER BY i.completed_at DESC LIMIT 1""")
    if not indexes:
        raise RuntimeError(f"No complete index for {preprocessing}")
    index = indexes[0]
    records = sql(f"""SELECT d.table_name,e.document_key,e.document
      FROM sde_dataset_tables d JOIN sde_documents e USING(table_key)
      WHERE d.generation={literal(index['sde_generation'])} ORDER BY d.table_name,e.document_key""")
    entries = [Entry(r["document_key"], r["table_name"], (d := json.loads(r["document"]))["names"],
                     d["context"]) for r in records]
    records = sql(f"""SELECT document_id,document FROM glossary_documents
      WHERE generation={literal(index['glossary_generation'])} AND scope={literal(scope)}
      ORDER BY document_id""")
    entries.extend(Entry(r["document_id"], "glossary", (d := json.loads(r["document"]))["names"],
                         d["context"], d.get("slang", "")) for r in records)
    return entries, index


class Dictionary:
    def __init__(self, entries: list[Entry], languages: set[str], supplied_aliases: list[dict]):
        self.entries = entries
        self.names: list[Name] = []
        self.by_text: dict[str, list[int]] = collections.defaultdict(list)
        self.postings: dict[str, set[int]] = collections.defaultdict(set)
        self.automaton = ahocorasick.Automaton()
        for i, entry in enumerate(entries):
            for language, text in entry.names.items():
                if language in languages:
                    self.add(Name(normalized(text), i, language, "name"))
            if entry.slang:
                self.add(Name(normalized(entry.slang), i, "mixed", "slang"))
        # Experimental aliases are separate from current corpus data.
        for alias in supplied_aliases:
            for i, entry in enumerate(entries):
                if matches(entry, alias):
                    self.add(Name(normalized(alias["alias"]), i, "zh", "supplied_alias"))
        for text, ids in self.by_text.items():
            if len(text) >= 2:
                self.automaton.add_word(text, (text, ids))
        self.automaton.make_automaton()
        self.exact_name = {text: ids for text, ids in self.by_text.items()}
        self.public_english: dict[str, list[int]] = collections.defaultdict(list)
        for i, entry in enumerate(entries):
            if entry.table != "glossary" and entry.names.get("en"):
                self.public_english[normalized(entry.names["en"])].append(i)

    def add(self, name: Name) -> None:
        if not name.text:
            return
        name_id = len(self.names)
        self.names.append(name)
        self.by_text[name.text].append(name_id)
        for char in set(name.text):
            if char.isalnum():
                self.postings[char].add(name_id)

    def candidates(self, text: str) -> list[int]:
        # In-memory character inverted index. A production implementation should
        # use overlap/length bounds before expensive distance calculations.
        ids: set[int] = set()
        for char in set(text):
            ids.update(self.postings.get(char, ()))
        return list(ids)

    def lookup(self, text: str, method: str, top: int) -> list[tuple[int, float, str]]:
        text = normalized(text)
        if not text:
            return []
        candidates = self.candidates(text)
        scored: dict[int, tuple[float, str]] = {}
        for name_id in candidates:
            name = self.names[name_id]
            alias = name.text
            if method == "exact":
                score = 1.0 if text == alias else 0.0
            elif method == "subsequence":
                chars = iter(alias)
                is_subsequence = all(any(c == target for target in chars) for c in text)
                score = 1.0 / (1 + Levenshtein.distance(text, alias)) if is_subsequence else 0.0
            elif method == "edit":
                score = Levenshtein.normalized_similarity(text, alias)
            elif method == "prefix":
                # Generic prefix completion, no domain-specific suffix list.
                score = len(text) / len(alias) if alias.startswith(text) else 0.0
            elif method == "fuzzy":
                ratio = len(text) / len(alias)
                prefix = 0.8 + 0.1 * ratio if alias.startswith(text) and ratio >= 0.5 else 0.0
                # Do not substitute a character in two-character Chinese words.
                # Such a correction is too ambiguous to distinguish from prose.
                edit = Levenshtein.normalized_similarity(text, alias) if len(text) >= 4 else 0.0
                if edit < 0.8:
                    edit = 0.0
                score = max(prefix, edit)
            else:
                raise ValueError(method)
            if score > scored.get(name.entry, (0.0, ""))[0]:
                scored[name.entry] = (score, alias)
        return [(entry, value[0], value[1]) for entry, value in
                sorted(scored.items(), key=lambda item: (-item[1][0], len(item[1][1]), item[0]))[:top]
                if value[0] > 0]

    def exact(self, text: str) -> list[dict]:
        text = normalized(text)
        hits = []
        for end, (alias, ids) in self.automaton.iter(text):
            start = end + 1 - len(alias)
            if not boundary_ok(text, start, end + 1, alias):
                continue
            grouped: dict[int, str] = {}
            for name_id in ids:
                name = self.names[name_id]
                grouped[name.entry] = name.provenance
            hits.append({"start": start, "end": end + 1, "span": alias, "method": "exact",
                         "candidates": [(entry, 1.0, alias) for entry in grouped]})
        # Keep distinct senses for the same span, but prefer longer overlapping
        # spans. This is candidate segmentation, not an automatic substitution.
        return self.expand_glossary(longest_nonoverlap(hits))

    def expand_glossary(self, hits: list[dict]) -> list[dict]:
        for hit in hits:
            seen = {candidate[0] for candidate in hit["candidates"]}
            expanded = list(hit["candidates"])
            for i, score, _ in hit["candidates"]:
                entry = self.entries[i]
                if entry.table != "glossary":
                    continue
                for official in self.public_english.get(normalized(entry.names.get("en", "")), []):
                    if official not in seen:
                        seen.add(official)
                        expanded.append((official, score, entry.names["en"]))
            hit["candidates"] = expanded
        return hits

    def retrieve(self, text: str, fuzzy: bool, top: int, threshold: float, global_limit: int | None = None) -> list[dict]:
        text = normalized(text)
        exact = self.exact(text)
        if not fuzzy:
            return exact
        candidates = []
        cache: dict[str, list] = {}
        for start, end in spans(text):
            if any(start < item["end"] and end > item["start"] for item in exact):
                continue
            span = text[start:end]
            if span not in cache:
                ranked = self.lookup(span, "fuzzy", top)
                cache[span] = [item for item in ranked if item[1] >= threshold]
            ranked = cache[span]
            if ranked:
                candidates.append({"start": start, "end": end, "span": span, "method": "fuzzy",
                                   "candidates": ranked})
        fuzzy_hits = []
        for item in sorted(candidates, key=lambda h: (-h["candidates"][0][1], -(h["end"]-h["start"]), h["start"])):
            if not any(item["start"] < old["end"] and item["end"] > old["start"] for old in fuzzy_hits):
                fuzzy_hits.append(item)
        hits = sorted(exact + fuzzy_hits, key=lambda h: h["start"])
        if global_limit is not None:
            # Deliberate anti-baseline: shows why flat global candidate limits
            # lose later mentions as messages get longer.
            used = 0
            limited = []
            for item in hits:
                remaining = global_limit - used
                if remaining <= 0:
                    break
                clone = dict(item)
                clone["candidates"] = item["candidates"][:remaining]
                limited.append(clone)
                used += len(clone["candidates"])
            return limited
        return hits


def boundary_ok(text: str, start: int, end: int, alias: str) -> bool:
    def word(char: str) -> bool:
        return char.isascii() and (char.isalnum() or char == "_")
    return not (word(alias[0]) and start > 0 and word(text[start-1])) and not (
        word(alias[-1]) and end < len(text) and word(text[end]))


def longest_nonoverlap(hits: list[dict]) -> list[dict]:
    accepted = []
    for item in sorted(hits, key=lambda h: (-(h["end"]-h["start"]), h["start"])):
        if not any(item["start"] < old["end"] and item["end"] > old["start"] for old in accepted):
            accepted.append(item)
    return sorted(accepted, key=lambda h: h["start"])


def spans(text: str):
    for match in CJK.finditer(text):
        for i in range(match.start(), match.end()):
            for length in range(2, min(12, match.end()-i)+1):
                yield i, i+length
    for match in LATIN.finditer(text):
        words = list(re.finditer(r"[A-Za-z][A-Za-z0-9'-]*", match.group()))
        for i, word in enumerate(words):
            for last in words[i:i+5]:
                yield match.start()+word.start(), match.start()+last.end()


def matches(entry: Entry, expected: dict) -> bool:
    return entry.table in expected["tables"] and entry.names.get("en") == expected["en"]


def audit(dictionary: Dictionary, case: dict, hits: list[dict]) -> dict:
    recovered = []
    flat = set()
    for hit in hits:
        flat.update(candidate[0] for candidate in hit["candidates"])
    for target in case["expected"]:
        # Require the correct mention span, not an accidental match elsewhere.
        found = any(target["mention"] in case["text"][hit["start"]:hit["end"]] and
                    any(matches(dictionary.entries[item[0]], target) for item in hit["candidates"])
                    for hit in hits)
        recovered.append({"mention": target["mention"], "target": target["en"], "found": found})
    return {"id": case["id"], "hits": len(hits), "unique_candidates": len(flat),
            "covered": sum(item["found"] for item in recovered), "expected": len(recovered),
            "targets": recovered,
            "spans": [{"span": h["span"], "method": h["method"],
                       "candidates": [{"entry": dictionary.entries[i].label(), "score": round(score, 4), "matched_name": name}
                                      for i, score, name in h["candidates"]]} for h in hits]}


def dense_comparison(config_path: str, index: dict, entries: list[Entry], cases: list[dict]) -> list[dict]:
    # Read only the embedding section; never print the full config or secrets.
    cfg = yaml.safe_load(pathlib.Path(config_path).read_text()).get("embedding", {})
    endpoint = cfg["endpoint"]
    parsed = urllib.parse.urlparse(endpoint)
    if parsed.scheme != "http" or parsed.username or parsed.password or parsed.query:
        raise ValueError("Experiment permits credential-free local HTTP embedding endpoints only")
    prefix = cfg.get("query_prefix", "")
    vectors = []
    for start in range(0, len(cases), cfg.get("batch_size", 32)):
        texts = [prefix + c["text"] for c in cases[start:start+cfg.get("batch_size", 32)]]
        req = urllib.request.Request(endpoint, data=json.dumps({
            "model": cfg["model"], "input": texts, "encoding_format": "float"
        }).encode(), headers={"Content-Type": "application/json"})
        with urllib.request.urlopen(req, timeout=120) as response:
            batch = json.load(response)["data"]
        vectors.extend(item["embedding"] for item in sorted(batch, key=lambda item: item["index"]))
    output = []
    for case, vector in zip(cases, vectors):
        encoded = "[" + ",".join(format(v, ".9g") for v in vector) + "]"
        started = time.perf_counter()
        ranked = sql(f"""SELECT m.document_id,1-(c.embedding <=> {literal(encoded)}::vector) score
          FROM embedding_index_documents m JOIN embedding_indexes i USING(index_id)
          JOIN embedding_cache c ON c.profile=i.profile AND c.scope=m.scope AND c.content_hash=m.content_hash
          WHERE m.index_id={literal(index['index_id'])} AND (m.source='sde' OR m.scope='shared')
          ORDER BY c.embedding <=> {literal(encoded)}::vector LIMIT 40""")
        keys = [r["document_id"].removeprefix("sde:") for r in ranked]
        targets = []
        for target in case["expected"]:
            candidates = {e.key for e in entries if matches(e, target)}
            ranks = [i+1 for i, key in enumerate(keys) if key in candidates]
            targets.append({"mention": target["mention"], "target": target["en"], "rank": min(ranks) if ranks else None})
        output.append({"id": case["id"], "covered_at_40": sum(t["rank"] is not None for t in targets),
                       "expected": len(targets), "targets": targets,
                       "search_ms": round((time.perf_counter()-started)*1000, 1)})
    return output


def synthetic_long(entries: list[Entry], count: int = 72) -> dict:
    # Deterministic unseen official names, including cosmetics, spread across a
    # paragraph. Exact full-name coverage must not require semantic inference.
    available = [e for e in entries if e.table == "types" and e.names.get("zh") and e.names.get("en")]
    selected = [available[(i*173) % len(available)] for i in range(count)]
    parts = []
    expected = []
    for i, entry in enumerate(selected, 1):
        mention = entry.names["zh"]
        parts.append(f"第{i}项请检查「{mention}」，稍后汇总状态。")
        expected.append({"mention": mention, "en": entry.names["en"], "tables": ["types"]})
    return {"id": "synthetic_72_full_names", "text": "".join(parts), "expected": expected}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--scope", default="shared")
    parser.add_argument("--languages", default="zh,en")
    parser.add_argument("--top-per-mention", type=int, default=3)
    parser.add_argument("--fuzzy-threshold", type=float, default=0.60)
    parser.add_argument("--preprocessing", default="translation-v2-compact")
    parser.add_argument("--alias-ablation", action="store_true")
    parser.add_argument("--dense", action="store_true")
    parser.add_argument("--config", default=str(ROOT/"config.yaml"))
    parser.add_argument("--output", default=".cache/termbase.json")
    parser.add_argument("--export-corpus", default="")
    args = parser.parse_args()
    fixture = json.loads((pathlib.Path(__file__).with_name("termbase_cases.json")).read_text())
    entries, index = load_corpus(args.scope, args.preprocessing)
    if args.export_corpus:
        path = pathlib.Path(args.export_corpus)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps([
            {"term": {"id": e.key if e.table == "glossary" else "sde:"+e.key,
                      "names": e.names, "context": e.context, "slang": e.slang,
                      "source": "" if e.table == "glossary" else "sde"},
             "source_table": e.table} for e in entries
        ], ensure_ascii=False))
    started = time.perf_counter()
    aliases = fixture["alias_ablation_only"] if args.alias_ablation else []
    dictionary = Dictionary(entries, set(args.languages.split(",")), aliases)
    report = {"corpus_entries": len(entries), "name_rows": len(dictionary.names),
              "unique_names": len(dictionary.by_text), "supplied_aliases": bool(aliases),
              "index_build_ms": round((time.perf_counter()-started)*1000, 1),
              "index": index["index_id"], "scope": args.scope,
              "configuration": {"top_per_mention": args.top_per_mention, "fuzzy_threshold": args.fuzzy_threshold},
              "examples": {}, "lookups": [], "negatives": []}
    cases = fixture["reference_cases"]
    for mode in ("exact", "fuzzy"):
        results = []
        for case in cases:
            started = time.perf_counter()
            hits = dictionary.retrieve(case["text"], mode == "fuzzy", args.top_per_mention, args.fuzzy_threshold)
            result = audit(dictionary, case, hits)
            result["lookup_ms"] = round((time.perf_counter()-started)*1000, 1)
            results.append(result)
        report["examples"][mode] = results
    for lookup in fixture["lookup_cases"]:
        result = {"mention": lookup["mention"], "expected": lookup["en"], "methods": {}}
        for method in ("subsequence", "edit", "prefix", "fuzzy"):
            ranked = dictionary.lookup(lookup["mention"], method, 5)
            result["methods"][method] = {
                "rank": next((i+1 for i, (doc, _, _) in enumerate(ranked) if matches(entries[doc], lookup)), None),
                "top": [{"entry": entries[i].label(), "score": round(score, 4), "name": name} for i, score, name in ranked]
            }
        report["lookups"].append(result)
    long_case = synthetic_long(entries)
    long_results = []
    for limit in (20, None):
        started = time.perf_counter()
        hits = dictionary.retrieve(long_case["text"], False, args.top_per_mention, args.fuzzy_threshold, limit)
        if limit is not None:
            # exact mode exits before applying a limit: simulate flat top-N here.
            for i, hit in enumerate(hits):
                hit["candidates"] = hit["candidates"][:max(limit-sum(len(h["candidates"]) for h in hits[:i]), 0)]
            hits = [h for h in hits if h["candidates"]]
        result = audit(dictionary, long_case, hits)
        result["global_limit"] = limit
        result["lookup_ms"] = round((time.perf_counter()-started)*1000, 1)
        result.pop("spans")
        long_results.append(result)
    report["long_input"] = long_results
    for text in fixture["negative_prose"]:
        started = time.perf_counter()
        hits = dictionary.retrieve(text, True, args.top_per_mention, args.fuzzy_threshold)
        report["negatives"].append({"text": text, "lookup_ms": round((time.perf_counter()-started)*1000, 1),
                                    "spans": [h["span"] for h in hits],
                                    "candidates": [entries[i].label() for h in hits for i, _, _ in h["candidates"]]})
    if args.dense:
        report["dense_full_sentence"] = dense_comparison(args.config, index, entries, cases)
        mention_cases = [{"id": c["id"]+"/"+t["mention"], "text": t["mention"], "expected": [t]}
                         for c in cases for t in c["expected"]]
        report["dense_known_mentions_oracle_segmentation"] = dense_comparison(args.config, index, entries, mention_cases)
    path = pathlib.Path(args.output)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(report, ensure_ascii=False, indent=2)+"\n")
    print(f"entries={len(entries)} names={len(dictionary.names)} build_ms={report['index_build_ms']} alias_ablation={bool(aliases)}")
    for mode, results in report["examples"].items():
        for result in results:
            print(f"{mode:5} {result['id']:20} coverage={result['covered']}/{result['expected']} candidates={result['unique_candidates']} ms={result['lookup_ms']}")
            print("  missing:", [t["target"] for t in result["targets"] if not t["found"]])
    for result in long_results:
        print(f"long global_limit={result['global_limit']} coverage={result['covered']}/{result['expected']} ms={result['lookup_ms']}")
    for result in report.get("dense_full_sentence", []):
        print(f"dense {result['id']} coverage@40={result['covered_at_40']}/{result['expected']}")
    print(f"Detailed report saved to {path}")


if __name__ == "__main__":
    main()
