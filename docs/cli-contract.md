# 网络运维 CLI 契约

适用于 NetOps CLI、Fabric、Wireless、Baseline、SWTele、Firemon、BAM，以及后续采用 NetOps 的命令行工具。业务模块负责解释设备数据，NetOps 负责操作员可以跨工具复用的行为。Expect 和 Net Connector 提供会话和采集能力，库的入口接受调用方的 context 和明确的执行模式。

## 从资料到结论

| 用户的任务 | 命令或参数 | 可以依赖的行为 |
|---|---|---|
| 告诉工具去哪里找设备 | `--environment NAME` | 环境绑定清单、缓存、设备身份和配置视图 |
| 设置工具 | `settings show`、`settings validate [FILE]`、`settings import FILE` | 查来源、校验结构、安装设置；导入可先用 `--dry-run` 预览 |
| 导入已有资料 | `cache import DIR --environment NAME` | 从目录读取，按清单匹配设备，返回固定快照 ID 和逐台导入结果，选中但缺少资料的设备也有记录。预览加 `--dry-run` |
| 了解缓存覆盖 | `cache status` | 列出所选设备的配置、回显和最近采集状态 |
| 复核当时的证据 | `snapshot list`、`snapshot show ID`、查询时加 `--snapshot ID` | ID 标识一次固定导入。重复导入相同证据得到相同 ID。较早的观测可用于复核 |
| 查现在的状态 | 支持联机的查询使用 `--live` | 即使缓存仍有效也读取本次数据。失败和部分成功须可见 |
| 断网查最近结果 | `--offline` | 只读本地证据，明确标出缺失、过期或无法校验的部分 |
| 选目标与并发 | `--select EXPR`、`--exclude EXPR`、`--parallel N` | 先按清单选设备，再采集；排除优先。并发数为正整数 |
| 执行设备变更 | `change --plan`、`change --show REF`、`change --apply PLAN_ID --confirm PLAN_ID`、`change --verify ATTEMPT` | 审阅的目标和操作绑定到摘要。一次执行生成独立回执；复核关联这次执行 |

完成资料导入后，同一环境中的工具可以消费自己支持的证据。设备基线使用配置，Fabric 和 Wireless 的部分诊断还需要运行回显。SWTele 的 `ledger build --snapshot ID` 用固定证据生成台账，后续用 `--batch` 指定分析批次。Firemon 的策略命中计数须携带自己的采样时间，历史配置本身无法证明当前命中情况。每个命令只应公开它能执行的操作。

## 配置和证据目录

共用环境清单、SSH 设置和有效期在 `~/.gatework/netops.yml` 的 `environments.<环境>` 中声明。模块设置位于 `~/.gatework/<工具>.yml`。读旧配置时也支持 `~/.gatework/environments/<环境>.yml`。环境引用清单、连接策略和凭据文件，工具设置引用本领域的策略、意图和显示选项。相对路径以声明它的文件为基准。进程环境覆盖凭据文件中的同名值。查看帮助或回放证据时无需加载凭据。

每个环境使用数据根目录下的 `<环境>.sqlite` 存储带来源的采集与结构化投影。通过 `netops export -o FILE` 导出版本化 SQL 视图，通过 `netops export --private -o FILE` 备份完整数据库。设备原文文件使用 `.txt` 扩展名，单条导出需提供能核对字节和摘要的观测 ID。

v2 的默认数据根为 `~/.local/share/gatework/v2`。文件归档位于其下的 `environments/lab` 目录。旧版私有数据仅供旧版工具查看。

| 相对位置 | 用途 |
|---|---|
| `cache/` | 可刷新的设备配置和运行观测 |
| `snapshots/<ID>/` | 固定证据、设备身份、观测时间及缺失记录 |
| `tools/<工具>/` | 台账、历史、变更计划、批次和执行回执 |

