# netops

`patrol.ReviewCommand` 和 `patrol.ReviewOperation` 复用领域只读来源。来源先执行原授权和范围校验，再按稳定对象、规则、区域和实采时钟投影。配置、运行、业务结果分别判定。未提供完整的同目标端到端证据时，业务保留 `not_verified`。内部身份和核验字段不进入旧版巡检输出。

### 巡检到交接

省略范围时按默认值读取。明确给出的环境、模块、区域、工单、对象、规则、固定批次与游标不得为空。固定批次成对提供，缺少一轮时保留最近可核验观测和缺口。

在 `patrol` 和 `review` 的 JSON 中，用 `result.handoffs` 关联可见行和复核动作。每条的 `item_index` 指向本页 `result.items`，`action_index` 指向外层 `next_actions`，均从零开始。模式 `fixed` 表示原两批，`latest` 表示另查同一对象的近期观测。没有映射的行不能凭位置猜测动作。巡检每页最多给出十个固定复核动作，保留领域的 `next_action` 和原生证据下钻。

`netops review --case dns` 只查该工单的授权来源。工单与 `--module`、`--fabric`、`--before`、`--after` 互斥。只复核指定对象时可重复使用 `--pin '模块=前批,后批,对象标识[,basis]'`，最多六个。对象标识为原复核动作中的 64 位小写十六进制 `subject_key`。MCP 使用数组 `pins`。不要手工构造标识或跨身份传递。

BAM 和 Firemon 的固定复核动作会在可核验时携带 `basis`。原观测和判定条件均匹配时标记 `matched_conditions`。若条件不符，保留 `review_basis_changed` 缺口并停止，不能自动去掉依据重试。旧请求和主动按当前条件重评的结果显示 `current_conditions`。判定依据仅用于一致性核对，不能授权读取，也不能让过期证据恢复有效。

网络运维工具的厂商无关内核：设备清单、配置解析、批量采集与缓存、配置备份与比对、合规检查、受控变更（规划、审批、分波下发、健康门禁、回滚）。

