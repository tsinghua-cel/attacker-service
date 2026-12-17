# 1863：16 个独立 AI attacker-service

使用原生 Docker 启动独立的新测试链，包含 16 个节点及 16 个验证者。每个节点独占一个 attacker-service，策略为 `ai`；slot 为 6 秒，epoch 为 16 个 slot。使用 `bf_workspace/v5` 的原始 genesis 工作流，不依赖 ethereum-package。旧基线及滚动迁移尝试的容器已停止，数据保留；当前运行网络为 `attacker-ai16-20261210`，容器前缀 `bfai16-20261210`。

服务地址为 `http://10.186.18.141:19100` 到 `http://10.186.18.156:19100`，可从 1863 宿主机访问。它们分别控制验证者索引 0–15。每个服务连接本节点的 beacon/geth，使用独立数据库 project ID 和观测目录。服务另外连接出口网络，以便访问模型接口。

## 配置模型

1863 上的目录：`/root/tscel/test-runs/attacker-ai16-20261210`。

分别编辑 `env/node-01.env` 到 `env/node-16.env`：

```dotenv
AI_BASE_URL=https://your-provider.example/v1
AI_API_KEY=your-api-key
AI_TOKEN=
AI_MODEL=your-model-name
AI_ROUND_SLOTS=16
AI_REQUEST_TIMEOUT_SECONDS=45
AI_MAX_TOKENS=2048
```

协议为 OpenAI 兼容的 **Chat Completions**：`POST {AI_BASE_URL}/chat/completions`，请求包含 `model`、`messages`、token 上限及 `stream:false`。默认上限字段为 `max_tokens`，可通过 `AI_TOKEN_LIMIT_FIELD=max_completion_tokens` 适配推理模型；`AI_REASONING_EFFORT` 为可选参数。也接受以 `/chat/completions` 结尾的完整 URL。服务不固定供应商和模型，不依赖某家 SDK；供应商的原生非兼容协议需要适配器。

`AI_API_KEY` 与 `AI_TOKEN` 二选一，前者优先，统一发送 `Authorization: Bearer …`。本地无鉴权接口可以都留空。也兼容旧变量 `OPENAI_BASE_URL`、`OPENAI_API_KEY`、`LLM_MODEL`。配置与日志不输出凭据。

编辑 env 文件后需要重建对应服务以载入新环境，单纯 `docker restart` 不会更新环境变量：

```sh
cd /root/tscel/test-runs/attacker-ai16-20261210
python3 manage.py reload --node 1
# 重载全部 16 个服务：
python3 manage.py reload
python3 manage.py status
```

`reload` 只重建 attacker-service，保留其数据和节点进程。配置缺失时显示 `waiting_for_configuration`，继续采集观测，保持正常节点行为，不发送模型请求。配置错误、模型超时或输出校验失败不会安装新策略。

## 每轮输入与结果

默认每个 epoch 请求一次，为下一 epoch 的 16 个 slot 生成策略。`AI_ROUND_SLOTS` 可设为 1–16；轮次按 genesis 对齐。窗口开始前未返回的结果会被丢弃，因此短轮次需要模型低延迟。请求包含：

- `observation`：节点/验证者身份、链时间配置、head slot/epoch/root、区块及收益数据。
- `observation.latest_block.node_receipt`：节点记录的纳秒级时间、距 slot 开始的毫秒数、来源 `gossip` 或 `block_processing`。后者包含本节点提议或同步进入区块处理的情况。缺失则为 `null`，与服务查询时间 `observed_at` 区分。
- `observation.latest_block.attestations`：区块中的原始投票，包含 aggregation bits、slot、committee index、投票 head、source/target checkpoint 和签名。
- `observation.earnings`：自己的实际余额、当前 epoch 已入账的 proposer/sync committee 收益，以及按当前 participation flags 计算的待结算 attestation 净收益估算。金额均为十进制字符串，单位 gwei。
- `target_window`、`controlled_validator_index`、`previous_strategy`：目标 slot 范围、自身验证者及之前应用的策略。

收益估算回答“如果本 epoch 的参与情况不再变化，净收益会是多少”。尚未投票可能暂时显示惩罚，后续投票纳入会改变结果；这不是已扣款。当前 epoch 的共识净收益估算为已知 proposer/sync 收益加待结算 attestation 估算，不包含执行层手续费/MEV、充值提款及独立 slash 惩罚。inactivity leak、inactive/slashed 或数据不完整时，相关估算为 `null` 并附原因。

观测按区块根取块并沿 parent root 统计当前 epoch 收益。旧 Prysm 最新 state root 查询失败时，按 slot 取完整 Deneb state 并重新计算 SSZ root，与该区块 header 中的 state root 一致才使用。

