# /// script
# requires-python = ">=3.12"
# dependencies = ["jieba==0.42.1", "rank-bm25==0.2.2"]
# ///
"""Read-only retrieval experiments against the isolated debug database.

Run from the repository root:
  UV_CACHE_DIR=.cache/uv uv run experiments/retrieval/probe.py

Only the explicitly configured local OpenAI-compatible embedding endpoint is used.
No chat/rerank provider is called and no database writes are performed.
"""
from __future__ import annotations

import argparse
import csv
import io
import json
import math
import subprocess
import unicodedata
import urllib.request
from collections import defaultdict
from dataclasses import dataclass
from typing import Iterable

import jieba
from rank_bm25 import BM25Okapi


@dataclass
class Document:
    table: str
    key: str
    data: dict

    @property
    def names(self) -> dict[str, str]:
        return self.data["names"]

    @property
    def label(self) -> str:
        return f"{self.table}: {self.names.get('en', '?')} / {self.names.get('zh', '?')}"

    @property
    def name_text(self) -> str:
        return " ".join(self.names.values())


def psql(sql: str) -> str:
    command = [
        "docker", "compose", "--profile", "debug", "exec", "-T", "db-debug",
        "psql", "-U", "eve_tran", "-d", "eve_tran", "--csv", "-P", "pager=off", "-c", sql,
    ]
    return subprocess.run(command, check=True, text=True, capture_output=True).stdout


def rows(sql: str) -> list[dict[str, str]]:
    return list(csv.DictReader(io.StringIO(psql(sql))))


def latest_index() -> dict[str, str]:
    found = rows("SELECT index_id,glossary_generation,sde_generation FROM embedding_indexes WHERE complete ORDER BY completed_at DESC LIMIT 1")
    if not found:
        raise RuntimeError("no complete debug embedding index")
    return found[0]


def corpus(index: dict[str, str], scope: str) -> list[Document]:
    generation = index["sde_generation"]
    sql = f"""SELECT d.table_name,e.document_key,e.document
      FROM sde_dataset_tables d JOIN sde_documents e USING(table_key)
      WHERE d.generation='{generation}'"""
    result = [Document(row["table_name"], row["document_key"], json.loads(row["document"])) for row in rows(sql)]
    if scope:
        glossary_generation = index["glossary_generation"]
        sql = f"""SELECT 'glossary' table_name,document_id document_key,document
          FROM glossary_documents WHERE generation='{glossary_generation}' AND scope='{scope}'"""
        result += [Document(row["table_name"], row["document_key"], json.loads(row["document"])) for row in rows(sql)]
    return result


