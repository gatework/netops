# v2 配置解析、脱敏和作业迁移

## 配置树

`config.Parse` 先按原始输入检查字节和物理行上限，再移除 NUL 填充。`RawDigest` 标识原始输入，`Content()` 提供移除填充后的行索引，`Digest` 仍按规范化行以 LF 连接计算。构树时最多接受 64 级命令，根节点不计级数。超过上限时返回 `*parse.LimitError`，其 `Resource` 为 `depth`。取消或超限均不返回部分文档。

`parse.Tree` 现在接收上下文并返回错误。原有节点字段改为只读访问方法。

```go
root, err := parse.Tree(ctx, content.All(), parse.TreeOptions{})
if err != nil {
    return err
}
for child := range root.Children() {
    visit(child.Line().Number, child.Text(), child.Depth())
}
```

- 可通过 `ChildCount()` 和 `ChildAt(i)` 按位置访问。越界时返回 nil。遍历所有后代用 `Walk()`。
- `Parent()` 和 `Indent()` 分别提供父节点和缩进宽度。查询返回独立视图，不能用指针相等来判断同一节点。需要定位命令时采用文档身份与行号。
- 备份、比对、合规和同步检查区分取消、超时和资源上限。调用方既可使用 `failure.Primary`，也可通过 `errors.Is` 检查上下文错误或 `parse.ErrLimit`。

## 字面量脱敏

`secret.Redactor` 在原文上合并重叠或相邻的命中区间。注册 `abc` 与 `bcd` 后，`xabcdx` 输出 `x[REDACTED]x`。替换文本不再参与匹配。最小长度以字节计。模块独立维护与 expect 相同的完整字面量测试向量，expect 还负责处理跨分块及流结束时的不完整前缀。

## 调度器

五段数字 cron 使用 `github.com/robfig/cron/v3` 解析和计算下次执行时间。表达式允许星号、逗号列表、范围和步长。仅在 `ParseSpec(expr, loc)` 的 `loc` 参数设置时区，默认使用 UTC。拒绝时区前缀、月份或星期名称、问号和秒字段。星期日统一为 `0`。升级前将 `0 0 * * 7` 改成 `0 0 * * 0`，包含星期日的范围如 `5-7` 改成 `0,5-6`。

保留 `@hourly`、`@daily`、`@midnight`、`@weekly`、`@monthly` 和 `@every`。文本间隔至少一分钟，程序调用 `Every` 至少一秒。夏令时跳过的本地时间可能缺席，回拨时同一时刻的钟面读数可能出现两次。`Next` 在搜索窗口内找不到合法日期时返回零时间。

调度循环在前一轮结束后才安排下一轮，错过的执行不补跑。作业 panic 记录为 `internal`，不保留异常正文。历史记录、事件和观察者回调的 panic 独立隔离，不改写作业状态。回调必须响应上下文取消，不得调用 `runtime.Goexit`。
