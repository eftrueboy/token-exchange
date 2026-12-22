# M1 R2 设计审核记录

**日期：** 2026-12-22
**审核对象：** `docs/m1/r2-design.md`
**审核方式：** 独立只读审查
**初稿结论：** 驳回

## 1. 初稿阻塞问题与修订

| # | 严重度 | 问题 | v2 修订 |
|---|---|---|---|
| 1 | 阻塞 | 流式 Usage 在最终事务前崩溃会丢失 | 新增 `usage_observations`，收到 Usage 后立即持久化；最终事务从观察记录确认 `usage_facts` |
| 2 | 阻塞 | 恢复遗漏 accepted，且可能误杀活跃请求 | 请求和 attempt 增加 owner、lease、fencing token、心跳；恢复只回收过期租约并覆盖 accepted/running |
| 3 | 阻塞 | 在旧 Usage 脏数据上直接加唯一约束和外键不可执行 | 规范事实改用新表 `usage_facts`；旧 `usage_events` 保留；约束在回填和校验后建立 |
| 4 | 阻塞 | Backfill/Switch 无水位和冻结窗口，可能丢增量或双写 | M1 使用维护窗口；记录 backfill watermark；停止旧写入后 Switch；Switch 后前向修复 |
| 5 | 阻塞 | 历史流式 success 被错误回填为成功 | 新增 `legacy_uncertain` 迁移状态和 `outcome_confidence`，保留原始状态，不推断结果 |
| 6 | 阻塞 | Usage 不能表达迟到确认和纠正，租户一致性无约束 | `usage_facts` 支持 revision、supersedes、is_current；增加租户和 attempt 复合外键；冗余身份字段改为派生 |
| 7 | 阻塞 | 价格快照不足，Provider 差异和部分 Usage 未表达 | 新增不可变 `model_price_versions`，保存费率快照、单位、币种、精度、舍入和生效区间；增加 `incomplete_usage` |
| 8 | 阻塞 | 幂等处理中、失败重试、并发冲突和终态重放未闭环 | 增加幂等状态、租约、唯一冲突读取、摘要规范化、终态重放和流式不可重放规则；仍待 API 批准 |
| 9 | 阻塞 | Provider Backfill 缺数据，优先级权威不明确 | 暂存字段允许为空，Switch 前补齐环境映射；优先级只保留在 routing_configs；增加默认渠道和 tie-break |
| 10 | 阻塞 | 缺少已开始向下游输出的持久化事实 | 增加 `output_may_have_started` 和 `downstream_output_started_at`，首次写入前持久化，禁止 abandoned |
| 11 | 阻塞 | 状态迁移和事件约束停留在文字层 | 增加精确迁移矩阵、事件类型 CHECK、复合外键、条件更新、终态前 attempt 终态检查 |
| 12 | 重要 | 多 attempt 请求级汇总语义不清 | Provider 和模型从当前有效 attempt 派生；请求只保留端到端延迟和首次输出指标 |
| 13 | 重要 | 配置审计和事实防篡改缺失 | 新增 `config_change_audit`；事实表只追加，通过权限或触发器保护 |
| 14 | 阻塞 | 测试缺少历史脏数据、迁移切换、幂等和输出标记场景 | 扩充真实 PostgreSQL、故障、并发和迁移测试矩阵 |

## 2. 初稿审核结论

初稿方向正确，但同库事务只能保证已提交事务的原子性，不能自动覆盖“上游已发生、Usage 已收到但尚未提交”的崩溃窗口。恢复、迁移、Usage 事件和幂等语义未闭环，因此驳回，不进入实施。

## 3. v2 复审状态

- v2 已针对上述问题修订。
- v2 复审结论：驳回。
- 主要剩余阻塞：观察提交前窗口承诺过强、租约与 attempt 创建协议不完整、复合外键字段缺失、纠正链无约束、价格区间与成本售价分离冲突、Backfill 冻结顺序仍可能丢增量。
- v3 已针对上述问题修订，等待复审。

