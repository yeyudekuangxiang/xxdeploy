#!/usr/bin/env bash
# 端到端测试：Docker 中启动带 sshd 的 Linux 容器作为目标机，通过 HTTP 接口用预置模板逐步执行发布。
# 依赖：docker、go、curl、jq、ssh-keygen、ssh-keyscan。xxdeploy 使用临时 HOME，不读写 ~/.ssh。
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
WORK=$(mktemp -d "${TMPDIR:-/tmp}/xxdeploy-e2e.XXXXXX")
IMAGE=xxdeploy-e2e-target
CONTAINER=xxdeploy-e2e-$$
SSH_PORT=${E2E_SSH_PORT:-2222}
API_PORT=${E2E_API_PORT:-5099}
BASE="http://127.0.0.1:${API_PORT}"
SECRET='S3cret-Token-xyz'
SERVER_PID=""
KEEP=${E2E_KEEP:-}

cleanup() {
  [ -n "$SERVER_PID" ] && kill "$SERVER_PID" 2>/dev/null || true
  docker rm -f "$CONTAINER" >/dev/null 2>&1 || true
  if [ -z "$KEEP" ]; then rm -rf "$WORK"; else echo "保留工作目录：${WORK}"; fi
}
trap cleanup EXIT

pass() { echo "  ✔ $*"; }
fail() { echo "  ✘ $*" >&2; echo "---- server.log ----" >&2; tail -n 30 "$WORK/server.log" >&2 || true; exit 1; }

api() {
  local method=$1 path=$2 body=${3:-}
  if [ -n "$body" ]; then
    curl -sS -X "$method" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' --data "$body" "$BASE$path"
  else
    curl -sS -X "$method" -H "Authorization: Bearer $TOKEN" "$BASE$path"
  fi
}
code_of() { curl -sS -o /dev/null -w '%{http_code}' -X POST -H "Authorization: Bearer $TOKEN" "$BASE$1"; }

detail() { api GET "/api/executions/$1"; }
step_field() { # exec step field：最近一次尝试的字段
  detail "$1" | jq -r --arg s "$2" --arg f "$3" '[.runs[] | select(.stepId==$s)] | max_by(.attempt) | .[$f] // empty'
}
attempts() { detail "$1" | jq -r --arg s "$2" '[.runs[] | select(.stepId==$s)] | length'; }
step_log() { # exec step：最近一次尝试的日志（含类型）
  api GET "/api/executions/$1/logs?stepId=$2&limit=20000" | jq -r '.lines[] | "[\(.s)] \(.m)"'
}

# 等待步骤结束；遇到执行前确认时按 $2（approve/reject）处理。
wait_idle() {
  local x=$1 decision=${2:-approve}
  for _ in $(seq 1 600); do
    local d; d=$(detail "$x")
    local waiting; waiting=$(jq -r '.execution.waitingStepId' <<<"$d")
    if [ -n "$waiting" ]; then
      local ok=true; [ "$decision" = reject ] && ok=false
      api POST "/api/executions/$x/confirm" "{\"stepId\":\"$waiting\",\"approve\":$ok}" >/dev/null
      echo "    · 确认「${waiting}」：${decision}"
    elif [ "$(jq -r '.execution.active' <<<"$d")" = false ]; then
      return 0
    fi
    sleep 0.2
  done
  fail "等待执行 $x 结束超时"
}

# 执行下一步并检查它是预期的步骤
next_step() {
  local x=$1 want=$2 decision=${3:-approve}
  local nxt; nxt=$(detail "$x" | jq -r .execution.nextStepId)
  [ "$nxt" = "$want" ] || fail "下一步应为 ${want}，实际为 ${nxt}"
  local resp; resp=$(api POST "/api/executions/$x/run-next")
  jq -e '.ok' >/dev/null <<<"$resp" || fail "执行下一步（${want}）失败：${resp}"
  wait_idle "$x" "$decision"
}

expect_status() {
  local got; got=$(step_field "$1" "$2" status)
  [ "$got" = "$3" ] || { step_log "$1" "$2" | tail -n 20 >&2; fail "步骤 $2 状态为 ${got}，期望 $3（$(step_field "$1" "$2" error)）"; }
}
expect_log() { step_log "$1" "$2" | grep -qF -- "$3" || { step_log "$1" "$2" | tail -n 25 >&2; fail "步骤 $2 的日志中没有「$3」"; }; }

