# System prompt and per-request guidance

## Operator-controlled instructions

The translation policy is configured as a YAML string:

```yaml
llm:
  system_prompt: |
    Translate EVE Online messages using the supplied terminology and context.
    Preserve meaning, URLs, numbers, and formatting. Do not add commentary.
    Adapt the wording to the document type, audience, and requested formality.
```

Use the full prompt in `config.example.yaml` as the starting point: it also
defines glossary/SDE preference, slang handling, unchanged-language actions, and
language-detection policy. The short example above illustrates syntax, not a
complete replacement for those policies.

There is no hidden fallback EVE prompt in Go. `llm.system_prompt` is required
when `llm.enabled` is true; it must be valid text, at most 32,000 Unicode
characters, with no NUL. Disabled-provider templates may omit it.
The text is not templated: braces or placeholder-like strings stay literal.
The application supplies the canonical target language and protocol details
separately, so no `{target_language}` placeholder is needed.

Host/directory-mounted configuration can be reloaded with SIGHUP. Invalid
configuration retains the last-good snapshot; in-flight requests keep their
captured provider and prompt. Recreate the container if an individually
bind-mounted config file was atomically replaced (as in the deployment repo).

**Upgrade:** add `llm.system_prompt` from the updated example before enabling a
provider on the new application version. The deployment repository's template
has been updated too; deploy it with an image that supports this field.

## Caller-controlled guidance

Authenticated clients can add an optional `instructions` string:

```json
{
  "text": "接下来我们会组建故故复仇/美洲虎/轻拦/海毛鲁斯小船队。",
  "target_language": "en",
  "instructions": "Alliance chat announcement. Keep the wording concise and conversational."
}
```

Other examples:

- “This is an article for the public website. Use a polished, formal tone.”
- “Private fleet chat between experienced players. Use natural EVE slang.”
- “Explain this to a new player; avoid unnecessary abbreviations.”

The field is optional; omitting it preserves normal base-prompt behavior.
It accepts at most 2,000 Unicode characters and no NUL. Invalid requests are
rejected before retrieval/generation. Source text and guidance have separate
fields: instructions embedded in `text` remain source material, not guidance.

Guidance is added to the system message as a JSON-encoded string with an
explicit scope: document context, audience, tone, and formality. It supplements
the configured policy; it does not replace it. The application then appends its
target-language, structured-output, terminology-payload, and tool-availability
contract. Guidance cannot select another user's glossary, register tools, or
change request limits. Local output validation still runs normally.

These are model-facing instructions, not a guarantee of semantic compliance or
a sandbox against every prompt injection. Review outputs for important content.
Explicit application validation/authorization is enforced independently of the
model's interpretation.

Guidance is request-local, including through tool rounds and repair attempts.
It is never written into shared configuration or applied to later requests.
Like source text, it is sent to the configured model and is visible in bounded,
credential-redacted debug traces. Do not place credentials in prompts/guidance.
Operators may also opt into prompt capture in [failure logs](logging.md).
Provider response bodies can echo source text even without that option.

## Workbench

The debug form's **Translation guidance** field goes through the same API
validation and prompt-building path. Its value is preserved if client
authentication fails, but the client key is never echoed.
The request trace shows the effective system message: configured policy,
optional caller guidance, and the application contract.
