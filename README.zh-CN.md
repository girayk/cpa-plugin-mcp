<div align="center">
  <img src="./logo.png" width="128" height="128" alt="MCP Bridge Logo" />
  <h1>MCP Bridge</h1>
  <p><strong>面向 CLIProxyAPI v8 的原生 Streamable HTTP MCP（JSON-RPC 2.0）服务端插件</strong></p>
  <p>直接在 <code>/v0/management/mcp</code> 暴露 CLIProxyAPI 模型、顺序回退、并行对比、可选配套插件与跨客户端会话交接——无需 Node.js、无需额外进程、无需额外端口。</p>

  <p>
    <a href="https://github.com/girayk/cpa-plugin-mcp/releases"><img src="https://img.shields.io/github/v/release/girayk/cpa-plugin-mcp?style=flat-square&color=10b981" alt="Release" /></a>
    <a href="./LICENSE"><img src="https://img.shields.io/badge/license-MIT-60a5fa?style=flat-square" alt="License: MIT" /></a>
    <img src="https://img.shields.io/badge/CLIProxyAPI-v8%20native-0f172a?style=flat-square" alt="CLIProxyAPI v8" />
    <img src="https://img.shields.io/badge/MCP-Streamable%20HTTP-2dd4bf?style=flat-square" alt="MCP Streamable HTTP" />
  </p>

  <p>
    <a href="./README.md">English</a> · <strong>简体中文</strong>
  </p>
  <p>
    <a href="#核心特性">核心特性</a> ·
    <a href="#mcp-工具最多-11-个">工具列表</a> ·
    <a href="#配套插件自动发现">自动发现</a> ·
    <a href="#会话交接桥接handoff">会话交接</a> ·
    <a href="#安装方式">安装方式</a> ·
    <a href="#连接-claude-code">连接指南</a> ·
    <a href="#配套插件套件">套件</a>
  </p>
</div>

---

