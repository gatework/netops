# netops

网络运维工具的厂商无关内核：设备清单、配置解析、批量采集与缓存、配置备份与比对、合规检查、受控变更（规划、审批、分波下发、健康门禁、回滚）。

`fabric`（数据中心）与 `wireless`（无线控制器）等工具在其上实现领域模型、厂商语法和规则目录。设备交互由 [net-connector](https://github.com/gatework/net-connector) 实现 `ops` 端口，netops 本身不依赖它。

开发网络运维命令行工具时，请遵循[运维 CLI 契约](docs/cli-contract.md)。

## 包

| 能力 | 包 | 说明 |
|---|---|---|
| 基础 | `secret` `failure` `evidence` | 不可打印的秘密；稳定失败码；证据状态、来源、覆盖度、显式字段指纹 |
| 整数和地址集合 | `set` `set/ipset` | [闭区间、CIDR、覆盖和缺口](set/README.md)，[不可变值与 Builder 迁移](set/MIGRATION.md) |
| 设备清单 | `device` `inventory` | 统一设备身份、去重校验的清单、选择器语法；静态 YAML 与 Netdisco 来源 |
| 配置解析 | `parse` `config` | 行索引、未解析行记账、字段/定宽表/缩进树；配置方言、规范化与摘要、秘密遮蔽 |
| 批量采集 | `capture` `batch` `store/snapshot` | 原始回显模型；有界并发与完整账目；快照目录 |
| 拓扑与描述 | `neighbor` `iface` `describe` | LLDP/CDP 邻居解析；接口名规范化；描述审计与可回滚变更 |
| 设备事实 | `facts` | 型号、序列号、版本、运行时间解析（7 个平台），与清单记录比对 |
| 缓存管理 | `cache` `ops.Read` `ops.Refresh` | 按维度 TTL、按需联机、离线回放、失败退避与逐命令取数回执 |
| 差异比对 | `diff` `drift` | 有界行级 diff 与统一格式、配置块结构 diff；语义偏差与共识 |
| 配置管理 | `store/archive` `baseline` `ops.Backup` `ops.Compare` `ops.Compliance` | 内容寻址版本库；分层基线与文本合规 |
| 巡检 | `assess` `health` | 规则引擎与类型化参数；健康快照、门禁与评级 |
| 变更管理 | `change` `governance` `rollout` `store/journal` | 不可变计划与防篡改信封；窗口、封网、审批；分波与反亲和；审计 |
| 批量下发 | `apply` `ops.Deploy` `ops.Rollback` | 单设备执行状态机；治理→分波→单会话（健康、检查点、执行、门禁、回滚、保存） |
| 工具装配 | `credential` `bootstrap` `term` | 凭据提供者；配置发现与 .env；退出码、表格、确认、JSON、中文文案 |
| 事件与告警 | `event` `notify` | 运维事件模型（内容派生 ID、过滤路由）；JSONL 文件、HMAC 签名 Webhook、终端投递 |
| 作业调度 | `job` `store/runs` | `@every`/`@daily`/5 段 cron（显式时区）；不重叠、不补跑；运行历史 |
| 设备租约 | `lease` `store/lease` | 跨工具、跨进程的设备变更互斥；TTL 过期接管；冲突报告持有者 |
| 软件生命周期 | `lifecycle` | 多厂商版本比较；目标/最低/禁用版本与 EOS/EOL 策略；转为发现 |
| 权限 | `authz` | 角色、权限、按设备选择器的作用域；拒绝时给出原因 |
| 报表 | `report` | 统一文档模型；文本、Markdown、CSV（防公式注入）、JSON |
| 带外变更检测 | `ops.CheckSync` | 运行配置与版本库最新版本比较（只读），不一致时发布事件 |

`ops.Read` 按设备分组交付查询所需的回显。`RefreshRequest.Probes` 声明允许向设备发送的命令。工具还可用 `ReadProbes` 声明能从本地缓存解析的完整命令集合。例如，软件资产查询可以复用已有的版本回显，即使当前采集策略关闭了版本探针。

平台能力（事件、调度、租约、生命周期、权限、报表）的设计与商用产品对照见 [docs/design-platform.md](docs/design-platform.md)。

## 最小用法

```go
plan, err := change.NewPlan(meta, dev, running, myChange, fingerprint)
rep, err := ops.Deploy(ctx, ops.DeployRequest[Model]{
	Plans: []*change.Plan[Model]{plan}, Dialer: dialer.Port(), Read: readModel,
	Journal: func(p *change.Plan[Model]) apply.Journal { return j.Execution(p.Meta().ID, p.Target().ID) },
	Strategy: rollout.Strategy{Canary: 1}, Mode: apply.ModeExecute, Save: true,
})
```

每个公开包都有可运行的 `Example*` 测试。

## 测试

- `make check`：格式、vet、lint、架构、`go test -race`、漏洞扫描。单元测试不连网、不连设备；工作流测试使用 `internal/fake` 的内存设备。
- `make fuzz`：解析器、方言、diff、选择器、计划信封与策略解码的模糊测试。
- 真实设备验证在消费模块中显式启用（如 `wireless` 的 `make corpus`）。

## 文档

[docs/design.md](docs/design.md) · [docs/adr/0001-netops-kernel.md](docs/adr/0001-netops-kernel.md) · [GLOSSARY.md](GLOSSARY.md) · [CHANGELOG.md](CHANGELOG.md)

## 多个工具共用设备环境

将网络环境保存为 `~/.gatework/environments/lab.yml`。清单、凭据文件和 SSH 主机密钥文件的相对路径均从这个目录解析。

```yaml
inventory: lab-inventory.yml
env_file: lab.env
config_ttl: 24h
ssh:
  known_hosts: lab-known-hosts
  port: 22
  login_timeout: 30s
  command_timeout: 2m
```

在 `lab-inventory.yml` 中为每台设备指定稳定的 ID、管理地址和连接平台。重复的 ID 或地址会使清单加载失败。

```yaml
devices:
  - {id: leaf1, mgmt: 192.0.2.11, platform: cisco_nxos, site: lab}
  - {id: ac1, mgmt: 192.0.2.12, platform: h3c_wireless, site: lab}
```

支持环境读取的命令优先使用 `--environment lab`，其次使用 `GATEWORK_ENVIRONMENT`、工具设置中的 `environment` 和已存在的 `default.yml`。环境中的活动证据位于 `~/.local/share/gatework/environments/lab/cache/`，固定快照位于同一环境的 `snapshots/`。用 `settings show --json` 核对生效路径。

例如，`wireless summary --environment lab --select site=lab --offline` 从该环境的缓存读取控制器证据。`wireless cache import DIR --environment lab --offline --dry-run` 可以在写入前查看旧快照的导入范围。
