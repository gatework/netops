# Gatework 运行目录规范

这份规范用于布局版本 4 的命令行与服务。Go 的模块路径仍是 `netops/v2`，机器输出仍采用 `gatework.operation.v2`。数据库格式和各操作的 `result_version` 单独演进。

## 安装和选择环境

默认根目录为 `~/.gatework`，主配置为 `~/.gatework/gatework.yml`。设置 `GATEWORK_HOME` 可将整个安装放在另一个绝对路径。切换环境依次使用 `--environment`、`GATEWORK_ENVIRONMENT`、主配置的 `default_environment`、`default`。受控服务固定绑定自己的环境。

首次使用已有旧配置的机器，先看下文的升级步骤。以下示例适合新目录。

```sh
netops settings init --environment lab
netops settings paths --environment lab --json
netops settings paths --purpose changes
netops settings paths --module wireless
netops settings doctor --json
netops settings validate --all-environments --json
```

首次指定环境会生成根设置、环境设置、空清单和 NetOps 模板。后续增加环境不会覆盖旧文件，也不会替换原默认环境。新目录省略环境名时默认创建 `prd`。可重复传 `--module` 补建领域配置，或在交互终端使用 `--interactive` 确认后创建。缺少项目、环境或默认清单时展示带环境名的初始化命令。自定义清单不由初始化修复。非空旧目录先预览迁移。普通查询和补全不会安装文件。使用 `netops commands --json` 获取命令目录，使用 `netops completion bash` 输出 Bash 补全脚本。业务目录按需创建。仅查路径不会打开数据库、创建目录或连接设备。

```text
~/.gatework/
├── gatework.yml
├── shared/leases/
└── environments/
    ├── lab/
    │   ├── config/
    │   │   ├── environment.yml
    │   │   ├── inventory.yml
    │   │   ├── known_hosts
    │   │   ├── netops.yml
    │   │   ├── wireless.yml
    │   │   ├── fabric.yml
    │   │   ├── baseline.yml
    │   │   ├── swtele.yml
    │   │   ├── firemon.yml
    │   │   ├── bam.yml
    │   │   └── net-mcp.yml
    │   ├── secrets/
    │   │   ├── devices.env
    │   │   ├── deploy.env
    │   │   └── providers/
    │   ├── data/
    │   │   ├── environment.sqlite
    │   │   ├── changes/
    │   │   │   ├── wireless/{plans,attempts}/
    │   │   │   └── fabric/{plans,attempts}/
    │   │   ├── collections/netops/{batches,latest}/
    │   │   ├── snapshots/shared/
    │   │   ├── configurations/shared/
    │   │   ├── observations/<模块>/
    │   │   ├── events/<模块>/
    │   │   ├── jobs/<模块>/
    │   │   ├── recordings/<模块>/
    │   │   └── security/net-mcp/
    │   ├── cache/{shared,<模块>}/
    │   ├── artifacts/
    │   ├── logs/<模块>/
    │   └── run/<模块>/
    └── prod/
```

图中花括号表示并列目录。每个模块只使用所需用途。共享清单、SSH 策略和有效期由 `config/environment.yml` 定义，模块文件只保存领域设置。配置引用相对声明文件解析。自动加载不搜索工作目录或旧版设置根。CLI 可显式导入配置，安装前会按目标位置校验。手工复制的清单、策略与主机密钥应放在环境的 config 内。

```sh
wireless settings import ./wireless.yml --environment lab --dry-run --json
wireless settings import ./wireless.yml --environment lab --json
wireless settings validate --environment lab --json
```

若目标已存在，需要明确使用 `--replace`。自行提供的凭据文件应设为 0600，根目录及私有子目录使用 0700。公开设置只引用凭据，例如 `env_file: ../secrets/devices.env`。凭据按需读取，进程同名变量优先。MCP 的服务部署可显式指定外部只读凭据文件。提供方令牌、部署凭据、个人环境各自隔离。个人 stdio 与受控 HTTP 服务使用独立账号和根目录，管理客户端可通过显式套接字连接。服务端的授权、审批、审计与设备租约继续生效。

## 相同用途采用相同层级