echo "== 准备目标机容器"
docker build -q -t "$IMAGE" "$ROOT/scripts/e2e" >/dev/null
ssh-keygen -q -t ed25519 -N '' -f "$WORK/id_e2e"
docker run -d --name "$CONTAINER" -p "127.0.0.1:${SSH_PORT}:22" "$IMAGE" >/dev/null
docker exec -i "$CONTAINER" sh -c 'cat > /home/deploy/.ssh/authorized_keys && chown -R deploy:deploy /home/deploy/.ssh && chmod 700 /home/deploy/.ssh && chmod 600 /home/deploy/.ssh/authorized_keys' < "$WORK/id_e2e.pub"
for _ in $(seq 1 50); do
  ssh-keyscan -t ed25519 -p "$SSH_PORT" 127.0.0.1 2>/dev/null > "$WORK/scan" || true
  [ -s "$WORK/scan" ] && break
  sleep 0.2
done
[ -s "$WORK/scan" ] || fail "sshd 未就绪"
REAL_FP=$(ssh-keygen -lf "$WORK/scan" | awk '{print $2}')
pass "容器 ${CONTAINER} 已启动（127.0.0.1:${SSH_PORT}，主机指纹 ${REAL_FP}）"

echo "== 启动 xxdeploy（临时 HOME，不读写 ~/.ssh）"
(cd "$ROOT" && go build -o "$WORK/xxdeploy" .)
mkdir -p "$WORK/home"
HOME="$WORK/home" E2E_TOKEN_SECRET="$SECRET" "$WORK/xxdeploy" -data "$WORK/data" -listen "127.0.0.1:${API_PORT}" -no-browser > "$WORK/server.log" 2>&1 &
SERVER_PID=$!
for _ in $(seq 1 100); do [ -s "$WORK/data/token" ] && curl -s "$BASE/api/auth/check" >/dev/null && break; sleep 0.1; done
TOKEN=$(tr -d '\n' < "$WORK/data/token")
api PUT /api/settings '{"listenAddr":"127.0.0.1:5080","sshConnectTimeout":5,"defaultTimeoutSec":120,"credentials":[{"name":"e2e-token","type":"secret","envVar":"E2E_TOKEN_SECRET"}]}' \
  | jq -e '.credentials[0].ready' >/dev/null || fail "保存设置失败"
pass "服务已启动 ${BASE}"

echo "== 服务器管理：添加、核对指纹并信任"
SRV=$(api POST /api/servers "$(jq -n --arg key "$WORK/id_e2e" --argjson port "$SSH_PORT" '{name:"e2e-target",host:"127.0.0.1",port:$port,user:"deploy",authType:"key",keySource:"path",keyPath:$key}')")
SID=$(jq -r .id <<<"$SRV")
[ -n "$SID" ] && [ "$SID" != null ] || fail "添加服务器失败：$SRV"
T=$(api POST "/api/servers/$SID/test" '{}')
[ "$(jq -r .hostKey.status <<<"$T")" = unknown ] || fail "首次连接应提示未知主机：$T"
[ "$(jq -r .hostKey.fingerprint <<<"$T")" = "$REAL_FP" ] || fail "显示的指纹与 ssh-keyscan 不一致"
HOSTKEY=$(jq -r .hostKey.key <<<"$T")
pass "首次连接不会自动接受，显示的指纹与 ssh-keyscan 一致"
ssh-keygen -q -t ed25519 -N '' -f "$WORK/other"
api POST "/api/servers/$SID/trust" "$(jq -n --arg k "$(cut -d' ' -f1-2 "$WORK/other.pub")" '{hostKey:$k}')" >/dev/null
T=$(api POST "/api/servers/$SID/test" '{}')
[ "$(jq -r .hostKey.status <<<"$T")" = mismatch ] || fail "信任了别的指纹后应提示不一致：$T"
pass "主机密钥与已信任的不一致时拒绝连接"
api POST "/api/servers/$SID/trust" "$(jq -n --arg k "$HOSTKEY" '{hostKey:$k}')" >/dev/null
T=$(api POST "/api/servers/$SID/test" '{}')
[ "$(jq -r .ok <<<"$T")" = true ] || fail "信任后连接失败：$T"
pass "信任后连接成功：$(jq -r '.results[] | select(.name=="SSH 登录") | .detail' <<<"$T")"

