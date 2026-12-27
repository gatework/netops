# 六个业务仓迁移到 NetOps v2

本页保留候选副本最初的差异和验收条件。接入实现见[业务接入](business-v2.md)，各业务仓的 `docs/migration-v2.md` 记录当前行为。

## 交付边界

截至 2026-12-26，六仓只在隔离的 `consumers/` 副本做过联调。真实业务仓未迁移、未提交、未发布。CLI 和 MCP 可以通过临时替换加载这些副本。即使构建和回放成功，仍需逐仓关闭下面的缺口并验证正式依赖。当前不应据此开放生产写操作。

下表统计本轮候选与业务仓基线间的差异。以当日 Go 1.27 工作区 `src/<仓名>` 的本地 `origin/main` 为基线。按相对路径比较副本中已有的 Go 文件，包含测试。右两列分别统计内容有变化的文件，以及把 `github.com/gatework/netops/v2` 还原为旧导入名后仍有差异的文件。统计不含 go.mod、go.sum、构建脚本及文档，不能作为通过测试的数量。

| 仓库 | 基线提交 | 变化的 Go 文件 | 除导入路径外有变化 | 迁移重点 |
|---|---|---:|---:|---|
| fabric | `d9f4a28` | 166 | 18 | 查询会话、只读缓存、保存回执 |
| wireless | `02d9862` | 151 | 18 | 多阶段采集、控制器授权与分轮执行 |
| swtele | `a2b42ae` | 318 | 17 | 凭据错误、动态探测、配置树 |
| baseline | `4456fef` | 190 | 54 | 配置树、报告重读、分批治理与持久化 |
| firemon | `902182f` | 148 | 14 | 区分运行配置保存、候选提交与启动配置证据 |
| bam-cli | `6efee4a` | 49 | 11 | 独立命令解析、API 变更前置检查 |

### 共同改动

1. 按对应提交新建迁移分支，核对主线后续变化。迁移代码、测试、架构检查中的完整导入路径。Go 版本声明为 `1.27.0`，本轮用 `go1.27.5`。副本中的目标依赖为 `netops/v2 v2.0.0`、`expect v0.12.0`、`net-connector v0.29.0` 和按需引入的 `netparse v0.4.0`。这些是候选版本，真实发布时需核实可解析的版本、重新整理 go.sum 并移除本地替换。
2. 对照 [ops/ports.go](../ops/ports.go) 给所有适配器加接口断言。将 `CheckCredentials(ctx, d) error` 与拨号分开，缓存满足请求时不触碰凭据。将请求预算传给 `Collect(ctx, commands, b)`，含登录、附加读取、读回与二次探测。显式预算不能因上下文中没有预算而丢失。包装过的会话需转发 `Identity()`，将缺失或不符写进读取回执。身份或 HA 不允许时测试设备变更字节为零。
3. 缓存写入使用 `MergeReport`，消费逐命令合并结果。缺命令、错误命令和跨设备或视图的证据不能拼成完整结果。旧数据、旧计划和旧报告先保留只读副本，从全新目录重新采集，旧数据只用旧工具只读查看，重新审批任何待执行计划。
4. 按 [ops/deploy.go](../ops/deploy.go) 在正式执行前提供真实授权、租约和治理请求，写前复核授权。保留原有摘要确认、执行日志与业务核验。保存检查 `SaveReceipt` 和错误两者，分别记录尝试、发送、肯定应答、启动配置核验及不确定性。未知结果仅允许只读核查。回执失败的写操作不能自动重发。
5. JSON 消费端校验 `schema = gatework.operation.v2`、`operation`、`result_version`、状态、证据和问题条目，再按操作解码 `result`。例如 `firemon.settings.show` 结果版本是 2，其余本轮配置查询为 1。不要把外层版本套用到业务结果。输出失败另测写入后的送达、执行回执及退出码。

### 需要同步替换的构造和调用

