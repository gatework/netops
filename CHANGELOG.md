# Changelog

格式遵循 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，版本遵循语义化版本。

## [Unreleased]

## [2.12.0] - 2026-12-28

- 快速指标和终端定位、其他运行态、运行配置的默认复用窗口分别调整为 30 分钟、120 分钟和 48 小时。保留已有显式设置。常规查询保持离线，计划采集单独开启。
- 增加项目和模块调度策略、连接错峰和按设备退避。兼容既有的并发设置，缺少项目配置时给出初始化命令。补齐 CLI 命令发现、帮助和 Bash 补全契约。
- 新增配置历史私有索引 v3、引用保护和容量统计。每台设备默认保留含当前在内最近 3 个变化版本，归属不明的迟到证据单列待核。旧库写入前须停写、预览并备份，详见[升级步骤](docs/layout-v4.md#配置历史索引升级)。

## [2.11.0] - 2026-12-28

- 托管环境切换到布局 v4。根级统一采集、登录、命令和证据有效期，环境设置总额和模块例外。新增同机共享并发、任务状态、取消及发布冲突检测。
- 统一批处理回调错误、配置复用时限与结构化操作声明。补齐中断恢复、证据留存及私有快照写入检查。
- Go 接入注意事项。bootstrap.Environment 与 cli/cachecmd.Scope 不再支持直接相等比较或用作 map 键。迁移前请阅读 [v4 环境布局](docs/layout-v4.md)。

- 版本化评估增加逐维度证据及恢复验证。新增同一读视图内的成员校验。含切片的 `assess.Observation` 不再支持直接相等或用作 map 键。升级前请阅读[多维判定的兼容性](docs/observation-lifecycle.md#多维判定的兼容性)。

## [2.9.0] - 2026-12-27

- 统一采集预览、单设备及能力级失败、回退证据及固定批次回放。设备身份冲突不能覆盖可信读数或作为有效模型返回。
- 校验当前读数分页版本、历史成员与证据引用。支持按环境设置历史窗口，轮替前核对完整备份，保留有效证据与正式引用。
- 新增共享命令行参数错误分类和采集解析错误。升级时先在副本演练，核实所有写入端和外部引用后再启用维护。详见 docs/observation-lifecycle.md。

## [2.8.0] - 2026-12-27

- `inventory.FileReader` 按文件摘要复用最近一次解析，支持调用方独立管理生命周期。新增可选的 `replay.RevisionedCurrent`，绑定当前观测和筛选条件，历史入口签名不变。

- 校准当前缓存与归档状态，复核复用时效和配置代次。固定快照按请求核验清单，复用已验证的解析结果。使用目标目录私有暂存并同步落盘。离线快照导入最多并发 16 个任务，按原始文件大小共享 64 MiB 读取预算，大结果支持模块指定导出提示。

## [2.7.0] - 2026-12-27

- 当前视图复核设备、维度和命令的身份。冲突的最近尝试标为失败，可信历史仅作回退。局部超时不会抹掉其他独立读数。
- 新增 `cache.Receipt.IdentityConflict` 与 `environment.ReadReceipt`，允许同一次私有库读取核对回执，免读原始命令正文。现有环境库无需迁移。
- 注册表对 `dependentSchemas` 限定的非法参数组合返回已声明的冲突字段，继续隐藏调用值和未声明的字段名。

## [2.6.0] - 2026-12-27

- 流式暂存采集数据，缩短 SQLite 写事务。历史回放保留评估版本，当前风险变更单独验证证据时效。

- 私有证据支持同事务索引和版本化评估，回放歧义时要求显式选择。联合判定同时检查辅助证据时钟。
- 增加调用方身份快照与字段授权，计划保存需要明确 save 权限。
- 已满足运行态的执行可用 `Attempt.ObserveStartup` 记录独立的启动配置比对。保留实际发送和保存确认状态，缺少持久化证明时停止后续步骤。
- 动态探针复用缓存需要明确的完整 `ReadProbes`。缺少该声明时自动模式重新展开计划，离线模式只提供不完整的诊断证据。
- 完整复用证据时不再推进设备访问时钟。未请求且无命令的维度不影响其余证据的身份判断，明确冲突仍优先。

## [2.5.0] - 2026-12-27

- 新增设备与能力选择、守卫叠加和按维度读取当前证据的接口。逐台检查请求维度的覆盖，分页时保留完整性判断。会话监听继承授权，按自身生命周期取消。
- SQLite 批次分开记录最近尝试、有效读数、来源和失败。增加私有证据校验、引用保护、备份核对与整批轮替，支持任务中断后保留已提交证据。
- SDK 迁移时请注意，CurrentMembers 和 CurrentMembersFor 使用 nil 表示所有设备，显式空切片不选设备。切换前重新生成轮替预览，先在副本演练并核对旧引用。所有写入端升级后再启用自动回收。

详见[证据生命周期与兼容说明](docs/observation-lifecycle.md)。

## [2.4.0] - 2026-12-27

- 新增布局 v3、环境选择、用途目录和显式证据存储接口。设备租约在安装根共享，清理活动缓存保留快照和配置归档。未选择托管模式的 SDK 调用保留原有目录约定。
- 统一日志与启动选项。文件日志按需开启并独立轮转，设置诊断和版本查询不创建日志。托管 SSH 默认使用当前环境的 `config/known_hosts`，替换策略仍要求显式指定文件。
- 增加配置与目录类型检查、相对批次引用、CLI 契约和跨模块搬迁演练。Go 模块路径保持 `github.com/gatework/netops/v2`。

**目录切换要求**：默认根为 `~/.gatework`，可通过 `GATEWORK_HOME` 选择全新绝对路径。先停止旧写入者并保留只读副本。用新版 NetOps CLI 执行 `netops settings migrate --from-config DIR --dry-run --json` 预览配置。重新部署凭据并重建缓存，旧记录只用原工具查看。参阅[布局和迁移步骤](docs/layout-v3.md)。

## [2.3.0] - 2026-12-26

- 环境和设备清单新增 `execution_owner`。`Environment.OwnerFor` 仅在声明唯一且有效时返回执行方。接入变更流程时应显式处理空值，见[执行方规则](docs/mcp-readiness.md#设备变更执行方)。
- `environment.CurrentMembersFor` 按设备和维度读取同一代缓存，分别报告损坏成员。原 `CurrentMembers` 保持严格语义。新增 `v2_locations` 视图，公开可选的区域、VRF 和 VNI，旧视图保留。详见[存储与升级说明](docs/observation-storage.md#reading-a-subset-of-the-current-cache)。
- 批量任务发生 panic 时按内部失败处理并停止重试该任务。CLI 异常回执关联操作和请求 ID，不输出原始异常内容。已发送操作在回执不确定时继续返回退出码 4。

## [2.2.0] - 2026-12-26

- 新增 `cli.RunBoundCommandProcess`，启动失败也能返回具体操作与结果版本。`cli.OperationLogger` 将采集及变更日志关联到请求，不改变全局日志设置。
- 增加 JSON 帮助、设置只读解析器与设备选择器路由。见 [CLI 契约](docs/cli-contract.md)。
- 批次回放保留身份状态，显式补采保留权限及参数失败。生命周期策略可导出已编译内容，加载时拒绝多份 YAML 文档。

## [2.1.0] - 2026-12-26

- 配置采集支持 `OpenConfigurationsWithOptions` 与 `RequireIdentity`。保留原构造函数签名。归档保留最近成功记录、失败尝试和来源，拒绝身份错配的采集。
- 补充限量 JSON 写入和配置证据读取接口，统一观测 ID 与归档回执。
- 操作声明支持固定结果版本。CLI 版本、早期失败与编码失败走统一结果边界。
- 采集预算、动态命令与身份合并规则统一。执行日志保留保存回执，包含保存专用操作和确认后关闭失败。见[业务接入](docs/business-v2.md)。

## [2.0.0] - 2026-12-26

- 清单区分拒绝、暂时不可用和合法空集。修复空页发布与错误回退。路径按设置文件、进程环境和命令行分别解析。
- 逐条冻结采集身份、来源与时间。外部回显只允许当前格式，保留失败证据，导入不能证明实时身份。
- 带保存的部署审批绑定每台设备的规程和基线。会话实现 `ops.ReviewedSaver`。使用 `DeployRequest.ChangeSet()` 生成审批对象。
- 切换到 `github.com/gatework/netops/v2` 和全新 v2 数据目录。旧记录只用原工具查看。见[迁移手册](docs/v2.md)。
- 统一配置来源、凭据读取、会话预算与错误处理。调整 Dialer、Session.Collect、变更治理、保存回执和 Store.MergeReport。配置树改用只读遍历，调度使用 robfig/cron/v3。
- 引入 gatework.operation.v2，区分操作结果与业务状态，关联请求日志和审计。

## [1.3.0] - 2026-12-26

- 最低构建版本统一为 Go 1.27.0，CI 使用 Go 1.27.x。

## [1.2.1] - 2026-12-26

- 环境库首次并发写入遇到 SQLite 忙时，按请求期限有限重试 WAL 切换。保持数据库身份校验顺序，不重放采集和写入。

## [1.2.0] - 2026-12-26

- 新增请求级 `budget`，分别限制单设备回显、整次采集和编码结果。`ops` 优先调用 `BoundedSession.CollectBounded`，旧会话返回后按命令补记字节，嵌套采集不重复计费。采集超限返回 `limit_exceeded`，保留此前已确认的结果。
- `batch.Options.Timeout` 改为每台设备的总时限，涵盖等待工作协程、分区排队、重试和退避。回执写入仍使用独立的 `SinkTimeout`。
- 服务端后台 `watch` 在返回任务编号后仍沿用原请求的预算和截止时间，各轮共用额度。隔离后台处理器的 panic 和 `runtime.Goexit`，异常退出后任务不再停留在运行中。
- 只把设备、命令、摘要和观测时间一致的成功回执标为本轮采集。回放时核对批次归属和命令证明，旧批次缺少逐命令证明时保留历史记录并报告证据缺口。
- 新增 `operator/replay.Reproject`，供消费方按固定批次和设备只读重建观测，返回解析器版本、证据引用和分页信息。`parse.Limits.Normalize` 统一解析上限的默认值和校验。
- 隔离探针、事件和结果回调对设备、采集证据与执行记录的修改，新增 `apply.Record.Clone`。自定义批任务可用 `batch.Options.CloneValue` 复制可变结果。采集回执分别保留操作、存储和关闭失败。

## [1.1.0] - 2026-12-26

- 新增固定批次、成员、回执和证据时窗查询。历史读取校验环境和模块归属。
- 统一只读刷新、分页、操作参数和日志契约。可选探针单独采集，未请求的命令结果不能写入证据。
- 变更执行复核授权。输出或持久化失败时保留设备端执行的不确定性。

## [1.0.0] - 2026-12-25

### v1 破坏性变更

- 保持单一模块路径。厂商方言、接口拼写、命令和模板移至 `net-connector/profiles`。通用报表渲染和脱敏会话持久化分别位于 `report/render`、`store/recording`。
- 使用 `Codec.NewPlan` 冻结审阅意图。执行采用 `apply.Begin`、`Attempt.Execute` 与 `Attempt.Finalize`，门禁失败后停止，回滚须单独审批并复核现场。
- 私有数据根新增 `v1` 子目录。快照、归档与计划采用新版格式。执行状态与审计事件在同一 SQLite 事务中提交。旧库仅供旧版查看。[切换与恢复手册](docs/v1.md)
- 权限和基线策略编译后只读，拒绝空白权限范围。备份和同步检查要求驱动提供完整配置证据。

### 修复与工程改进

- 治理策略拒绝未知变更类别和无效冻结期。变更集审批须覆盖最后创建的成员，逐波复查时间限制，工单不一致时拒绝执行。
- 执行日志的 SQLite 格式升级至第 2 版。审批关联成员及正文校验值，逐设备核对最近事件与执行记录，防止迟到的旧执行覆盖新回执。
- 快照清理跳过持锁写入，导入前校验重复地址，拒绝跨主机合并。同步检查读取归档正文并按当前方言复核。
- 清理归档先验证全部引用，阻止损坏索引和并发写入导致对象误删。运行快照按数字序号恢复，校验身份、大小和摘要。
- 修复跨设备缓存回退、规则元数据别名、超大调度步长、差异预算、Webhook 跳转及错误文本泄漏问题。
- 部署前检查同波设备的管理地址，金丝雀波次也遵守容量、角色、分区和反亲和约束。修复最终日志写入失败后误报部署成功的问题。
- 部署期间自动续租。未指定租约用途时，每次执行使用独立标识。续租失败会停止后续波次，已发送的命令需要人工复核。已过期的租约须重新获取。
- 事件路由、内存事件、Webhook 请求头和操作目录不再共享调用方可编辑的字段。Webhook 的取消与超时支持 `errors.Is`，错误文本隐藏请求 URL。
- 监听任务在返回票据前保存 JSON 参数副本，进度查询返回的最近一轮结果和错误码与后台任务相互独立。
- 新增 `batch.Report.SuccessfulResults`，保留 `Succeeded` 兼容入口。两者都返回成功结果列表。

## [0.26.0] - 2026-12-25

### Changed

- **破坏性变更**。`netops/set` 改用不可变集合值，批量构造使用 `Builder`。`RelationOther` 拆为部分重叠与相离，旧编号 4 不再有效。参见[迁移指南](set/MIGRATION.md)。
- 新增 `netops/set/ipset`，支持 IPv4、IPv6、CIDR、地址区间、覆盖判断、并交差和精确前缀分解。文本列表最多 8 MiB、65,536 项。
- `device.ParseAddressRange` 返回 `ipset.Range`。新增 `device.ParseAddressSet` 汇总管理地址，保留 IPv4 尾段缩写和映射规则。库存过滤按规范区间查询。模块移除 `go4.org/netipx`。

## [0.25.0] - 2026-12-25

- 新增 `collection.OpenConfigurations`、`ops.ConfigCapturer` 和 `ops.CaptureConfig`，通过已有会话端口读取并归档带证据的配置。缓存命中和离线读取无需加载设备凭据。
- `apply.Run` 在现场基线检查通过后调用可选的 `WritePreparer`。部署可通过 `ops.Preflighter` 在检查点和首条写入意图之前拒绝整批命令。原 `ops.Session` 与 `ops.Dialer` 保持不变。

## [0.24.0] - 2026-12-04

- 操作声明可按本次调用的授权范围生成目录，也可将采集限定到已获准的物理管理地址。
- 批量采集报告完成数量，持久化成功后报告可回查的证据编号。操作注册复用相同输入和输出契约的校验器。
- 参数校验错误可返回字段名和原因。

## v0.23.0（2026-12-04）

- 路由注册核对原生命令和参数。共享工件读写、机器态错误和 CLI 后续建议使用同一契约。导出公开 SQLite、私有备份或单条观测时可取得字节数与 SHA-256 回执。

## [0.22.1] - 2026-12-03

- Go 结果结构中的 nil map 正确对应 JSON null。含有映射的数组、组合及引用保留其值类型校验。

## [0.22.0] - 2026-12-03

- 操作目录支持按 ID 校验调用、复合授权、类型化结果和人工交接参数。会话监听公开任务回执的结构。
- 监听作业可通过 `job.Every` 按秒设定固定采样间隔。
- 支持按采集 ID 和设备选择器读取经摘要核验的固定采集回显。

## [0.21.1] - 2026-12-03

- 通过 Cobra 输出 JSON 时保留最终退出状态，供 CLI 和 agent 区分成功、部分结果和错误。

## v0.21.0（2026-12-03）

- 共享环境支持从 netops.yml 读取配置。新增环境 SQLite 库，记录采集、观测、检查结果、计划与执行回执，并提供只读查询和结构化导出。
- 命令目录公开输入、结果和人工交接路由。新写出的设备回显使用 .txt，旧 .output 快照仍可读取。

## [0.20.1] - 2026-12-03

- 共享 CLI 契约和验收覆盖 Fabric、Baseline、Firemon 和 NetOps 的四个变更动作，检查完整摘要确认、互斥参数、退出码和错误调用后的本地状态。

## [0.20.0] - 2026-12-02

- 各工具可按运维任务声明帮助分组。未知帮助主题、输出管道关闭和变更摘要不匹配有统一的错误处理。
- `GATEWORK_CONFIG_HOME` 和 `GATEWORK_DATA_HOME` 支持独立设置与数据根。每个环境分别保存缓存、固定快照和工具状态。旧目录可在迁移副本中验证后切换。
- 固定快照按成员及命令校验正文。使用快照时可限定设备和所需命令，`snapshot show` 可查看成员的正文校验结果。

## [0.19.0] - 2026-12-02

- 按清单设备身份绑定运行快照与配置备份；保留逐命令读取、备份持久化回执及取消后的设备结果。CLI 可在访问设备前校验清单并回报输出流错误。

## [0.18.1] - 2026-12-02

- 提前校验导入目录和快照 ID。无效路径或 ID 返回退出码 2，格式有效但无对应证据的快照查询返回退出码 1。跨工具验收覆盖这两类参数错误。设置校验可检查快照字段的含义，字段类型错误会报告行号。

## [0.18.0] - 2026-12-02

- 运维 CLI 共用任务分组、参数、中文帮助、JSON 输出和退出码，发布可复用的 CLI 契约及二进制验收脚本。
- `cache import` 按设备身份导入配置与运行回显并生成固定快照，记录缺项与冲突。预览和重放保留证据时间及摘要。
- 变更执行按批次生成独立回执，区分命令发送、核验、持久化与关闭会话的结果。

## [0.17.0] - 2026-12-02

- 读取计划分别声明可复用的缓存回显与允许联机执行的命令。自动模式依照证据时间和业务维度选取数据，保留来源、摘要及实际采集尝试。

## [0.16.0] - 2026-12-01

- 读取回执按命令记录来源、观测时间与 SHA-256，分别呈现实际采用的数据和采集尝试。运行快照支持按所需命令读取，配置归档保留最近尝试和已验证的配置版本。
## [0.15.1] - 2026-12-02

- 设备清单和选择条件在预检和执行时使用相同校验。读取历史备份时核对采集回执中的设备身份与当前清单，身份冲突可追溯。
- CLI 共享帮助主题解析，输出管道关闭时返回对应的退出状态。

- `ops.Collect`、`ops.Refresh` 与 `ops.Read` 在读取缓存或连接设备前校验管理地址的唯一性。两个 ID 指向同一地址时返回 `batch.ErrInvalid`。
- `store/snapshot.ReadLegacyDir` 可读取缺少长度或成功标记的旧导出回执，并核对已声明的失败、字节数与摘要。

- `ops.Backup` 与 `ops.CheckSync` 可直接使用会话的 `ConfigReader`。缺少读取能力和备用命令时，该设备回报 `unsupported`。
- `ops.Read` 按整个选择集报告一次非空采集计划，分组回传每台设备的结果，取消时保留已完成的观测并为待处理设备给出取消回执。
- 配置备份的在线复用核对设备 ID、平台、视图、名称和厂商。旧批次仍可离线读取。`backup.Save` 返回文件的实际持久化状态。
- 应用可单独使用 `cli.FormatFlags` 和 `cli.ValidateFormat` 接入公共输出选项。

## [0.15.0] - 2026-12-01

- 公共 CLI 支持按环境和设备选择器预演、导入和查看运行时快照与配置备份。配置导入校验来源摘要并保留原始观测时间。
- 同一设备的自动刷新使用跨进程锁。等待方取得锁后重新检查所需维度，复用已完成的采集。
- 共享环境支持 `runtime_ttl`。省略时沿用 `config_ttl`。

## [0.14.0] - 2026-12-01

- 采集回执按设备、命令和维度记录来源、时间与失败原因。实时读取保留同批成功回显，自动读取按维度验证可复用证据。
- 设备选择器支持别名。配置备份支持校验回执和原生导出，共享终端进度输出支持采集计划。

## [0.13.0] - 2026-12-01

- 设备探测接口由 `Command(device, dimension)` 迁移为 `ProbeCommands(device, dimensions) []string`。一个维度可依赖多条命令，新鲜度取所需命令中最早的采集时间。
- `bootstrap.Env.ReadEnvironment` 解析共享环境。配置归档和运行时快照按设备身份、管理地址、平台与视图隔离，`snapshot.Fleet` 支持按清单查询和导入预演。
- 实时刷新仅返回本次采集的输出，并传递失败原因。自动刷新可在配置读取失败时返回带失败原因的历史配置。

- 新增 `ops.Read`。调用方可分组消费设备回显，控制批量读取的内存占用。

## [0.12.0] - 2026-12-01

- `store/backup.Directory.Records` 保留清单中每个目标的状态和原因，按 schema 2 备份回执核对来源，读取时验证配置字节数与 SHA-256。重复地址或复用文件名的记录均标记冲突。
- `assess.Subject` 在序列化含斜杠的资源名时使用带前导斜杠的转义路径，读取时也支持旧接口名路径。豁免匹配继续使用 `String()` 的可读路径。
- `config.Document.RawDigest` 对包含 NUL 填充的配置保留采集原始字节的摘要，行号仍按解析后的配置定位。
- `assess.Param.DefaultValue` 返回参数的类型化默认值，便于消费者解释实际生效的策略。

## [0.11.0] - 2026-12-01

- Add shared Chinese Cobra help, completion, output format validation, build version and terminal lifecycle in `cli`.
- Settings JSON now carries `schema`, `generated` and `result`. Read `.result.path` and `.result.source` in place of the former top-level fields. Both `validate` and `import` support JSON. An unknown settings subcommand reports an argument error.
- Add explicit credentials-file selection with process environment precedence.

## [0.10.0] - 2026-12-01

- 提供前台 CLI 终端回显管理。在 macOS 和 Linux 上抑制非交互阶段的回车回显，并在确认和退出时恢复终端设置。
- 凭据文件语法错误只报告文件位置，避免错误消息包含凭据原文。

## [0.9.0] - 2026-12-01

- 提供共享的 `settings show`、`validate` 和 `import` 命令。导入通过符号链接引用源配置，保留相对路径及同目录凭据的解析位置。
- 设置文件只接受一份 YAML 文档。已导入的源文件如果被删除，读取设置时会报告错误。

## [0.8.0] - 2026-11-30

- 新增离线备份目录索引与设置文件发现接口。快照导入保留原始提示符，可根据相同观测修复历史耗时。

## [0.7.0] - 2026-11-30

- 新增支持上下文取消的终端确认接口，等待输入期间可响应中断。

## [0.6.0] - 2026-11-30

- 新增 `term.SingleLine`，表头与字段统一显示控制字符，每条记录占一个逻辑行。
- 快照读写在设备粒度隔离，中断替换后仍可读取旧数据，并校验空回显的完整性。

## [0.5.4] - 2026-11-30

- 快照读取支持路径中的方括号，批量读取时跳过已经移除的设备目录，并报告回显文件缺失。
- 缓存清理保留中断写入后仅存的设备备份，并收紧临时目录名称匹配。

## [0.5.3] - 2026-11-30

- 快照导入在设备锁内判断新鲜度与合并，并发导入同一份快照只计一次更新。
- 统一清单、快照、缓存与导入的 CLI 契约。


### Fixed

- 设备租约改为按管理地址（`lease.Key`）记录：各工具对设备的命名不同（交换机名、地址、清单 ID），按 ID 记录的租约无法跨工具互斥。`ops.Deploy` 已改为按 `lease.Key` 获取租约。

## [0.5.1] - 2026-11-22

### Added

- `bootstrap.Env.SharedDir` 与 `bootstrap.LeaseArea`：所有工具共享的数据区（默认 `~/.local/share/gatework/<name>`，可用 `$GATEWORK_<NAME>_DIR` 覆盖），设备租约必须放在这里才能跨工具互斥。

## [0.5.0] - 2026-11-22

### Added

- 平台能力，对照商用 NCCM 与网络自动化产品补齐（[docs/design-platform.md](docs/design-platform.md)）：
  - `event`：运维事件模型（内容派生 ID）、过滤路由与总线；
  - `notify`：JSONL 文件、HMAC-SHA256 签名且有界重试的 Webhook、终端投递；
  - `job`：调度表达式（`@every`、`@hourly`、`@daily`、`@weekly`、5 段 cron）与不重叠的调度器；`store/runs` 保存运行历史；
  - `lease`：跨工具设备租约，全部成功或全部回退，TTL 过期接管；`store/lease` 为文件实现；
  - `lifecycle`：多厂商版本比较，以及目标、最低、禁用版本与 EOS/EOL 策略；
  - `authz`：角色、权限与设备作用域；
  - `report`：统一报表与文本、Markdown、CSV、JSON 渲染。
- `batch.Options.Retry`（只读任务的有界重试，默认只重试瞬时失败）与 `Partition`/`PartitionLimit`（按分区限流）；`batch.Result.Attempts`。
- `ops.Deploy`：
  - `Authorize`：任何设备越权即整体拒绝（`ErrUnauthorized`，`DeployReport.Denied`）；
  - `Leases`/`Holder`/`LeaseTTL`：按波次租约；
  - `Notify`：发布变更事件。
- `ops.Collect` 与 `ops.Backup` 增加 `Pacing` 与 `Notify`（`collect.failed`、`config.changed`）。
- `ops.CheckSync`：只读的带外变更检测（`in_sync`、`out_of_sync`、`no_baseline`）与 `ops.Versions` 端口。

### Changed

- `store/archive.ErrNotFound` 现在就是 `config.ErrNotArchived`，只依赖端口的调用方也能识别"未归档"。`errors.Is` 的判断结果不变，只是错误文本变了。

## [0.4.0] - 2026-11-21

### Added

- `ops.ConfigReader` 为会话提供可选的运行配置读取能力。备份优先使用会话自身的读取方式，并保留对通用命令会话的支持。

### Changed

- 更新 `glob`、`flock` 和 `renameio/v2`，继续支持 Go 1.26。

## [0.3.0] - 2026-11-20

### Changed

- `bootstrap`：统一 gatework 工具目录布局。配置发现改为 `$<APP>_CONFIG` → `./<app>.yml` → `~/.gatework/<app>.yml`（不再查找 `$XDG_CONFIG_HOME/<app>/` 与 `~/.config/<app>/`）；`.env` 随之默认为 `~/.gatework/.env`。新增 `Env.ConfigPath`、`Env.DataDir`（`~/.local/share/gatework/<app>`，不随 `$XDG_DATA_HOME` 变化）与常量 `ConfigHome`、`DataHome`。

## [0.2.0] - 2026-11-20

- 新增 `netops/set`，完整提供原 `gatework/set v0.2.0` 的整数闭区间 API。

## [0.1.0] - 2026-11-20

### Added

- 首个版本：替代 go-netops v0.4.2 与 parser v0.2.2 的运维内核（ADR 0001）。
- 基础：`secret`、`failure`（稳定失败码）、`evidence`（不可变覆盖度、显式字段指纹）、`device`（统一身份、清单、选择器）。
- 解析：`parse`（并入 parser 的 Content/Cursor 与 textscan，新增定宽列与缩进树）、`config`（Cisco 与 Comware 方言、规范化摘要、秘密遮蔽）。
- 采集与缓存：`capture`、`batch`、`cache`、`store/snapshot`（兼容 net-connector 批量目录与旧 wireless/fabric 缓存）。
- 比对与配置管理：`diff`（有界行级 diff、统一格式、配置块结构 diff）、`drift`、`baseline`、`store/archive`（内容寻址版本库与保留策略）。
- 巡检：`assess`（类型化参数、可并行、可取消、多策略共享）、`health`（门禁与评级）。
- 变更：`change`（幂等复核、反向计划、防篡改信封、显式编解码表）、`governance`（窗口、封网、审批、紧急变更）、`rollout`（金丝雀、分层、分区、反亲和、失败预算）、`apply`（单会话执行状态机、命令脱敏、有界持久化、dry-run）、`store/journal`（计划、审批、执行、审计）。
- 迁移 wireless 时补充：`change.Effect`（相对前态验证的命令式变更，如踢下线）、`ops.DeployRequest.Read` 接收计划（读回可依赖计划）、`ops.CollectRequest.OnCapture`（采集后派生记录，如终端位置）；完整观测允许携带说明性问题（如容忍的计数漂移）。
- 拓扑与设备事实：接口名规范化、LLDP/CDP 邻居解析、接口描述审计、设备信息与清单比对。
- 装配：`credential`、`inventory`（静态 YAML、Netdisco）、`bootstrap`、`term`、`ops`（Collect、Refresh、Backup、Compare、Compliance、Deploy、Rollback）。
