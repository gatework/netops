# 专业 CLI 的工件输入与导出

每次调用创建一个 `artifact.Workspace`，用 `defer workspace.Close()` 回收临时文件。只读查询没有工件参数时无需创建目录。调用方持有业务语义，包括接受的文件类型、输出名称、依赖文件和返回文档中的引用。

## 输入

传入相对工件根目录的引用，例如 `capture/config.json`。声明 `FileOnly`、`DirectoryOnly` 或 `FileOrDirectory`，与原生命令支持的形状保持一致。输入目录树只接受普通文件和目录，拒绝隐藏路径、上级路径和符号链接。

`Stage` 共享一次调用的暂存目录和 256 MiB 输入预算；重复引用同一普通文件复用已暂存副本。默认目录遍历上限为 8192 个条目。Firemon 的工单与关联计划共用目录，并采用原有的 4096 个不同文件上限。Fabric 的两个比较输入使用 `StageIsolated`，各自有独立的目录与预算。依赖采样时间的 Baseline、Wireless、Fabric 和 SWTele 通过 `PreserveTimes` 保留文件修改时间。

## 输出

原生命令先在私有工作目录生成文件。Baseline、Wireless 和 Firemon 使用 `CreateOutputDir` 和 `PublishDirectory` 一次发布整个目录，返回目录和包含目录前缀的文件引用。SWTele 用 `PublishFile` 返回单个文件的平面引用。Fabric 用 `PublishNamedFile` 保留导出文件原名，并沿用 256 MiB 单文件发布上限。发布在工件根目录内通过重命名完成，操作失败时清理未发布的文件。

已有引用仍从原工件根目录读取。无需改写既有配置、快照或导出目录。