| 项目 | 迁移操作 | 最迟完成时点 |
|---|---|---|
| `Options.Identity`、`IdentityOff/Warn/Enforce`、`WithIdentity` | 取消三态开关。只关闭诊断时用 `SuppressIdentityWarning` 或 `WithoutIdentityWarning()`。身份与 HA 双重写保护不可关闭 | 连接器 v0.29 候选接入 |
| `Dialer.CanConnect`、两参 `Collect`、`BoundedSession` | 用 `CheckCredentials` 和三参 `Collect`。在适配层调用 `budget.WithContext(ctx, b)`，保留已有预算。真实驱动和测试替身同步实现 | 编译 v2 前 |
| `ops.Saver`、布尔保存选项 | 使用 `ops.ReviewedSaver`，按目标 ID 冻结 `SaveProcedures`。从部署请求生成 `ChangeSet()`，审批时使用 `Journal.ApproveSaveSet`。见[受审保存](reviewed-save.md) | 生成第一份新审批前 |
| `ops.Snapshots.Merge`、按设备使用最后一次身份 | 按 `Snapshots.MergeReport` 检查每条合并决定，读 `CommandReceipt.Identity`、`CollectionID`，禁止借用另一命令的身份 | 建新库时 |
| 直接修改解析树 | 改用只读访问器。从文本构造测试文档，不能用节点指针跨文档对齐 | 编译 v2 前 |
| stdout 直接解码领域对象 | 先核对 `operation` 和独立的 `result_version`，区分业务终态与交付错误。保留 request_id 和未决执行引用 | 两个入口一起切换前 |

## 采集次数、身份与运行回显迁移

`ops.Commands` 按命令原字符串保留首次出现的顺序。同一设备的一轮逻辑探针中，多维度共用一条命令时只读取一次。`ops.RunProbes` 跨阶段共享已经回答的命令，包括失败回答。连续采样要分轮执行并保留各轮的完整结果和时间，不能靠重复字符串安排两次采集。最新缓存只保存每条命令的胜出结果。需要原始执行顺序时读取固定批次，按位置核对每一份证明。

| 使用方 | 采集与回放约定 |
|---|---|
| Fabric | 按设备在一轮内共享拓扑、接口及配置读取。配置预检、变更后读回与跨时比较分别取样。对外采集包使用所选环境。 |
| Wireless | 用户、AP 及认证维度共用当前轮所需命令。动态跟进另记采集 ID。巡检、复核和变更读回分轮保存。对外采集包使用所选环境。 |
| SWTele | 同一轮共享原始观测。动态协议探测和下一轮采集各自留证，不能按命令文本把新回显记入旧轮。私有输入暂存仍使用 `WriteDir`。 |
| Baseline | 多项规则可核对同一版本配置。整改前后分别采样。Comware WLAN 认证语法无法解析时标为证据不足，保留首个问题行号。 |
| Firemon | 同一配置读取可提供多个规则的输入。运行配置、提交和启动配置核验分别留证，重复命令不能证明持久化。 |
| BAM | 以 API 请求及回执为单位。若接入设备探针，在跨时核验处显式另开一轮。 |

- 外部运行回显使用 `snapshot.WriteExport(ctx, dir, environment, device, capture)`。每台设备对应一个以管理地址命名的目录。只导入当前 schema 2 的完整导出包。环境、设备键、主机、逻辑视图、命令总数、连续序号、状态、正文和摘要必须一致。导入预览与执行共用校验。无效成员阻止发布，清单缺员或命令失败可形成带缺口的固定快照，活动缓存保持原状。完整包先发布固定快照，再逐设备按时间合并，存储故障时按实际更新数核对。配置文本仍走独立的配置导入流程。
- `WriteDir` 仅用于私有存储，不能作为可移植导出。旧回显只能用于只读诊断，不能改版本号冒充新包。测试副本在临时目录中用合成设备清单生成当前格式。新采集的每条命令保留 `collection_id` 与 `identity`。前者标识一次底层采集调用，同一次的多条命令再按输出位置区分。外部文件的正向身份声明降为 `unavailable`，不符结论保留。旧私有快照中缺身份的命令同样不能借用其他命令的结论。对需要正向身份的操作，先重新采集再生成计划。

## 分仓实施与验收

### Fabric

