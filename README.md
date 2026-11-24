# startAllSs-admin

`startAllSs.sh` 的可视化配置管理台。用 Go 实现的单二进制 Web 服务，提供可配置的 Web 界面，对 `startAllSs.sh` 进行配置管理（容器、命令、项目根目录、端口、子域名、自愈周期等），并能触发脚本的启动/状态/检查/停止、查看日志、管理 launchd。

> **设计原则**：`startAllSs.sh` 本身**仍然是 macOS 服务**（由 `com.51pwn.startallss` LaunchAgent 托管，行为不变）。本项目只是它的「配置前端」，不替代它的执行职责。

---

## 功能

- **服务配置**：每个被托管服务可编辑 Docker 容器、启动命令、项目根目录、本地协议/Host/端口/探活路径、tmux 会话、公网子域名（可多条）。
- **单服务运行状态与启停**：每个服务卡片实时显示运行状态（容器 `n/m`、tmux 会话、本地探活 HTTP 码），并带「▶ 启动 / ↻ 重启 / ■ 停止」按钮，可只操作单个服务；支持手动刷新与 15 秒自动刷新。
- **全局配置**：根域名、Cloudflared 容器、隧道 ID、CF 模式、日志路径、**自愈周期（秒，对应 launchd `StartInterval`）**、各类 `*_ONLY` / `SKIP_*` 跳过开关。
- **应用配置**：一键把 Web 配置写盘 —— 生成 `startAllSs.config`（供脚本 source）+ 更新 plist 的 `StartInterval` + 重载 launchd，立即生效。
- **运行控制**：在界面上执行 `start / status / check / stop / restart`，实时回显输出；可开启自动刷新状态。
- **日志**：tail launchd 日志与 compose 运行日志。
- **Launchd**：查看 `launchctl print` 状态、手动重载、立即触发一次自愈。

---

## 目录结构

```
startAllSs-admin/
├── main.go          # HTTP 服务、路由、API handler
├── config.go        # 配置模型 / 默认值 / 渲染为 shell 配置
├── apply.go         # 应用配置：写 startAllSs.config + 改 plist + 重载 launchd
├── launchd.go       # plist 编辑、launchctl reload/kickstart/print
├── runner.go        # 执行 startAllSs.sh、tail 日志
├── plist.template   # 生成/兜底用的 LaunchAgent plist 模板
├── web/             # 内嵌单页 Web 界面（index.html / app.js / style.css）
├── run.sh           # 前台构建并启动（调试用）
├── install.sh       # 安装为持久 macOS LaunchAgent
└── bin/             # 构建产物（go build 生成）
```

配置文件位置（运行时自动创建）：

| 文件 | 作用 |
|---|---|
| `~/.startAllSs-admin/config.json` | Web 界面的唯一事实来源（保存的配置） |
| `<startAllSs.sh 同目录>/startAllSs.config` | 应用配置后生成，被 `startAllSs.sh` source |
| `~/Library/LaunchAgents/com.51pwn.startallss.plist` | 被管理服务的 plist，其 `StartInterval` 由本工具维护 |

---

## 快速开始

### 环境要求

- macOS（依赖 `launchctl`、`shlock`、`docker`、`tmux`、`cloudflared`，均随 `startAllSs.sh` 既有环境）
- Go 1.21+（构建用；运行二进制不需要 Go）

### 1. 前台启动（调试）

```sh
cd startAllSs-admin
./run.sh
# 等价于：go build -o bin/startAllSs-admin . && ./bin/startAllSs-admin
```

默认监听 `http://127.0.0.1:8787`。

### 2. 命令行参数

| 参数 | 默认值 | 说明 |
|---|---|---|
| `--script` | `/Users/51pwn/MyWork/goSqlite_gorm/startAllSs.sh` | 被管理的 `startAllSs.sh` 路径 |
| `--host` | `127.0.0.1` | Web 监听地址（默认仅本机） |
| `--port` | `8787` | Web 监听端口 |
| `--token` | （空） | 可选访问令牌，设置后访问 `/api/*` 需带 `?token=xxx` 或请求头 `X-Admin-Token` |

