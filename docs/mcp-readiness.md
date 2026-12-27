# 固定批次与只读刷新

操作结果、权限和脚本迁移见 [CLI 与 MCP 操作结果 v2](operation-v2.md)。接入业务仓前请核对[迁移清单](consumer-migration.md)。

## 责任分工

| 包 | 公开能力 | 必须保持的条件 |
|---|---|---|
| `device`、`cache` | 选择器、逻辑视图、来源与回执 | 选择器中的空子句无效。单命令维度用 `DimensionReceipt.MatchesCommand` 核对来源、时刻、摘要格式，另查状态和命令失败 |
| `evidence` | `ObservePublications`、`TrackCollection` | 在事务提交后通知。嵌套观察者保留上层进度。不同 ID 不能合并成一个成功回执 |
| `store/environment` | `ListBatches`、`ListMembers`、`PinnedMember` | 在同一稳定读内校验私有标记、环境、模块和批次。读取历史设备身份，拒绝混入当下清单。原始命令与主体仅在内部使用 |
| `operator` | 操作注册、权限、输入和返回值契约 | 在边界处调用 `Registry.Call`。直接调用处理函数不构成授权。禁止向客户端拼接底层错误 |
| `operator/replay` | `Operations`、`Model`、`Request.Select`、`Page.Add`、`Paginate` | 统一环境解析、分页、回执筛选、证据定位和后续查询。解析器由提供者注入，内核不识别具体厂商或业务表 |
| `operator/replay/replaytest` | 合成批次、目录访问、隔离与损坏回执测试 | 仅供消费方测试。修改进程环境的用例不可并行 |

## 接入步骤

1. 先注册本域的 `collect`，要求仅操作清单目标，接受 `select`、`exclude`、`max-age`。环境绑定版本自行固定环境。采集后写入环境库并由存储层发出本模块 `collection_id`。
2. 在声明托管权限前追加 `replay.Operations` 和一个有明确表名枚举的 `replay.Model`。首项为默认表。模型只读取已验证的 `Request.Member`，必要时按 `Request.Ref` 加载同一批次的私有领域评估。不要在解码回调中修改成员或回执。
3. 在领域内选择允许的命令、核实维度和平台，调用 `Request.Select` 获取原始序号对应的证据 ID。仅输出审阅过的字段。大型表在稳定遍历时通过 `Page.Add` 计数和截页。不要混用按行过滤前后的总数。
4. 通过 `Page.Gaps` 返回稳定代码。缺失、失败、回退、重复或时间不可信均不能推导健康结论。总数是可投影行数，设备自身声明的总数须由领域校验。解码大表时检查取消。
5. 对照开放和环境绑定两套目录测试授权与结果。核对修改后的下游访问指纹，只更新审阅通过的条目。

## 运行边界

批次列表按完成时刻排序，无完成时刻使用开始时刻，再按 ID 降序。使用 `next_before` 继续浏览。成员按设备键升序，成员和模型通过 `next_offset` 翻页。默认 50，最大 100。新索引在首次打开私有写库时添加，历史只读文件无需先改写。

固定 ID 不可用时返回 `partial`，数据库在查询中变化会返回 `collection_changed`，可按相同参数重读。完整性校验错误拒绝输出未验证的内容。结果不传输命令、提示符、正文、凭据或设备标签。IP、MAC 和设备 ID 仍按环境授权保护。

刷新要求明确的正向选择器与 `collect` 权限，不接受命令、凭据、路径、写入或缓存年龄参数。没有确定的提交 ID 时不得用最新批次替代。若前台中断，观察到的提交引用可以由外层进度处理器保留。重新发起刷新前先检查是否已有提交。

```sh
go test -race -shuffle=on ./operator/... ./cache ./evidence ./store/environment
./scripts/check-consumers.sh isolated
```

## 设备变更执行方

从 v2.2 升级到 v2.3 时，使用字段名构造 `bootstrap.Environment`、`device.Device`
和 `environment.Location`。新增字段会影响按位置传值的结构体字面量。

环境配置和清单中的 `execution_owner` 仅接受 `cli` 或 `motor` 作为有效执行方。
`bootstrap.Environment.OwnerFor(d.ExecutionOwner)` 返回两者一致的声明或唯一显式声明。
均缺省、未知值和冲突声明都会返回空字符串，调用方必须拒绝写入。
同一环境中由不同系统管理的设备应省略环境级默认值，逐设备声明。
清单 `defaults` 与设备条目的声明发生冲突时，清单解码会报错。

读取、分析和离线预览不产生执行授权。设备变更消费者需在评审时固定环境、
清单版本、证据及所有参与设备的执行方，执行前重新核对。托管调用不能以
`cli` 身份下发。该字段表示执行责任归属，现有授权、独立复核和设备租约仍须生效。

## 采集、诊断及命令交付契约