| 用途 | 位置与使用者 | 运维处理 |
|---|---|---|
| 根级互斥 | `shared/leases/`，跨模块和环境 | 同一设备的写入方使用同一租约根，搬迁前先停止写入 |
| 共享证据 | `data/environment.sqlite` | 含来源、观测和私有原文。按私有数据库管理 |
| 固定快照和配置历史 | `data/snapshots/shared/`、`data/configurations/{shared,swtele}/` | 保留摘要、来源及引用，不随缓存清理 |
| 文件采集批次 | `data/collections/<模块>/batches/` | NetOps、Baseline、Fabric、SWTele、Firemon。发布成功后按模块维护相对 latest 指针 |
| 变更 | `data/changes/<模块>/` | NetOps、Baseline、Fabric、Wireless、Firemon、BAM。计划放 plans，尝试附件放 attempts，共享日志库使用 journal.sqlite。保留各领域专用证据 |
| 业务历史 | `data/observations/<模块>/` | Wireless 漫游、SWTele 指标、Firemon 命中、MCP 联合观测 |
| 事件与作业 | `data/events/<模块>/`、`data/jobs/<模块>/` | Wireless 和 SWTele 的业务记录，按各自策略保存 |
| 录像、授权和审计 | `data/recordings/<模块>/`、`data/security/net-mcp/` | 独立录像文件与服务状态需单独保护。关联采集的录像也可能在私有数据库中 |
| 可重建缓存 | `cache/{shared,<模块>}/` | 停止读写后可重建。重建前查询应明确报告缺失 |
| 工件与进程文件 | `artifacts/`、`run/<模块>/{tmp,control.sock}` | 工件供显式传入传出。进程目录只存运行中的临时文件或套接字 |
| 程序诊断 | `logs/<模块>/diagnostic-*.jsonl` | 仅在启用文件日志后生成，独立于业务事件、变更回执和终端录像 |

## SSH 主机信任

托管环境省略 `ssh.known_hosts` 时使用该环境的 `config/known_hosts`。严格校验需要预先部署可信记录。`accept-new` 只在该环境内保存新记录，`replace` 必须显式指定信任文件。迁移时单独核对文件内容和归属。

## 只读采集的公共设置

`gatework.yml` 中使用以下字段。安装新环境时通过 `netops settings init --environment prd` 写入根配置与环境模板。环境默认覆盖只在创建相应环境时生成，已有文件不会被重写。

```yaml
layout_version: 4
default_environment: prd
collect:
  parallel: 50
  device_timeout: 5m
ssh:
  login_timeout: 15s
  command_timeout: 30s
freshness:
  fast: 30m
  runtime: 2h
  running_config: 48h
refresh:
  mode: offline
  retry_after: 2m
schedule:
  enabled: false
  fast: 30m
  runtime: 2h
  running_config: 48h
  timeout: 20m
  # offset: 0s
```

`environments/prd/config/environment.yml` 持有本环境清单、信任文件与共享上限。模块文件只存领域参数。早期 v4 配置中的模块 `parallel` 作为最后一级显式并发来源，仍受当前上限约束。环境的 `runtime_ttl`、`config_ttl` 兼容读取，同级 `freshness.runtime`、`freshness.running_config` 优先。模块中的 workers、timeout、ssh 等其他公共键仍会触发配置错误。用 `netops settings defaults --templates` 查看注释示例，已有文件在初始化时保留。

```yaml
inventory: inventory.yml
ssh:
  known_hosts: known_hosts
  host_key_policy: strict
collect:
  max_parallel: 50
  modules:
    fabric: {parallel: 20}
    wireless: {parallel: 10}
history:
  config_versions: 3
  full_days: 7
  daily_days: 30
```

优先顺序为显式 `--parallel`、模块例外、环境、根、旧模块 `parallel`、内置值，取值 1 到 500。环境上限、服务或 MCP 的更低限制始终有效。若请求复用，按各维度取 `--max-age` 和该维度有效期的较短值。依赖完整批次的操作取最短窗口。零表示重新采集。查询默认读已有证据。`refresh.mode: auto` 只调整已授权且支持复用的采集请求。终端定位和快速指标使用 `fast` 与 `runtime` 中较短的一项。巡检与历史维护须单独启动。显式采集按模块能力选择 `--kind runtime`、`--kind running-config`、`--kind both` 或 `--dimension`。

计划由项目 `schedule.enabled` 和各环境 `collect.modules.<模块>.schedule.enabled` 共同控制。模块需指定 `select: [site=lab]` 或 `all: true`，周期字段继承项目值，显式 `0s` 停用一类。预览用 `netops schedule plan --json`，核对范围后用 `netops schedule run` 在前台运行。计划与 `freshness` 分别配置。历史维护使用单独授权。

共享目录 `environments/<环境>/run/admission` 存放本机任务和锁。使用 `netops settings explain --module wireless --json` 看额度来源，使用 `netops jobs list --json` 和 `netops jobs show JOB_ID --json` 查看占用和峰值。冲突发布、活跃期间改变环境上限或同模块共享默认会在准入时被拒绝。先排空旧任务，再修改策略。不要删除运行中的锁文件。独立服务根和其他主机分别限流。

