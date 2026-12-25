# set

用规范化闭区间判断 VLAN、端口和 IPv4/IPv6 地址的覆盖关系，计算交集和缺口。这两个包属于 `github.com/gatework/netops`，要求 Go 1.26.0 或更高版本。`set/...` 的实现和测试只依赖自身与标准库。

- `set.Set[T]` 适用于内置整数及其派生类型，包括带符号范围。
- `ipset.Set` 使用 `net/netip`，同一个集合可以同时包含两种地址族。整个 IPv6 地址空间只需要一个区间。
- 两种集合的零值都是空集。值可以安全复制、复用和并发读取。用 `Builder` 批量构造，用 `Equal` 判断相等。

## 使用版本

从 `netops v0.26.0` 起，导入 `github.com/gatework/netops/set` 和 `github.com/gatework/netops/set/ipset` 即可使用这两个包。旧版整数集合使用指针和可变方法，升级前请阅读[迁移指南](MIGRATION.md)。在模块根目录运行 `go test ./set/...` 可验证示例。

## 判断覆盖和缺口

已有地址覆盖 `192.0.2.0/25`，需求是 `192.0.2.64` 到 `192.0.2.191`。两者有交集，需求中还有 64 个地址未被覆盖。

```go
package main

import (
	"fmt"
	"log"
	"net/netip"

	"github.com/gatework/netops/set/ipset"
)

func main() {
	have, err := ipset.Parse("192.0.2.0/25")
	if err != nil {
		log.Fatal(err)
	}
	want, err := ipset.Parse("192.0.2.64-192.0.2.191")
	if err != nil {
		log.Fatal(err)
	}
	p := netip.MustParsePrefix("192.0.2.0/24")
	fmt.Println(have.ContainsPrefix(p), have.OverlapsPrefix(p)) // false true
	fmt.Println(have.Compare(want))                            // overlap
	fmt.Println(have.Intersection(want))                       // 192.0.2.64/26
	fmt.Println(want.Difference(have))                         // 192.0.2.128/26
}
```

`want.Difference(have)` 返回待补齐的部分。反过来的 `have.Difference(want)` 返回已有集合中超出需求的部分。规则顺序、动作、域名解析、未知对象和设备能力由业务层处理。解析失败时先处理错误，避免把不确定的输入解释为空集。

## 批量构造整数集合

```go
var b set.Builder[uint16]
b.Add(80, 80)
b.Add(443, 443)
ports := b.Build()
b.Add(8080, 8085)
expanded := b.Build()
fmt.Println(ports.Compact())    // 80,443
fmt.Println(expanded.Compact()) // 80,443,8080-8085
```

也可以用 `set.Parse[uint16]("10-20,30,15-25")` 读取列表，或用 `set.New(set.Range[uint16]{Min: 10, Max: 20})` 构造。整数值的类型范围由 `T` 决定，VLAN 号等业务限制由调用方检查。

## 查询与关系

`a.Compare(b)` 按下表从上到下判定。关系是集合关系，不提供排序。`IsSubset` 和 `IsSuperset` 包括相等，严格包含使用 `IsProperSubset` 和 `IsProperSuperset`。

| 返回值 | 含义 |
| --- | --- |
| `set.RelationEqual` | 成员相同，包括两个空集 |
| `set.RelationSuperset` | a 严格包含 b，包括非空集对空集 |
| `set.RelationSubset` | a 是 b 的真子集，包括空集对非空集 |
| `set.RelationOverlap` | 有共同成员，双方各有对方未覆盖的成员 |
| `set.RelationDisjoint` | 两者均非空且没有共同成员 |

`Overlaps` 只回答交集是否非空。它在两边相等且非空、或其中一方被另一方完全覆盖且非空时也返回 `true`。空集与自身 `Equal`，但没有共同成员。