- 调用方冻结必选命令。会话只返回该次请求内的输出。`ops.Collect` 和 `ops.RunProbes` 复制命令切片、验证设备与逻辑视图，超范围结果返回 `protocol`，不会进入保存钩子。`ops.OptionalProbes` 由探针定义，必选成功后单独调用和验收，允许可选维度被拒绝。多次响应按同一命令的最后一次判定，引用仍用捕获中的原始序号。
- `ops.RefreshRequest.RequireIdentity` 要求缓存绑定设备、平台和视图。会话身份由 `ops.IdentityReporter` 单独报告。`capture.Output` 与 `cache.CommandReceipt` 保存相同的采集 ID 和会话结论。只有所需命令全部成功、带可核对的采集 ID 且均匹配时，汇总身份才是 `matched`。任何不符优先报告 `mismatch`，其余缺口为 `unavailable`。最近一次尝试只影响退避和诊断。
- 使用 `cache.SummarizeCommands` 汇总命令证明。完整维度按最早成功命令计算观测时间。混合来源按采集、回退、复用、历史的顺序展示，逐命令保留原来源。回放核对正文、设备与实际执行位置。规划仍需分别验证身份、时效、命令完整性和业务解析结果。
- 跨模块私有查询在入口绑定 `environment.WithPrivateEnvironment`。在执行每次 `Read` 的查询前，用同一只读视图检查环境与私有标记。不要用不识别环境的 `ReadSQLite` 读取跨域私有视图。失去身份或跨代读取时丢弃本次结论。
- 库函数向上返回带原因的错误。复合错误用 `errors.Join` 保留各分支，由 `failure.Classify` 给出公共类别，无效枚举归入 `internal`。不要把原始回显、路径、目标、身份、命令参数或错误文本放进可公开的结构化事件。
- 前台 CLI 用 `cli.RunProcess` 统一信号和日志。在单次执行内使用 `cli.NewDelivery`，将 `Output` 交给命令，`defer delivery.Finish(&exitCode)` 包住包括 JSON 尾部在内的最后一次写入。已发送变更时用 `Sent` 标记本地执行 ID。读取输出丢失返回 1，已下发而回执丢失返回 4，先查执行记录。执行 ID 须由本地生成。
- `bootstrap.OperationLogger` 只在进程边界构造。子命令通过 `cli.OperationLogger(ctx)` 复用带 `request_id` 的日志器。个人 CLI 和 stdio 默认静默，`GATEWORK_LOG_LEVEL` 接受 `off`、`debug`、`info`、`warn` 和 `error`。操作日志和业务输出分流。只有 HTTP 托管调用写持久授权审计。
- 命令边界捕获 panic 时会丢弃尚未交付的结果。机器模式输出 `internal_error`，错误流只保留错误码、操作名和请求 ID。若结果自定义编码器发生 panic，则在写出前转换为 `invalid_result`。可能已经下发的操作保持退出码 4。

## 只读重建接口

`replay.Reproject` 与 `replay.Model` 使用同一条固定批次读取、授权、校验及分页路径。前者额外要求非空解析版本和原命令回执。领域层负责纯解析、逐维度验证和公开行的选择。使用 `Request.Proofs()` 取得副本，使用 `Request.Reference(n)` 将从 1 起算的原命令位置转成公开观测 ID。失败或未验证的位置不能为事实作证。请勿从正文重新生成缺失的证明。

公开结果应同时保留批次、设备键、解析版本、观测引用和缺口。原批次缺证明时只返回可解释的缺口。设备身份、序号、命令或正文摘要冲突时拒绝读取。只读重建不打开设备连接，不写领域投影，不改变最新批次。

## 在宿主中启用限额

- 每次顶层请求创建一个 `budget.New(budget.Limits{})`，通过 `budget.WithContext` 传给全部阶段。嵌套操作继承同一额度。默认每地址 128 MiB、整次采集 256 MiB、注册表编码结果累计 32 MiB。负数无效，未安装预算时保留原行为。
- 设备适配器统一实现 `ops.Session.Collect(ctx, commands, b)`。读取前调用 `b.Acquire` 取得临时额度，按返回上限收紧待匹配输入和输出，保留结果前按实际字节调用 `Charge`，退出时释放额度。并发时需复核扣减结果。独立的 `Limits.InFlight` 默认与请求总额相同。
- `operator.Registry.Call` 对编码后的结果计费。该限额控制注册表接受的结果，不限制序列化前的内存、文件传输或传输协议开销。已提交的批次独立有效。遇到超限先核查已发布引用，避免盲目重试。
- `batch.Options.Timeout` 从提交设备任务起覆盖等待工作协程、分区、重试和退避。持久化收尾使用 `SinkTimeout`。对有可变字段的结果设置 `CloneValue`，避免观察者和持久化回调共享可修改状态。
- 限额模式下后台监听在返回任务 ID 后保留调用时的截止时间和额度，客户端可显式取消。无预算的调用方继续使用原会话生命周期。设备驱动和回调必须响应上下文取消。
