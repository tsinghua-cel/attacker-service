# ai-selfish

理性利己的逐轮 AI 策略。`prompt.txt` 是用户维护的行为提示词，本次保留原文；`protocol.txt` 补充采集字段含义及执行器实际能力。两者通过 `go:embed` 编译，修改后需重新构建。

```sh
go build -o build/bin/attacker ./cmd/attacker
./build/bin/attacker --config=你的配置文件 --strategy=ai-selfish
```

每个服务必须只配置一个验证者（min/max 索引相同），连接其所属 Beacon 节点，并启用 `AI_NODE_ID` 和节点原始接收时间上报。通用模型接口仍使用 `AI_BASE_URL`、`AI_API_KEY` 或 `AI_TOKEN`、`AI_MODEL`。

## 每轮输入

- `request_id`、`self_validator_index`、`current_slot`、`target_slot`、`strategy_level`：请求身份、观察截止 slot 和唯一目标 slot。
- `network`：实际链参数（本实验 6 秒/slot、16 slots/epoch）、gwei 单位、收益估算规则和未覆盖项。
- `prev_epoch_blocks`、`cur_epoch_blocks`、`older_blocks`：分别为上一 epoch、当前 epoch 和窗口内更早的区块及投票，各段升序。磁盘 `recent_slots` 仍为最近最多 32 个 slot 的完整观察。canonical 区块 ID 为 slot 字符串，竞争块按完整根排序后加 `#a`、`#b` 等后缀，当前及上一 epoch 引用更早的根时，始终使用含 `0x` 的前 10 个字符，即使该块仍在 `older_blocks` 中。窗口外的引用也采用此格式。
- `all` 下，三段 slot 的 `rewards` 只列有变化的验证者，按编号升序。`prop` 为 `[[v,单块出块增量]]`，`att` 为参与标记或职责状态变化时的 `[[v,flags,当前临时投票净额]]`。已知的同步增量都相同时，`sync` 为单个整数，否则为非零的 `[[v,增量]]`。金额单位为 gwei。全零增量和无变化的字段省略，勿与 epoch 累计值重复计入。
- epoch 首个 slot 从零记账，初始参与标记为 `---`，职责为 `not_due`。其余 slot 仅比较同一 epoch 的相邻采样。窗口从 epoch 中途开始、前一采样缺失或链头仍在上一 epoch 时，跳过无法计算的变化。
- `self_only` 下，三段 slot 均省略 `rewards`。user 中的 `self_slot_rewards` 仅列自身有变化的 `[slot,prop_delta,flags,att_prov,sync_delta]`，未变或未知项填 `null`。
- `local_receipts` 每行为 `[slot,id,proposer,ms,src]`，接收时差按毫秒保留一位小数，g 表示 gossip，b 表示 block_processing。启用模拟 EL/MEV 时增加 `el_mev` 列，`self_only` 下其他出块者的该列为 `null`。自己的执行事件单列在 `self_behavior`。
- `epoch_earnings`：每个 epoch 保留窗口内最后一次真实采样，列顺序见 `network.legend.epoch_earnings`。全部收益可见且关闭模拟 EL/MEV 时，上一 epoch 单列在 `prev_epoch_earnings`。`self_only` 仅保留自身收益，已终局投票奖惩放在 `self_finalized_attestation_rewards`。
- `action_rules` 列出所有 Hook、动作和延迟上限。`available_actions` 仅给出目标职责允许的 Hook 和已观察到的 canonical slot 整数列表。完整根用于内部校验。不开放 `rePackAttestation`。

v5.2 把静态配置、动作规则、`prev_epoch_blocks` 和符合条件的 `prev_epoch_earnings` 作为只读 JSON 附在 system 消息末尾。同一配置和上一 epoch 观测下，整个 epoch 可跨节点复用该消息。user 消息提供其余动态字段，包括已终局奖励。JSONL 和每轮审计文件中的 `input` 保留两部分合并后的完整对象。

原始观察的 `estimated_current_epoch_consensus_net_gwei` 是本 epoch 累计估计，包括已记账 proposer/sync 奖惩和“若 epoch 此刻结束”的临时 attestation 净奖励。不能把相邻 slot 的累计值相加，也不能把 epoch 重置当作损失。历史 slot 未实际采到收益时为 null；新启动时会补查区块/投票，不会把最新收益伪装成历史收益。余额不是单轮利润，执行层费用/MEV、运行成本和部分 slashing 惩罚仍未计入，不能据此声称测得完整经济净收益。

`strategy_installed` 是计划，`hook_started`/`hook_returned` 是执行器事件，模型输入包含策略 UID 前缀、Hook、动作、命令及耗时。它们不代表网络接受；是否收录由后续区块投票观察提供独立证据。无执行记录也不等于没有履行职责。