跨布局切换请使用新的私有根。保留 v3 目录只读。仅从可验证原始资料重建，或在授权环境重新采集。不要跨版本复制运行库、指针或审批记录。同版搬迁步骤只适用于相同布局。

## 配置历史索引升级

布局 v4 与环境库内部的配置索引分别演进。新建环境库使用私有索引 v3，旧库仍可读取。既有库在首次写入前须显式升级。普通读取不会创建索引。不要混用新旧写入端。

1. 停止该环境的采集、定时任务、后台服务与维护程序，保留一致备份，在副本先演练。确认未决审批、回滚和固定批次引用。
2. 使用 `store/environment.PreviewConfigurationIndex` 校验原始证据与引用，审阅返回的环境、当前版本、目标版本和摘要。源库或计划发生变化时重新预览。
3. 确认环境和目标后，向 `ApplyConfigurationIndex` 提供同一环境、一个不存在的新备份路径和已核对的摘要。该操作先创建并验证备份，再在写事务中复核并应用。遇到拒绝或中断时先核实索引版本和备份，切勿直接重试。
4. 用 `CheckHistoryWriter` 和 `VerifyHistory` 核实兼容性和完整性。复核各设备的版本与待核证据后，逐一恢复写入程序。若需回退，先再次停写，保留切换后的库并评估增量，再从升级前的一致备份恢复。旧程序不得接管新索引。

`history.config_versions` 默认值为 3，包含当前版本。连续采集相同配置只延长观测区间。已回收的变化版本若使迟到记录无法唯一归属，保留两端已发布版本及首次时间，将中间证据列为待核。受审批、回滚、固定引用或待核保护的批次可能额外占用空间。历史维护须单独授权。SQLite 会复用空闲页，回收后文件大小可能不变。

## 诊断日志

```yaml
layout_version: 4
default_environment: lab
logging:
  level: info
  file:
    enabled: true
    max_size_mb: 50
    max_age_days: 14
    max_backups: 10
```

程序诊断使用 stderr，机器结果独占 stdout。默认模板关闭文件日志，CLI 的操作日志可通过 `GATEWORK_LOG_LEVEL` 或 `logging.level` 开启，支持 debug、info、warn、error、off。启用文件且未指定级别时使用 info。设置和预览命令不会额外打开文件日志。各进程独立轮转并在下一次首次写入该模块日志时按天清理旧文件，备份数量按单进程计算。未达到日志等级的事件不创建空文件。文件创建或写入失败会提示并继续使用 stderr。仅记录固定的操作、状态、标识和耗时等诊断字段，业务原文和凭据另行管理。

## 两种搬迁

### 从旧版启用新布局

1. 停止所有旧写入者，包括自动任务和服务。记录仍在等待确认的操作，使用原工具复核。旧版和新版根目录之间不共享租约。
2. 显式预览旧配置。旧根与新根重名也可以执行预览。

   ```sh
   netops settings migrate --from-config "$HOME/.gatework" --dry-run --json
   ```

3. 预览只列已知文件、目标路径、应移除的字段和需复核的引用。它不会输出字段值、读取凭据文件、写入新根或自动合并冲突。嵌套环境需拆到各自的 environment.yml。遇到旧工具生成的配置链接时会标记 `symlink_not_followed` 和 `manual_import_required`。自行核对链接来源后显式导入普通文件。手工核对 `destination_conflict`、`destination_exists` 和相对路径。
4. 保留旧根及旧数据的只读副本。若继续使用默认路径，先将旧根另行归档。也可先选择一个空的绝对路径作为 `GATEWORK_HOME`。初始化遇到未标记的非空目录会停止。
5. 重新安装公开配置，按环境单独提供凭据和主机密钥。取消旧根、独立缓存和输出目录的环境变量。执行 doctor、全环境校验以及各领域校验。经过授权后重新采集。不复制旧数据库、快照、缓存、执行记录或服务授权。

### 同版本整体搬迁

只能在维护窗口搬迁同一版布局。旧工具的配置转换预览和旧数据只读归档仍遵循上一节。