`GATEWORK_CONFIG_HOME` 和 `GATEWORK_DATA_HOME` 分别覆盖设置根和数据根的父目录。`GATEWORK_DATA_HOME=/srv/gatework` 会使用 `/srv/gatework/v2`。跨工具的设备变更租约位于数据根的 `leases/`，继续使用同一租约根协调在线写设备。清理缓存时只处理可重建资料，快照、数据库、录像和执行记录各自管理。设置导入支持预览。升级时先停止旧版写入者，再用新版重新采集。

## 参数和默认值

- `--settings FILE` 指工具设置。使用 `--no-settings` 跳过自动发现。设置中的相对资源路径以设置文件所在目录解析。
- 环境的选择顺序是显式参数、`GATEWORK_ENVIRONMENT`、工具设置的 `environment`、共享设置的 `environment`、`default`。环境清单内用稳定设备 ID、管理地址、平台及视图区分目标。
- `--env-file FILE` 指凭据文件。帮助、版本、设置校验和固定快照回放可在没有设备凭据时运行。
- 外部目录只在导入或明确的导出操作中出现。查询中的 `--snapshot` 接受 ID。`--live` 与显式快照、`--offline` 互斥，冲突在连接前返回。
- 普通查询使用当前环境最近的本地证据。显式采集通过 `collect`、`--collect` 或 `--live` 发起。按时间复核时，保留实际来源、观测时间、缺口和刷新失败原因。
- 使用完整的长参数编写脚本。保留 `-h` 给帮助、`--version` 给版本、`-o` 给输出。避免跨工具复用相同短参数来表达不同概念。

## 变更动作

实现设备变更的工具使用同一个 `change` 入口。每次调用选择一个动作，业务参数随动作校验。脚本从旧子命令迁移时，将动作名改为对应的长参数。用操作名、计划摘要和执行 ID 核对业务对象。保存启动配置单独走 `netops change --plan --kind save --snapshot ID` 和人工执行流程。

| 动作 | 输入与结果 |
|---|---|
| `--plan` | 接收工具的意图、配置或变更来源，生成可审阅计划。需要区分计划种类的工具通过规划参数选取。 |
| `--show REF` | 读取已有计划或工具支持的执行回执。 |
| `--apply PLAN_ID --confirm PLAN_ID` | 两个值必须匹配完整计划摘要。通过确认、设备授权与执行门禁后才可写设备。 |
| `--verify ATTEMPT` | 读取执行回执并复核已执行的结果。 |

互斥动作、旧动作位置参数和执行确认错误在打开计划或设备会话前返回退出码 2。业务专用的恢复计划沿用 `--plan`，保存后再用自己的摘要执行。普通查询和数据管理继续使用各自的领域命令。

Fabric 从运行快照和意图生成计划，也可用 `--plan --rollback-from EXECUTION_ID --switch IP` 生成恢复计划。Baseline 从检查报告生成修复计划。Firemon 可用 `--show FILE` 审阅导出的审批文件。NetOps 原先放在计划动作后的业务类型改用 `--plan --kind deploy` 或 `--plan --kind topology`。

## 帮助与终端

根帮助先说明能解决的运维问题，给出可执行的日常示例。每个工具用本领域的任务命名分组，例如无线的终端定位、防火墙的访问核查。每个公开命令恰好属于一组。最后的「其他命令」包含 help 和 completion。子命令帮助给出参数、输入类型和预期作用。例子使用文档地址、示例环境和占位 ID。

已接入 `cli.Configure` 与 `cli.Execute` 的命令可以用 `--help --json` 或 `help 子命令 --json` 查看机器帮助。支持格式选择的命令也接受 `--help --format json`。操作名为 `<工具名>.help`，结果版本 1，返回命令路径、用法、说明、示例、子命令和公开选项。选项只显示名称、类型和用途。

需要联动运行参数的工具可用 `cli/settings.ResolvedCommand`。默认的 `show` 和 `validate` 使用只读解析器，未找到自动发现的设置文件时仍检查环境。显式 `validate --syntax-only` 和 `import` 校验来源文档。解析器不得登录设备或写入业务数据。

