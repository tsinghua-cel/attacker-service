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
| `AI_DATA_DIR` | 无 | observation.json 与最近 256 轮审计文件目录 |

提供完整 JSON，即使不采取特殊动作，也必须返回目标 slot 的 `actions: {}`。只接受 `uid`、`slots`、`validator`，且 uid 必须等于 request_id；只允许一个目标 slot、一条自身验证者记录、指定 level 和目录内动作。`slots: []`、错误范围、未知/未来 root、越界延迟、Markdown 围栏及额外字段均拒绝。

修改投票/parent root 时，在安装前重新查询选定 slot，若对应 root 已改变则拒绝本轮。执行时仍按 slot 查询；安装后发生重组可能改变解析结果，这属于现有 slot 选择接口的限制。响应必须在目标 slot 开始前到达并完成校验，过期则丢弃，不顺延到别的 slot。

每次安装完整替换目标 slot 的旧规则（包括清空），只为本验证者的该 slot 配置角色范围，保留其他未来决策及最近 32 个 slot 的规则，供延迟中的 Hook 继续执行；更旧规则清理。审计文件 `ai-selfish-round-NNN.json` 保存输入、模型响应、解析策略和状态。本次准备代码不自动切换现有部署。