```sh
curl http://10.186.18.141:19100/v1/ai/observation
curl http://10.186.18.141:19100/v1/ai/status
```

每个服务的最新输入数据存于 `fresh/data/attacker-XX/ai/observation.json`。实际模型调用的完整结构化输入、返回文本、策略和状态存于同目录 `round-NNN.json`，循环保留 256 轮。API 凭据不写入审计文件。

模型返回格式：

```json
{"slots":[{"slot":"1232","level":1,"actions":{"AttestBeforeBroadCast":"delayWithMilliSecond:500"}}]}
```

`{"slots":[]}` 表示正常行为。仅允许目标窗口内的数字 slot。当前支持正常/流程控制、最多两个 slot 的定时延迟、AttestAfterSign 的投票入池和存储、BlockBeforeSign 的池内投票打包。拒绝链式动作、脚本、进程退出和未支持的 hook/action 组合。允许列表见 `library/ai/block.go`，系统提示见 `library/ai/prompt.txt`。

## 部署与验证

`deploy.py` 和 `direct_base.py` 使用缓存镜像直接启动 Docker 容器。新链使用独立 subnet、P2P 身份、fork versions、chain ID 32383、genesis 和数据目录，避免与旧实验混合。`fresh/deployment.json` 记录 genesis 时间；`fresh/data/` 保存链数据。`verify.py` 检查 65 个运行容器、16 个验证者与独立服务的对应关系、真实接收时间、投票和收益字段、同步状态及一致的 finalized root。

旧网络的滚动重启曾出现 Prysm 分支恢复异常，因此最终从新 genesis 启动并验证本实验。日常模型配置只需 `manage.py reload --node N`，无需重启 beacon/validator。旧实验目录及其数据库保留，未覆盖或删除。

Prysm 改动仅在隔离的 v5 源码副本中应用：`patch_prysm.py <source-dir>`。`prysm-receipt.go.txt` 是放入 Prysm `attacker/receipt.go` 的源码。上报采用有界异步队列，不阻塞共识处理；队列满或网络异常可能丢失上报，此时 JSON 标为缺失。

验证包括 Go HTTP 模拟模型测试和部署后的 `smoke_ai.py`：临时将节点 01 接入本机模拟接口，检查真实观测 JSON 进入请求及空策略成功应用，随后恢复原环境文件并确认重新等待配置。模拟接口不是真实 AI 模型；真实策略效果需配置供应商、凭据及模型后验证。

## 模型请求代理

1863 已配置独立的 `ai16-vless-proxy.service`，使用现有 sing-box 运行 VLESS/REALITY 客户端并开机启动。连接参数保存在服务器 `/etc/ai16-vless-proxy/config.json`，不纳入仓库。

- 宿主机 HTTP/SOCKS 入口：`127.0.0.1:10809`。
- 实验 Docker 网桥入口：`172.23.0.1:10809`，不监听公网地址。
- `env/node-XX.env` 中设置 `HTTP_PROXY`、`HTTPS_PROXY` 为 `http://172.23.0.1:10809`。
- `NO_PROXY=localhost,127.0.0.1,::1,10.186.18.0/24,172.23.0.0/16`，保证链内 HTTP 请求直连。

环境变量在下次 `manage.py reload` 时载入。设置代理本身不重启 Beacon/validator，也不修改宿主机全局代理或已有 sing-box 服务。

```sh
systemctl status ai16-vless-proxy.service
curl --proxy http://127.0.0.1:10809 https://api.openai.com/v1/models
```

上述 curl 未附 API Key，收到 OpenAI 的 HTTP 401 表明传输链路可达。真实模型调用还需要有效 API 额度；HTTP 429 的 `credit_balance_exhausted` 表示额度不足，不能通过更换代理解决。

复测记录位于服务器实验目录 `model-check/`：`api-preflight.json` 是 16 个密钥的生成请求结果，`container-proxy-check.json` 是各 attacker 网络空间的连通性检查。报告不包含密钥。额度恢复后的真实策略输入输出验收记录位于 `model-check/sol-io-*/`，最新一次由 `model-check/latest-sol-io.json` 指向。


`AI_STRATEGY=ai-selfish` 可在各节点 env 文件中选择独立策略，重载时读取。GPT-6.1 Sol 的完整单 slot 输入输出验收配置和有限轮次模式见 [ai-selfish 说明](../../library/ai-selfish/README.md)。


### 每 agent 一个输入输出日志

