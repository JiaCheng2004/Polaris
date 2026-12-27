<div align="center">

<img src="./docs/assets/banner.svg" alt="Polaris：一个 API，一个密钥，多家 AI 供应商" width="100%">

[![Release](https://img.shields.io/github/v/release/JiaCheng2004/Polaris?style=flat-square&color=1f64ae&label=release)](https://github.com/JiaCheng2004/Polaris/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/JiaCheng2004/Polaris/ci.yml?branch=main&style=flat-square&label=CI)](https://github.com/JiaCheng2004/Polaris/actions/workflows/ci.yml)
[![npm](https://img.shields.io/npm/v/%40jiacheng2004%2Fpolaris?style=flat-square&color=1f64ae)](https://www.npmjs.com/package/@jiacheng2004/polaris)
[![Go reference](https://img.shields.io/badge/go-reference-00ADD8?style=flat-square&logo=go&logoColor=white)](https://pkg.go.dev/github.com/JiaCheng2004/Polaris/pkg/client)
[![License](https://img.shields.io/badge/license-Apache--2.0-F97316?style=flat-square)](./LICENSE)

[快速开始](#快速开始) · [主要功能](#主要功能) · [供应商](#供应商) · [生产环境](#生产环境) · [文档网站](https://jiacheng2004.github.io/Polaris/) · [English](./README.md)

</div>

Polaris 是部署在你自己环境中的 AI 网关，连接你的应用与各家 AI 供应商。应用只需要一个 API 和一个密钥。
Polaris 保管各供应商的密钥、选择模型、在模型失败时切换到备用模型、让每个项目不超出自己的预算，
并记录每个请求的费用。

```mermaid
flowchart LR
    apps["你的应用：<br/>新代码、OpenAI 和<br/>Anthropic 的 SDK、<br/>Claude Code"]
    subgraph polaris [Polaris]
        direction TB
        key["检查密钥和权限"] --> rails["执行护栏"]
        rails --> money["在预算中预留费用"]
        money --> ask["调用模型或备用模型"]
        ask --> book["记录实际费用"]
    end
    providers["17 家 AI 供应商：<br/>OpenAI、Anthropic、<br/>Google、Mistral、<br/>Ollama 等"]
    apps -- "一个 API，<br/>一个密钥" --> polaris
    polaris -- "供应商的密钥" --> providers
```

> [!IMPORTANT]
> **v0.1.0 是第一个正式版本。** 网关、接口契约和客户端已经完成并经过测试，但供应商部分还没有得到证实：
> 适配器只用模拟的供应商测试过，还没有人留下用真实 API 运行这个版本的记录。请先用你自己的密钥试用你需要的模型。
> 在你[明确接受这一点](./docs/PROVIDERS.md#runtime-gate)之前，生产环境的网关会拒绝所有供应商。
> [项目状态](./docs/PROJECT_STATUS.md)说明了哪些内容经过了测试。文档正文目前只有英文版。

## 主要功能

| 功能 | 说明 |
| --- | --- |
| **一个 API** | 对话、向量、图片、视频、语音合成、转写、实时音频和文件，对接 17 家[供应商](#供应商) |
| **现有客户端** | OpenAI 和 Anthropic 的 SDK 以及 Claude Code 只需更换[地址和密钥](./docs/INTEGRATION_RECIPES.md) |
| **不会静默丢弃内容** | 如果模型或某种格式无法表达请求的要求，Polaris 会拒绝该请求，并列出所有不支持的部分 |
| **硬预算** | 在调用供应商之前，先在 PostgreSQL 中预留费用，所以即使有大量并发请求和多个网关实例，限额依然有效 |
| **项目隔离** | 每个项目有自己的密钥、权限、预算、文件、用量报告和审计记录 |
| **可靠性** | 备用模型、熔断、过载保护，以及一个请求所有尝试共用的上限。已经产生效果的请求不会重复执行 |
| **[护栏](./docs/GUARDRAILS.md)** | 对个人信息、凭据、指定词语和提示词注入进行报告、遮盖或拦截 |
| **运维** | Prometheus 指标、OpenTelemetry 链路追踪、结构化日志、无需重启即可重新加载的配置，以及可选的[控制台](./docs/CONSOLE.md) |

Polaris 不是 Agent 框架、知识库或模型托管服务，边界见[产品范围](./docs/PRODUCT_SCOPE.md)。

## 快速开始

你需要 OpenAI 或 Anthropic 的密钥。有三种启动方式：

**使用 Docker**

```bash
export OPENAI_API_KEY='<key>' # 或 ANTHROPIC_API_KEY
docker run --rm -p 127.0.0.1:8080:8080 -e OPENAI_API_KEY -e ANTHROPIC_API_KEY \
  ghcr.io/jiacheng2004/polaris:0.1.0
```

**使用编译好的程序**，这里以 Apple 芯片的 Mac 为例。[发布页面](https://github.com/JiaCheng2004/Polaris/releases)
还有 Linux、Intel 芯片的 Mac 和 Windows 的压缩包。

```bash
mkdir polaris && cd polaris
curl -L https://github.com/JiaCheng2004/Polaris/releases/download/v0.1.0/polaris_0.1.0_darwin_arm64.tar.gz | tar -xz
OPENAI_API_KEY='<key>' ./polaris
```

**从源代码运行**，需要 Go 1.27

```bash
git clone https://github.com/JiaCheng2004/Polaris.git && cd Polaris
OPENAI_API_KEY='<key>' make run
```

三种方式都会在 `http://127.0.0.1:8080` 启动一个使用 SQLite、没有身份认证的网关。它只适合在你自己的电脑上试用，
不要暴露到网络。发一个请求试试：

```bash
curl http://127.0.0.1:8080/v1/interactions \
  -H 'Content-Type: application/json' \
  -d '{
    "protocol_version": "v1",
    "model": "default-chat",
    "input": [{
      "id": "message_1",
      "type": "message",
      "message": {"role": "user", "content": [{"type": "input_text", "text": "你好！"}]}
    }],
    "output": {"modalities": ["text"], "text": {"format": "text"}}
  }'
```

`default-chat` 是一个 OpenAI 模型的别名。如果你用的是 Anthropic 的密钥，请改用 `anthropic/claude-sonnet-5-6`。
`GET /v1/models` 会列出所有可用模型；加上请求头 `Accept: text/event-stream` 即可流式返回。

你也可以继续使用现有的客户端。下面是用 OpenAI 的 SDK 调用 Claude：

```python
from openai import OpenAI

client = OpenAI(base_url="http://127.0.0.1:8080/v1", api_key="unused")  # 这个网关不需要密钥
answer = client.chat.completions.create(
    model="anthropic/claude-sonnet-5-6",
    messages=[{"role": "user", "content": "你好！"}],
)
print(answer.choices[0].message.content)
```

### 项目、密钥和预算

这些功能需要更多服务。克隆仓库，把 `.env.example` 复制为 `.env` 并填入供应商的密钥，然后启动开发环境。
它用 PostgreSQL、Valkey、S3、Prometheus 和 Grafana 运行生产配置，下面的命令还会启动控制台：

```bash
COMPOSE_PROFILES=console ./scripts/stack.sh up dev
./scripts/stack.sh bootstrap dev
```

第二条命令创建一个项目，并把它的第一个 API 密钥写入 `tmp/bootstrap/project-admin.json`。
用这个密钥打开控制台 `http://localhost:5173`：

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/console-overview-dark.png">
  <img src="./docs/assets/console-overview-light.png" alt="控制台的概览页面，数据为示例：最近 14 天的请求数、Token 数、费用、错误率，以及费用最高的模型">
</picture>

<p align="center"><sub>控制台，图中为示例数据</sub></p>

## 供应商

| 功能 | 供应商 |
| --- | --- |
| 对话 | OpenAI、Anthropic、Google Gemini、xAI、DeepSeek、Mistral、Groq、Together、Fireworks、OpenRouter、NVIDIA NIM、Amazon Bedrock、通义千问、字节跳动，以及通过 Ollama 运行的本地模型 |
| 向量 | OpenAI、Google Gemini、Amazon Bedrock、NVIDIA NIM |
| 图片 | OpenAI、Google Gemini、字节跳动、通义千问 |
| 视频 | Google Vertex AI、字节跳动、Replicate |
| 语音合成 | 字节跳动 |
| 转写 | OpenAI、字节跳动 |
| 实时音频 | OpenAI、字节跳动 |

所需的凭据、各家的特点，以及在生产环境中允许使用的功能，见[供应商](./docs/PROVIDERS.md)。

## 生产环境

```mermaid
flowchart LR
    apps["应用"] --> tls["TLS 代理"] --> polaris["Polaris<br/>一个或多个实例"] --> providers["AI 供应商"]
    polaris --> pg[("PostgreSQL<br/>所有必须<br/>准确的数据")]
    polaris --> valkey[("Valkey<br/>限流和缓存")]
    polaris --> s3[("S3<br/>文件内容")]
```

1. 复制并修改 [`config/polaris.example.yaml`](./config/polaris.example.yaml)。
   [配置文档](./docs/CONFIGURATION.md)说明了每一项设置。
2. 用 `polaris --migrate` 在 PostgreSQL 16 或更高版本中建表，再用
   [`polaris --bootstrap-project-admin`](./docs/AUTHENTICATION.md#the-first-administrator) 创建第一个项目。
3. 决定你愿意在没有认证记录的情况下接受[哪些供应商和功能](./docs/PROVIDERS.md#runtime-gate)。
4. 在公开地址前面放置一个 TLS 代理。就绪检查和指标使用单独的内部地址。

> [!TIP]
> 所有压缩包和镜像都带有签名，并由公开的工作流从对应标签的源代码构建。安装之前请先
> [验证版本](./docs/RELEASE_RUNBOOK.md#verify-a-release)。

## 客户端

| 用途 | 安装方式 |
| --- | --- |
| [TypeScript](./sdk/typescript/README.md)，用于 Node.js 和浏览器 | `npm install @jiacheng2004/polaris` |
| [Go](https://pkg.go.dev/github.com/JiaCheng2004/Polaris/pkg/client) | `go get github.com/JiaCheng2004/Polaris/pkg/client@v0.1.0` |
| Python 和其他语言 | OpenAI 和 Anthropic 的 SDK，只需[更换地址](./docs/INTEGRATION_RECIPES.md) |

[`examples`](./examples/README.md) 中有 curl、Go 和 TypeScript 的示例程序。

## 文档

[文档网站](https://jiacheng2004.github.io/Polaris/)包含所有页面，并支持搜索。

| 页面 | 内容 |
| --- | --- |
| [API 说明](./docs/API_REFERENCE.md)、[OpenAPI](./spec/openapi/polaris.v1.yaml)、[AsyncAPI](./spec/asyncapi/polaris.v1.yaml) | 请求、响应和事件的格式 |
| [集成示例](./docs/INTEGRATION_RECIPES.md) | 如何配合现有 SDK、Claude Code 或 Ollama 使用 |
| [配置](./docs/CONFIGURATION.md)、[身份认证](./docs/AUTHENTICATION.md) | 如何部署，谁可以做什么 |
| [供应商](./docs/PROVIDERS.md)、[价格](./docs/PRICING.md) | 每家供应商支持什么，费用如何计算 |
| [架构](./docs/ARCHITECTURE.md)、[决策记录](./docs/adr/README.md) | 如何实现，以及为什么这样设计 |
| [更新日志](./CHANGELOG.md)、[项目状态](./docs/PROJECT_STATUS.md) | 有哪些变化，以及已知的限制 |
| [贡献指南](./docs/CONTRIBUTING.md) | 如何修改代码 |

## 帮助与许可证

提问方式见 [SUPPORT.md](./SUPPORT.md)。安全漏洞请按照 [SECURITY.md](./SECURITY.md) 私下报告。

Polaris 使用 [Apache-2.0](./LICENSE) 许可证。[`NOTICE`](./NOTICE) 和 [`LICENSES`](./LICENSES) 列出了其中包含的他人作品。
