# CLI 与 MCP 操作结果 v2

## 读取结果

CLI 默认保留各命令的人读输出。传入 `--json` 或 `--format json` 后，业务结果写到 stdout，一次一份文档。进度、日志和错误提示走 stderr。帮助、补全和交互提示遵从终端约定。MCP 客户端读取工具的 structuredContent，stdio 的 stdout 只承载协议帧。目录检索、资源、提示词及管理命令有各自的协议。

下面展示一个省略可选时间字段的参数错误示例。请求 ID 每次生成，不能用于重放或授权。

```json
{
  "schema": "gatework.operation.v2",
  "operation": "netops.backup.remote",
  "request_id": "EXAMPLE",
  "result_version": 1,
  "status": "invalid",
  "result": null,
  "evidence": [],
  "issues": [
    {"code":"invalid_arguments","field":"save","reason":"use_change_plan_kind_save","exit_code":2}
  ],
  "next_actions": []
}
```

| 字段 | 消费规则 |
|---|---|
| schema | 固定为 gatework.operation.v2，不认识的外层版本需停止解析 |
| operation | 稳定的点分操作名。选择操作变体时区分离线、刷新和实时 |
| result_version | 正整数。与 operation 一起决定 result 的解码方式 |
| request_id | 不透明关联 ID。CLI 完成日志、MCP 审计及业务结果由入口传递 |
| status | 本次调用的公共结果，见下表 |
| result | 成功或部分成功的领域载荷。失败可为 null。不可假定始终是对象 |
| evidence | 证据引用、列表或来源对象。按该操作的契约读取 |
| issues | 诊断数组。按每项的 code 处理，不解析本地化文案 |
| next_actions | 建议数组。再次调用时仍需校验权限和环境 |
| state、generated、pagination、freshness、artifacts | 可选。保留生命周期、生成时间、分页、来源兼容字段或导出引用 |

`operator.ResultSchema()` 是公共 schema 的 Go 定义。每个操作另外提供 input_schema 和 output_schema。程序使用 `netops describe OPERATION --json` 或 MCP tools/list 获取具体形状。信封允许附加字段。不要据此把未知操作当作已授权操作。

## 状态和退出码

| status | CLI 退出码 | 软件处理 |
|---|---:|---|
| ok | 0 | 调用完成。仍需看领域状态和证据 |
| partial | 1 | 已有部分数据，检查缺项、未覆盖设备和失败原因 |
| failed | 1 | 操作失败，按 code 处理 |
| denied | 1 | 权限不足，仅返回允许的诊断信息 |
| invalid | 2 | 参数或设置有误，先修正输入 |
| findings | 3 | 已完成并达到检查阈值 |
| needs_review | 4 | 状态未定，保留执行或批次 ID，禁止自动重发 |
| requires_operator | 4 | 转交运维人员。MCP 返回交接指引，不执行建议的命令 |
| interrupted | 130 | 中断。写入可能已发生时优先返回 4 |

MCP 中 invalid、denied、failed 和 interrupted 标记为工具错误。传输错误单独处理。某操作保留 `state=pending` 且 `status=ok` 表示成功创建待审记录。任何自动化都不能以此推断对方已批准或设备已执行。遇到 unconfirmed，外层为 needs_review。运行配置复核的 running_verified 保存在变更回执中。

正常机器输出只写一次。标准输出断管或短写时无法保证有完整文档，调用方要同时检查退出码和 JSON 解码。如果本地已知发送但结果无法交付，退出 4，按原执行记录复核。已写出的命令不会因打印失败自动重放。

## 迁移旧脚本

| 旧读取方式 | v2 方式 |
|---|---|
| 把 schema 拆成动作和版本 | 校验公共 schema 后读 operation、result_version |
| 依赖 netops.describe.v2 / netops.describe.v1 | operation 固定 netops.describe，分页 2，具名详情与完整目录 1 |
| 从 CLI 文本提取错误或仅判断非零退出 | 对出错的调用也读 stdout，再按 status 和 issues[].code 处理 |
| 用 pending、approved、accepted、verified 等作调用状态 | 查看 state 和领域回执。调用结果另看 status |
| 直接执行下一步建议或把任意命令交给模型 | 只使用调用者可见、输入已声明的操作。人工交接时中止自动链 |
| 使用 backup save 或传输时顺带保存 | 独立创建 change --plan --kind save，人工复核和确认 |

一个能同时保留失败结果与退出码的例子如下。该脚本只读本地资料。

```sh
out=$(mktemp)
trap 'rm -f "$out"' EXIT
rc=0
netops inventory list --offline --json >"$out" || rc=$?
jq -e '.schema == "gatework.operation.v2"
  and .operation == "netops.inventory.list"
  and .result_version == 1
  and (.request_id | type == "string" and length > 0)' "$out" >/dev/null || exit 1
jq '{operation,request_id,status,issues,targets:.result.targets}' "$out"
exit "$rc"
```

## 访问边界

个人 stdio 和 HTTP 均以服务端注册表为准。查询、显式只读采集、规划及复核的权限分开授予。跨域查询按来源再次投影。设备级授权不等于整个快照的访问权限。敏感设置、原始文件和备份另有访问要求。

普通设备写操作使用 operator_cli 人工交接。原有受控部署继续在有明确配置的托管环境中执行，沿用审批、操作者确认、审计和回执约束。新增 netops.change.plan.save 只规划，要求 snapshot 和计划权限。MCP 中移除 netops.backup.save 与 netops.migrate。变更权限或结果 schema 后，逐条复核 reviewed_access.json 中的指纹、权限和作用域。

## 入口与兼容调用

配置 `GATEWORK_LOG_LEVEL=info` 后，CLI 的 `finished` 记录按 `request_id` 关联交付文档。记录中的 `status` 是操作结果，`code` 是最终进程退出码，`delivery_failed` 单独指示输出失败。多种结果共享退出码 1 或 4，消费端应直接读取 `status`。如果写操作已发送但回执无法输出，保留原执行 ID 并先复核。

开发者在每次调用中创建独立的 `cli.Delivery`，把 `Output` 交给新建的 Cobra 树，按顺序使用 `cli.Configure`、`cli.Execute`、`cli.ConfigureFailure`，在返回时推迟执行 `Finish`。文本入口若有明确领域状态，可用 `ReportStatus` 或令返回错误实现 `ResultStatus() string`。禁止向日志传入命令参数、设备原文和底层写入错误。需要在 Cobra 启动前识别带值参数的进程可使用 `cli.RunCommandProcess` 并传入无副作用的命令树构造函数。

`operator.Runner` 通过 `term.OutcomeWriter` 或普通 `io.Writer` 交付完整的同一份文档。v2 必须带齐所有公共字段并使用已声明的状态，未知公共版本一律拒绝。兼容层仅对旧式领域文档补足版本、状态与建议，保留分页及其他附加信息。最外层重新绑定操作名和请求 ID。已交付的完整结果不因事后取消而消失。取消后才提交的结果可保留 `interrupted` 或 `needs_review` 及已有引用。判断是否已向设备发送需查询独立执行回执，不能信任普通业务字段中的 `stored`。