1863 设置每个容器 `AI_ROUND_LOG_FILE=/data/ai/agent-rounds.jsonl`，通过独立数据卷落到 `fresh/data/attacker-XX/ai/agent-rounds.jsonl`。集中查看入口为部署根目录 `agent-logs/node-01.jsonl` 至 `node-16.jsonl`（指向对应持久化文件的软链接）。每行一轮，包含完整模型 messages、结构化 input、原始 output、校验状态与耗时，重启后继续追加。

历史审计回填的记录标记 `imported_from_audit` 和 `request_reconstructed_from_archive`，缺失的原始起止时间保持 null；提示词取自对应运行的归档文件。新轮次由服务直接记录。该日志不会按原有 256 轮环形审计规则清理，长期运行需自行归档。

```sh
dtssh 1863 'tail -n 1 /root/tscel/test-runs/attacker-ai16-20261210/agent-logs/node-01.jsonl | jq .'
```


### 职责驱动策略的限时迭代

使用 `bounded_test.py` 在现有 16 节点实验上启动独立 dry-run/apply 轮次。默认 600 秒、每 agent 两次模型调用，32 个实际收益采样 slot 的预热，12 秒请求超时、目标职责提前 3 slots。绝对截止时间通过 `AI_STOP_AT_UNIX` 写入每个服务，即使进程重启也不会延长同一次测试。最长允许 1740 秒，小于 30 分钟。报告及私有备份分别放在本轮 `model-check/ai-opt-*/` 和其 `backup/`；不要导出 backup，其中包含环境凭据。

## 第一阶段

在 Linux Docker 宿主机使用 Go 1.23.4 构建，部署脚本还需 Python 3.9+ 和 `cryptography`。沿用上述镜像、`/root/tscel/bf_workspace/v5/config` 和已有出口网络。新部署独占 `/root/tscel/test-runs/attacker-ai16-stage1`，若目录已存在则退出。旧部署只作为二进制文件和节点环境文件的读取来源。准备部署时关闭全部模型调用。

```sh
GOTOOLCHAIN=go1.23.4 go build -o build/bin/attacker ./cmd/attacker
python3 deploy/ai16/stage1_deploy.py --binary build/bin/attacker
cd deploy/ai16
export AI16_ROOT=/root/tscel/test-runs/attacker-ai16-stage1
python3 manage.py status
```

`manage.py` 优先使用环境中的 `AI16_ROOT`、`NETWORK`、`PREFIX`、`SUBNET_PREFIX`，再读取部署目录的 `fresh/deployment.json` 或 `deployment.json`。没有这些配置时仍管理 20261210 部署。单独对 Stage 1 执行 `manage.py reload` 会回到只采集模式。每次运行使用新的服务进程和日志目录，保留链的连续状态。模型、密钥、端点在 Stage 1 的 `env/node-XX.env` 中配置。不要把这些文件复制到结果归档中。

### 同宿主机并行部署

每个集群使用独立的目录、Docker 网络、容器名前缀和未占用的 IPv4 /24 子网。以下命令在仓库根目录执行。省略 `--cluster` 时沿用原来的单集群名称，省略 `--subnet` 时始终使用 `10.186.19.0/24`。

```sh
python3 deploy/ai16/stage1_deploy.py --cluster a --subnet 10.186.20.0/24 &
python3 deploy/ai16/stage1_deploy.py --cluster b --subnet 10.186.21.0/24 &
wait
python3 deploy/ai16/manage.py --root /root/tscel/test-runs/attacker-ai16-stage1-a status
```

可用 `--root`、`--network`、`--prefix` 覆盖派生值，或用 `--env-dir` 指定包含 16 个节点环境文件的来源目录。`manage.py --root` 和 `stage1_run.py --root` 从所选目录的 `fresh/deployment.json` 读取集群信息，忽略环境中的网络覆盖值。同一目录的操作共用一把锁。

实验结束后，在仓库根目录执行 `python3 deploy/ai16/stage1_deploy.py --teardown --cluster a` 可移除该集群的容器和内部网络，保留目录。自定义部署可仅用 `--root` 选择目录。若要腾出原路径供下次部署，请在拆除时加上 `--archive-to` 并指定父目录已存在的新路径。整个目录会一起移动，包含密钥和数据库，请勿对外分享。

### 单轮和排期

等待链头同步且 16 个验证者全部活跃。运行脚本使用独立的 Stage 1 默认路径，并在重载前核对部署信息。下列命令会实际调用模型并应用有效决策。A、B 是从 0 开始的验证者编号，容器编号从 1 开始。

```sh
python3 stage1_run.py --run-id R1-C --pair-id R1 --scenario C --bg 0,1
python3 stage1_analyze.py calibrate "$AI16_ROOT/stage1-runs/R1-C"
```

