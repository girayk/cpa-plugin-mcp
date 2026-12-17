<div align="center">
  <img src="./logo.png" width="128" height="128" alt="MCP Bridge Logo" />
  <h1>MCP Bridge</h1>
  <p><strong>Native Streamable HTTP MCP (JSON-RPC 2.0) server plugin for CLIProxyAPI v8</strong></p>
  <p>Expose your CLIProxyAPI models, fallback chains, parallel comparisons, optional companion plugins, and cross-client session handoffs directly at <code>/v0/management/mcp</code> — zero Node.js, zero extra processes, zero extra ports.</p>

  <p>
    <a href="https://github.com/girayk/cpa-plugin-mcp/releases"><img src="https://img.shields.io/github/v/release/girayk/cpa-plugin-mcp?style=flat-square&color=10b981" alt="Release" /></a>
    <a href="./LICENSE"><img src="https://img.shields.io/badge/license-MIT-60a5fa?style=flat-square" alt="License: MIT" /></a>
    <img src="https://img.shields.io/badge/CLIProxyAPI-v8%20native-0f172a?style=flat-square" alt="CLIProxyAPI v8" />
    <img src="https://img.shields.io/badge/MCP-Streamable%20HTTP-2dd4bf?style=flat-square" alt="MCP Streamable HTTP" />
  </p>

  <p>
    <strong>English</strong> · <a href="./README.zh-CN.md">简体中文</a>
  </p>
  <p>
    <a href="#features">Features</a> ·
    <a href="#mcp-tools-up-to-11">Tools</a> ·
    <a href="#companion-auto-discovery">Auto-Discovery</a> ·
    <a href="#handoff-context-bridge">Handoffs</a> ·
    <a href="#installation">Installation</a> ·
    <a href="#connect-claude-code">Connect</a> ·
    <a href="#companion-suite">Suite</a>
  </p>
</div>

---

