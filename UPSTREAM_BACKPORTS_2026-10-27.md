# 社区更新移植记录（2026-10-27）

生产分支：`/home/narwal/workdir/tools/CLIProxyAPI`，模块保持 `github.com/router-for-me/CLIProxyAPI/v7`。
社区参考：`/home/narwal/workdir/CLIProxyAPI`，使用已提交的源码作为移植依据；没有覆盖参考目录的本地修改。

本次按功能适配移植，未直接合并社区 v8，也未升级 Go 版本或引入 v8 的插件、Home、SIWC 等体系。

## 已移植

| 范围 | 社区参考提交 | 本项目行为 |
| --- | --- | --- |
| Gemini/Vertex 流完整性 | `4f2e5270`、`aa4130e6` | 只有收到 finishReason 或提示被阻止后才视为完整；提前 EOF/读取失败标记为 stream_truncated，保留已观察用量，不触发凭据冷却或重复生成；结束标记在完整性检查后发送。 |
| 凭据不完整扫描 | `7484a521`、`5fe203d5`、`57a12996` | 暂时不可读目录/文件、空文件、无效 JSON 不被当作凭据删除；保留原账号及文件归属并失效缓存哈希，允许恢复后重新读取；真正删除仍移除账号。保留本项目的并发修订号保护。 |
| 冷却状态的请求顺序 | `35af74f9`、`d5816d5e` | 每次派发携带递增序号；较早派发的成功请求不能清除较新故障形成的有效冷却，包括流式异步完成；凭据文件刷新保留运行中的模型与账号冷却。 |
| Gemini JSON Schema | `a0fd8448`、`c558d320`、`29150a22`、`b2fda98e` | 本地引用、组合 Schema、同级约束和数组兼容性修复；包含社区对应回归测试。本项目的 Antigravity 清理仅遍历工具参数声明和响应 Schema，保留对话及工具实参原样。 |
| Gemini 签名 | `88ac14f3`、`a4660260`、`e5434f65`、`58a4d04f`、`1398f273`、`a8582fba` | 每组并行函数调用仅首个缺签名调用补 bypass；保留有效原生签名。Vertex bare-Tink 仅识别已观察 key ID，Vertex 保留，普通 Gemini/Antigravity/Gemini CLI 按非 Vertex 策略处理。继续保留本分支已有的 Gemini 2.5 field-1 封装支持。 |
| Antigravity 缓存用量 | `912a038b` | 修复 Claude 格式流式响应缺少候选 token 时将缓存输入误算为输出的问题，并避免负输入计数。 |
| Vertex 区域 | `88732ad5`、`ba06ec58` | 默认 global；支持 us/eu REP 域名；显式区域配置继续生效。 |
| 日志 | `4337f1f0`、`179d43dc` | 访问日志转义路径控制字符；请求日志文件名同时清理 URL 与 request ID 中的路径分隔符、父目录片段。保留本分支已有的临时文件原子发布和保留策略。 |

## 验证

已运行相关包测试：util、signature、所有 translator、executor/helps、watcher、auth/usage、logging、cmd、redisqueue、OpenAI handlers、cliproxy service、config 和 management handlers。

新增行为回归覆盖：

- 模拟 Gemini/Vertex HTTP 上游的正常结束、流截断及签名端点区分。
- 请求执行失败和首帧失败后不再次调用上游、不冷却账号。
- 空写、半写和目录读取失败后的凭据保留、恢复及真实删除。
- 冷却期间旧请求成功、文件刷新、流式直接/包装完成路径。
- Schema 引用展开与对话工具实参保持原样。
- 缓存 token 回退计算、日志换行转义和文件名路径清理。

对新增凭据扫描、冷却与流式路径执行了针对性 race 检查。发布使用 production 部署技能的 Linux/amd64 构建、远程 SHA-256 校验、systemd 启动与 `/readyz` 验证流程，失败时由脚本自动回滚。

工作区保持未提交状态。原有及并行进行的模型、配置等修改未被重置或覆盖；发布产物包含构建时工作区中的源码。

## 本次发布结果

- 使用技能：`/home/narwal/.agents/skills/deploy-cliproxyapi-production/SKILL.md`。
- 模块：`github.com/router-for-me/CLIProxyAPI/v7`。
- 版本标签：`v7.1.40-266-g8514c0f4-dirty`；基准提交：`8514c0f4`。
- 生产 Go 二进制 SHA-256：`d5bf77a7df4819c788d1cd315f9f90fa710586e8a24f778a9951c0857e296afa`。
- 部署脚本确认：`cpa` 为 active/enabled，`/readyz` 检查通过，远程二进制摘要匹配。
- 发布耗时：63 秒；发布成功，未触发回滚。

## 管理前端与 SSE / WebSocket 转发对齐

参考目录仍为 `/home/narwal/workdir/CLIProxyAPI`，参考 HEAD 为 `67465884`；生产项目保持 v7 模块，按行为适配本次涉及的转发路径。

- 管理前端 `/home/narwal/workdir/tools/Cli-Proxy-API-Management-Center` 删除专用 User-Agent 编辑项、客户端特征展示、特征元数据解析、对应状态/API 字段和中英文文案。编辑其他认证字段时不再推导、规范化或提交 UA；已有原始 JSON 中的未知字段保留。通用自定义 Header 编辑继续保留。
- SSE 请求不再自动设置 WS 上游偏好；只有下游为 WebSocket、凭据显式启用 WS 且上游支持时选择 WS。自定义 API-key 上游尊重 WS 开关，已知仅支持 HTTP 的 Azure 端点继续使用 HTTP。
- Codex HTTP 流读取错误、通用 response.failed，以及 WS 流式/非流式读取断连，不再由执行器自动重放已经提交的请求。已知陈旧会话和加密内容错误的定向恢复、发送失败恢复和管理器配置的重试策略仍由各自现有路径负责。
- HTTP SSE 和流转非流式都识别旧版 response.done 并规范为 response.completed，与 WS 保持一致。
- Responses SSE 跟踪协议终态，提前 EOF 通过 CloseError 返回失败；终态后的事件不再写给客户端。单块中有多帧时逐帧处理，避免跳过终态。
- 分块恰好结束于空 data: 时继续等待有效数据，避免误发空帧。数据解析兼容 data: 后没有空格、多行 data: 按 SSE 协议以换行连接、CRLF 边界。

验证：前端 `npm run build:singlefile`（含 TypeScript 检查）及相关文件 ESLint 通过；后端 executor、executor/helps、handlers、OpenAI handlers、auth、cliproxy service 六个包测试通过。新增模拟上游覆盖 SSE/WS 断连请求次数、通用终态失败不重放、response.done、提前 EOF、终态后事件、单块多帧和分块/多行 data:；对应关键路径 race 检查通过。原有未提交的模型别名及其他修改保留。