## 4. v2 复审问题与 v3 修订

| # | v2 阻塞问题 | v3 修订 |
|---|---|---|
| B1 | 观察持久化承诺过强，已提交观察可能永不确认 | 限定为已提交观察可恢复；增加观察写入失败指标、独立未确认扫描和终态后迟到确认 |
| B2 | 租约、attempt 创建和终态检查未形成并发协议 | 请求为唯一租约权威；所有操作先锁请求；attempt 创建检查 running/fencing；恢复同事务终止所有 attempt |
| B3 | 复合外键字段和唯一键缺失 | 补齐 requests、attempts、usage_facts 的 tenant_id 与对应唯一键 |
| B4 | revision/supersedes/is_current 无约束 | 拆分为不可变 usage_facts 和受控 usage_current；增加 revision、单 successor、复合外键和纠正原因 |
| B5 | 价格区间不可变与换价冲突 | 费率内容不可变，effective_to 受控关闭并审计；按 attempt 绑定价格，长请求保留绑定版本 |
| B6 | 成本售价未真正分离 | 增加成本/销售费率字段和快照契约；attempt 保存模型/Provider/价格快照；M1 不计算金额 |
| B7 | Backfill 后冻结仍可能丢增量 | 维护窗口先停止旧写入再 Backfill；历史 success 保守回填；异常隔离表；稳定来源映射 |
| I1 | 幂等状态和重放未闭环 | 增加状态枚举、过期处理、终态错误元数据、快照和流式不可重放规则 |
| I2 | 事件约束不足 | 拆分 request_events/attempt_events，增加聚合版本、迁移矩阵和 diagnostics |
| I3 | 路由算法和快照不完整 | 明确过滤、默认渠道、priority、tie-break 和 attempt 路由快照 |
| I4 | 部分 Usage 和多 attempt 汇总不清 | 增加 usage_completeness、final_attempt_id，明确 attempt 用量分别保存、请求汇总求和 |
| I5 | 历史价格无迁移路径 | 增加 model_prices 回填、异常处理和 Switch 前缺失价格阻断 |
| I6 | 审计和防篡改缺物理保障 | 明确审计同事务、只追加权限和触发器审查门槛 |
| I7 | 测试缺精确断言 | 增加崩溃窗口、迟到确认、终态竞争、纠正链、价格并发和迁移增量测试 |
| I8 | M1 可能越界实现计价 | 明确 M1 只保存版本和快照，金额字段保持 null |

## 5. v3 复审状态

- v3 复审结论：驳回。
- 主要剩余阻塞：观察确认与最终化并发、本地租约到期副作用、首个 attempt 协议矛盾、复合外键列序、Usage 线性链、价格区间并发、历史 attempt 状态。
- v4 已针对上述问题修订，等待复审。

## 6. v3 复审问题与 v4 修订

| # | v3 问题 | v4 修订 |
|---|---|---|
| B1 | 扫描与最终化确认不幂等，current 可能倒退 | 增加 observation_seq 和 observation_state；所有路径调用统一 confirm_usage_observation，锁内重查并按序号确认 |
| B2 | 数据库 fencing 不能阻止过期 owner 外部副作用 | 增加本地单调 deadline 和看门狗，到期立即停止下游并取消上游 |
| B3 | 首个 attempt 无法从 accepted 创建 | create_attempt 同事务创建首个 started attempt 并将请求改为 running |
| B4 | 复合外键列序和身份约束错误 | 修正 supersedes 四列顺序；补来源观察、request_event、provider/model 复合外键和直接外键 |
| B5 | Usage 纠正链可能分叉或跳号 | 单 root 部分唯一索引、连续 revision、单 successor、链头触发器、受限存储过程 |
| B6 | 价格区间无数据库并发保障 | 使用 btree_gist 排除约束、规范化 scope key、effective_to 保护触发器 |
| B7 | 历史 legacy_uncertain 无法映射 attempt | attempt 增加仅迁移可写的 legacy_uncertain 终态 |
| I1 | 多 attempt 聚合未写进正文 | 增加请求级聚合章节，汇总所有 attempt 的 current Usage |
| I2 | 幂等失败未区分 terminal/retryable | 增加 retryable、recovery_pending 状态和重试规则 |
| I3 | 测试缺预期断言 | 增加并发确认、乱序、链约束、权限、价格区间和停写探针断言 |
| I4 | 路由快照缺版本 | 增加不可变 routing_versions，attempt 引用版本并保存端点与凭据引用 |
| I5 | 价格快照缺交叉约束 | 增加非负、至少一类费率、状态/快照一致性、M1 金额 NULL 约束 |
| I6 | 停写无强制手段 | 撤销旧表 DML、检查连接、写入探针、异常状态和 Switch 放行条件 |
| I7 | Usage 状态组合无约束 | 增加 actual/estimated 与 complete/partial、unknown/invalid 与 unknown 的交叉 CHECK |

