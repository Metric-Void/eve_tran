# EVE Tran

This repository is for an EVE Translation tool. It's goal is to provide accurate
translations for mostly EVE-related messages, chats and short paragrahs.

It works like an LLM Agent framework: It will provide RAG and context to an LLM
along with the content to translate, as well as tools for the LLM to call and 
search the database.

## Stack
The system is built on Go + PostgreSQL. Translation interface is exposed via
an OpenAPI-like interface. Documentation with Swagger.

## Fundamental Idea
EVE-related knowledge can be ingested from two sources: The EVE Static Data Export
(SDE), which provide names for in-game items and entities in all languages, and a
user-defined glossary, which contains user-specific terms and nomenclatures.

The tool should gather useful information regarding the input, search it from the
database, and provide it to the LLM tool. Because many EVE terms clash with daily
terms but have completely different meanings thus translation, RAG will be fed into
the model actively instead of relying on the LLM issuing tool calls, since the LLM
may choose to not issue a tool call because a term is so common it couldn't imagine
there's a separate context under it, and not issue tool calls.

## Contract
- Code and documentation should be organized. Avoid haphazard patches to solve issues.
Instead, for issues that came up, investigate on what's the best solution for it, keep
things versatile and professional.
- Avoid hard-coding fixes into the code itself. Make most parameters configurable by
user in `config.yaml`.

## Algorithmic Exploration
Although the final program will be built with Golang, during development when testing
algorithmic changes or ideas, you can prototype with Python (`uv`) as it provided
much more ML-related libraries for fast prototyping and testing.

During testing, it is okay to issue real API requests to potentially paid API endpoints.
The configured API key have credit limits so it won't wreak havoc.