echo "== 代码仓库：本机 Git 仓库（模拟开发者提交的代码）"
ORIGIN="$WORK/origin"
git init -q -b main "$ORIGIN"
mkdir -p "$ORIGIN/app/wwwroot" "$ORIGIN/src/MyApp"
echo v2 > "$ORIGIN/app/MyApp.dll"; echo pdb > "$ORIGIN/app/MyApp.pdb"; echo new > "$ORIGIN/app/wwwroot/new.js"
echo pkg-config > "$ORIGIN/app/appsettings.Production.json"
echo '<Project Sdk="Microsoft.NET.Sdk.Web"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>' > "$ORIGIN/src/MyApp/MyApp.csproj"
git -C "$ORIGIN" add -A
git -C "$ORIGIN" -c user.name=dev -c user.email=dev@example.com commit -q -m "MyApp v2"
REPO=$(api POST /api/repositories "$(jq -n --arg url "$ORIGIN" '{name:"myapp",type:"git",url:$url,authType:"none"}')")
RID=$(jq -r .id <<<"$REPO")
[ -n "$RID" ] && [ "$RID" != null ] || fail "添加代码仓库失败：$REPO"
RT=$(api POST "/api/repositories/$RID/test" '{}')
jq -e '.ok and .defaultBranch == "main"' >/dev/null <<<"$RT" || fail "测试仓库连接失败：$RT"
pass "代码仓库已添加：$(jq -r .message <<<"$RT")"