- `adapter/netconnector/query.go` 的 `Query.CheckCredentials` 要透传构造拨号器和凭据提供者的错误。保留 `Query.Open` 对设备及视图的约束和 `Close` 的清理。副本中 `querySession.Collect` 忽略显式预算，只从上下文取值。正式接入时覆盖配置归档、运行态和 `CollectRaw`，显式转发身份，避免嵌入整个会话绕开配置验证。
- `internal/cli/environment_store.go` 的 `storedMember.MergeReport` 继续返回 `fs.ErrPermission`。用固定批次验证读命中不拨号、写入被拒、同地址不同视图不能复用。
- `adapter/netconnector/client.go` 的 `Client.Save` 已在保存前比对运行配置指纹。副本仍丢弃保存回执。正式迁移需将回执交给上层，测试指纹漂移零发送、应答丢失停止、未核验启动文件不标记已核验。

### Wireless

- `internal/cli/history.go`、`blacklist.go` 和 `internal/workflow/collect.go` 需将同一预算传到历史查询、黑名单及可选探测。副本存在接收后忽略预算参数的包装器。测试仅显式传预算、第二阶段超限、缺必需命令和控制器身份冲突。
- **副本的授权和治理只适合隔离回放。** `internal/bootstrap/change_store.go` 的 `ExecuteStations` 校验审阅摘要和控制器，存在托管授权时调用它。缺少授权回调时，仅凭计划成员匹配就能通过该回调。`internal/workflow/apply.go` 用首个就绪计划的工单和当前轮大小生成普通变更策略，缺少跨轮总量约束。
- 正式入口应从当前环境清单及执行者权限取得授权和独立治理策略，校验整个请求的目标、工单、窗口和审批，逐轮重查，托管模式缺授权时拒绝。验证撤权后后续动作零发送、封禁失败后不踢客户端、单独踢客户端不保存、只读复核不重复执行。

### SWTele

- `internal/bootstrap/collect.go` 副本将 `CanConnect` 的所有失败折叠为 `credential.ErrNotFound`，`Open` 和批量筛选仍使用布尔值。统一从 `CheckCredentials` 返回取消、授权拒绝、环境读取、缺凭据等原始类型化错误，并在设备回执中区分原因。
- `internal/bootstrap/native_round.go` 从静态命令扩展到依赖命令，须传递显式预算，续采时不重复扣除已保留数据。验证缓存命中零凭据查询，续采只补缺项，凭据拒绝和取消均不拨号。
- `vendors/comware/config.go`、`vendors/nxos/config.go` 使用只读节点方法。回放端口、VLAN 和 LLDP 配置，并在 Fabric、Wireless 发布兼容版本后更新这两个直接依赖。

- SWTele 的缓存导入测试使用完整的当前导出格式。为地址表、端口样本、路径和台账验证真实操作名、结果版本、批次与缺项。缓存暂存与可交换导出分开，私有文件不得充当外部采集包。

### Baseline

- `vendors/`、`internal/token`、`internal/mgmt`、`internal/repairvendor` 和 `remediate/recheck.go` 使用 `Text()`、`Line()`、`Parent()`、`ChildCount()` 和 `for child := range n.Children()`。节点视图的指针不保证相同。`internal/repairvendor/source_acl.go` 在同一文档内按行号核对父子关系，跨文档须另绑文档身份。检查同名 ACL、重复内容、敏感行遮蔽与层级超限。
- `internal/cli/inspection.go`、`recheck_report.go` 同时校验统一外层、`baseline.check` 或 `baseline.report`、结果版本 1 和报告内层版本。验证错误操作、旧外层、重复字段及截断文件拒绝进入整改。
- `internal/deploy/deploy.go` 原调用缺 `Governance`，`internal/deploy/persistence.go` 的旧单返回值不满足新的 `ops.ReviewedSaver`。审阅前区分候选提交和运行配置保存。原生提交须绑定模板及阶段正文，保存前后都要验证冻结的规程。副本按已验证并确认的清单中各波次的设备总数限制普通变更，保留当前清单授权、设备租约和逐波复核。实际部署还需接入环境要求的审批和维护窗口，不能用本轮实际设备数替代独立上限。
- `internal/bootstrap/deploy.go` 直接传递底层保存回执。明确的原生提交可作为持久化命令的肯定应答，启动配置仍由独立探测核实。验证拒绝授权零拨号、应答不确定阻断下一波、只读复核不写、仅在明确未持久化且原计划和读回仍匹配时允许独立记录的保存重试。