Connect **Claude Code** (or any Streamable HTTP MCP client) directly to CLIProxyAPI to query every upstream model, run ordered fallbacks, compare models side-by-side, pass session context between **PI-Desktop** and **Claude Code**, and optionally tap into **[LLM Council](https://github.com/girayk/cpa-plugin-llm-council)** and **[Smart Auto Router](https://github.com/girayk/cpa-plugin-smart-auto-router)**.

## Native MCP Endpoint

```text
http://127.0.0.1:8317/v0/management/mcp
```

> **Why `/v0/management/mcp` instead of root `/mcp`?**
> CLIProxyAPI mounts all plugin HTTP routes under `/v0/management/` and automatically protects them with your management key (`Authorization: Bearer <key>`). Everything runs inside `cliproxyapi` with no second port to manage.

---

## Architecture

```mermaid
flowchart LR
    CC["Claude Code / MCP Client"] -->|"Streamable HTTP (JSON-RPC 2.0)"| MCP["MCP Bridge (/v0/management/mcp)"]
    MCP -->|"host.model.execute"| CPA["CLIProxyAPI Upstream Models"]
    MCP -.->|"optional effective-config (loopback)"| LC["LLM Council (profiles & presets)"]
    MCP -.->|"optional effective-config (loopback)"| SAR["Smart Auto Router (virtual models)"]
    MCP <-->|"atomic JSON"| HF["Handoff Store (handoffs.json)"]
    PD["PI-Desktop / WebUI"] -.->|"Handoffs tab / API"| HF
```

---

## Features

- **Completely In-Process:** Runs as a native CLIProxyAPI v8 shared library — no Node.js runtime, no sidecar daemon, no extra port.
- **Standalone & Zero Hardcoded Models:** Works out of the box with *any* CLIProxyAPI provider catalog, even without `llm-council` or `smart-auto-router`.
- **Automatic Companion Discovery:** Probes `llm-council` and `smart-auto-router` via their loopback `effective-config` endpoints (30s TTL cache). Missing/disabled companion tools are automatically hidden from `tools/list`; installed presets (including custom ones!) are auto-populated.
- **Fallback & Parallel Compare:** `ask_with_fallback` tries an ordered model list with per-call timeouts and attempt diagnostics; `parallel_compare` queries 2–6 models concurrently with timings, pairwise TF cosine similarity, and a bounded line diff.
- **Session Handoff Bridge:** Atomically persisted (`0600` JSON) cross-client context transfer between PI-Desktop, Claude Code, and the WebUI — with copy-ready Markdown rendering.
- **Built-In Visual Dashboard:** Open `/v0/resource/plugins/mcp-bridge/config` for **Overview** (connection snippet + live call log), **Handoffs** (create/view/copy/delete), and **Tools** (live companion plugin badges + active tool table), synced with CLIProxyAPI's Light/White/Dark theme.

---

## MCP Tools (up to 11)

| Tool | Category | Description | Default / Companion |
| :--- | :--- | :--- | :--- |
| **`list_models`** | Models | List live CLIProxyAPI models plus discovered companion virtual models (optional substring `filter`). | Always active |
| **`ask_council`** | Models | Consult LLM Council (`mode: "full"` / `"fast"`) or any discovered `preset` (e.g. `council-review`). | *Optional:* `llm-council` |
| **`cross_review`** | Models | Adversarial second-family code, `git diff`, or plan review focusing on real bugs, security & edge cases. | `auto-review` *(or explicit `reviewer_model`)* |
| **`ask_smart_router`** | Models | Route prompts via Smart Auto Router (`mode: "auto"` / `"max"`) with optional `@tag` overrides. | *Optional:* `smart-auto-router` |
| **`ask_model`** | Models | Directly query any specific model ID in CLIProxyAPI in-process. | Always active |
| **`ask_with_fallback`** | Compare | Try an ordered `models[]` list with per-call timeout; returns first success + `attempts` diagnostics. | Always active |
| **`parallel_compare`** | Compare | Query 2–6 models concurrently; returns raw JSON with timings, `fastest_model`, `pairwise_similarity`, and bounded `line_diff` (120-line cap). | Always active |
| **`handoff_save`** | Handoff | Create or update a structured session handoff (`title`, `summary`, `decisions`, `next_steps`, `files`, `tags`, `context` up to 64 KB). | Persisted JSON |
| **`handoff_get`** | Handoff | Fetch a handoff by `id` (or `"latest"`, with optional `tag` / `source` filter) plus copy-ready `markdown`. | Persisted JSON |
| **`handoff_list`** | Handoff | List saved handoffs newest-first as compact summaries (`tag`, `source`, `limit`). | Persisted JSON |
| **`handoff_delete`** | Handoff | Delete a handoff by `id`, or clear all with `clear_all: true`. | Persisted JSON |

---

## Companion Auto-Discovery

- Probes `/v0/management/plugins/llm-council/effective-config` and `/v0/management/plugins/smart-auto-router/effective-config` in parallel (1.5s timeout, 30s TTL cache).
- **Loopback-only security:** `management_base_url` strictly allows `127.0.0.1`, `localhost`, or `::1` over `http`/`https` with redirects disabled. Caller auth headers are never sent off-machine or stored.
- **Fail-open on unreachable port:** Only explicit HTTP `404`/`405`/`501` or `enabled: false` hides optional tools. If CLIProxyAPI runs on a custom port and `management_base_url` wasn't set, tools stay visible (`unknown` state, 5s cache) and return helpful messages if a model is missing.
- **Custom alias & preset support:** If you rename a profile in `llm-council` or add custom presets (e.g. `council-security`), `ask_council` picks them up automatically.

---

## Handoff Context Bridge

- **Atomic persistence:** Stored as `0600` JSON via temp file + rename at `~/.cli-proxy-api/plugin-data/mcp-bridge/handoffs.json` (max `50` records by default; falls back to in-memory if home directory is unavailable).
- **Management API** (`Authorization: Bearer <management-key>`):
  - `GET /v0/management/plugins/mcp-bridge/status` — config, active sessions, `companions`, `active_tools`, call history (append `?refresh=1` to bypass companion cache).
  - `GET /v0/management/plugins/mcp-bridge/handoffs` — list (`?tag=`, `?source=`, `?limit=`) or fetch (`?id=<id|latest>`).
  - `POST /v0/management/plugins/mcp-bridge/handoffs` — create or update from JSON.
  - `DELETE /v0/management/plugins/mcp-bridge/handoffs` — delete via `?id=<id>` or JSON (`{"id":"..."}` / `{"clear_all":true}`).

---

## Installation

### Prerequisites
- **CLIProxyAPI v8+** with `plugins.enabled: true`
- **Go 1.24+** with CGO enabled (`clang` / `gcc`) when building from source

### Option 1: CLIProxyAPI Plugins Store
Search for **MCP Bridge** (`mcp-bridge`) in the official [CLIProxyAPI Plugins Store](https://github.com/router-for-me/CLIProxyAPI-Plugins-Store) and install it with one click.

### Option 2: Prebuilt Release Binary
Download the archive matching your OS and architecture from [Releases](https://github.com/girayk/cpa-plugin-mcp/releases) (all 6 platforms published with `checksums.txt`: `darwin`, `linux`, `windows` × `amd64`, `arm64`), extract the shared library, and place it into:

```text
~/.cli-proxy-api/plugins/<GOOS>/<GOARCH>/
```

### Option 3: Build & Install from Source

```bash
git clone https://github.com/girayk/cpa-plugin-mcp.git
cd cpa-plugin-mcp
make install-local
```

### Enable in `~/.cli-proxy-api/config.yaml`

```yaml
plugins:
  enabled: true
  configs:
    mcp-bridge:
      enabled: true
      # Optional companion model overrides (defaults shown):
      # council_model: council
      # council_fast_model: council-fast
      # smart_router_model: smart-auto
      # smart_max_model: auto-max
      # review_model: auto-review
      # Optional handoff store settings:
      # handoff_store_path: ~/.cli-proxy-api/plugin-data/mcp-bridge/handoffs.json
      # max_handoffs: 50
      # Optional companion auto-discovery (loopback only):
      # management_base_url: http://127.0.0.1:8317
      # discovery_cache_seconds: 30
```

Restart CLIProxyAPI (e.g. `brew services restart cliproxyapi` on macOS).

---

## Connect Claude Code

```bash
claude mcp add --transport http --scope user cliproxy \
  http://127.0.0.1:8317/v0/management/mcp \
  --header "Authorization: Bearer YOUR_MANAGEMENT_KEY"
```

Verify:

```bash
claude mcp list
```

> **Need local HTTPS or a shorter `/mcp` path?**
> Put a lightweight local reverse proxy such as [Caddy](https://caddyserver.com/) in front of `127.0.0.1:8317` (e.g. `https://localhost:8417` with `tls internal`, `flush_interval -1`, rewriting `/mcp` → `/v0/management/mcp`).

---

## Development

```bash
make test          # Run unit tests
make build         # Compile shared library into dist/
make install-local # Build and install into ~/.cli-proxy-api/plugins/<GOOS>/<GOARCH>/
```

---

## Companion Suite

| Plugin | Role | Repository |
| :--- | :--- | :--- |
| **Smart Auto Router** | Quality-first multi-family router, cooldown circuit breaker & metrics | [cpa-plugin-smart-auto-router](https://github.com/girayk/cpa-plugin-smart-auto-router) |
| **LLM Council** | Karpathy-style 3-stage multi-model deliberation, debate roles & presets | [cpa-plugin-llm-council](https://github.com/girayk/cpa-plugin-llm-council) |
| **MCP Bridge** *(this repo)* | Native Streamable HTTP MCP server with fallback, compare & session handoffs | [cpa-plugin-mcp](https://github.com/girayk/cpa-plugin-mcp) |

## License

Licensed under the [MIT License](./LICENSE).