echo "== 由模板创建流程"
P=$(api POST "/api/pipelines?template=linux-dotnet-git")
PID=$(jq -r .id <<<"$P")
# 目标机没有 .NET SDK：用自定义命令模拟 dotnet 发布（从拉取的代码 WorkProject 复制出发布目录）
P=$(jq --arg sid "$SID" --arg rid "$RID" '
  .target.serverId = $sid
  | .variables += [{name: "ApiToken", value: "e2e-token", source: "credential", secret: true, description: "e2e"},
                   {name: "PublishDir", value: "{{WorkDir}}/publish", source: "plain", description: "模拟发布的输出目录"}]
  | (.steps[] | select(.id == "checkout") | .params.repo) = $rid
  | (.steps[] | select(.id == "dotnet-publish")) |= (.action = "custom.local" | .name = "模拟 dotnet 发布" | del(.output)
      | .params = {file: "sh", args: "-c \"mkdir -p {{PublishDir}} && cp -R {{WorkProject}}/app/. {{PublishDir}}/ && echo publish token={{ApiToken}}\"", workDir: "", env: ""})
' <<<"$P")
api PUT "/api/pipelines/$PID" "$P" | jq -e '.id' >/dev/null || fail "保存流程失败"
STEPS=$(api GET "/api/pipelines/$PID" | jq '.steps | length')
[ "$STEPS" -ge 10 ] || fail "步骤数 $STEPS < 10"
pass "流程已保存，共 ${STEPS} 个步骤（验收 1）"

ERRS=$(api POST "/api/pipelines/$PID/validate" | jq '[.issues[] | select(.level == "error")] | length')
[ "$ERRS" = 0 ] || { api POST "/api/pipelines/$PID/validate" | jq .; fail "校验有错误"; }
DR=$(api POST "/api/pipelines/$PID/dry-run")
jq -e '.items[] | select(.stepId == "dotnet-publish") | .commands[0].cmd | test("token=\\*\\*\\*")' >/dev/null <<<"$DR" || fail "试运行未脱敏"
jq -e '.items[] | select(.stepId == "stop") | .commands[0].cmd == "sudo -n systemctl stop myapp.service"' >/dev/null <<<"$DR" || fail "停服命令不正确"
pass "校验通过；试运行展示每步命令，敏感变量显示为 ***"

PF=$(api POST "/api/pipelines/$PID/preflight")
jq -e '.ok' >/dev/null <<<"$PF" || { jq -r '.results[] | "[\(.status)] \(.name)：\(.detail)"' <<<"$PF"; fail "预检未通过"; }
for name in "SSH 连接" "远程 tar" "远程 rsync" "服务单元" "sudo 授权：停止服务" "sudo 授权：覆盖并列出变化"; do
  st=$(jq -r --arg n "$name" '[.results[] | select(.name | startswith($n))][0].status' <<<"$PF")
  [ "$st" = ok ] || { jq . <<<"$PF"; fail "预检 ${name} = ${st}"; }
done
pass "预检通过：SSH、远程命令、服务单元、逐条 sudo 授权"

echo "== 第一次发布：逐步执行"
X=$(api POST /api/executions "{\"pipelineId\":\"$PID\"}" | jq -r .id)
[ "$(code_of "/api/executions/$X/run-step/stop")" = 409 ] || fail "应拒绝跳步执行"
pass "不能跳过下一步去执行其他步骤"
next_step "$X" checkout;       expect_status "$X" checkout succeeded
[[ "$(detail "$X" | jq -r .execution.version)" == main@* ]] || fail "未记录版本：$(detail "$X" | jq -r .execution.version)"
WD=$(detail "$X" | jq -r .execution.workDir)
[ -f "$WD/workproject/app/MyApp.dll" ] && [ ! -e "$WD/workproject/.git" ] || fail "代码没有复制到本次执行的目录 $WD/workproject"
expect_log "$X" checkout "首次拉取"; expect_log "$X" checkout "src/MyApp/MyApp.csproj（Web 应用，net8.0）"
pass "拉取代码：克隆到本机缓存，复制到本次执行的目录 work/${WD##*/work/}/workproject，版本 $(detail "$X" | jq -r .execution.version)"
next_step "$X" dotnet-publish; expect_status "$X" dotnet-publish succeeded
expect_log "$X" dotnet-publish 'token=***'
next_step "$X" package;        expect_status "$X" package succeeded
expect_log "$X" package "打包完成"; expect_log "$X" package "按规则排除 1 项：MyApp.pdb"
pass "打包：逐个列出文件，排除 *.pdb，显示包路径与大小"
next_step "$X" upload;         expect_status "$X" upload succeeded
expect_log "$X" upload "校验通过：远程文件 SHA-256 与本地一致"
pass "上传：自动创建远程目录，SHA-256 校验一致"
next_step "$X" extract;        expect_status "$X" extract succeeded
expect_log "$X" extract "已从暂存目录移除"; expect_log "$X" extract "wwwroot/new.js"
pass "解压：列出暂存文件，保留文件 appsettings.Production.json 已从暂存目录移除（验收 3）"
next_step "$X" preview;        expect_status "$X" preview succeeded
expect_log "$X" preview ">f+++++++++ wwwroot/new.js"; expect_log "$X" preview "将新增 1 个文件"
pass "预览覆盖：rsync --itemize-changes 输出与中文汇总（验收 4）"
next_step "$X" backup;         expect_status "$X" backup succeeded
expect_log "$X" backup "如需回滚"
next_step "$X" stop reject
[ "$(attempts "$X" stop)" = 0 ] || fail "拒绝确认后不应执行停服"
next_step "$X" stop;           expect_status "$X" stop succeeded
expect_log "$X" stop "服务已停止"
pass "停服：拒绝确认时不执行；确认后执行并确认 inactive"
next_step "$X" overwrite;      expect_status "$X" overwrite succeeded
expect_log "$X" overwrite "已确认服务 myapp.service 处于停止状态"
[ "$(docker exec "$CONTAINER" cat /var/www/myapp/MyApp.dll)" = v2 ] || fail "文件未覆盖"
[ "$(docker exec "$CONTAINER" cat /var/www/myapp/appsettings.Production.json)" = keep ] || fail "保留文件被覆盖"
pass "覆盖：逐文件列出变化，目标机上的 appsettings.Production.json 保持不变（验收 5）"
next_step "$X" start;          expect_status "$X" start succeeded
next_step "$X" status;         expect_status "$X" status succeeded
expect_log "$X" status "服务运行正常"
next_step "$X" logs;           expect_status "$X" logs succeeded
expect_log "$X" logs "Started myapp.service"
pass "启动并观察、状态检查、查看日志（验收 6）"
D=$(detail "$X")
[ "$(jq -r .execution.status <<<"$D")" = succeeded ] && [ "$(jq -r .execution.closed <<<"$D")" = true ] || fail "执行应成功并结束"
[ "$(code_of "/api/executions/$X/run-next")" = 409 ] || fail "完成后不能再执行"
pass "全部完成，执行自动结束（禁用的健康检查步骤不影响结果）"

echo "== 第二次发布：启动失败自动显示日志，修复后重试"
docker exec "$CONTAINER" sh -c 'touch /etc/fakesvc/myapp.service.crash'
X2=$(api POST /api/executions "{\"pipelineId\":\"$PID\"}" | jq -r .id)
echo v3 > "$ORIGIN/app/MyApp.dll"
git -C "$ORIGIN" -c user.name=dev -c user.email=dev@example.com commit -q -am "MyApp v3"
for s in checkout dotnet-publish package upload extract preview backup stop overwrite start; do next_step "$X2" "$s"; done
expect_log "$X2" checkout "新增 1 次提交"; expect_log "$X2" checkout "MyApp v3"
WD2=$(detail "$X2" | jq -r .execution.workDir)
[ "$WD2" != "$WD" ] && [ "$(cat "$WD2/workproject/app/MyApp.dll")" = v3 ] && [ "$(cat "$WD/workproject/app/MyApp.dll")" = v2 ] || fail "两次执行的工作目录应互不影响"
pass "第二次拉取只获取新的提交，两次执行的工作目录互不影响"
expect_status "$X2" start failed
expect_log "$X2" start "Unhandled exception"
D=$(detail "$X2")
[ "$(jq -r .execution.status <<<"$D")" = failed ] && [ "$(jq -r .execution.closed <<<"$D")" = false ] && [ "$(jq -r .execution.nextStepId <<<"$D")" = start ] \
  || fail "启动失败后应停在该步骤等待重试"
NEW=$(api POST /api/executions "{\"pipelineId\":\"$PID\"}")
[ "$(jq -r .executionId <<<"$NEW")" = "$X2" ] || fail "有未完成的执行时不应创建新执行：$NEW"
pass "启动失败：$(step_field "$X2" start error)（验收 7）"
docker exec "$CONTAINER" sh -c 'rm -f /etc/fakesvc/myapp.service.crash'
next_step "$X2" start;  expect_status "$X2" start succeeded
[ "$(attempts "$X2" start)" = 2 ] || fail "重试应产生第 2 次尝试"
for s in status logs; do next_step "$X2" "$s"; done
[ "$(detail "$X2" | jq -r .execution.status)" = succeeded ] || fail "重试后应完成"
pass "修复后点击「重试」继续，流程完成"

echo "== 停止正在执行的步骤"
P2=$(api POST "/api/pipelines/$PID/copy")
P2ID=$(jq -r .id <<<"$P2")
P2=$(jq '.steps = [{id: "slow", name: "远程长任务", action: "custom.remote", enabled: true, timeoutSec: 90, params: {command: "echo begin; sleep 77", workDir: "", remoteTimeout: "true"}}]' <<<"$P2")
api PUT "/api/pipelines/$P2ID" "$P2" >/dev/null
X3=$(api POST /api/executions "{\"pipelineId\":\"$P2ID\"}" | jq -r .id)
api POST "/api/executions/$X3/run-next" >/dev/null
for _ in $(seq 1 50); do step_log "$X3" slow | grep -q begin && break; sleep 0.2; done
T0=$(date +%s)
api POST "/api/executions/$X3/cancel" >/dev/null
wait_idle "$X3"
T1=$(date +%s)
[ "$(detail "$X3" | jq -r .execution.status)" = cancelled ] && [ "$(step_field "$X3" slow status)" = cancelled ] || fail "停止后状态应为 cancelled"
[ $((T1 - T0)) -le 6 ] || fail "停止耗时过长：$((T1 - T0))s"
sleep 1
if docker exec "$CONTAINER" sh -c 'ps | grep -v grep | grep -q "sleep 77"'; then fail "远程进程没有被终止"; fi
pass "停止：$((T1 - T0))s 内结束，远程 sleep 进程也已终止（验收 8）"
api POST "/api/executions/$X3/close" >/dev/null
[ "$(detail "$X3" | jq -r .execution.closed)" = true ] || fail "结束执行失败"

echo "== 历史、日志下载与脱敏"
H=$(api GET "/api/executions?pipelineId=$PID")
[ "$(jq -r '.total' <<<"$H")" = 2 ] || fail "历史记录数不对"
curl -sS -H "Authorization: Bearer $TOKEN" -D "$WORK/headers" -o "$WORK/download.log" "$BASE/api/executions/$X/logs?download=1"
grep -qi 'content-disposition: attachment' "$WORK/headers" || fail "下载未返回附件"
grep -q '覆盖并列出变化' "$WORK/download.log" && grep -q '\[成功\]' "$WORK/download.log" || fail "下载日志缺少内容"
if grep -rq "$SECRET" "$WORK/data/logs" "$WORK/download.log" "$WORK/data/xxdeploy.db"*; then fail "出现明文敏感值"; fi
pass "执行历史可查，下载日志 $(wc -l < "$WORK/download.log" | tr -d ' ') 行；日志、下载、数据库中都没有明文敏感值（验收 9、10）"

echo "== 共享 SSH 会话：步骤之间继承目录和环境变量"
SP=$(jq -n --arg sid "$SID" '{name:"e2e-shared",enabled:true,target:{serverId:$sid},variables:[],steps:[
  {id:"sh1",name:"进入目录并设置变量",enabled:true,action:"custom.remote",sharedSession:true,params:{command:"mkdir -p /tmp/xx-shared/sub && cd /tmp/xx-shared && export GREETING=\"hello world\" STAGE=1 && exit 0",remoteTimeout:"true"}},
  {id:"sh2",name:"继承并修改",enabled:true,action:"custom.remote",sharedSession:true,params:{command:"echo \"pwd=$(pwd)\" && echo \"g=$GREETING s=$STAGE\" && unset GREETING && export STAGE=2 && cd sub",remoteTimeout:"true"}},
  {id:"sh3",name:"独立会话",enabled:true,action:"custom.remote",params:{command:"echo \"pwd=$(pwd) g=${GREETING-none} s=${STAGE-none}\"",remoteTimeout:"true"}},
  {id:"sh4",name:"再次共享",enabled:true,action:"custom.remote",sharedSession:true,params:{command:"echo \"pwd=$(pwd) g=${GREETING-none} s=${STAGE-none}\"",remoteTimeout:"false"}},
  {id:"sh5",name:"预置步骤：独立 SSH 会话",enabled:true,action:"service.logs",sharedSession:false,params:{service:"myapp.service",lines:"5"}},
  {id:"sh6",name:"预置步骤：默认共享",enabled:true,action:"service.logs",params:{service:"myapp.service",lines:"5"}}]}')