- 导入历史报告的测试同时覆盖有效文档与重复键。副本采用标准库 `encoding/json/v2.UnmarshalRead` 拒绝重复的操作名或版本字段。没有可用目标时，按是否交付了可解释的部分证据区分 `partial` 与 `failed`，各入口验证一致。

### Firemon

- `adapter/netconnector/client.go` 的 `session.Save` 保留 `requireRunning`，副本仅返回错误。真实仓须把保存证据带入部署回执，与 `CommitState` 的候选配置提交证据分别记录。检查 HA 角色切换、主备不确定、部分成员成功、保存应答丢失及提交后读回失败。对未决成员只读核对，禁止自动重放整组操作。
- CLI 查询按实际操作版本解码。对 `firemon.settings.show` 单独断言结果版本 2，勿将整个工具的所有结果强制成同一版本。

- `operator/operator.go` 和 `operator/invocation.go` 在 v2 投递时保留真实操作与结果版本，拒绝越权，区分失败和部分成功。`hits/codec.go` 导入封套要验证请求标识、结果版本、操作、状态、证据与原始回执。独立 CSV 和原始快照 JSON 需分别验收。测试锁标记与模拟凭据应使用互不重叠的值，不能通过关闭遮蔽来匹配锁标记。

### BAM CLI

- 临时副本的 `operator/operator.go` 和 `internal/cli/reviewed_change.go` 同步收紧参数。BAM 的 `change --show` 只接受 64 位小写十六进制计划摘要，`change --verify` 只接受 32 位小写十六进制执行 ID。查看计划与复核时不再接受覆盖原范围的设备、视图或对象选项。服务部署仍需单独审批。
- 真仓需同步注册表、单动作校验、v2 结果测试及 HTTP 权限目录。空引用、位置动作、关闭规划、截断或不匹配的确认摘要必须在加载环境和调用 API 前返回 2、`invalid`、`invalid_arguments`。运行 `scripts/check-cli-contract.py` 验证空 HOME 下无本地写入，再运行模拟服务测试，检查无效输入不产生请求或执行回执，正常审批与回读仍遵守对象绑定和条件写入。
- 保留 API 专用的 `bam config show`、`bam config check`。临时副本与本机回放未验证正式 BAM 和 BDDS 的部署权限与远端证据，不能代替真实仓发布前的独立验收。

- 测试直接读取 `evidence.source`、`result[].view_id` 和问题码，避免依赖 JSON 缩进或空格。验证显式刷新与历史查询的 API 请求次数、同名不同组视图隔离、拒绝访问后的缓存状态及中断回执。没有观察结果的部署等待返回 `failed`，不能当作执行成功。

### 另行处理 Motor

`motor` 基线 `825efc1` 直接依赖 NetOps v1、连接器、Fabric、Firemon 和 Wireless。`internal/netops/access/session.go` 嵌入连接器会话，`internal/netops/wireless/task.go` 仍调用双参数 `session.Collect`。本轮没有创建其迁移副本，默认检查也不含它。继续隔离旧版本入口，迁移时单独核对服务身份、后台任务、变更审计、预算与租约。在独立的 `consumers/motor` 副本准备好之后显式执行 `netops/scripts/check-consumers.sh workspace motor`。未完成前不要让该入口共用新写入流程。

## 验收证据和拒绝条件

每一轮给 `GATEWORK_REPORT_DIR` 一个尚不存在的私有目录。报告记录工具链、模式、源提交和文件内容摘要、声明依赖、实际加载模块、执行命令和包级通过数。两个入口另存 `go version -m`。工作区和隔离模式都拒绝持久的 `replace`，禁止引用 NetOps v1。普通 Git 工作树和临时副本的身份分开记录。验收脚本的独立回归测试为 `python3 -B netops/scripts/test-consumers.py -v`。