## 7. v4 复审状态

- v4 复审结论：驳回。
- 新阻塞：扫描破坏最终事务原子性、unknown/invalid 无生成路径、retryable 与终态冲突、后续 attempt 并发、租约过期数据库写、版本身份外键、价格历史不可表达、迁移来源映射不完整。
- v5 已针对上述问题修订，等待复审。

## 8. v4 复审问题与 v5 修订

| # | v4 问题 | v5 修订 |
|---|---|---|
| N1 | 扫描可在请求非终态时提交 current | 扫描只处理终态 request/attempt；首次 Usage 与终态同事务，迟到确认才追加 |
| N2 | unknown/invalid 无生成路径 | 新增 finalize_attempt_usage，每个终态 attempt 必有 unknown/invalid/actual 链 |
| N3 | retryable 与请求终态冲突 | 新增 idempotency_records/executions，重试创建新 request_id 代际 |
| N4 | 后续 attempt 可并发活跃 | create_attempt 要求无 started attempt、前一 attempt 可 failover、全部未输出、序号和次数受限 |
| N5 | 租约过期 owner 仍可写数据库 | 所有状态变更同时校验 fencing 和租约；本地 deadline + 原子 gate；写头前持久化输出标记 |
| N6 | 路由/价格版本身份外键缺失 | 增加 routing_versions 组合唯一键和 attempt 复合外键；价格 scope 复合引用 |
| N7 | 历史精度/区间/来源不可实施 | precision/rounding 可 null + unspecified；生成 scope key；区间 CHECK；历史价格排序推导 |
| N8 | 迁移一对多和历史状态映射缺失 | source_map 增加 target_type；所有历史状态保守 legacy_uncertain；定义迁移合成字段 |
| I1 | 观察状态与 fact 关联不足 | 增加 fact/observation 复合外键、序号一致性和 exhausted/manual_review |
| I2 | 线性链机制不具体 | 明确 deferred trigger、存储过程、行锁和重建算法 |
| I3 | 请求级聚合不完整 | 定义 event_type 过滤、完整性、final attempt 和历史纳入规则 |
| I4 | 状态交叉 CHECK 不一致 | 补齐 estimated+complete、unknown/invalid Token null、输出标记时间一致性 |
| I5 | 路由快照不完整 | routing_versions 增加 upstream_model |
| I6 | 幂等 TTL/恢复退出缺失 | 提出 TTL、重试预算、fingerprint_version 和恢复转换规则 |
| I7 | 事件版本机制不具体 | 触发器校验事件版本等于 aggregate 当前版本 |
| I8 | 测试缺预期断言 | 增加前置条件—操作—预期断言矩阵 |

## 9. v5 复审状态

- v5 复审结论：驳回。
- 新阻塞：unknown root 的 NULL 序号、迟到 invalid 分支冲突、终态后租约检查、恢复 token 同步、幂等并发 claim、版本身份 NULL 绕过、快照内容未绑定、历史价格区间伪造、历史 attempt 缺 current。
- v6 已针对上述问题修订，等待复审。

## 10. v5 复审问题与 v6 修订