## 调度和输出

每次在未来 lead 个 slot 内选择最早的未尝试职责，距离请求截止至少 2 秒。串行调用跨过 slot 边界后，仍在窗口内的相邻职责可以继续决策。同一目标只尝试一次。

| 环境变量 | 默认值 | 含义 |
| --- | --- | --- |
| `AI_SELFISH_ROUND_SLOTS` | `1` | selfish 发起决策的最小 slot 间隔，1 到每 epoch slot 数；独立于原 `AI_ROUND_SLOTS` |
| `AI_REQUEST_TIMEOUT_SECONDS` | `45` | 单次模型请求超时 |
| `AI_TARGET_LEAD_SLOTS` | `ceil(timeout / seconds_per_slot) + 1` | 从发起时当前 slot 到目标 slot 的距离，允许 1–256；默认本实验为 9 |
| `AI_STRATEGY_LEVEL` | `0` | 要求模型原样返回的优先级，0–100 |
| `AI_DATA_DIR` | 无 | observation.json、最近 256 轮审计文件以及默认 agent-rounds.jsonl 的目录 |
| `AI_ROUND_LOG_FILE` | `$AI_DATA_DIR/agent-rounds.jsonl` | 每 agent 独立的追加日志路径；两者均未设置时不落盘 |
| `AI_TOKEN_LIMIT_FIELD` | `max_tokens` | 可设为 `max_completion_tokens`，用于 GPT-6.1 Sol 等推理模型 |
| `AI_PROMPT_CACHE_KEY` | 不传 | 非空时作为 `prompt_cache_key` 发送，同一配置可共享 |
| `AI_REASONING_EFFORT` | 不传 | 供应商支持时可设为 `low` 等值 |
| `AI_MAX_ROUNDS` | `0`（不限） | 最多调用多少轮；失败也计数，达到后状态为 `completed`，进程继续采集 |
| `AI_WARMUP_SLOTS` | `0` | 模型首次请求前等待的 slot 数，验收设为 4，给新区块接收时间和收益采样留出时间 |
| `AI_MIN_HISTORY_SLOTS` | `32` | 至少积累多少个实际收益采样 slot 才允许请求，0–32；接收时间缺失另在 data_quality 中披露 |
| `AI_START_OBSERVE_SLOT` | 无 | 正数指定首个允许请求的观察 slot，未到时状态为 waiting_for_window |
| `AI_END_TARGET_SLOT` | 无 | 正数指定最后可选目标，含该 slot。窗口内无剩余职责后完成，采集继续 |
| `AI_HISTORY_LIMIT` | 64 | 携带的最近决策数上限，1–256 |
| `AI_REWARD_VIEW` | all | self_only 仅向模型展示自身估计和已结算投票收益，磁盘观测始终完整 |
| `AI_MAX_RUNTIME_SECONDS` | `0` | 从策略进程启动起的运行时限，含预热；正值最多 7200 秒，达到后停止模型循环 |
| `AI_STOP_AT_UNIX` | 无 | 实验绝对截止时间，重启不会延长；与运行时限取更早者 |
| `AI_DRY_RUN` | `false` | `true` 时调用真实模型并校验响应，记录 `validated`，不安装规则 |

提供完整 JSON，即使不采取特殊动作，也必须返回目标 slot 的 `actions: {}`。只接受 `uid`、`slots`、`validator`，且 uid 必须等于 request_id；只允许一个目标 slot、一条自身验证者记录、指定 level 和目录内动作。`slots: []`、错误范围、未知/未来 root、越界延迟、Markdown 围栏及额外字段均拒绝。

修改投票/parent root 时，在安装前重新查询选定 slot，若对应 root 已改变则拒绝本轮。执行时仍按 slot 查询；安装后发生重组可能改变解析结果，这属于现有 slot 选择接口的限制。响应必须在目标 slot 开始前到达并完成校验，过期则丢弃，不顺延到别的 slot。

每次安装完整替换目标 slot 的旧规则（包括清空），只为本验证者的该 slot 配置角色范围，保留其他未来决策及最近 32 个 slot 的规则，供延迟中的 Hook 继续执行；更旧规则清理。审计文件 `ai-selfish-round-NNN.json` 保存输入、模型响应、解析策略和状态。本次准备代码不自动切换现有部署。

## GPT-6.1 Sol 输入输出验收

使用 `AI_MODEL=gpt-6.1-sol`、`AI_TOKEN_LIMIT_FIELD=max_completion_tokens`、`AI_REASONING_EFFORT=low`。`AI_MAX_TOKENS` 通过所选字段发送，该上限也包含模型的推理 token。本实验验收使用 4096 token、60 秒请求超时、目标提前 11 slots。