> 例如限定端口并加令牌：`./run.sh --port 9000 --token mysecret`，然后访问 `http://127.0.0.1:9000/?token=mysecret`。

### 3. 安装为持久 macOS 服务（推荐）

让管理台开机自启、崩溃自动重启：

```sh
cd startAllSs-admin
./install.sh                 # 安装到 127.0.0.1:8787
./install.sh 9000            # 指定端口
./install.sh 8787 mytoken    # 指定端口 + 访问令牌
```

安装后会注册 LaunchAgent `com.51pwn.startallss-admin`（`RunAtLoad` + `KeepAlive`），日志在 `/tmp/startAllSs-admin.log`。

查看状态：

```sh
launchctl print gui/$(id -u)/com.51pwn.startallss-admin
```

卸载：

```sh
launchctl bootout gui/$(id -u)/com.51pwn.startallss-admin
rm ~/Library/LaunchAgents/com.51pwn.startallss-admin.plist
```

---

## 使用流程（Web 界面）

打开 `http://127.0.0.1:8787`，顶栏实时显示 launchd 状态（运行态 / 自愈周期秒数 / 已运行次数），并提供「⚡ 触发」「↻ 重载」快捷按钮。

五个标签页：

### 1. 服务配置

左侧是服务卡片列表（chat / platform / scrcpy / strategy / qs / vi / gp / rcm / netscope / adguard），点击卡片在右侧编辑。每个服务可配置：

| 字段 | 对应脚本变量 | 说明 |
|---|---|---|
| 展示名 | — | 仅界面显示 |
| 类型 | — | `docker-single` / `docker-compose` / `tmux` |
| 项目根目录 | `*_DIR` | 如 `/Users/51pwn/MyWork/E2E_chat/app` |
| Docker 容器 | `*_CONTAINER` / `*_CONTAINERS` | 逗号分隔，platform 支持多个 |
| 启动命令 | `GP_RUN_CMD` 等 | 如 `python3 ./run.py` |
| 协议 / Host / 端口 | `*_LOCAL_URL` | 拼成 `scheme://host:port` |
| 本地探活路径 | — | 拼到本地 URL 后做健康检查 |
| tmux 会话 | `*_TMUX_SESSION` | tmux / process 类型服务使用 |
| 自愈守护 | — | 关联的 launchd label，停止该服务时一并暂停、启动时恢复（见下） |
| 公网子域名 | `*_PUBLIC_URL` | 可增删多条；platform 第一条→`www`、第二条→`aitag` |
| 探活路径 | — | 公网探活用 |

`vi` 服务额外字段：`VI_QDRANT_PORT` / `VI_BIN_PATH` / `VI_LOG_DIR` / `VI_STOP_SCRIPT` / `VI_START_SCRIPT`；
`gp` 服务额外字段：`GP_PYTHON`。

> 服务的 `key`（chat/platform/...）决定它映射到脚本的哪组变量，**不可在界面修改**，避免映射错乱。

#### 单服务运行状态与启停（卡片上的按钮）

每个服务卡片顶部有一条状态行，数据由后端实时采集（不依赖 `startAllSs.sh`，也不会触发整栈自愈）。
卡片上的 `🔌 http(s)://127.0.0.1:<端口>/` 是本地访问链接，点一下就在**新窗口**打开该服务首页（`target=_blank rel=noopener`，不会顺带选中卡片）；编辑面板标题右侧也有「↗ 打开本地服务」快捷入口。链接固定是 `scheme://host:port/`（不带探活路径），点开即服务首页。

不同服务类型的状态判定：

| 类型 | 状态判定 | 探活 |
|---|---|---|
| `docker-single` / `docker-compose` | `docker inspect` 逐个容器：全部 running → 运行中；部分 → 部分运行；都不在 → 已停止（并区分「容器不存在」和「存在但停了」） | `本地基础URL + 探活路径`，8s 超时，允许自签证书 |
| `tmux` | `tmux has-session` 是否存在会话；会话缺失但探活正常 → 标注「运行中（tmux 会话缺失）」 | 同上 |
| `process` | `lsof -iTCP:<端口> -sTCP:LISTEN` 找到监听 PID → 运行中（显示 PID）；端口通但没抓到 PID → 运行中；tmux 会话在但端口不通 → 已停止（会话残留） | 同上 |