将 **Claude Code**（或任何支持 Streamable HTTP 的 MCP 客户端）直接连接到 CLIProxyAPI，即可调用全部上游模型、执行顺序故障回退、并排对比模型输出、在 **PI-Desktop** 与 **Claude Code** 之间传递会话上下文，并可选联动 **[LLM Council](https://github.com/girayk/cpa-plugin-llm-council)** 与 **[Smart Auto Router](https://github.com/girayk/cpa-plugin-smart-auto-router)**。

## 原生 MCP 端点

```text
http://127.0.0.1:8317/v0/management/mcp
```

> **为什么是 `/v0/management/mcp` 而不是根路径 `/mcp`？**
> CLIProxyAPI 将所有插件 HTTP 路由统一挂载在 `/v0/management/` 下，并自动使用管理密钥（`Authorization: Bearer <key>`）鉴权。这样一切都在 `cliproxyapi` 进程内安全运行，无需开启第二个端口。

---

## 架构概览

```mermaid
flowchart LR
    CC["Claude Code / MCP 客户端"] -->|"Streamable HTTP (JSON-RPC 2.0)"| MCP["MCP Bridge (/v0/management/mcp)"]
    MCP -->|"host.model.execute"| CPA["CLIProxyAPI 上游模型"]
    MCP -.->|"可选 effective-config（仅回环）"| LC["LLM Council（配置与预设）"]
    MCP -.->|"可选 effective-config（仅回环）"| SAR["Smart Auto Router（虚拟模型）"]
    MCP <-->|"原子 JSON"| HF["Handoff 存储 (handoffs.json)"]
    PD["PI-Desktop / WebUI"] -.->|"Handoffs 标签页 / API"| HF
```

---

## 核心特性

- **完全进程内运行：** 作为 CLIProxyAPI v8 原生动态库加载，无需 Node.js、无需伴生进程、无需额外端口。
- **独立可用、零硬编码：** 即使未安装 `llm-council` 或 `smart-auto-router`，也能直接适配任意 CLIProxyAPI 模型目录。
- **配套插件自动发现：** 通过回环地址并发探测 `llm-council` 与 `smart-auto-router` 的 `effective-config`（默认缓存 30 秒）。未安装或已禁用的配套工具会自动从 `tools/list` 隐藏；已安装的预设（含自定义预设）会自动填充。
- **回退与并行对比：** `ask_with_fallback` 按顺序尝试模型列表并附带单次超时与尝试日志；`parallel_compare` 并发查询 2–6 个模型，返回耗时、成对 TF 余弦相似度及有界行级 diff。
- **跨端会话交接（Handoff）：** 通过 `0600` 权限原子 JSON 文件在 PI-Desktop、Claude Code 与 WebUI 之间共享结构化上下文，并支持一键生成可复制的 Markdown。
- **内置可视化面板：** 打开 `/v0/resource/plugins/mcp-bridge/config` 即可查看 **Overview**（连接命令与实时调用记录）、**Handoffs**（新建/查看/复制/删除）与 **Tools**（配套插件在线状态徽章与活跃工具表），自动同步宿主 Light/White/Dark 主题。

---

## MCP 工具（最多 11 个）

| 工具 | 分类 | 说明 | 默认 / 配套依赖 |
| :--- | :--- | :--- | :--- |
| **`list_models`** | 模型 | 列出 CLIProxyAPI 实时模型及已发现的配套虚拟模型（支持子串 `filter`）。 | 始终启用 |
| **`ask_council`** | 模型 | 调用 LLM Council（`mode: "full"` / `"fast"`）或任意已发现的 `preset`（如 `council-review`）。 | *可选：* `llm-council` |
| **`cross_review`** | 模型 | 跨家族对抗式代码、`git diff` 或架构评审，聚焦真实 Bug、安全与边界条件。 | `auto-review` *（或显式 `reviewer_model`）* |
| **`ask_smart_router`** | 模型 | 通过 Smart Auto Router 路由提示词（`mode: "auto"` / `"max"`），支持 `@tag` 覆盖。 | *可选：* `smart-auto-router` |
| **`ask_model`** | 模型 | 直接在进程内查询 CLIProxyAPI 中任意指定模型 ID。 | 始终启用 |
| **`ask_with_fallback`** | 对比 | 按顺序尝试 `models[]`（含单次超时），返回首个成功结果与 `attempts` 诊断信息。 | 始终启用 |
| **`parallel_compare`** | 对比 | 并发查询 2–6 个模型，返回耗时、`fastest_model`、`pairwise_similarity` 与有界 `line_diff`（最多 120 行）。 | 始终启用 |
| **`handoff_save`** | 交接 | 创建或更新结构化会话交接记录（`title`、`summary`、`decisions`、`next_steps`、`files`、`tags`、`context` 上限 64 KB）。 | 本地 JSON |
| **`handoff_get`** | 交接 | 按 `id`（或 `"latest"`，支持 `tag`/`source` 过滤）获取交接记录与可复制的 `markdown`。 | 本地 JSON |
| **`handoff_list`** | 交接 | 按更新时间倒序列出已保存的交接摘要（`tag`、`source`、`limit`）。 | 本地 JSON |
| **`handoff_delete`** | 交接 | 按 `id` 删除单条记录，或 `clear_all: true` 清空全部。 | 本地 JSON |

---

## 配套插件自动发现

- 并发探测 `/v0/management/plugins/llm-council/effective-config` 与 `/v0/management/plugins/smart-auto-router/effective-config`（超时 1.5 秒，缓存 30 秒）。
- **仅限回环安全约束：** `management_base_url` 严格仅允许 `127.0.0.1`、`localhost` 或 `::1` 的 `http`/`https` 地址，且禁用重定向；鉴权请求头绝不会发往外部主机或被存储。
- **不可达时 Fail-Open：** 仅当明确收到 HTTP `404`/`405`/`501` 或 `enabled: false` 时隐藏可选工具。若你使用自定义端口且未配置 `management_base_url`，工具会保持可见（`unknown` 状态，缓存 5 秒），并在模型缺失时返回清晰提示。
- **自定义别名与预设：** 在 `llm-council` 中重命名配置或新增预设（如 `council-security`）后，`ask_council` 会自动识别并更新。

---

## 会话交接桥接（Handoff）

- **原子持久化：** 通过临时文件 + 重命名写入 `~/.cli-proxy-api/plugin-data/mcp-bridge/handoffs.json`（权限 `0600`，默认最多保留 `50` 条；若无法获取主目录则自动回退为内存模式）。
- **管理 API**（需 `Authorization: Bearer <management-key>`）：
  - `GET /v0/management/plugins/mcp-bridge/status` — 配置、活跃会话、`companions`、`active_tools` 与调用历史（追加 `?refresh=1` 强制刷新配套缓存）。
  - `GET /v0/management/plugins/mcp-bridge/handoffs` — 列表（`?tag=`、`?source=`、`?limit=`）或单条（`?id=<id|latest>`）。
  - `POST /v0/management/plugins/mcp-bridge/handoffs` — 通过 JSON 创建或更新。
  - `DELETE /v0/management/plugins/mcp-bridge/handoffs` — 通过 `?id=<id>` 或 JSON（`{"id":"..."}` / `{"clear_all":true}`）删除。

---

## 安装方式

### 环境要求
- **CLIProxyAPI v8+**（需开启 `plugins.enabled: true`）
- 源码编译需 **Go 1.24+** 及 CGO 工具链（`clang` / `gcc`）

### 方式一：CLIProxyAPI 插件商店
在官方 [CLIProxyAPI Plugins Store](https://github.com/router-for-me/CLIProxyAPI-Plugins-Store) 中搜索 **MCP Bridge**（`mcp-bridge`）一键安装。

### 方式二：下载预编译二进制
前往 [Releases](https://github.com/girayk/cpa-plugin-mcp/releases) 下载对应系统与架构的压缩包（已提供全部 6 个平台及 `checksums.txt`：`darwin`、`linux`、`windows` × `amd64`、`arm64`），解压后放入：

```text
~/.cli-proxy-api/plugins/<GOOS>/<GOARCH>/
```

### 方式三：源码编译安装

```bash
git clone https://github.com/girayk/cpa-plugin-mcp.git
cd cpa-plugin-mcp
make install-local
```

### 在 `~/.cli-proxy-api/config.yaml` 中启用

```yaml
plugins:
  enabled: true
  configs:
    mcp-bridge:
      enabled: true
      # 可选：配套模型覆盖（以下为默认值）
      # council_model: council
      # council_fast_model: council-fast
      # smart_router_model: smart-auto
      # smart_max_model: auto-max
      # review_model: auto-review
      # 可选：会话交接存储设置
      # handoff_store_path: ~/.cli-proxy-api/plugin-data/mcp-bridge/handoffs.json
      # max_handoffs: 50
      # 可选：配套插件自动发现（仅回环地址）
      # management_base_url: http://127.0.0.1:8317
      # discovery_cache_seconds: 30
```

重启 CLIProxyAPI（macOS 示例：`brew services restart cliproxyapi`）。

---

## 连接 Claude Code

```bash
claude mcp add --transport http --scope user cliproxy \
  http://127.0.0.1:8317/v0/management/mcp \
  --header "Authorization: Bearer YOUR_MANAGEMENT_KEY"
```

验证连接：

```bash
claude mcp list
```

> **需要本地 HTTPS 或更短的 `/mcp` 路径？**
> 可在 `127.0.0.1:8317` 前部署轻量级反向代理（如 [Caddy](https://caddyserver.com/)，监听 `https://localhost:8417`，启用 `tls internal`、`flush_interval -1`，并将 `/mcp` 重写至 `/v0/management/mcp`）。

---

## 开发与测试

```bash
make test          # 运行单元测试
make build         # 编译动态库至 dist/
make install-local # 编译并安装到 ~/.cli-proxy-api/plugins/<GOOS>/<GOARCH>/
```

---

## 配套插件套件

| 插件 | 定位 | 仓库 |
| :--- | :--- | :--- |
| **Smart Auto Router** | 质量优先多家族智能路由、熔断冷却与指标监控 | [cpa-plugin-smart-auto-router](https://github.com/girayk/cpa-plugin-smart-auto-router) |
| **LLM Council** | Karpathy 风格三阶段多模型委员会、辩论角色与预设 | [cpa-plugin-llm-council](https://github.com/girayk/cpa-plugin-llm-council) |
| **MCP Bridge** *（当前仓库）* | 原生 Streamable HTTP MCP 服务端、回退对比与跨端交接 | [cpa-plugin-mcp](https://github.com/girayk/cpa-plugin-mcp) |

## 开源协议

基于 [MIT License](./LICENSE) 开源。