```sh
REPORTS=$(mktemp -d)
export GATEWORK_CONSUMERS_DIR="$PWD/consumers"
GATEWORK_REPORT_DIR="$REPORTS/candidate" netops/scripts/check-consumers.sh isolated
```

报告只证明所选目标在该模式下通过。正式验收须用六个已迁移的真实仓，核对十二仓版本、干净工作树、签发来源、依赖图和构建产物摘要。现场资格始终独立记录。逐个环境、机型和版本保留操作者、维护窗口、只读基线、审批、租约、实际发送与读回、断联和恢复演练结果。任一未决回执、身份冲突或来源拒绝都先停止写入。数据库恢复后先读原记录再决定是否重做计划。

## 分层验证与发布次序

以下命令从共同父目录运行，四个基础仓和 `netops-cli`、`net-mcp` 并列，六个临时副本放在 `consumers/`。需要 Go、Python 3 和支持竞态检测的构建环境。离线运行要求工具链及外部依赖已缓存。

```sh
ROOT="$PWD"
export GOTOOLCHAIN=go1.27.5 GOPROXY=off
unset GATEWORK_CONSUMERS_DIR
netops/scripts/check-consumers.sh workspace
netops/scripts/check-consumers.sh isolated
```

1. **基础仓与联调。** 不设变量且不指定模块时只检查四个基础仓。下列命令显式选择隔离副本，默认扩展为十二仓。可在模式后列出目标仓名缩小范围。`workspace` 创建临时 go.work 并按要求的路径和版本替换候选依赖。`isolated` 在 `GOWORK=off` 下使用临时 modfile 和本地依赖，检测工作区掩盖的问题。两者都检查构建、vet、竞态测试及实际测试依赖中的 v1 残留。

```sh
export GATEWORK_CONSUMERS_DIR="$ROOT/consumers"
netops/scripts/check-consumers.sh workspace
netops/scripts/check-consumers.sh isolated
netops/scripts/check-consumers.sh workspace baseline netops-cli
```

2. **命令和托管链路。** 构建到新临时目录。契约检查覆盖七个 CLI 的帮助、配置 JSON、参数错误和帮助输出断管。托管回放另验人工确认、执行和回执。托管脚本包括无线，迁移到正式仓时还须保留上述拒绝和多轮测试。真实设备与真实 API 的现场验收另行安排。

```sh
OUT=$(mktemp -d)
sh net-mcp/scripts/build-local.sh go suite "$OUT"
python3 netops/scripts/check-cli-contract.py "$OUT/netops" "$OUT/fabric" \
  "$OUT/wireless" "$OUT/swtele" "$OUT/baseline" "$OUT/firemon" "$OUT/bam"
sh net-mcp/scripts/build-local.sh go verify-managed
```

3. **发布门禁。** 依次准备 Expect 和 NetOps v2，随后准备 Netparse 和 Net-connector，再处理六仓，其中 SWTele 等待 Fabric 和 Wireless。同步更新 NetOps CLI、MCP 的业务仓版本，最后更新 MCP 的 CLI 版本。逐仓先验证已发布的上游依赖。恢复可访问正式版本的模块代理，或预热对应缓存。下列模式拒绝 go.mod 中的替换，关闭工作区并执行 `go mod tidy -diff`、`go mod verify` 和构建测试。未发布的版本解析失败应阻断发布。

```sh
unset GOPROXY
export GATEWORK_CONSUMERS_DIR="/path/to/migrated/repositories"
netops/scripts/check-consumers.sh release expect netops
netops/scripts/check-consumers.sh release netparse net-connector
netops/scripts/check-consumers.sh release
```

归档每仓提交、实际依赖版本、失败用例和通过记录。只在正式依赖校验、业务仓独立测试、跨仓回放以及真实环境放行条件全部满足后切换入口。回退时整组切回已验证版本并保留新产生的执行日志，先核对未决回执，再决定是否需要新计划。