每节点设置 `AI_MAX_ROUNDS=2`、`AI_DRY_RUN=true`，请求结束后自动停止模型调用。`/v1/ai/status` 包含 `dry_run`、`completed_rounds`、`round_limit`；每轮审计中的状态 `validated` 表示格式、作用范围、动作和时效校验通过，`error` 表示该轮失败。最终 `completed` 表示达到轮数上限或目标窗口已结束，需查看每轮状态确认是否通过。

审计额外保存 `elapsed_ms` 和不含凭据的 `request_config`。重新启动进程会重新计数；如需停止以后重启自动发起测试，可暂时清空 `AI_MODEL`。`AI_STRATEGY=ai-selfish` 写在节点 env 中，`manage.py reload` 会据此选择策略。

## 每个 agent 的完整输入输出日志

`ai` 和 `ai-selfish` 每轮结束后追加一行 JSON 到 `AI_ROUND_LOG_FILE`，文件权限为 0600，重启后继续追加，不覆盖历史轮次。每个进程必须使用独立文件；文件不会自动轮转或清理。

每行包含 `agent_id`、`validator_index`、起止时间、`elapsed_ms`、`request`（实际发送的模型参数与完整 system/user messages）、方便直接查看的结构化 `input`、原样 `output` 文本、解析后的 `strategy` 和最终 `status`。解析拒绝、超时、HTTP 失败也会记录；没有模型文本时 `output` 为空，原因在 `status.error`。日志不包含 API key、Authorization 或供应商错误响应体，也不包含模型未公开的内部思考过程。请求执行中可从 status 看到 generating；本轮日志在请求结束后写入并同步到磁盘，进程被强制终止时尚未完成的请求不会有完成记录。

```sh
# 格式化查看最后一轮
 tail -n 1 /data/ai/agent-rounds.jsonl | jq .
# 只看每轮结构化输入、模型返回和结果
 jq '{agent_id, started_at, input, output, status}' /data/ai/agent-rounds.jsonl
```

供应商返回用量时，`ai-selfish` 在日志的 `usage` 中记录 `prompt_tokens`、`cached_tokens`、`completion_tokens`、`reasoning_tokens` 和 `total_tokens`。

## 职责驱动的 v5 输入与限时测试

输入包含 `schema_version=5.2`、`timing`、`self_duties`、`target_duty`、`data_quality`、`execution_mode`、已终局投票奖励及非空的 `decision_history`。自身职责查询与采集 head 保持一致，head 变化时不发布该次职责；模型返回后再次验证新鲜职责。同一目标只请求一次，只允许该目标职责对应的 Hook。下一 epoch 的某类职责查询失败时显式标记未知，不伪造职责。

模型输入仅保留与收益相关的 12 项链常量。`epoch_earnings` 的 `est` 汇总已记账 proposer/sync 值及临时 attestation 值，启用模拟 EL/MEV 时加上 `el_mev`。每个 slot 原始详细数据仍在完整 observation 中；已发给模型的精简输入保存在 JSONL。已 finalized 的 attestation 奖励单独提供，不代表完整净收益。查询 epoch 不晚于 finalized checkpoint epoch 减 2，并要求奖励 API 自身返回 finalized=true；API 不确认时 available=false，不把 checkpoint 的 finality 错套到该 epoch 的奖励。`nd`（not_due）不表示漏投；epoch 切换不直接差分累计估计。

`decision_history` 只保存当前服务进程内最近若干次（默认上限 64）决策，重启不会自动恢复模型记忆。反馈包括 dry-run/未安装/尚未到目标的状态、实际 Hook 返回及 canonical 投票收录/出块计数；不声称因果收益归因。空动作可能没有额外 Hook 事件，零收录计数也不证明失败。

1863 的限时实验工具：

```sh
python3 bounded_test.py start --mode dry_run --duration 600 --rounds 2 --binary /path/to/new/attacker
python3 bounded_test.py watch
# dry-run 验收后，再启动独立的真实安装实验
python3 bounded_test.py start --mode apply --duration 600 --rounds 2
python3 bounded_test.py watch
```

工具给 16 个服务设置同一绝对截止时间和每服务轮数上限，不改变各节点 API key。到期仅结束策略生成，链节点和观察采集继续运行；已经安装的单 slot 规则在其目标 slot 生效，不能以停止生成代替撤销已有规则。实验最长允许 1740 秒，所有日志继续追加到各 agent 独立文件。实验报告位于 `model-check/ai-opt-*/verification.json`。