卡片底部三个按钮（点按钮不会触发展开编辑器）：

- **▶ 启动**：容器类型先 `docker start` 已存在的容器；有容器不存在且目录里有 compose 文件时，回退 `docker compose -f <file> up -d`。tmux 类型优先执行「启动脚本」，其次「启动命令」，都没配则自动识别目录下的 `start.sh` / `start0.sh` / `run.sh`，用 `tmux new-session -d -s <会话> -c <目录>` 拉起。
- **■ 停止**：容器类型执行 `docker stop`（**不会** `compose down`，不删容器/网络/卷）；tmux / process 类型先执行「停止脚本」或结束 tmux 会话，再按端口找到 PID 发 `SIGTERM`，16 秒内没退再 `SIGKILL`。停止前会弹一次确认。停止成功后会登记「手工停止」状态（见下）。
- **↻ 重启**：先停再等 2 秒启动，输出里分段回显。

启停结果与命令输出显示在「操作输出」面板；`enabled=false` 的服务会被拒绝操作并提示先启用。docker / tmux 的报错（例如 Docker 守护进程不可用、目录没有 compose 文件）会原样带到界面，便于定位。

#### 手工停止是持久状态（自愈与探活都会跳过）

管理台点「■ 停止」不只是把进程/容器停掉，还会把服务 `key` 记进 `~/.startAllSs-admin/state.json` 的 `stopped` 列表，「应用配置」时渲染成 `STOPPED_SERVICES='tv stock'` 写进 `startAllSs.config`。

脚本侧据此短路，避免「停 5 分钟又被 launchd 拉起来 + 还在 curl 它的公网地址」：

| 脚本动作 | 已手工停止的服务 |
|---|---|
| `start`（launchd 每 5 分钟自愈） | 跳过对应 `ensure_*`，不拉起 |
| `verify_all_public`（每轮必跑的公网验证） | 不 curl，只打印「跳过 公网 tv（管理台已手工停止）」 |
| `status` | `[public tv]` / `[local 8080]` 显示「手工停止（跳过探活）」，不发请求 |
| `check`（只读健康检查） | 整块跳过，不再因为「故意停掉的服务」把 `_rc` 判成 1（避免 `check || start` 的 cron 把它复活） |
| `LOCAL_SERVICE_*` 通用服务 | 同样按 key 跳过拉起/修复/探活 |

恢复：在管理台点「▶ 启动」或「↻ 重启」，成功即清除停止态（下一轮自愈恢复正常托管）。卡片和编辑面板会显示「手工停止 · 自愈与探活已跳过」提示。

> 注意：被标记停止的服务如果本来就是要重建的容器（如 `ws-scrcpy-home` 已 MISSING），自愈不会帮你 `compose up` 重建——这正是「手工停止」的语义。要重建就先点「启动」。

#### 单二进制 / 前台进程（process 类型）

不是 Docker、也不是自己建 tmux 会话的程序（如 NetScope 这种单二进制），用 `process` 类型纳入管理：

| 字段 | 说明 |
|---|---|
| 启动命令 | 完整命令行，如 `./netscope -iface en0 -port 8899`（相对路径按项目根目录解析） |
| tmux 会话 | 托管用的会话名，留空则用服务 `key`；启动时会 `tmux new-session -d -s <会话> -c <目录> <命令> >> <日志> 2>&1` |
| 日志文件 | stdout/stderr 重定向到这里；留空则 `/tmp/<key>.log` |