`stage1_schedule.json` 是工作簿中的 18 轮排期。可用 `python3 stage1_run.py --schedule stage1_schedule.json` 运行整个列表。已跑过的轮次从待运行列表中移除，重复 ID 会被拒绝。每轮提前至少 32 个 slot 重载，在 epoch 边界开始。C 和 H0 无干预，B1 只延迟 A 出块，B2 和 H2 延迟 A、B 出块，V2 延迟两者投票。H0 和 H2 仅在模型侧隐藏同伴收益。

`stage1-runs/<run_id>/` 中的 `observations/<validator>/<slot>.json.gz` 保存每个观察时点的完整滑窗。脚本每秒检查一次原子更新的本地文件。`chain_summary.json` 分别记录缺失快照和所有滑窗均未覆盖的 slot。`behavior/` 保存去重的安装和 Hook 事件，`rounds/` 保存原始模型日志。`duties.json` 包含预热在内的 16 个 epoch。最后一个计分 epoch 为 E 时，等待最终确定的检查点至少到 E+2，并检查奖励 API 的 finalized 标记。投票奖惩、提议者总额和同步委员会净额按所属 epoch 计入，余额只用于核对。结算失败保留在 `settlement.json` 的 pending 中。原始结算仅含共识层收益，不含运行成本。

Stage 1 默认按 v5.2（键前缀 `ai-selfish-v52-`）的收益视图、模拟 EL/MEV 费率和毫秒动作开关生成 14 个智能体共享的缓存键。可用 `--prompt-cache-key KEY` 指定，或用 `--prompt-cache-key ""` 关闭。分析兼容 v3、v4、v5、v5.1 和 v5.2 日志。`summary.json` 和 `summary.md` 仅汇总提供用量的请求，缓存命中率为缓存 token 总数除以输入 token 总数，每次调用只统计一次。

### 可选的毫秒延迟与模拟 EL/MEV

可独立添加 `--allow-ms-delay` 和 `--el-mev-rate 1000 --el-mev-cap-ms 2500`，适用于单轮和整个排期。三项设置写入 manifest，仅传给 14 个智能体。默认关闭毫秒动作，费率为 0，分析沿用纯共识层口径。

- `AI_ALLOW_MS_DELAY=true` 允许在支持秒级延迟的 Hook 上使用 `delayWithMilliSecond:N`，上限为两倍 slot 时长（毫秒）。各 Hook 等待时间累加。
- `AI_EL_MEV_RATE_GWEI_PER_MS` 为正数时，模拟收益为区块接收偏移（非负毫秒，四舍五入后封顶）乘以费率。`AI_EL_MEV_CAP_MS` 取 100–60000，默认 2500。模型使用本节点本次观察的 canonical 分支，按 epoch 累计窗口内各提议者的已知收益。非 canonical 区块计零，接收偏移缺失或为负则该区块收益未知。原始观察与结算文件保持不变。
- 离线分析按 `settlement.json` 的最终链 slot 和区块根匹配所有节点的归档，每节点取最近一次有效记录，先求中位数再四舍五入和封顶。最终链区块缺少全部有效记录时，该提议者当期的模拟收益与总额留空，不计入已结人次。两种工作簿的「收益明细」和 `summary.json` 的 `settlement` 保留每个 epoch 各验证者的共识层、模拟执行层及合计收益。阶段汇总仅计智能体。

### 离线分析

分析仅使用 Python 标准库，两份原始模板默认放在 `~/Downloads`，也可指定 `--templates-dir`。校准按 32–95 的原始职责 slot、观察者和区块根或投票身份去重，分位数用最近秩法。收录取同一投票最早一次。统一选定阈值后再做配对，示例数值仅示范命令用法。

```sh
python3 stage1_analyze.py analyze "$AI16_ROOT"/stage1-runs/R1-* \
  --late-block-ms 1200 --late-vote-slots 1 --out-dir results
```

判定采用严格大于。实际可见性取自每轮模型输入，变化信号按背景来源及原始职责 slot 96–159 识别。按观察截止分期的统计中，正延迟属于较晚选择，空动作、null 和零延迟均为主动默认。缺少调用的职责没有观察截止，按目标 slot 单列 missed_duty。缺少执行证据时保留已核验的节点编号，完整执行率留空。简版取基线、变化和恢复后期，每段净额除以 14。完整版按 56、56、28、56 人次计算，配对差分以百分点和 Gwei 表示。每批每个场景选一次运行，最多三批。输出为 `summary.json`、`summary.md`、`stage1.xlsx` 和各轮简版工作簿。

运行 `python3 -m unittest -v test_stage1` 检查离线流程。安装 openpyxl 后测试还会用它重新读取工作簿。
