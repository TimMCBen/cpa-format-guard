# format-guard

A lightweight [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) plugin that rejects requests by
client API format, upstream format and model — for example, "Claude models may only be called through
`/v1/messages`".

Why: CPA translates between API formats. Translation is convenient but not always lossless (for example,
the Chat Completions → Claude translator moves mid-conversation `system` messages to the top-level
`system` field, which breaks prompt caching). With format-guard you can force clients onto the native API.

- Decides from request metadata only. It never reads request or response bodies.
- Runs after credential selection, so it knows the real upstream format.
- Rejected requests never reach the upstream and consume no tokens.
- No rules configured = no effect.

## Install

Requires CPA v8 (plugin schema 10, tested on 8.0.79), linux/amd64, glibc ≥ 2.34.

1. Copy `format-guard.so` to `<plugins dir>/linux/amd64/format-guard-v0.2.0.so`
   (the plugins dir defaults to `plugins/` under CPA's working directory).
2. Add rules to your CPA config and restart CPA:

```yaml
plugins:
  enabled: true
  configs:
    format-guard:
      enabled: true
      rules:
        - name: claude-native-only
          source_formats: [openai]        # Chat Completions
          to_formats: [claude]            # routed to a Claude-format upstream
          models: ["claude-*"]
          message: "Claude models must be called via /v1/messages."
          code: claude_requires_messages_api
```

3. Check the log for `pluginhost: plugin registered plugin_id=format-guard`.

## Rules

Rules are checked in order; the **first matching rule wins**. A rule matches when all of its
non-empty fields match; an omitted field matches anything.

| Field | Meaning |
|---|---|
| `name` | Label, for your own reference. |
| `source_formats` | Client API format (see table below). |
| `to_formats` | Upstream format after credential selection, same names. |
| `models` | Glob patterns (`*`, `?`, `[...]`), case-insensitive, matched against both the requested model and the selected upstream model. Provider prefixes like `vendor/` are ignored. |
| `stream` | `true` = only streaming requests, `false` = only non-streaming. Omit for both. |
| `action` | `deny` (default) or `allow`. Put `allow` rules first to carve out exceptions. |
| `status_code` | HTTP status for `deny`, 4xx only, default `400`. |
| `message`, `code` | Returned to the client. |

Format names:

| Name | Client endpoint |
|---|---|
| `openai` | `/v1/chat/completions` |
| `openai-response` | `/v1/responses` |
| `claude` | `/v1/messages` |
| `gemini` | Gemini `generateContent` endpoints |
| `codex`, `antigravity`, ... | Provider-specific formats |

Rejected requests get an OpenAI-style error body:

```json
{"error":{"message":"Claude models must be called via /v1/messages.","type":"invalid_request_error","code":"claude_requires_messages_api"}}
```

## More examples

```yaml
rules:
  # Exception first: keep Haiku available everywhere.
  - action: allow
    models: ["claude-haiku-*"]
  # Claude only through its native API (blocks Chat Completions and Responses).
  - source_formats: [openai, openai-response]
    to_formats: [claude]
    models: ["claude-*"]
  # Gemini models: no streaming through Chat Completions.
  - source_formats: [openai]
    models: ["gemini-*"]
    stream: true
    status_code: 422
```

## Build

```sh
CGO_ENABLED=1 go build -buildmode=c-shared -trimpath -ldflags="-s -w" -o format-guard.so .
go test ./guard/
```

## License

MIT