- **判活**：以「端口有没有监听」为准（`lsof` 找 PID），不依赖进程名匹配，所以手工在终端起的实例也能被识别（显示其 PID），再点「启动」会直接返回「已在运行（PID x），无需启动」。
- **用 tmux 托管的原因**：进程挂在 tmux server 下，管理台自己重启（launchd `kickstart -k`）不会把它带走；同时可以 `tmux attach -t <会话>` 直接看实时输出。
- **启动失败诊断**：启动后 20 秒内端口未监听，会把日志尾部一起回显（常见原因：端口被占用、缺少 BPF 抓包权限、命令写错）。
- 这类服务**不写入** `LOCAL_SERVICE_*`（`startAllSs.sh` 只认 docker / tmux），生成配置里只留一行注释，不会被脚本误拉起。
- 内置的 `netscope`（NetScope 网络监控，`http://127.0.0.1:8899`）就是例子：目录 `/Users/51pwn/MyWork/NetScope`，命令 `./netscope -iface en0 -port 8899`。

#### 带自愈守护的服务（停止时同步暂停守护）

有些服务外面还有一层 launchd 定时守护，会在服务挂掉时自动把它拉起来（例如 AdGuardHome 的 `scripts/watchdog.sh`，每 60 秒探测 DNS 是否真的在拦截广告域名，连续 2 次异常就 `docker compose up -d --force-recreate`）。这种服务如果在管理台点「停止」却只停容器，**2 分钟后就会被守护自动拉起**，看起来像"停止无效"。

在服务的「自愈守护」字段填上守护的 launchd label（如 `com.51pwn.adguard.watchdog`）后：

- **■ 停止**：停容器后 `launchctl bootout gui/<uid>/<label>`，守护不再复活它；卡片状态行显示「守护 已暂停」
- **▶ 启动**：先启动容器，再 `launchctl bootstrap gui/<uid> ~/Library/LaunchAgents/<label>.plist`，守护恢复；显示「守护 运行中」
- 未填 label 的服务不涉及守护，行为和之前一致
- 注意：守护 plist 仍在 `~/Library/LaunchAgents`，**重新登录会按 `RunAtLoad` 自动加载**，届时服务会被重新拉起（这是预期行为，避免你忘了恢复）

内置的 `adguard`（AdGuardHome + mitmproxy 广告过滤栈，`http://127.0.0.1:3001`，容器 `adguardhome` / `mitmproxy`）就是例子。它同时标记了 `adminOnly`：不写入 `LOCAL_SERVICE_*`，避免被 `startAllSs.sh` 的全栈自愈和它自己的 watchdog 两边抢着拉起。

#### 新增：无域名映射的本地服务

点「＋ 新增本地服务」可以登记任意**没有公网域名**的本地服务（内网页面、本机 Docker 项目、tmux 进程等）：

- 这类服务的 `publics` 留空即可，**不会再被自动补子域名**，也不会参与公网 `https://xxx` 校验。
- 生成配置时不写 `*_PUBLIC_URL`，而是统一输出到 `LOCAL_SERVICE_COUNT` / `LOCAL_SERVICE_<n>`，由 `startAllSs.sh` 的通用逻辑托管：
  - **启动**：容器没跑 → `docker compose up -d`；容器存在但停止 → `docker start`；tmux 会话不存在 → 新建。
  - **修复**：本地 HTTP 探活不通时，自动 `docker compose restart` / `docker restart` / 重建 tmux 会话，再探一次。
  - **状态监测**：`status` 打印每个容器状态与本地 HTTP 码，`check` 只读校验，`stop` 一并停止。
- 支持三种类型：`docker-compose`（可管多个容器）、`docker-single`、`tmux`。
- 内置的 `rcm`（remote-connect-manager，`http://127.0.0.1:8088`）就是这样一个例子：双容器 `remote-connect-manager` + `rcm-guacd`，无域名映射。

### 2. 全局

- 根域名 `baseDomain`：子域名统一拼成 `<subdomain>.<baseDomain>`。
- 隧道相关：`CF_CONTAINER`、`TUNNEL_ID`、`CF_MODE`（container/host）、`CF_CONFIG`、`CF_LOG`、`CF_TUNNEL_PIDFILE`。
- 运行日志 `RUN_LOG`。
- **自愈周期（秒）**：写入 plist 的 `StartInterval`，即 launchd 每隔多久跑一次 `startAllSs.sh start` 来自愈。
- 跳过开关：对应 `STACK_ONLY` / `SKIP_BUILD` / `SCRCPY_ONLY` / `STRATEGY_ONLY` / `QS_ONLY` / `VI_ONLY` / `GP_ONLY` / `SKIP_ADB`。

