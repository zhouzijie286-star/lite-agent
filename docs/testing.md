# Lite Agent 测试与验收

[使用手册](usage.md) · [架构](architecture.md)

勾选项记录已验证的范围，不代表当前设备或外部服务可用。测试函数名与源码保持一致。

## 如何复现和记录

在仓库根目录，使用 Linux、Go 1.27.5、GCC、CGO 和已准备好的依赖。测试使用模拟模型与渠道传输，SQLite、文件、Shell 和进程退出使用真实本地资源。使用隔离测试环境，不指向线上数据目录；非 root 环境会跳过部分宿主机用例。

```sh
GOFLAGS= go test -count=1 -v ./...
GOFLAGS= go test -tags sqlite_fts5 -count=1 -v ./...
GOFLAGS= go test -race -count=2 -tags sqlite_fts5 ./...
GOFLAGS= go vet -tags sqlite_fts5 ./...
```

逐项统计以实际输出中的 `PASS`、`SKIP`、`FAIL` 为准，不按源码函数数推算。后续验收记录构建标识、环境、复现步骤、预期、实际结果和脱敏证据。外部渠道联调、付费 API 和部署须另行授权。

## 单文件模型配置（本地离线）

- [x] `TestYAMLProviders`、`TestAliasRestart`：默认别名、同供应商多模型、跨供应商切换、子代理、路由隔离和重启恢复；模拟传输核对完整地址、模型 ID 和凭据归属。
- [x] `TestConfigRejectsInvalid`、`TestNoLegacyModelConfig`、`TestExistingSetup`：拒绝旧格式、重名和无效值，忽略旧档案，向导复验不改写已有多供应商配置。
- [ ] 验证迁移流程及外部供应商调用。

## 本地会话、工作区与记忆

- [x] 本地：`TestSetup`、`TestBadKey`、`TestM3EnvKey` 覆盖向导、错误凭据和环境变量方式；`TestChat` 覆盖重启恢复、下一轮读取手改人格、日记按需检索和新会话隔离。
- [x] 本地：`TestEdit`、`TestConflict`、`TestM3FTS` 覆盖底层长期记忆编辑、冲突及检索；`TestM3History`、`TestTools` 覆盖整轮历史与压缩后保留原文。
- [ ] 用两个独立 CLI 进程完成两轮对话，检查第二轮能否恢复上轮测试代号。
- [ ] 用当前构建从空目录完成向导、中断续配、索引重建和真实摘要。对照请求确认工作区规则、原文、工具调用与结果的关联未被破坏。

## 手机私聊和投递恢复

- [x]  Telegram 面板（离线）：`TestPanelSettings`、`TestPanelProviderIsNotAlias`、`TestPanelHistory`、`TestPanelTask` 覆盖原地编辑、返回、同名供应商、分页和防止过期按钮误停任务。`TestPanelMarkdown`、`TestPanelDeliveryRecovery` 检查表情与长代码块的格式范围、格式回退、原消息缺失和超时不重发。
- [ ] 真机：检查窄屏标签、面板返回与刷新、长代码复制和投递回执。

- [x] 离线：`TestTGUncaptioned`、`TestWXUncaptioned`、`TestNoCaptionVision`、`TestAttachmentErrors` 覆盖无配文、附件回执、视觉输入和异常分支。`TestTGReceive`、`TestTGSend`、`TestWXMedia` 核对模拟渠道收发；非真机回执。
- [x] 离线：`TestTelegramTyping`、`TestTelegramTypingRefresh`、`TestTypingStop`、`TestTypingRateLimit`、`TestTypingScope` 覆盖 Telegram 正在输入请求、续期、停止、限流与渠道隔离。手机显示未实测。
- [x] 本地：`TestRoutes`、`TestQR`、`TestRecovery`、`TestCrash` 覆盖模拟双端路由、扫码流程、配对码复用、批次中断及发送结果未知时不重发。
- [ ] Telegram：验证私聊菜单和 `/start` 回复，重启后检查主人绑定、轮询、历史及手机收件。
- [ ] 当前构建在 Telegram 和个人微信分别完成绑定、真实收信、模型回复、手机确认。验证陌生账号、群聊、过期配对码、伪造回调被拒绝，绑定替换不丢工作区。
- [ ] 双端同时在线时，核对偏好共享、历史隔离、回信不串线和单端故障恢复。确认日志和模型请求不包含渠道凭据。微信当前没有审批通知，需要审批时应拒绝而非自动执行。
- [ ] 分渠道记录文字、引用、编辑、图片、文件、语音的处理与降级表现。主动发送单独验收，不能用被动回复代替。

