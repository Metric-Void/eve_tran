# /// script
# requires-python = ">=3.12"
# dependencies = ["jieba==0.42.1", "rank-bm25==0.2.2"]
# ///
"""Compare terminology-document representations on real debug-corpus hard negatives."""
from __future__ import annotations

import json
import math
import urllib.request

from probe import Document, corpus, latest_index

ENDPOINT = "http://172.16.0.6:11434/v1/embeddings"
MODEL = "qwen3-embedding:8b"


def embed_many(texts: list[str]) -> list[list[float]]:
    request = urllib.request.Request(
        ENDPOINT,
        data=json.dumps({"model": MODEL, "input": texts, "encoding_format": "float"}).encode(),
        headers={"Content-Type": "application/json"},
    )
    with urllib.request.urlopen(request, timeout=180) as response:
        payload = json.load(response)
    vectors = [None] * len(texts)
    for item in payload["data"]:
        vector = item["embedding"]
        norm = math.sqrt(sum(value * value for value in vector))
        vectors[item["index"]] = [value / norm for value in vector]
    return vectors


def query(text: str) -> list[float]:
    instructed = "Instruct: Retrieve terminology entries matching the meaning and context of the query.\nQuery: " + text
    return embed_many([instructed])[0]


def representation(doc: Document, mode: str) -> str:
    names = "\n".join(f"{lang}: {doc.names[lang]}" for lang in sorted(doc.names))
    if mode == "names":
        return names
    context = doc.data.get("context", "")
    if mode == "compact":
        context = context[:240]
    return names + "\nContext: " + context


def evaluate(label: str, docs: list[Document], query_text: str, target) -> None:
    query_vector = query(query_text)
    for mode in ("current", "compact", "names"):
        vectors = []
        for start in range(0, len(docs), 32):
            vectors += embed_many([representation(doc, mode) for doc in docs[start:start + 32]])
        scores = [sum(a * b for a, b in zip(query_vector, vector)) for vector in vectors]
        order = sorted(range(len(docs)), key=lambda i: (-scores[i], docs[i].key))
        print(f"\n{label} / {mode}")
        for rank, i in enumerate(order[:8], 1):
            marker = " TARGET" if target(docs[i]) else ""
            print(f"{rank:2} {scores[i]:.6f} {docs[i].label}{marker}")


def main() -> None:
    documents = corpus(latest_index(), "")
    typhoon = [doc for doc in documents if "typhoon" in doc.name_text.lower() or "台风" in doc.name_text]
    regions = [doc for doc in documents if doc.table == "mapRegions"]
    marauder = [doc for doc in documents if "marauder" in (doc.name_text + doc.data.get("context", "")).lower() or "掠夺" in doc.name_text]
    evaluate("Typhoon hard negatives", typhoon, "台风", lambda doc: doc.table == "types" and doc.names.get("en") == "Typhoon")
    evaluate("Pochven against every region", regions, "Pochven", lambda doc: doc.names.get("en") == "Pochven")
    evaluate("Marauder hard negatives", marauder, "掠夺", lambda doc: doc.table == "groups" and doc.names.get("en") == "Marauder")


if __name__ == "__main__":
    main()