def embed(endpoint: str, model: str, text: str, instructed: bool = True) -> list[float]:
    if instructed:
        text = "Instruct: Retrieve EVE Online terminology entries matching entity names and their context; prioritize base ships, item groups, and regions over cosmetic variants.\nQuery: " + text
    request = urllib.request.Request(endpoint, data=json.dumps({"model": model, "input": [text], "encoding_format": "float"}).encode(), headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(request, timeout=120) as response:
        data = json.load(response)
    return data["data"][0]["embedding"]


def dense(endpoint: str, model: str, index: dict[str, str], scope: str, query: str, limit: int = 40, instructed: bool = True) -> list[tuple[Document, float]]:
    vector = embed(endpoint, model, query, instructed)
    encoded = "[" + ",".join(format(value, ".9g") for value in vector) + "]"
    sql = f"""WITH authorized AS MATERIALIZED(
      SELECT m.source,m.scope,m.document_id,c.embedding FROM embedding_index_documents m
      JOIN embedding_indexes i ON i.index_id=m.index_id
      JOIN embedding_cache c ON c.profile=i.profile AND c.scope=m.scope AND c.content_hash=m.content_hash
      WHERE m.index_id='{index['index_id']}' AND (m.source='sde' OR m.scope='{scope}')
    ), ranked AS (
      SELECT source,scope,document_id,1-(embedding <=> '{encoded}'::vector) similarity FROM authorized ORDER BY embedding <=> '{encoded}'::vector LIMIT {limit}
    ) SELECT r.source,COALESCE(d.table_name,'glossary') table_name,r.document_id document_key,
      COALESCE(e.document,g.document) document,r.similarity FROM ranked r
      LEFT JOIN glossary_documents g ON r.source='glossary' AND g.generation='{index['glossary_generation']}' AND g.scope=r.scope AND g.document_id=r.document_id
      LEFT JOIN sde_dataset_tables d ON r.source='sde' AND d.generation='{index['sde_generation']}'
      LEFT JOIN sde_documents e ON e.table_key=d.table_key AND e.document_key=substring(r.document_id FROM 5)
      WHERE (r.source='glossary' AND g.document IS NOT NULL) OR (r.source='sde' AND e.document IS NOT NULL)
      ORDER BY r.similarity DESC"""
    return [(Document(row["table_name"], row["document_key"], json.loads(row["document"])), float(row["similarity"])) for row in rows(sql)]


def char_tokens(text: str, unigrams: bool = False) -> list[str]:
    text = unicodedata.normalize("NFKC", text).lower()
    result: list[str] = []
    word: list[str] = []
    def flush() -> None:
        if word:
            result.append("".join(word))
            word.clear()
    def cjk(char: str) -> bool:
        return "\u3040" <= char <= "\u30ff" or "\u3400" <= char <= "\u9fff" or "\uac00" <= char <= "\ud7af"
    for i, char in enumerate(text):
        if cjk(char):
            flush()
            if unigrams:
                result.append(char)
            if i + 1 < len(text) and cjk(text[i + 1]):
                result.append(text[i:i + 2])
        elif char.isalnum():
            word.append(char)
        else:
            flush()
    flush()
    return sorted(set(result))


def bm25(documents: list[Document], query: str, segmenter: str, limit: int = 40) -> list[tuple[Document, float]]:
    if segmenter == "char":
        tokens = [char_tokens(doc.name_text) for doc in documents]
        query_tokens = char_tokens(query)
    elif segmenter == "char-unigram":
        tokens = [char_tokens(doc.name_text, True) for doc in documents]
        query_tokens = char_tokens(query, True)
    elif segmenter == "jieba":
        tokens = [list(jieba.cut_for_search(doc.name_text)) for doc in documents]
        query_tokens = list(jieba.cut_for_search(query))
    else:
        raise ValueError(segmenter)
    model = BM25Okapi(tokens)
    scores = model.get_scores(query_tokens)
    order = sorted(range(len(documents)), key=lambda i: (-scores[i], documents[i].key))[:limit]
    return [(documents[i], float(scores[i])) for i in order if scores[i] > 0]


def is_target(doc: Document) -> str | None:
    en, zh = doc.names.get("en"), doc.names.get("zh")
    if doc.table == "types" and en == "Typhoon" and zh == "台风级":
        return "Typhoon base"
    if doc.table == "groups" and en == "Marauder" and zh == "掠夺舰":
        return "Marauder group"
    if doc.table == "mapRegions" and en == "Pochven":
        return "Pochven region"
    if doc.table == "glossary" and doc.key == "pochven":
        return "Pochven glossary"
    return None


def print_result(name: str, ranked: list[tuple[Document, float]], targets: dict[str, int]) -> None:
    print(f"\n== {name} ==")
    for rank, (doc, score) in enumerate(ranked[:12], 1):
        print(f"{rank:2} {score:9.5f} {doc.label}")
    for rank, (doc, _) in enumerate(ranked, 1):
        target = is_target(doc)
        if target:
            targets.setdefault(target, rank)
    print("target ranks:", targets or "not returned")


def fuse(rankings: Iterable[list[tuple[Document, float]]], limit: int = 40) -> list[tuple[Document, float]]:
    scores: dict[tuple[str, str], float] = defaultdict(float)
    docs: dict[tuple[str, str], Document] = {}
    for ranking in rankings:
        for rank, (doc, _) in enumerate(ranking, 1):
            key = (doc.table, doc.key)
            docs[key] = doc
            scores[key] += 1.0 / (60 + rank)
    order = sorted(docs, key=lambda key: (-scores[key], key))[:limit]
    return [(docs[key], scores[key]) for key in order]


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--query", default="开着台风进故土 762掠夺不及吾")
    parser.add_argument("--endpoint", default="http://172.16.0.6:11434/v1/embeddings")
    parser.add_argument("--model", default="qwen3-embedding:8b")
    parser.add_argument("--scope", default="shared")
    parser.add_argument("--skip-dense", action="store_true")
    args = parser.parse_args()
    index = latest_index()
    documents = corpus(index, args.scope)
    print(f"corpus={len(documents)} index={index['index_id'][:12]} query={args.query}")
    for segmenter in ("char", "char-unigram", "jieba"):
        print_result(f"name-only BM25 ({segmenter})", bm25(documents, args.query, segmenter), {})
    if args.skip_dense:
        return
    rankings = []
    for query in (args.query, "台风", "掠夺", "故土", "Pochven"):
        ranking = dense(args.endpoint, args.model, index, args.scope, query)
        print_result(f"dense existing document vectors: {query}", ranking, {})
        rankings.append(ranking)
    print_result("RRF full query + entity anchors", fuse(rankings), {})


if __name__ == "__main__":
    main()