- [x] 离线：`TestMobileBoundary`、`TestRetiredCommands` 验证三个渠道的旧记忆命令均不再执行，检查帮助、菜单和正常记忆注入。`TestQuickModel`、`TestPreviewBoundToModel`、`TestRequestCapabilities` 覆盖直选、旧控件与请求字段。
- [ ] 新菜单和设置仍需 Telegram、微信真机复核；模拟请求不证明供应商实际接受档位。

## 工作任务、权限与中断

- [x] 本地：`TestWorkShell`、`TestWorkOrdinary`、`TestWorkHostFiles`、`TestWorkPreserveMode` 覆盖带参数命令、管道、普通文件免批、宿主路径及覆盖后保留权限。
- [x] 本地：`TestWorkFixed`、`TestWorkRisk`、`TestM3Conflict`、`TestM3ApprovalStop` 覆盖固定文件审批、风险判定、版本冲突和停止时审批失效。`TestWorkSkills`、`TestWorkWeb` 覆盖脚本入口和网页规则。
- [x] 本地：`TestWorkDelegate`、`TestM3Workers`、`TestWorkChildPrivacy`、`TestM3ShutdownWorkers` 覆盖分派、排队、子任务只读范围和取消。`TestWorkBudget` 与 `TestM3BudgetSafety` 分别验证默认不限和显式预算约束。
- [x] 本地：`TestM3ProfileRouting`、`TestM3SSE`、`TestM3MenusRegistered`、`TestM3Callback` 覆盖模型路由、流式结果、菜单和回调。`TestM3ControlLane`、`TestWorkStopHost`、`TestM3StopDurable` 覆盖控制指令、前台进程组及取消状态持久化。
- [x] 本地：`TestM3CrashAfterWrite` 和 `TestM3InterruptedEffect` 验证写入后中断，恢复时标记待核实，不自动重复操作。
- [x] `TestInstanceProtection`：检查不同实例的敏感路径，并确认无关路径不匹配。
- [ ] 核对运行程序与发布件一致，检查主进程和 Shell 身份是否符合配置，并执行 SQLite 快速检查。
- [ ] 在主人私聊用真实模型完成一次可核对的普通文件任务，并行分派三份材料，追加第四份检查排队和最终汇总。分别核对默认预算、显式共享预算和供应商用量。
- [ ] 用隔离样本验证 `normal` 与 `strict`：普通命令是否按策略执行，固定文件改动是否展示原文和新文，拒绝、过期、参数变化和重复票据是否都不能执行。不要用真实破坏性命令试验。
- [ ] 在等待模型、审批、运行命令和排队时分别测试 `/status`、`/steer`、`/stop`。核对迟到结果、外部副作用及脱离进程组的后台任务，不把取消等同于回滚。
- [ ] 对比独立执行账号、宿主 root 和只读子任务的路径权限；检查符号链接、私密标记和并发覆盖。固定文件要求版本复查，普通文件单独记录冲突处理能力，不把文本审批当作 root 隔离证明。

## 安装与恢复

