# 业务接入与验收

## 一、依赖方向

沿用 Go 1.27 的标准库和现有依赖。业务模型与规则留在各领域内。应用入口用构造函数装配清单、凭据、租约、日志和存储，每个消费者只声明所需的小接口。netparse 负责解析，expect 负责会话匹配，net-connector 负责设备和厂商交互。netops/v2 维护与厂商无关的配置、预算、证据、批处理和执行协议。SWTele 只消费 Fabric 与 Wireless 公开的业务模型。netops-cli 组合能力，net-mcp 投影同一批操作声明。

## 二、接入契约

| 边界 | 调用方应做的事 | 必测情况 |
|---|---|---|
| 入口 | Cobra 根命令调用一次 Configure。进程使用 RunCommandProcess，传入同一命令树工厂。用 bootstrap.OperationLogger、log/slog 和上下文传递请求 ID | 不合法的日志级别、错误参数、冲突格式、取消、输出短写 |
| 配置 | 使用 bootstrap 的环境和文件解析。文件相对路径从声明位置解析。按需取凭据并区分缺失、拒绝和取消 | 凭据文件丢失、空文件、无设备权限、固定批次禁止拨号 |
| 设备 | 由 net-connector/bootstrap.ServiceLimits 注入名额和预算。Local 保留前台生命周期，Request 限制服务请求。已有预算继续使用。先选目标，再校验身份、视图和 SSH 状态 | 并发上限、动态命令、第二阶段预算耗尽、关闭后仍保留回执 |
| 采集 | 使用 ops、collection 和 store/snapshot 的显式预算。记录每条命令的身份、采集 ID、来源、时间和合并结果。缺少必需命令时保留部分结果 | 同地址异视图、旧成功加新失败、缓存损坏、部分命中、重试重复计费 |
| 执行 | 生成固定目标和保存规程的计划。执行授权独立于请求内容。回读并验证后用 Attempt.SaveWithReceipt。只保存的适配器提供 SaveReviewedWithReceipt | 摘要变化拒绝发送、发送后丢确认、持久化失败、确认后断开、只读复验 |
| 输出 | 声明 WithResultVersions。外壳固定，按 operation 和 result_version 选择解码器。小型只读用例可用 BindQuery，分页和证据投影保留领域适配器 | 错误 ID、错误版本、无结果、部分证据、受限目录、不可编码的结果 |

保存回执分开记录 attempted、sent、confirmed、startup_verified 和 uncertain。启动配置须有独立验证。一次已确认的保存遇到会话关闭或落库失败时，先保留那次发送与应答，再把执行交给人复核。禁止用重试掩盖结果不确定的变更。

## 三、迁移和发布

- 旧环境留作只读档案，使用旧版本查询。隔离凭据和任务。全新数据根重新采集，重新拟案、复核和审批。禁止恢复旧审批、锁和在途执行。
- 首先验证共享库，再验证 Fabric、Wireless 和 Baseline，然后是依赖前两者的 SWTele，最后验证组合 CLI 与 MCP。核对每个模块的实际依赖图、无持久 replace、无旧 NetOps 依赖。工作区联测和独立模块测试分别记录。
- 生产放行还要求明确目标机型与软件版本、真实维护窗口、执行人、变更单、带外恢复能力与业务核验。模拟应答和单元测试不构成现场放行。旧候选资料见[消费端差异](consumer-migration.md)。