SPID=$(api POST /api/pipelines "$SP" | jq -r .id)
api POST "/api/pipelines/$SPID/dry-run" | jq -e '.items[0].commands[0].note | test("共享 SSH 会话")' >/dev/null || fail "试运行应注明共享 SSH 会话"
SX=$(api POST /api/executions "{\"pipelineId\":\"$SPID\"}" | jq -r .id)
for s in sh1 sh2 sh3 sh4 sh5 sh6; do next_step "$SX" "$s"; expect_status "$SX" "$s" succeeded; done
expect_log "$SX" sh2 "pwd=/tmp/xx-shared"
expect_log "$SX" sh2 "g=hello world s=1"
expect_log "$SX" sh3 "pwd=/home/deploy g=none s=none"
expect_log "$SX" sh4 "pwd=/tmp/xx-shared/sub g=none s=2"
for s in sh2 sh4 sh6; do
  expect_log "$SX" "$s" "使用本次发布的共享 SSH 连接"
  if step_log "$SX" "$s" | grep -q "连接服务器"; then fail "共享步骤 $s 不应重新登录"; fi
done
for s in sh3 sh5; do
  expect_log "$SX" "$s" "连接服务器"
  if step_log "$SX" "$s" | grep -q "使用本次发布的共享 SSH 连接"; then fail "独立步骤 $s 不应使用共享连接"; fi
