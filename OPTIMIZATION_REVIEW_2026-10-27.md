# 优化检查记录（2026-10-27）

检查对象：当前工作区，基于 `8514c0f4`，包含现有未提交修改。审计阶段仅复现和测量；随后实施的修改与验证结果见文末“落地记录”。审计结论来自本地代码和隔离测试，不代表已确认生产事故。以下源码行号记录于修改前。

## 优先处理

| 优先级 | 问题 | 影响 | 证据 |
| --- | --- | --- | --- |
| P1 | Gemini CLI / Antigravity 流式完成判定不完整 | 提前 EOF 可能被当作成功；扫描错误之前就发送合成完成事件 | Gemini CLI 已复现；Antigravity 同类路径已核实源码 |
| P1 | Gemini 系列流读取未接入现有 idle watchdog | 上游连接保持但不再发送数据时，缺少该层主动收尾，持续占用请求和账号并发 | 源码确认，未做生产故障注入 |
| P1 | 持续结果上报不断推迟持久化，失败批次不重新入队 | 内存状态与落盘长期不一致；异常退出后可能恢复旧冷却状态 | 延后落盘已复现；错误处理由源码确认 |
| P2 | 同一账号重复 Register 可恢复过期的持久化冷却 | 已成功恢复的模型重新不可用 | 隔离生命周期测试已复现 |
| P2 | 最后一个慢订阅者被移除时，当前用量事件丢失 | 事件既未发送也未进入兜底队列 | 已复现 |
| P2 | 管理分页为全部候选构建动态响应 | 小分页仍有较高分配与 GC 成本 | 现有基准测量 |
| P2 | 负载与额度感知的账号选择每次扫描整个候选集 | 账号增加时调度成本增长，且扫描位于模型调度锁内 | 源码及现有基准测量 |

## 1. 统一流式完成与停滞处理

相关位置：

- `internal/runtime/executor/gemini_cli_executor.go:413`：直接扫描响应体；扫描结束后先翻译 `[DONE]`，再检查 `scanner.Err()`。
- `internal/runtime/executor/antigravity_executor.go:1523`：相同顺序，`1553` 先合成完成，`1561` 才检查扫描错误；正常 EOF 缺少终态校验。
- `internal/runtime/executor/stream_idle_guard.go:48`：已有 `guardStreamIdle`，其他若干执行器已使用。
- Gemini、Vertex、Gemini CLI、Antigravity 的对应流读取路径仍直接扫描响应体。客户端使用无整体超时的流式请求，因此终态校验不能替代读取停滞保护：只有读取返回，才能进入完成判定。

复现：模拟 Gemini CLI 返回 HTTP 200、一个部分文本 SSE、随后正常 EOF，没有 `finishReason`。当前生成 2 个下游块，未返回错误。

建议：统一先判断扫描结果及协议终态，再发送完成事件；复用已有 idle guard，确保取消和关闭时清理计时器。区分已收到终态后的尾部停滞与生成未完成，保留已收到的用量，并沿用已接收生成后的不重试、不误冷却策略。

边界情况：`internal/runtime/executor/helps/gemini_stream.go:23` 只要任一 candidate 有 `finishReason` 就标记完成。已复现 candidate 0 完成、candidate 1 未完成时提前 EOF 仍通过校验。若路由允许多 candidate，应按已观察/预期 candidate 跟踪终态；单 candidate 路由的影响较小。

## 2. 给持久化设置最长等待，并保留失败任务

相关位置：`sdk/cliproxy/auth/persistence_runtime.go:305`、`:348`、`:367`、`:392`。

`runPersistLoop` 每收到一次 wake 都把 1 秒计时器重新开始；持续请求结果间隔小于 1 秒时，无法保证多久落盘。`flushPersistQueue` 则先清空脏 ID 集合，再执行存储写入；锁或写入失败只记日志，没有重新入队。后续没有新事件时，该次更新不会主动重试。

复现：每 150 ms 上报一次成功结果，连续 12 次，持续约 1.80 秒，期间持久化次数为 0；停止循环时才触发写入。持续延后的可能性来自每次 wake 重置计时器的逻辑。

建议：首个脏状态启动有上限的批次计时器，后续事件只合并 ID；失败任务重新入队并退避；为存储操作提供有界 context。恢复、禁用、冷却等关键状态应有明确的最大落盘延迟。验证时覆盖持续流量、存储失败后恢复、删除与重建账号、关闭时排空。

## 3. 恢复状态也需要版本信息

相关位置：`sdk/cliproxy/auth/manager_registry.go:80`、`sdk/cliproxy/auth/persistence_runtime.go:44`。

同 ID、同主体账号再次 Register 时先应用持久化快照，再保留现有运行状态。保留逻辑主要复制仍在冷却中的模型状态，已恢复的空冷却状态不能覆盖旧持久化快照。