`fabric`（数据中心）与 `wireless`（无线控制器）等工具在其上实现领域模型、厂商语法和规则目录。设备交互由 [net-connector](https://github.com/gatework/net-connector) 实现 `ops` 端口，netops 本身不依赖它。

当前模块路径为 `github.com/gatework/netops/v2`。托管入口升级请阅读 [目录布局 v4](docs/layout-v4.md)、[CLI 与 MCP 的 JSON 契约](docs/operation-v2.md)和[六仓迁移清单](docs/consumer-migration.md)。

开发网络运维命令行工具时，请遵循[运维 CLI 契约](docs/cli-contract.md)。

接入固定批次、模型分页或只读刷新时，参见[公共回放契约与验收](docs/mcp-readiness.md)。

## 包

| 能力 | 包 | 说明 |
|---|---|---|
| 基础 | `secret` `failure` `evidence` | 不可打印的秘密；稳定失败码；证据状态、来源、覆盖度、显式字段指纹 |
| 整数和地址集合 | `set` `set/ipset` | [闭区间、CIDR、覆盖和缺口](set/README.md)，[不可变值与 Builder 迁移](set/MIGRATION.md) |
| 设备清单 | `device` `inventory` | 统一设备身份、去重校验的清单、选择器语法；静态 YAML 与 Netdisco 来源 |
| 配置解析 | `parse` `config` | 行索引、未解析行记账、字段/定宽表/缩进树；配置方言、规范化与摘要、秘密遮蔽 |
| 批量采集 | `capture` `batch` `store/snapshot` | 原始回显模型；有界并发与完整账目；快照目录 |
| 拓扑与描述 | `neighbor` `iface` `describe` | 邻居模型、接口名规则与描述审计，模板和命令由消费方注入 |
| 设备事实 | `facts` | 通用解析与清单比对，平台规程由 `net-connector/profiles` 提供 |
| 缓存管理 | `cache` `ops.Read` `ops.Refresh` | 按维度 TTL、按需联机、离线回放、失败退避与逐命令取数回执 |
| 差异比对 | `diff` `drift` | 有界行级 diff 与统一格式、配置块结构 diff；语义偏差与共识 |
| 配置管理 | `store/archive` `baseline` `ops.Backup` `ops.Compare` `ops.Compliance` | 内容寻址版本库；分层基线与文本合规 |
| 值班交接 | `patrol` | 回放常规巡检或指定批次，分别展示采集覆盖、评估范围、参考清单与只读复核操作 |
| 巡检 | `assess` `health` | 规则引擎与类型化参数；健康快照、门禁与评级 |
| 变更管理 | `change` `governance` `rollout` `store/journal` | 不可变计划与防篡改信封；窗口、封网、审批；分波与反亲和；审计 |
| 批量下发 | `apply` `ops.Deploy` `ops.Rollback` | 分波、现场复核、门禁、保存。恢复操作独立审批与执行 |
| 工具装配 | `credential` `bootstrap` `term` | 凭据提供者；配置发现与 .env；退出码、表格、确认、JSON、中文文案 |
| 事件与告警 | `event` `notify` | 运维事件模型（内容派生 ID、过滤路由）；JSONL 文件、HMAC 签名 Webhook、终端投递 |
| 作业调度 | `job` `store/runs` | `@every`/`@daily`/5 段 cron（显式时区）；不重叠、不补跑；运行历史 |
| 设备租约 | `lease` `store/lease` | 跨工具、跨进程的设备变更互斥；TTL 过期接管；冲突报告持有者 |
| 软件生命周期 | `lifecycle` | 多厂商版本比较；目标/最低/禁用版本与 EOS/EOL 策略；转为发现 |
| 权限 | `authz` | 角色、权限、按设备选择器的作用域；拒绝时给出原因 |
| 报表 | `report` `report/render` | 文档模型与文本、Markdown、CSV、JSON 输出 |
| 会话录像 | `store/recording` | 持久化连接器已脱敏的会话流，须显式启用 |
| 带外变更检测 | `ops.CheckSync` | 运行配置与版本库最新版本比较（只读），不一致时发布事件 |

`ops.Read` 按设备分组交付查询所需的回显。`RefreshRequest.Probes` 声明允许向设备发送的命令。工具还可用 `ReadProbes` 声明能从本地缓存解析的完整命令集合。例如，软件资产查询可以复用已有的版本回显，即使当前采集策略关闭了版本探针。

动态探针 `PlannedProbes` 在会话中发现后续命令。需要离线复用时，调用方应通过 `ReadProbes` 提供完整、可信的静态命令集合，例如展开后的 `ops.CommandSet`。没有该集合时，Auto 遵守权限、预算和失败退避，重新发现依赖。Offline 只展示已知命令的证据并标记不完整，不会触发会话。缓存中的命令文本不会变成下发清单。

平台能力（事件、调度、租约、生命周期、权限、报表）的设计与商用产品对照见 [docs/design-platform.md](docs/design-platform.md)。

## 常规巡检选批

`patrol.SelectRounds(ctx, query, limit)` 仅读取本地巡检回执并核验 SQLite 中的成员、维度、采集来源和时间，按新到旧返回最多 `limit` 轮已核验记录，`limit` 取 2 至 5。调用方提供已解析的环境、模块、目录、数据库路径、配置和当前时间。设备授权受限时需要先确认全环境授权才能使用 `patrol.WithFullSchedule`。结果包含内部路径和批次引用，CLI 与 MCP 应按业务权限投影。

自动选批要求任务、范围、成员和维度一致，采集时间严格递进。swtele 的态势查询仅使用 `runtime`，原有 `patrol` 命令保留其他任务类别的回退规则。最近两轮可比时，`Selection.Query` 中的 `Before` 和 `After` 是业务批次 ID。否则两项留空并报告 `regular_pair_unverified`，仅有一轮时仍可读取 `Rounds[0]`。失败、复用或中断会截断 `Rounds[:Continuous]` 的连续趋势窗口，保留可比的两轮及缺口。显式指定两个不同批次时原样返回这对 ID，`Scheduled` 为假，由业务侧核验授权、批次和可比性。

## 巡检事件与跨域读取

`netops.patrol` 与 `wireless.patrol` 的 v2 结果在符合条件的原始条目上增加 `event`。其他巡检提供方保持 v1。调用方可以用 `event.ref` 跨轮次重查同一环境、规则与稳定对象。关联组引用只用于一次批次，重查时沿用范围、数据源和批次。缺少引用、没有命中、证据中断都不能推出恢复。

- 领域提供方核实对象以后填写 `patrol.Item.Correlation`。原始身份仅供本次内存关联，禁止用显示名称或用户输入作为稳定键。没有足够证据时保留原始条目。
- 总览先按请求授权，再核验常规回执。`Report.Link` 只能用同一请求中已获准的轮次。关联在筛选和分页前完成，按最早观测起算五分钟，避免用一串相邻时间将不同事件合并。
- 只有已保存的评估和常规调度证据使用 `saved`。临时分析使用 `preview`。查询不新增持久化记录。重放受原评估和回执保留期约束。
- 组合诊断通过 `operator.WithDiagnosisAccess` 绑定当前请求允许的额外读取。默认不开放账号解析、地址登记或策略快照。嵌套授权只能缩小范围，不能以用户参数提升权限。

## 规划与执行

组合根显式登记意图类型。下例中 `Model` 和 `Intent` 来自消费方，`fingerprint` 计算模型指纹。

```go
codec, err := change.NewCodec(fingerprint, change.DecodeAs[Model, *Intent]("site.update"))
if err != nil {
	return err
}
plan, err := codec.NewPlan(meta, dev, running, intent)
if err != nil {
	return err
}
envelope, err := plan.Envelope()
if err != nil {
	return err
}
return journal.SavePlan(ctx, envelope, actor)
```

审批绑定 `request.ChangeSet()`。未附带保存时等价于 `ops.ChangeSet(plans)`。附带保存时按[保存审批规程](docs/reviewed-save.md)使用 `journal.ApproveSaveSet`。执行时用 `codec.Decode` 读取已审阅信封，将授权、治理、租约、执行日志和设备端口传入 `ops.Deploy`。结果不确定时停止写入，按[恢复流程](docs/v2.md)核对现场。可运行示例见 [change 测试](change/change_test.go)。

## 测试

- `make check` 执行格式、依赖、静态检查、架构约束、随机顺序竞态测试与漏洞扫描。
- `make fuzz` 覆盖区间集合、解析器、方言、差异、选择器、计划、策略和调度。
- `make check-consumers` 默认在临时工作区检查四个基础库。设置 `GATEWORK_CONSUMERS_DIR` 后可联验六个业务仓及两个入口。详见[切换手册](docs/v2.md)。

## 文档

[固定批次、证据重建和调用限额](docs/mcp-readiness.md) · [docs/design.md](docs/design.md) · [docs/adr/0001-netops-kernel.md](docs/adr/0001-netops-kernel.md) · [GLOSSARY.md](GLOSSARY.md) · [CHANGELOG.md](CHANGELOG.md)

## 多个工具共用设备环境

先运行 `netops settings init --environment lab`，将网络环境保存为 `~/.gatework/environments/lab/config/environment.yml`。清单、凭据文件和 SSH 主机密钥文件的相对路径均从这个目录解析。

```yaml
inventory: lab-inventory.yml
env_file: ../secrets/devices.env
freshness: {running_config: 24h}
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

支持环境读取的命令优先使用 `--environment lab`，其次使用 `GATEWORK_ENVIRONMENT`、根配置的 `default_environment` 和 `default`。用 `netops settings paths --json` 核对各用途路径。目录规范、变更记录、轮转日志与历史处理见[布局 v4](docs/layout-v4.md)。

例如，`wireless summary --environment lab --select site=lab --offline` 从该环境的缓存读取控制器证据。布局 v4 首次使用需要重新采集，旧版私有数据只用旧版工具查看。