| 操作 | 契约 |
| --- | --- |
| `Contains` | 单点查询。无效或带 zone 的地址不匹配 |
| `ContainsPrefix` / `OverlapsPrefix` | IP 前缀的全覆盖 / 任意相交。无效前缀均返回 `false` |
| `Union` / `Intersection` / `Difference` | 返回新值，可共享不可变存储 |
| `Len` / `Size` | 分别为区间数、成员数。后者超出 `uint64` 时返回 `0, false`，如 IPv6 `/64` |
| `Min` / `Max` | 空集返回零值和 `false` |
| `All` / `Ranges` | 可重复遍历的有序快照 / 可由调用方修改的切片副本 |
| `ipset.Set.Prefixes` | 按地址顺序返回最少且精确的 CIDR 列表 |
| `ipset.Range.Prefix` | 仅在整个区间恰好是一个 CIDR 时返回该前缀和 `true` |

## 输入和序列化

- `set.New` 和整数 `Builder.Add` 接受反向端点。`set.Parse` 拒绝降序区间，负数区间可写成 `-5--3`。空白列表表示空集。`Compact` 为列表格式，`String` 保留 `{[1,4], [7,7]}` 形式。
- `ipset.Parse` 接受非空逗号列表。每项是单个地址、CIDR 或两个完整地址组成的闭区间。CIDR 自动屏蔽主机位。拒绝空项、zone、反向或跨族区间及 `any`、`none` 等业务关键字。
- `ipset.New` 接收 `netip.Prefix`，`FromAddr` 和 `FromRange` 接收地址。只需单个区间时用 `ParseRange`、`NewRange` 或 `RangeOfPrefix`。`ParseRange` 拒绝任何列表，哪怕各项可以合并。IPv4 排在 IPv6 之前。`::ffff:192.0.2.1` 是 IPv6，与 `192.0.2.1` 不相等。需要折叠时，调用方应在导入、查询和持久化三个边界采用同一策略。
- `ipset.Builder` 记录首次错误，此后 `Build` 持续返回空集和错误，`Reset` 后可复用。已经发布的集合和迭代器保持原值。两种 Builder 在首次使用后都不能复制或无同步地并发使用。
- 两种集合均实现 `encoding.TextMarshaler` 与 `encoding.TextUnmarshaler`。空集编码为零长度文本，对应 JSON 字符串 `""`。`ipset.Parse("")` 仍报告错误。`UnmarshalText` 只有在整个输入成功时才替换目标，调用方须独占目标变量。
- 文本输入最多 8 MiB、65,536 项，合并前就计入重复项。`MarshalText` 拒绝超过 65,536 个区间的结果，避免产生解码器无法读回的记录。类型化构造和集合运算不限项数。错误可用 `errors.Is` 匹配 `set.ErrSyntax`、`ipset.ErrInvalidAddress` 或各包的 `ErrLimit`。

## 成本与验证

令 n、m 为输入的区间数，k 为输出的前缀数。所有集合运算都无需逐个展开成员。

| 操作 | 最坏时间 | 额外空间 |
| --- | --- | --- |
| `New`、批量添加后首次 `Build` | O(n log n) | O(n) |
| 值复制、`Len`、`Min`、`Max`、无新增时的 `Build` | O(1) | O(1) |
| 单点和单前缀查询 | O(log n) | O(1) |
| 相等、包含、相交、`Compare` | O(n + m) | O(1) |
| 并、交、差 | O(n + m) | O(n + m) |
| `Size`、遍历 `All` | O(n) | O(1) |
| `Ranges` | O(n) | O(n) |
| `Prefixes` | O(k × 地址位宽) | O(k) |

```sh
make check
make fuzz-set
GOWORK=off go test -run '^$' -bench . -benchmem -count=10 ./set/...
go doc ./set
go doc ./set/ipset
```

整数和双栈地址各覆盖六点域的全部 4,096 个集合对。两套模型均以独立的逐点集合验证结果。`make fuzz-set` 对两个包分别执行集合代数和文本解析的模糊测试，每项默认 30 秒。

## 文档索引

- [升级与回退](MIGRATION.md)
- [术语表](../GLOSSARY.md)
- [区间存储与快照决策](../docs/adr/0002-immutable-ranges.md)
- [整数示例](example_test.go) 和 [地址示例](ipset/example_test.go)
- [变更记录](../CHANGELOG.md)和 [CI](../.github/workflows/ci.yml)