| # | v5 问题 | v6 修订 |
|---|---|---|
| B1 | unknown root 序号 NULL 无法比较 | COALESCE(source_observation_seq, 0) 作为比较基准 |
| B2 | 迟到 invalid 规则冲突 | 无 current 才生成 invalid root；已有 current 则 stale |
| B3 | 终态后租约阻止迟到确认 | 生命周期写检查租约；终态 Usage 确认由受限存储过程执行，不要求 owner 租约 |
| B4 | 恢复 token 不同步 attempt | 恢复同事务递增 started attempt token；终态 attempt 保留历史 token；deferred 校验 |
| B5 | 幂等 retryable 无并发 claim | 行锁、条件状态转换、原子预算递增、同事务创建代际、单 active execution |
| B6 | 版本身份 NULL 绕过 | runtime/legacy all-or-null CHECK，price 双列同时为空或非空 |
| B7 | 快照内容未绑定 | routing/price snapshot hash 与版本行触发器校验 |
| B8 | 历史价格推导伪造区间 | 新 legacy_price_observations 只保存点事实，不进入运行时选价 |
| B9 | 历史 attempt 缺 current | Backfill 为每个导入 attempt 生成 unknown/invalid/actual current |
| I1 | 不可变版本引用可变身份 | 身份列不可更新，变更创建新 ID/版本，禁止级联改写 |
| I2 | 价格时间有效性无落点 | create_attempt 存储过程验证 started_at 位于价格区间，started_at 不可变 |
| I3 | 幂等 TTL 不完整 | 过期返回 idempotency_expired；processing/recovery_pending 不自动新建 |
| I4 | 响应快照事务未定义 | 非流式快照、请求终态、Usage、幂等 succeeded 同事务提交 |
| I5 | 事件矩阵缺失 | 增加 request/attempt event_type 与前后状态精确矩阵 |
| I6 | 来源映射事务缺失 | 目标行与 source_map 同事务，确定性 UUID 或唯一来源映射 |
| I7 | 聚合边界不完整 | 增加 no-attempt、estimated-only、mixed 和 partial 规则 |
| I8 | 测试缺负向断言 | 增加 NULL 序号、invalid、终态租约、token 同步、claim、快照哈希、历史 current 断言 |

## 11. v6 复审状态

- v6 复审结论：驳回。
- 新阻塞：legacy 路由约束冲突、快照只绑定哈希、恢复被租约规则误伤、幂等流式/恢复终态不闭环、较新 invalid 压制 valid。
- v7 已针对上述问题修订，等待复审。

## 12. v6 复审问题与 v7 修订

| # | v6 问题 | v7 修订 |
|---|---|---|
| B1 | legacy 路由五列全空与 NOT NULL 冲突 | 仅可空版本引用列 all-or-null；model/provider 身份始终非空；复合外键加入 routing_version |
| B2 | 快照只绑定哈希 | 版本行保存 snapshot JSONB；attempt/fact 触发器比较完整内容和 canonical hash |
| B3 | 恢复被租约规则阻止 | 定义受限恢复过程，验证旧租约过期后递增 token 并终止 |
| B4 | 幂等流式/恢复终态不闭环 | 新增 finalize_idempotency，所有终态和恢复路径同事务更新 execution/record |
| B5 | 较新 invalid 压制 valid | 首次终态化优先最高序号 valid/partial，仅无有效观察时选 invalid |
| I1 | 终态 attempt 缺 current 无兜底 | deferred trigger 断言 + 独立 current 缺口修复扫描 |
| I2 | actual completeness 口径冲突 | 只基于 actual current，estimated 单独统计 |
| I3 | pricing_status 与字段不互斥 | snapshot_present 完整字段；missing/not_evaluated 价格字段全空 |
| I4 | 迁移事件类型缺失 | legacy 不写运行时事件，由迁移控制表审计 |
| I5 | 测试断言错误 | 终态创建 attempt 改为零成功；补快照内容、valid/invalid、幂等终态和 legacy 路由断言 |
| S1 | Usage 归一化规则缺失 | 增加类型、字段映射、缺失、额外字段和 estimated 来源规则 |
| S2 | 价格回退和快照过期不明确 | 明确有效精确价格回退；增加 response_snapshot_expires_at |