1. 暂停所有 CLI 写入、定时作业、MCP 服务和后台采集，等待占用租约的进程退出。逐个核对未决执行、设备读回结果和审计记录。先人工处理不确定状态，保留原租约及回执，禁止通过删除锁文件恢复写入。
2. 对每个环境执行 `netops settings paths --transfer --environment lab --json`。合并结果时按路径去重。使用 `result.root` 计算相对路径，保留已存在的文件、子目录、权限和批次相对链接。目录清单可能包含尚未创建的路径，复制时跳过缺失的可选项，不预建空的 attempts。清单会列出根设置、环境公开配置文件、库存、主机密钥、嵌套策略、环境数据库、采集与配置归档、快照、观察记录、任务、事件、变更和工件。检查公开配置和工件中是否误放了密钥或敏感正文。遇到配置目录中的链接或疑似私钥应先人工整理。
3. 在停写的源端，对每一个已有 SQLite 数据库（包括环境库、每个独立账本和需搬迁的授权审计库）检查完整性和 WAL。下面的命令仅用于已确认存在的数据库，检查点会写数据库，不能用于历史归档或只读预览。

   ```sh
   test -f "$db" || exit 1
   sqlite3 -bail "$db" 'PRAGMA integrity_check;'
   sqlite3 -bail "$db" 'PRAGMA wal_checkpoint(TRUNCATE);'
   ```

   第一条结果必须只有 `ok`。WAL 模式检查点应返回 `0|0|0`，非 WAL 模式可能返回 `0|-1|-1`。遇到 busy、损坏、未完成检查点或仍存活的写入者，停止搬迁。保持停写直至复制结束，使用 SQLite 在线备份接口或停机一致副本，不手工删 WAL、SHM 或 journal。
4. 普通清单排除 `secrets/`、`data/security/`、独立录像、租约、缓存、日志和运行资源。单独交付凭据，复核服务外部只读引用。按授权使用 `settings paths --purpose security` 核对并受控搬迁安全库，保留审计连续性。录像和租约需单独审查。缓存重新建立。
5. 目标根及私有目录使用 0700，私有文件使用 0600。切换 `GATEWORK_HOME` 后逐环境执行 `settings doctor`、`settings validate --all-environments`、`inventory list --offline` 和 `change --show <执行ID>`，核对原审批摘要、回执、工件和数据库。确认服务策略、执行归属和套接字长度。设备读回另行授权。新旧副本禁止同时写设备。回退时先停新系统并核对切换期间的回执。

托管 NetOps 变更的私有计划使用 schema 2，清单、SSH 主机密钥路径与批次目录相对当前环境。计划绑定已配置的主机密钥文件内容、连接策略及目标身份。根目录移动不会改变审批摘要，信任文件增删或变化需要重新审阅。旧版绝对路径计划不改写、不重签，继续用原工具查阅。

## 开发约束

NetOps 的 `bootstrap.Purpose` 和 `Layout.Locations` 定义公共用途、位置和默认搬迁规则。每个业务仓在 `operator.LayoutSpec` 声明实际存储和离线配置校验器，CLI 组装模块。MCP 网关与 CLI 复用 `gatewayconfig.LayoutSpec`，无需让 CLI 依赖网关进程。所有模块默认具备配置、日志和运行目录。新增用途时同步补齐目录方法、用途字典、保留规则、模块声明以及实际落盘和搬迁测试。网关的 `make check-layout` 用 Go 解析到的依赖执行静态检查和真实 CLI 演练，并进入 `make check`。

可执行入口调用 `cli.ProcessOptions(...).StartContext` 或 `cli.RunAppProcess`，服务请求逐次注入环境。库代码使用 `bootstrap.ResolveLayout`、`Layout.Environment` 和 `EnvironmentPaths.Module` 派生路径，按用途选择方法。SDK 中未设置 `GATEWORK_HOME` 的显式旧调用保留原路径契约。托管入口只接受 v4。检查新路径时同时执行 `python3 netops/scripts/check-layout.py --netops bin/netops` 和跨模块回放。

### 托管证据存储

从已加载的环境配置取得 `paths := profile.Storage()`。仅读取固定快照且无需加载配置正文时，可用 `env.StorageProfile(name)` 解析路径。两个接口都不创建目录。调用方仍需在打开存储前完成环境和权限校验。

| 用途 | 入口 |
|---|---|
| 活动缓存 | `snapshot.NewFleet(paths.Cache, inv)` |
| 导入备份和运行回显 | `snapshot.ImportSetAt(ctx, paths, profile.Name, inv, src, preview)` |
| 枚举固定快照 | `snapshot.SetIDsAt(paths.Snapshots)` |
| 读取快照并核对环境与设备身份 | `snapshot.OpenBoundSetAt(ctx, paths.Snapshots, profile.Name, id, inv)` |
| 读取历史配置 | `archive.OpenExisting(paths.Configurations)` |

`snapshot.OpenSetAt` 只负责打开固定快照和校验清单。直接使用它的业务调用方需要单独核验成员范围。清除活动缓存不影响固定快照或配置历史。

仅提供缓存目录的旧版 SDK 接口保留原有独立存储约定。新入口应使用上述显式路径。即使某个独立缓存目录恰好名为 `environments/lab/cache/shared`，SDK 也不会根据该名称切换到托管数据目录。
