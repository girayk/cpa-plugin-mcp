# cpa-plugin-mcp

A native **CLIProxyAPI v8** dynamic library plugin that exposes a **Streamable HTTP Model Context Protocol (MCP)** endpoint directly inside CLIProxyAPI on port `8317` — **zero Node.js, zero extra processes, zero extra ports**.

Connect **Claude Code** (or any Streamable HTTP MCP client) directly to CLIProxyAPI to call **[LLM Council](https://github.com/girayk/cpa-plugin-llm-council)**, **[Smart Auto Router](https://github.com/girayk/cpa-plugin-smart-auto-router)**, cross-family reviews, and every upstream model (Gemini, GPT/Codex, Qwen, DeepSeek, etc.) completely in-process.

---

## Native MCP Endpoint

```text
http://127.0.0.1:8317/v0/management/mcp
```

> **Why `/v0/management/mcp` instead of root `/mcp`?**
> CLIProxyAPI's plugin host mounts all plugin HTTP routes under `/v0/management/` (and protects them with your CLIProxyAPI management key automatically). This keeps the endpoint authenticated and running natively inside `cliproxyapi` without opening a second port.

---

## Exposed MCP Tools

| Tool | Description | Default Model |
| :--- | :--- | :--- |
| **`list_models`** | List all live models registered in CLIProxyAPI (with optional substring filter). | `host.auth.models` |
| **`ask_council`** | Consult the 3-stage Karpathy LLM Council (`mode: "full"`) or 2-stage fast council (`mode: "fast"`). | `council` / `council-fast` |
| **`cross_review`** | Adversarial second-family code, `git diff`, or architecture review focusing on real bugs, security, and edge cases. | `auto-review` *(or `reviewer_model`)* |
| **`ask_smart_router`** | Route prompts through Smart Auto Router (`mode: "auto"` / `"max"`) with optional `@neon`, `@codex`, `@xhigh` overrides. | `smart-auto` / `auto-max` |
| **`ask_model`** | Directly query any specific model ID in CLIProxyAPI in-process. | *Explicit `model` arg* |

---

## Installation

### Option 1: Prebuilt Release Binary
Download the zip for your OS/architecture from [Releases](https://github.com/girayk/cpa-plugin-mcp/releases) and copy the library into `~/.cli-proxy-api/plugins/<GOOS>/<GOARCH>/`.

### Option 2: Build & Install from Source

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
```

Restart CLIProxyAPI (e.g. `brew services restart cliproxyapi`).

---

## Connect Claude Code (One Command)

```bash
claude mcp add --transport http --scope user cliproxy \
  http://127.0.0.1:8317/v0/management/mcp \
  --header "Authorization: Bearer YOUR_MANAGEMENT_KEY"
```

Verify connection:

```bash
claude mcp list
```

You can also open the **MCP Bridge** panel in CLIProxyAPI's Management UI (`/v0/resource/plugins/mcp-bridge/config`) to copy the exact command and monitor live MCP tool calls.

---

## License

Licensed under the [MIT License](LICENSE).