### 3. 运行控制

按钮对应 `sh startAllSs.sh <action>`：`启动/自愈`、`状态`、`健康检查`、`重启`、`停止`。输出实时回显；可点「自动刷新」每 30s 拉一次状态。

### 4. 日志

切换查看 launchd 日志（`/tmp/startAllSs.launchd.log`）或 compose 运行日志（`RUN_LOG`），可调尾部行数。

### 5. Launchd

展示 `launchctl print` 的关键字段与原始输出，可「重载」（bootout+bootstrap）或「立即触发」（kickstart）。

### 保存与应用

- **「保存」**：仅把界面配置写入 `~/.startAllSs-admin/config.json`，不影响运行中的服务。
- **「应用配置」**：在保存基础上，渲染生成 `startAllSs.config` → 写入脚本同目录 → 更新 plist `StartInterval` → 重载 launchd。修改容器/目录/端口/子域名/自愈周期后，必须点「应用配置」才会对 `startAllSs.sh` 生效。
- **「预览」**：查看将要生成的 `startAllSs.config` 内容，不写盘。

#### 公网子域名到底是怎么生效的（应用配置会做的事）

一个子域名能访问，需要 4 段链路全部到位，缺一段就是「配了但打不开」：

1. **界面配置**：服务的「公网子域名」→ `*_PUBLIC_URL`（只影响脚本里的地址变量，**本身不产生任何路由**）。
2. **Cloudflare DNS**：`<sub>.<baseDomain>` 必须是代理开启的 CNAME → `<TUNNEL_ID>.cfargotunnel.com`。只是 `*.51pwn.com` 通配符解析出来的地址并不指向本隧道，会得到 522/超时。
3. **隧道 ingress**：`CF_CONFIG` 里必须有对应 `hostname`，回源 `scheme://host.docker.internal:<本地端口>`（https 上游自动加 `noTLSVerify`）。
4. **隧道进程加载配置**：容器模式要把配置送进容器再重启（该容器的 `/etc/cloudflared/config.yml` 是**镜像内烘焙**的，没有 bind mount）。

「应用配置」现在会把这 4 步补齐：

- 写 `startAllSs.config` + 同步 plist 周期 + 重载 launchd（原有行为）；
- 重写 `CF_CONFIG` 中的 **managed 块**（`# >>> startAllSs-admin managed ...` 标记之间），只补「配置里有子域名、但文件里没有该 hostname」的规则，**手写规则一律保留**（www / aitag / tv 等历史规则不受影响）；子域名删掉后 managed 块里对应规则自动消失；
- 配置有变化时 `docker cp` 送进 `CF_CONTAINER` 并 `docker restart`（无变化则不动隧道，避免无谓中断）；
- 为每个子域名确保 DNS：读 `~/.cloudflared/cert.pem` 里的 apiToken 调 Cloudflare API，缺记录就建 CNAME、指错就改写；API 不可用时回退 `cloudflared tunnel route dns -o`；
- 同步过程全部写进「应用配置」返回值 `tunnelLog`，界面会展示在预览区；失败只告警，不阻断 shell 配置落地。

> 注意：cloudflared 容器一旦被 compose **重新创建**，容器内配置会回退到镜像里烘焙的旧版本，届时再点一次「应用配置」即可（脚本自愈不会重建该容器）。

---

## 它如何作用于 startAllSs.sh

`startAllSs.sh` 顶部会 source 同目录下的 `startAllSs.config`（由本工具生成）：

```sh
SAS_SELF_DIR=$(cd "$(dirname "$0")" && pwd)
SAS_CONFIG="${SAS_CONFIG:-$SAS_SELF_DIR/startAllSs.config}"
[ -f "$SAS_CONFIG" ] && . "$SAS_CONFIG" 2>/dev/null || true
```

脚本内所有常量都写成 `${VAR:-默认值}`，因此：

- 有 `startAllSs.config` 时，以其中的值为准；
- 没有该文件（或解析失败）时，完全回退到脚本内置默认值 —— **不配置 = 原行为**。

