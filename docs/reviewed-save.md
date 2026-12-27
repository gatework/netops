# 部署附带保存的审批与回放

部署时设置 `Save: true`，必须同时提供 `SaveProcedures`。按目标设备的 `device.Device.ID` 建表，每个计划对应一条已审规程摘要。计划 ID 和管理地址均不能代替设备 ID。缺项、多余项、重复目标、无效摘要，或者关闭保存时仍附带规程，均在拨号前拒绝。

## 规划与审阅

1. 组合根离线解析平台驱动，将 `connector.SaveDigest(driver)` 的返回值与目标、配置基线和完整计划一起固定在审阅件中。切换保存策略或驱动规程时生成新审阅件。审批后的执行入口不得重新生成一组摘要来替换原值。
2. 以 `request.ChangeSet()` 为审批对象。保存场景由 `change.SaveMemberDigest` 逐设备绑定计划摘要、目标 ID 和规程摘要，策略版本写在散列域中，之后用 `change.SetDigest` 生成与顺序无关的集合摘要。未启用保存时结果与 `ops.ChangeSet(plans)` 一致。普通部署审批不授权附带保存。
3. 先用 `journal.SavePlan` 保存各计划信封。对启用保存的计划调用 `journal.ApproveSaveSet(ctx, planIDs, procedures, approval)`。它在同一事务中逐项校验已存信封、设备和规程的对应关系、审批时间和集合摘要。无保存的计划继续调用 `journal.ApproveSet`。两者均通过 `journal.SetApprovals(ctx, digest)` 读取，填入 `Governance.Request.Approvals`。调用方仍需提供适用于该环境的审批策略、主体授权、租约和执行日志。

## 执行与复核

- `ops.Deploy` 在调用外部授权函数前复制规程表。设备通过基线检查且实际需要变更时，适配器先做整批预检并调用 `ops.ReviewedSaver.CheckSave`，确认无漂移后才能执行检查点或发送配置。已满足的计划、只读预检和健康检查失败的计划均不会额外发送保存命令。
- 正常写入经过运行配置回读和健康门禁后，`apply.Attempt.Save` 先持久化唯一的保存意图并复核授权，再调用 `ops.ConfirmSave`。不要在外层重复登记。会话必须在发送处复核冻结规程，恰好调用一次发送前回调，遇到回调错误立即停止。未实现 `ReviewedSaver` 的旧会话不允许降级成裸 `Save`。
- `ConfirmSave` 保留失败回执。仅接受已尝试、已发送、肯定应答且无不确定性的结果。肯定应答只能证明该命令已被设备接受。启动配置需要独立回读证据。即使 `Outcome.Saved` 已记录应答，也要检查执行记录的最终状态、日志落盘和会话关闭结果。
- 任何已发送但应答不明、关闭失败或回执落盘失败的执行都需只读核查。不得自动重发、覆盖未决回执或自动回滚。原审批只覆盖原有目标和规程。
