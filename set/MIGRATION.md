# 从 netops v0.25.0 迁移

整数集合沿用 `github.com/gatework/netops/set`，双栈地址集合使用其子包 `ipset`。两者随 `netops` 一起交付。先用已固定的旧版导出有代表性的测试样本，尤其是省略字段、显式空值、全量 VLAN、IPv4 映射地址和已持久化的关系。

## API 对照

| 旧用法 | 新用法 |
| --- | --- |
| `s := set.New(rs...)`，返回指针 | 同一调用返回值 `set.Set[T]` |
| `s, err := set.Parse[uint16](text)` | 成功返回集合值，失败返回空值及错误。先处理错误 |
| `s.Add(lo, hi)` | 批量导入用 `b.Add(lo, hi)`，最后 `s := b.Build()` |
| `s.Merge(t)` | `s = s.Union(t)`，或在构造期间调用 `b.AddSet(t)` |
| `s.Clone()` | `snapshot := s`。复制指针仍然指向同一个变量 |
| `s.Intersection(&t)`、`s.Difference(&t)` | 传入值 `t`，接收返回的集合值 |
| `s.Compare(t) == set.RelationOther` | 分别处理 `RelationOverlap` 与 `RelationDisjoint` |
| `s == t` 的指针身份比较 | 按成员比较用 `s.Equal(t)`。集合含切片，不能作为 map 键 |

`RelationUnknown` 的值为 0，`Equal`、`Superset`、`Subset` 的编号仍为 1、2、3。旧编号 4 保留且 `Valid` 返回 `false`。部分重叠与相离分别为 5、6。旧记录若只有 4，必须取回两侧集合重新计算，无法重算时保留未知状态。跨模块以命名常量显式映射，避免强转。

## 可选字段与线格式

- `nil *set.Set[T]` 可以表示字段缺失。若业务需要区别“未下发”和“明确清空”，保留可选指针，并在操作前判断 `nil`。复制含指针的计划后，若还会解码或替换指针所指的变量，应先复制变量再取地址。
- 值和指针都会使用文本编码。JSON 中一个空的集合值是 `""`。旧代码若依赖非指针值编码成 `{}`，须先迁移记录。JSON 的 `null`、字段缺失及设备的 `all`/`none` 由外层协议定义。
- 原整数列表仍支持 `-5--3,7`。统一按 `errors.Is` 分类错误。超出文本预算的导入应按完整记录分批解析，全部验证成功后用 `Builder.AddSet` 汇总。不要把解析失败的部分结果发布给查询方。

## 迁移地址调用方

`ipset.New(prefixes...)`、`ipset.FromAddr(addr)`、`ipset.FromRange(lo, hi)`、`ipset.Parse(text)` 和 `ipset.Builder.Build()` 都返回 `(ipset.Set, error)`。已校验的域对象可以封装这些构造器。`ipset.Range` 通过 `From()`、`To()`、`Prefix()` 和 `String()` 读取。

IPv4 映射地址属于 IPv6。若业务把映射地址解释为 IPv4，单地址和查询值可用 `Addr.Unmap`。只有完全位于映射空间且前缀长度至少为 96 的块，才可以转换为长度减 96 的 IPv4 前缀。更宽的 IPv6 前缀可能在差集后留下恰好落在映射空间的片段。若现有文本格式读回该片段会改变地址族，应拒绝写出或升级协议。

例如 `::fffe:0:0/95` 减去 `::fffe:0:0/96` 得到 `::ffff:0.0.0.0/96`。库会把它作为 IPv6 往返。无条件折叠映射前缀的业务解析器会把它当作 IPv4 全域，必须单独覆盖这个回归场景。

## 管理地址与设备清单

`device.ParseAddressRange` 返回 `ipset.Range`。可用 `From`、`To`、`Prefix`、`Contains` 和 `IsValid`。需要编译整批过滤条件时使用 `device.ParseAddressSet`，查询前先校验地址并按管理地址约定执行 `Unmap`。设备层支持 `192.0.2.1-7` 缩写，通用 `ipset.ParseRange` 要求两个完整地址。清单查询用 `IsEmpty` 判断是否配置了包含条件，无需为每行展开 CIDR。

## 联调、交付与回退

1. 从模块根目录执行 `make check` 和 `make fuzz-set`。同机、同一 Go 版本复测构造、查询、比较、并交差及下游的规则评估。
2. 在消费模块和 `netops` 之外建立临时工作区，加入所有要联调的模块。用 `GOWORK` 指向该工作区并从各模块执行 `go test ./...`。工作区通过只说明这些源文件能够共同工作。
3. 发布包含两个包的 `netops` 后，按实际版本更新消费模块的 `go.mod`，运行 `GOWORK=off go mod tidy` 和 `make check`。先验证直接消费库，再验证上层应用。不要提交本地工作区或路径替换。
4. 回退时一并回退调用方代码和 `netops` 版本，恢复旧版可读的记录。遇到新关系编号或新地址编码时，优先从原始输入重新构造。若输入不足，不猜测策略结论。