done
pass "共享步骤复用一个 SSH 连接，继承 cd、export、unset；独立步骤（远程命令和勾选了「独立 SSH 会话」的预置步骤）单独登录、不受影响"
# 预置的远程步骤也共用本次发布的连接：第一次发布中只有第一个远程步骤（上传）登录
expect_log "$X" upload "连接服务器"
for s in extract preview backup stop overwrite start status logs; do
  expect_log "$X" "$s" "使用本次发布的共享 SSH 连接"
  if step_log "$X" "$s" | grep -q "连接服务器"; then fail "预置步骤 $s 不应重新登录"; fi
done
pass "预置的远程步骤共用本次发布的 SSH 连接（只在第一个远程步骤登录一次）"

echo "== sudo 需要密码：由 xxdeploy 自动输入"
OPS_PW='Ops-Pa55 w0rd!'
ops_server() { # ops_server sudo方式 [sudo密码]
  jq -n --argjson port "$SSH_PORT" --arg pw "$OPS_PW" --arg hk "$HOSTKEY" --arg mode "$1" --arg sp "${2:-}" \
    '{name:"e2e-ops",host:"127.0.0.1",port:$port,user:"ops",authType:"password",password:$pw,hostKey:$hk,sudoMode:$mode,sudoPassword:$sp}'
}
sudo_test() { api POST "/api/servers/$OSID/test" '{}' | jq -r '.results[] | select(.name == "sudo 密码") | "\(.status) \(.detail)"'; }
OSID=$(api POST /api/servers "$(ops_server login)" | jq -r .id)
[ -n "$OSID" ] && [ "$OSID" != null ] || fail "添加 ops 服务器失败"
R=$(sudo_test); [[ "$R" == ok* ]] || fail "测试连接时 sudo 密码验证未通过：$R"
pass "测试连接：${R#ok }"
# 故意用 1.0.3 的写法（流程级的 serviceName 和 {{Target.ServiceName}}）：接口保存时自动转换为流程变量
OP=$(jq -n --arg sid "$OSID" '{name:"e2e-sudo",enabled:true,target:{serverId:$sid,serviceName:"myapp.service"},variables:[],steps:[
  {id:"ops-sudo",name:"自定义命令里的 sudo",enabled:true,action:"custom.remote",sharedSession:true,params:{command:"sudo -n id -u && echo hello | sudo tee /tmp/ops-sudo >/dev/null && sudo cat /tmp/ops-sudo && X=$(sudo -n id -un) && echo \"sub=$X\" && { sudo -n cat; echo \"stdin-end\"; }",remoteTimeout:"true"}},
  {id:"ops-stop",name:"停止服务",enabled:true,action:"service.stop",params:{service:"{{Target.ServiceName}}",wait:"10"}}]}')