## 13. v7 复审状态

- v7 复审结论：驳回。
- 新阻塞：版本 snapshot 与身份列未绑定、价格关闭竞态、在途下游写、幂等 TTL/恢复、聚合口径、人工恢复审计。
- v8 已针对上述问题修订，等待复审。

## 14. v7 复审问题与 v8 修订

| # | v7 问题 | v8 修订 |
|---|---|---|
| B1 | 版本 snapshot 与权威列不一致 | 版本触发器由列重建 snapshot、逐字段校验并重算 hash；增加 canonical_schema_version |
| B2 | 价格关闭与 attempt 绑定竞态 | 同 scope advisory lock，关闭触发器锁内重查 |
| B3 | 在途下游写无法撤回 | 增加写 deadline、最大在途时间和 watchdog 关闭连接；gate 只防新写 |
| B4 | 幂等 TTL/恢复无执行路径 | 独立 TTL 扫描；区分 upstream/platform/replay；request 终态不可改 |
| B5 | actual completeness 口径冲突 | 明确无 actual、非 estimated unknown/invalid、全部 actual complete 的算法 |
| B6 | 人工恢复无不可变审计 | 新增 recovery_audit，人工恢复和 TTL 转换同事务写入 |
| I1 | 观察写入受客户端取消影响 | 使用脱离客户端取消的有界上下文 |
| I2 | 终态 delivery 更新无租约协议 | 终态专用受限过程，单向迁移，不要求活跃租约 |
| I3 | 路由决策与版本绑定非原子 | 从不可变版本候选决策并同事务绑定同一版本 |
| I4 | 迁移 trigger 顺序不明 | Backfill 后启用或按 attempt/current 原子导入 |
| I5 | 价格 snapshot 的 effective_to 语义含糊 | snapshot 为绑定时不可变事实，关闭只更新独立列 |
| I6 | execution 租户身份缺约束 | request 复合唯一键 + execution 复合外键 |
| I7 | 新竞态测试缺失 | 增加价格并发、在途写、TTL、审计和聚合断言 |
| S1 | event_type 范围过大 | M1 限制 llm_call |
| S2 | 自动纠正元数据缺失 | 迟到确认固定 reason=late_observation、actor=usage_confirmer |
| S3 | canonical 测试向量缺失 | 增加 null、数字、Unicode、数组和键顺序向量 |

## 15. v8 复审状态

- v8 复审结论：驳回。
- 已关闭：本地在途 I/O fencing、actual completeness、人工/TTL 恢复审计。
- 剩余阻塞：
  1. 价格 snapshot 不可变与 effective_to 关闭规则冲突，且价格表缺 canonical_schema_version。
  2. 精确 Provider 价格与模型默认价格之间存在跨 scope 并发竞态。
  3. 路由候选未限制为当前版本，旧默认渠道可能被选中。
  4. 幂等 TTL 可能终态化仍活跃的长请求。
  5. 旧代际 finalize 可覆盖新代际幂等记录。
  6. execution 与 idempotency record 的租户/代际身份约束不足。
  7. 较低序号 valid 观察可能被较高序号 invalid root 压制。
- 重要补充：流式 delivery/replay 终态、迁移 trigger 全量校验、已知上游失败分类、自动纠正审计、价格关闭单向约束。
- 当前状态：`Blocked by Review v8`，不得进入实施。

## 16. 下一步决策

继续实施前必须由项目负责人选择：

1. **继续 v9**：逐项关闭上述七个阻塞，并再次独立复审。
2. **简化 M1 设计**：减少幂等代际、价格区间、路由版本和自动恢复范围，保留已确认的核心不变量后重新设计。
3. **暂停 R2**：保留当前文档和代码，不进入事实模型改造。

在做出选择前，不生成 v9，不修改业务代码、迁移或数据库。
