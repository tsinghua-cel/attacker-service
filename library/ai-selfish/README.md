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
- `recent_slots`：最近最多 32 个 slot，按时间排序，包含当前 slot。每项包括本地可获取的区块/竞争区块、proposer、原始接收时差、按委员会与 SSZ bitlist 解码的投票验证者、投票自身 slot/head/checkpoint、全部验证者收益快照，以及自身策略安装和实际 Hook 调用记录。
- `available_actions`：与输出解析器相同的动作目录，给出延迟上限及已观察到的 canonical slot/root。当前执行器没有 `rePackAttestation`，因此不开放。

收益的 `estimated_current_epoch_consensus_net_gwei` 是本 epoch 累计估计，包括已记账 proposer/sync 奖惩和“若 epoch 此刻结束”的临时 attestation 净奖励。不能把相邻 slot 的累计值相加，也不能把 epoch 重置当作损失。历史 slot 未实际采到收益时为 null；新启动时会补查区块/投票，不会把最新收益伪装成历史收益。余额不是单轮利润，执行层费用/MEV、运行成本和部分 slashing 惩罚仍未计入，不能据此声称测得完整经济净收益。

`strategy_installed` 是计划，`hook_started`/`hook_returned` 是执行器事件，包含策略 UID、Hook、动作、命令及耗时。它们不代表网络接受；是否收录由后续区块投票观察提供独立证据。无执行记录也不等于没有履行职责。

## 调度和输出

默认每个 slot 尝试启动一轮，串行请求模型，不等待旧的 reward feedback。慢模型会降低实际决策频率，不追补已错过的轮次。

| 环境变量 | 默认值 | 含义 |
| --- | --- | --- |
| `AI_SELFISH_ROUND_SLOTS` | `1` | selfish 发起决策的最小 slot 间隔，1 到每 epoch slot 数；独立于原 `AI_ROUND_SLOTS` |
| `AI_REQUEST_TIMEOUT_SECONDS` | `45` | 单次模型请求超时 |
| `AI_TARGET_LEAD_SLOTS` | `ceil(timeout / seconds_per_slot) + 1` | 从发起时当前 slot 到目标 slot 的距离，允许 1–256；默认本实验为 9 |
| `AI_STRATEGY_LEVEL` | `0` | 要求模型原样返回的优先级，0–100 |
| `AI_DATA_DIR` | 无 | observation.json、最近 256 轮审计文件以及默认 agent-rounds.jsonl 的目录 |
| `AI_ROUND_LOG_FILE` | `$AI_DATA_DIR/agent-rounds.jsonl` | 每 agent 独立的追加日志路径；两者均未设置时不落盘 |
| `AI_TOKEN_LIMIT_FIELD` | `max_tokens` | 可设为 `max_completion_tokens`，用于 GPT-6.1 Sol 等推理模型 |
| `AI_REASONING_EFFORT` | 不传 | 供应商支持时可设为 `low` 等值 |
| `AI_MAX_ROUNDS` | `0`（不限） | 最多调用多少轮；失败也计数，达到后状态为 `completed`，进程继续采集 |
| `AI_WARMUP_SLOTS` | `0` | 模型首次请求前等待的 slot 数，验收设为 4，给新区块接收时间和收益采样留出时间 |
| `AI_DRY_RUN` | `false` | `true` 时调用真实模型并校验响应，记录 `validated`，不安装规则 |

提供完整 JSON，即使不采取特殊动作，也必须返回目标 slot 的 `actions: {}`。只接受 `uid`、`slots`、`validator`，且 uid 必须等于 request_id；只允许一个目标 slot、一条自身验证者记录、指定 level 和目录内动作。`slots: []`、错误范围、未知/未来 root、越界延迟、Markdown 围栏及额外字段均拒绝。

修改投票/parent root 时，在安装前重新查询选定 slot，若对应 root 已改变则拒绝本轮。执行时仍按 slot 查询；安装后发生重组可能改变解析结果，这属于现有 slot 选择接口的限制。响应必须在目标 slot 开始前到达并完成校验，过期则丢弃，不顺延到别的 slot。

每次安装完整替换目标 slot 的旧规则（包括清空），只为本验证者的该 slot 配置角色范围，保留其他未来决策及最近 32 个 slot 的规则，供延迟中的 Hook 继续执行；更旧规则清理。审计文件 `ai-selfish-round-NNN.json` 保存输入、模型响应、解析策略和状态。本次准备代码不自动切换现有部署。

## GPT-6.1 Sol 输入输出验收

使用 `AI_MODEL=gpt-6.1-sol`、`AI_TOKEN_LIMIT_FIELD=max_completion_tokens`、`AI_REASONING_EFFORT=low`。`AI_MAX_TOKENS` 通过所选字段发送，该上限也包含模型的推理 token。本实验验收使用 4096 token、60 秒请求超时、目标提前 11 slots。

每节点设置 `AI_MAX_ROUNDS=2`、`AI_DRY_RUN=true`，请求结束后自动停止模型调用。`/v1/ai/status` 包含 `dry_run`、`completed_rounds`、`round_limit`；每轮审计中的状态 `validated` 表示格式、作用范围、动作和时效校验通过，`error` 表示该轮失败。最终 `completed` 只表示达到轮数上限，需查看每轮状态确认是否通过。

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