OPID=$(api POST /api/pipelines "$OP" | jq -r .id)
PF=$(api POST "/api/pipelines/$OPID/preflight")
for name in "sudo 密码" "sudo 授权：自定义命令里的 sudo" "sudo 授权：停止服务"; do
  st=$(jq -r --arg n "$name" '[.results[] | select(.name == $n)][0].status' <<<"$PF")
  [ "$st" = ok ] || { jq -r '.results[] | "[\(.status)] \(.name)：\(.detail)"' <<<"$PF" >&2; fail "预检 ${name} = ${st}"; }
done
pass "预检：sudo 密码正确，自定义命令与预置步骤中的 sudo 都允许执行"
OX=$(api POST /api/executions "{\"pipelineId\":\"$OPID\"}" | jq -r .id)
next_step "$OX" ops-sudo
expect_status "$OX" ops-sudo succeeded
for s in "sudo 需要密码时自动输入" "hello" "sub=root" "stdin-end"; do expect_log "$OX" ops-sudo "$s"; done
step_log "$OX" ops-sudo | grep -q '^\[out\] 0$' || fail "sudo id -u 应输出 0"
next_step "$OX" ops-stop
expect_status "$OX" ops-stop succeeded
if grep -rqF "$OPS_PW" "$WORK/data/logs" "$WORK/data/xxdeploy.db"*; then fail "日志或数据库中出现了 sudo 密码明文"; fi
pass "执行：自定义命令（管道、命令替换、读标准输入）与停止服务中的 sudo 都自动输入了登录密码，日志和数据库中没有明文"
api PUT "/api/servers/$OSID" "$(ops_server custom 'Wrong-Pa55')" >/dev/null
R=$(sudo_test); [[ "$R" == fail*不正确* ]] || fail "错误的 sudo 密码应提示不正确：$R"
OP=$(api GET "/api/pipelines/$OPID" | jq '.steps[0].params.command = "sudo -n true; sudo -n true; sudo -n id -u"')
api PUT "/api/pipelines/$OPID" "$OP" >/dev/null
OX2=$(api POST /api/executions "{\"pipelineId\":\"$OPID\"}" | jq -r .id)
next_step "$OX2" ops-sudo
expect_status "$OX2" ops-sudo failed
[[ "$(step_field "$OX2" ops-sudo error)" == *"sudo 密码不正确"* ]] || fail "失败原因应为 sudo 密码不正确：$(step_field "$OX2" ops-sudo error)"
n=$(step_log "$OX2" ops-sudo | grep -c "incorrect password attempt" || true)
[ "$n" = 1 ] || fail "密码错误时应只尝试一次，实际 ${n} 次"
api POST "/api/executions/$OX2/close" >/dev/null
pass "密码错误：测试连接提示不正确；执行时命令中有 3 处 sudo，只尝试 1 次后失败，并提示修改 sudo 密码"

echo
echo "端到端测试全部通过"