- [x] `TestM5Install`、`TestM5UnrelatedBinary`、`TestM5GuidedTelegram`：隔离目录安装、保留数据卸载、拒绝卸载非托管程序；新装与迁移后分别走中文向导、模拟模型验证、Telegram 配对、收件和首轮回复。HTTP 为模拟传输。
- [x] `TestM5Rescue`、`TestM5Upgrade`、`TestM5MissingDatabase`：配置损坏时诊断和备份重建、修复环境变量名、拒绝错误签名、迁移失败保留旧版、配置和库损坏时离线回滚。另用同一源码的两个 Linux amd64 构建和临时测试签名核对二进制与数据库成对切换；候选进程中断后原版自检通过。没有测试物理断电。
- [x] `TestM5Portable`、`TestM5SessionExport`、`TestM5BackupPrivacy`：敏感夹具排除、人格、日记、会话、权限及定时任务恢复，拒绝覆盖和截断包。普通文件工具限制读取回滚副本；不构成对 root Shell 的沙箱。
- [ ] 让未参与开发的新用户在干净的支持环境按中文向导完成安装、绑定和首轮对话。无需编辑 YAML、Markdown 或开放公网端口。记录所有需要旁人解释的步骤。
- [ ] 实机：模型不可用或主服务无法启动时，验证外部注入凭据及恢复后的实际收发。
- [ ] 实机：检查脱敏迁移包，跨机器恢复后重新绑定，确认人格、偏好、历史与计划仍在；卸载默认保留个人数据。

## 定时任务与长期运行

- [x] 本地 SQLite + 模拟 Telegram：`TestM4Reminder`、`TestM4QuietRestart`、`TestM4DST`、`TestM4TimerIDAndFailure`、`TestM4TimerMenuAndIngress` 覆盖普通提醒零模型请求、时区、静默、重启补发、路由去重、失败与回执未知。`TestM4SmartIsolation`、`TestM4Heartbeat`、`TestM4SchedulePrivacy`、`TestM4SmartRecheck`、`TestM4TimerRateBoundary` 验证后台上下文及用量隔离、默认关闭心跳、变更阻断和发送前复核。
- [x] 本地模拟故障：`TestM4ModelFailures`、`TestM4QueueReason`、`TestM4ChannelFailureBudget`、`TestM4TimerChannelPause` 分别验证断网、429、鉴权失效、错误脱敏、有限退避、排队原因和暂停后恢复。
- [ ] Telegram 定时主动发送真机收件、真实模型与实际断网恢复另验。微信未开放定时主动推送。
- [ ] 在 1C1G Linux 上完成下述资源测试并保存原始采样；记录内核、模型、上下文长度、输入规模和各阶段持续时间。未测试不得标注达标。
- [ ] 连续 72 小时循环执行收发、检索、摘要和并发任务。无 OOM 或意外重启；记录峰值、分位数、空闲回落、队列长度和磁盘增长。资源紧张时仍可查状态和停止任务。

### 资源测试口径（拟定目标，非实测值）

同一服务 cgroup 统计主程序、工具子进程，每秒采集 memory.current，另记 memory.peak 及 OOM 事件。按十进制 MB 报告，分别列出各阶段峰值和 P95；下列作为各阶段峰值目标。两条内置渠道同时在线，记录测试插件开关，追加一次启用参考渠道插件的对照。独立压测驱动与远端模型不计入服务进程组。

| 场景 | 可复现负载 | 峰值目标 |
| --- | --- | --- |
| 空闲 | 启动稳定后仅保持双渠道轮询 15 分钟 | < 80 MB |
| 日常 | 两端交替发起 30 轮短文本对话并读取偏好 | < 150 MB |
| 长对话 | 触发至少一次历史摘要，检索日记，流式读取 10 MB 文本并限制回填 | < 250 MB |
| 并发 | 主代理同时派发三个独立的文本检索与汇总任务，重复 10 轮 | < 400 MB |

额外施压测试超大附件、队列满、重型工具。单独报告这些压力场景的占用与降级行为，不以主进程 RSS 代替整组数据。合成负载与真实模型结果分开标注。

## 暂不支持的扩展

第三方渠道插件尚未实现。以下检查仅在引入插件后适用：

- [ ] 通过本地菜单安装一个真实的第三方渠道插件，完成双向通信；禁用、升级失败回滚和进程崩溃不打断内置渠道。插件伪造内置渠道身份或越权审批被拒绝。