复现：建立 429 冷却并保存旧快照，更新为成功恢复，再以同一主体 Register；旧快照中的冷却重新生效。该结果针对重复 Register 生命周期，不等同于所有 watcher 更新都会触发。

建议：恢复状态也携带更新序号/版本，合并时让较新的内存状态覆盖旧快照；显式表示“已清除冷却”，避免只合并非空失败状态。与持久化调度修复一起验证，但两者是独立问题。

## 4. 修复事件投递结果，并补充丢弃指标

相关位置：`internal/redisqueue/queue.go:72`、`:147`。

`publishToSubscribers` 只要开始时存在订阅者就返回 true，即使所有订阅者的缓冲已满、全部被移除也如此。调用方因此跳过队列兜底。

复现：容量为 1 的唯一订阅者被第一个事件填满，第二个事件触发移除；函数仍返回 true，订阅者未收到第二个事件，兜底队列也为空。

建议：返回是否至少有一次发送成功；无人接收时走已有保留队列，并增加慢订阅者断开、丢弃和队列深度指标。如需每个订阅者可靠恢复，再单独设计事件序号和重放机制。

另一个可观测性改进：`sdk/cliproxy/usage/manager.go:479` 的有界队列默认容量 512，满时丢弃旧事件是已有测试覆盖的策略。应增加丢弃计数和插件耗时指标；不要把它当作意外逻辑错误，或直接改成无界队列。

## 5. 分页先筛选与排序，最后构建响应

相关位置：`internal/api/handlers/management/auth_files.go:220`、`:230`、`:251`。

现有实现已把完整凭据详情克隆延后到页面范围，但仍先取得全部摘要、为全部匹配账号构建动态 map，再去重、排序和切页。建议用轻量类型完成筛选、排序与计数，只为当前页构建响应；类型统计可按账号配置修订缓存。运行状态参与筛选或排序时需明确缓存失效条件。

本地现有基准，512 个合成账号，200 ms 单次测量：

| 场景 | 耗时/次 | 分配字节/次 | 分配次数/次 |
| --- | ---: | ---: | ---: |
| 默认分页 | 4.285 ms | 3,199,222 B | 19,782 |
| 摘要首页 20 条 | 2.942 ms | 2,480,141 B | 14,228 |
| provider 筛选 | 2.300 ms | 2,078,759 B | 14,361 |
| 旧版完整列表 | 9.628 ms | 10,843,387 B | 42,396 |

这里的 MB 是进程内分配量，不是 HTTP 响应大小。需要结合页面轮询频率判断实际收益。

## 6. 调度扫描先做局部优化

相关位置：`sdk/cliproxy/auth/scheduler.go:1471`、`:2100`、`:2149`、`:2190`。

模型调度锁内会遍历候选账号，比较在途请求数与额度得分；额度计算又读取限额快照。它承担最小负载和额度优先语义，不能直接用游标或随机选择替换而声称行为相同。

本地现有基准，Intel i7-12700，linux/amd64，200 ms 单次测量：

| 场景 | 耗时/次 | 分配字节/次 | 分配次数/次 |
| --- | ---: | ---: | ---: |
| PickNext，500 账号 | 13.065 μs | 480 B | 1 |
| PickNext，1000 账号 | 26.029 μs | 480 B | 1 |
| PickNext + MarkResult，1000 账号 | 26.014 μs | 818 B | 3 |
| 并行干净成功结果 | 157.3 ns | 0 B | 0 |

建议先缓存额度评分并处理到期/更新失效，再评估按负载维护候选结构与缩短锁范围。已有干净成功路径为零分配，应保留。没有生产 CPU/锁剖析前，不建议先重写整个调度器。

## 验证记录与执行顺序

使用 Go overlay 将审计测试注入编译，文件只保存在 `/tmp/cliproxy-optimization-audit-3lerijf0/`，没有向源码树添加测试。以下 5 个用例在普通运行及 `-race` 下均通过；这些用例断言异常行为能够复现，并不表示问题已修复：

- `TestOptimizationAuditGeminiCLITruncationReportsSuccess`
- `TestOptimizationAuditMultiCandidateTerminationIsPremature`
- `TestOptimizationAuditPersistentTrafficDefersAllWrites`
- `TestOptimizationAuditStalePersistedStateRevivesRecoveredCooldown`
- `TestOptimizationAuditLastSlowSubscriberLosesCurrentEvent`

```sh
go test -race -overlay /tmp/cliproxy-optimization-audit-3lerijf0/overlay.json \
  ./internal/redisqueue ./sdk/cliproxy/auth ./internal/runtime/executor \
  -run '^TestOptimizationAudit' -v -count=1

go test ./internal/api/handlers/management -run '^$' \
  -bench '^BenchmarkListAuthFilesFilteredManager$' -benchmem -benchtime=200ms -count=1

go test ./sdk/cliproxy/auth -run '^$' \
  -bench 'BenchmarkManager(PickNext(500|1000|AndMarkResult1000)|MarkCleanModelSuccessParallel)$' \
  -benchmem -benchtime=200ms -count=1
```