标准输出承载结果。进度、警告、缓存回退说明、错误进入标准错误。`--format json` 和 `--json` 同义；互相冲突的格式参数返回用法错误。命令按[统一操作契约](operation-v2.md)输出一份 JSON 文档。使用 `operation` 和 `result_version` 区分业务结果，调用状态看 `status`。JSON 写入失败也要反映在退出状态。

终端收到的设备标签、账号和提示符须经过单行转义。普通查询可关闭标准输入运行。交互期间通过共享终端入口管理回显，按回车不会在结果中插入空行，退出时恢复终端。受控变更只接受与计划匹配的显式确认。

| 退出码 | 脚本含义 |
|---:|---|
| 0 | 操作成功 |
| 1 | 运行失败、数据不完整或查询对象未找到；检查结果中的逐设备状态 |
| 2 | 用法、设置或参数组合无效 |
| 3 | 获得确定的领域结论并达到报告阈值，例如合规违规或流量未放通 |
| 4 | 结论待复核，例如不能确认设备是否完成变更 |
| 130 | 操作被中断 |

## 接入与验收

1. 用 Cobra 注册领域命令。用 `cli.ApplySections` 声明有序的领域分组，用 `cli.Configure` 注册帮助、输出格式与参数校验，用 `cli.Execute` 运行命令和检查输出错误。二进制入口用 `cli.RunProcess`。
2. 环境读取复用 `bootstrap.Env` 和 `cli.ReadOptions`，设备筛选复用 `cli.DeviceSelector`。设置、缓存和固定快照命令分别复用 `cli/settings`、`cli/cachecmd`。诊断接收已选择的证据，按本模块的能力处理缺项。
3. 用真实二进制从仓库外运行 `--help`、`--version` 和示例中的只读命令，分别捕获 stdout、stderr 和退出状态。断开标准输入覆盖自动化场景。递归检查子命令帮助里的路径、ID、数据单位和相互冲突的参数。
4. 对一次有缺项的导入检查逐设备状态。对同一资料重复导入、预览导入和较早资料重放分别验证 ID、写入范围和缓存时间。涉及写设备的命令通过可计数的测试传输验证拒绝或复核时的写入次数。

在 NetOps 仓库运行 `python3 scripts/check-cli-contract.py /path/to/fabric /path/to/baseline /path/to/firemon /path/to/netops` 可验收完整的变更命令集。也可单独传入任意工具。检查程序在临时用户目录中遍历帮助，校验 JSON、退出码、动作互斥与摘要确认。


## 面向 agent 的路由

`netops describe [操作 ID] --json` 与 `net-mcp` 的 `tools/list` 发布已链接模块的操作契约。专业模块定义业务参数和处理器。操作 ID 使用点号，MCP 工具名使用下划线。新路由需声明读取、采集、规划、复核或人工操作效果，输入 schema 仅接受已登记业务参数。会写设备的操作提供人工 CLI 交接。

结构化查询给出 `schema`、`status`、`result`、`evidence`、`issues` 和 `next_actions`。采集与执行回执使用各自的稳定 ID。后续查询携带 ID 时须绑定原环境和来源，保留当时的设备身份、采样时间和局部失败。


### 操作发现、证据和交接

默认目录每页列出 25 项，用模块或任务筛选，用操作 ID 读取完整声明。具名工具的可见性取决于当前端点、环境与调用者权限。一次后续建议同时给出操作 ID、原生 CLI 的参数数组和 HTTP 工具实参。自动化客户端按数组传参；人工操作可复制文本视图中的命令。重放指定采集时，证据不足应指出缺少的成员和采集 ID。

跨模块查询中的 `collection_id` 指一次环境采集，`device_key` 指该采集中的成员。专业模块的 `snapshot`、`batch` 和 `plan` 分别沿用各自的资料及生命周期契约。可编程的原因放入 `issues[].code`；目标、设备键和采集 ID 单独返回。机器模式下，参数校验失败也写出结果信封，并保留原退出码。