无域名映射的本地服务用另一套变量传递，每行一条：

```sh
LOCAL_SERVICE_COUNT='1'
LOCAL_SERVICE_1='rcm|remote-connect-manager|docker-compose|/Users/51pwn/MyWork/remote-connect-manager|remote-connect-manager rcm-guacd|http://127.0.0.1:8088|/|-|-'
# key|名称|类型|目录|容器(空格分隔)|本地URL|探活路径|tmux会话|启动命令（空字段写 -）
```

脚本据此逐条执行「拉起 / 修复 / 探活」，不碰任何公网域名相关逻辑；`LOCAL_SERVICE_COUNT=0`（或变量缺失）时该段完全不生效。

自愈周期不写进脚本，而是写到 LaunchAgent plist 的 `StartInterval`，由 launchd 按周期触发 `startAllSs.sh start`。

---

## HTTP API 参考

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/health` | 健康检查 |
| GET | `/api/meta` | 脚本/配置/plist 路径与当前 StartInterval |
| GET | `/api/config` | 读取当前配置 |
| PUT/POST | `/api/config` | 保存配置到 `config.json` |
| GET | `/api/render` | 预览将生成的 `startAllSs.config` |
| POST | `/api/apply` | 应用配置：写配置文件 + 改 plist + 重载 launchd |
| POST | `/api/run` | body `{"action":"start\|status\|check\|stop\|restart"}`，执行脚本 |
| GET | `/api/status` | 等价于 `action=status` |
| GET | `/api/services/status` | 每个服务的实时运行状态（容器 / tmux / 本地探活）；`?key=chat` 只看一个 |
| POST | `/api/services/action` | body `{"key":"chat","action":"start\|stop\|restart"}`，只操作单个服务，返回命令输出与操作后的状态 |
| GET | `/api/logs?file=launchd\|compose&lines=200` | tail 日志 |
| GET | `/api/launchd` | `launchctl print` 信息 |
| POST | `/api/launchd?action=reload\|kickstart` | 重载 / 立即触发 |

示例：

```sh
# 查看配置
curl -s http://127.0.0.1:8787/api/config | python3 -m json.tool

# 应用配置
curl -s -X POST http://127.0.0.1:8787/api/apply | python3 -m json.tool

# 触发一次自愈
curl -s -X POST 'http://127.0.0.1:8787/api/launchd?action=kickstart'

# 单服务状态（全部 / 单个）
curl -s http://127.0.0.1:8787/api/services/status | python3 -m json.tool
curl -s 'http://127.0.0.1:8787/api/services/status?key=qs' | python3 -m json.tool

# 单服务启停 / 重启
curl -s -X POST http://127.0.0.1:8787/api/services/action \
  -H 'Content-Type: application/json' -d '{"key":"scrcpy","action":"restart"}'
```

若启动时设置了 `--token`，所有 `/api/*`（`/api/health` 除外）需附带令牌：

```sh
curl -s -H 'X-Admin-Token: mysecret' http://127.0.0.1:8787/api/config
# 或
curl -s 'http://127.0.0.1:8787/api/config?token=mysecret'
```

---

## 常见问题

**Q：改了配置为什么没生效？**
A：「保存」只写 `config.json`；需点「应用配置」才会生成 `startAllSs.config` 并重载 launchd。自愈周期改完也要点应用。

**Q：管理台本身是服务吗？和 startAllSs 的服务什么关系？**
A：两个独立的 LaunchAgent：
- `com.51pwn.startallss` —— 原有的、执行 `startAllSs.sh` 的服务（被管理对象）；
- `com.51pwn.startallss-admin` —— 本管理台（配置前端），由 `install.sh` 安装。

**Q：把配置改坏了怎么办？**
A：`startAllSs.sh` source 配置失败会自动回退默认值（`|| true`），不会导致服务起不来。也可手动删除 `<脚本目录>/startAllSs.config` 让脚本回到纯默认值；`config.json` 删除后下次启动会用内置默认值重建。

**Q：想换被管理的脚本路径？**
A：启动时加 `--script /path/to/startAllSs.sh`；生成的 `startAllSs.config` 会写到该脚本的同目录。