建议执行顺序：流式完成和停滞处理 → 有界持久化及状态合并 → 事件投递修复与丢弃指标 → 分页分配优化 → 基于生产剖析决定调度结构优化。每批分别建立回归与验收，避免把正确性修复和调度策略变化混在一起。

## 落地记录

已实施：

- 新增 `gemini_stream_reader.go`，Gemini、Vertex 两条流式路径、Gemini CLI、Antigravity 流式及 Claude 流转非流式统一使用。读取停滞 5 分钟后释放连接；取消也主动关闭响应体。完成后尾部停滞保持成功，未完成则报告截断并保留用量。只在完成判定通过后发送合成完成事件。
- 完成判定支持 `response` 包装，等待所有已观察候选以及请求显式配置的 `candidateCount`；提示词阻止事件仍作为终态。
- 持久化改为首个脏状态触发 1 秒批处理窗口，不随新事件延后。失败 ID 保留并自动重试，后台失败批次等待 5 秒；每个账号的锁获取及存储共用 10 秒 context。时间上限针对支持 context 取消的存储操作；批次仍串行执行。
- Register 只在账号首次进入内存时加载持久化状态；同主体更新保留内存中的新状态。模型合并同时保留带时间戳的成功恢复状态。
- 订阅广播以实际成功发送为准，无人接收时进入现有保留队列。慢订阅者断开和用量队列丢弃旧记录增加累计计数日志，按 1、2、4、8……次采样输出，避免过载日志放大。
- 普通分页使用类型化摘要完成筛选、计数和排序，仅为当前页构建响应。重名合并、订阅排序、Premium 筛选等需要完整语义的情况继续使用原路径。缓存刷新继续只处理当前页并保持原并发限制。
- 调度索引记录候选集中是否存在可参与额度排名的快照；没有额度快照时，第一个符合条件的零负载账号就是原排序结果，可以提前结束扫描。额度快照出现或移除会重建索引；有额度排名时继续保留原比较策略，并跳过负载更高账号的额度计算。未引入额度评分时间缓存。

新增正式回归覆盖：Gemini CLI 与 Antigravity 的完整/截断响应、Antigravity 流转非流式、停滞与取消、多个候选、持续流量下落盘、存储恢复后自动重试、恢复后重复注册、慢订阅者兜底与健康订阅者广播、额度快照变化与负载过滤。分页测试比较优化路径与原路径完整 JSON，覆盖 11 种查询组合。相关包测试及 race 检查通过。

同机本地基准对比（200 ms，单次测量，有正常运行波动）：

| 场景 | 审计基线 | 优化后 | 变化 |
| --- | ---: | ---: | ---: |
| 512 账号摘要首页 20 条分配 | 2,480,141 B/次 | 718,520 B/次 | 约 -71% |
| 摘要首页耗时 | 2.942 ms/次 | 1.560 ms/次 | 约 -47% |
| 默认分页分配 | 3,199,222 B/次 | 1,271,608 B/次 | 约 -60% |
| provider 筛选分配 | 2,078,759 B/次 | 716,494 B/次 | 约 -66% |
| 500 账号选择，无额度快照 | 13.065 μs/次 | 0.534 μs/次 | 约 -96% |
| 1000 账号选择，无额度快照 | 26.029 μs/次 | 0.540 μs/次 | 约 -98% |
| 并行干净成功结果 | 157.3 ns/次，0 分配 | 156.6 ns/次，0 分配 | 基本持平 |

调度收益适用于该基准的无额度快照场景；有额度快照或全部账号忙碌时仍可能全量扫描，不能由此推断生产请求吞吐提升倍数。完整列表路径未做结构变更。长期保留队列、订阅游标重放、插件隔离及生产锁剖析不在这次改动范围内。

发布验证：

- 执行器及 helps、账号调度与持久化、用量分发、订阅队列、管理接口 6 个相关包完成测试和 `-race` 验证。
- 服务层、配置、模型注册及 OpenAI 接口 4 个集成相关包测试通过；`git diff --check` 通过。
- 使用 `deploy-cliproxyapi-production` 技能脚本构建并发布 Linux/amd64、CGO disabled 的 Go 服务，模块 `github.com/router-for-me/CLIProxyAPI/v7`。
- 部署标签：`v7.1.40-266-g8514c0f4-dirty`，commit：`8514c0f4`。构建包含现有未提交的上游移植、模型与别名等修改，工作区未提交、未清理。
- Go 二进制大小：54,317,218 字节。
- SHA-256：`264ea195215eb15f9d24d315eecbd43af4537beeb8062b4d1a6c4d3d1a886e39`，上传及安装校验通过。
- `cpa` 为 active、enabled；`/readyz` 检查通过。部署耗时 66 秒，无需回滚。
