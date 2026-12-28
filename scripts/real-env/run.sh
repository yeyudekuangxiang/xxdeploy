#!/usr/bin/env bash
# 通过 xxdeploy HTTP 接口在真实环境中逐步执行发布（需先执行 up.sh）：
#   1. 添加服务器 app01（账号密码登录），核对主机指纹后信任
#   2. 添加代码仓库（SVN，账号密码），测试连接
#   3. 从「Linux .NET 发布（SVN）」模板创建流程，选择服务器和仓库，校验 → 试运行 → 预检
#   4. 第一次发布（r1，首次部署）：每一步都用「执行下一步」，关键步骤通过接口确认
#   5. 开发者提交 r2（版本 2.0.0，新增前端脚本），第二次发布用「自动执行」：每步成功后倒计时 5 秒执行下一步，
#      需要确认的步骤仍等待确认（这里通过接口批准）
#   6. 直接登录目标机核对结果，查看执行历史、下载日志、检查明文密码
set -euo pipefail

W=${XXREAL_DIR:-/tmp/xxdeploy-real}
[ -s "$W/env" ] || { echo "请先执行 scripts/real-env/up.sh" >&2; exit 1; }
# shellcheck disable=SC1091
source "$W/env"
PX=${PREFIX:-xxreal}
HERE=$(cd "$(dirname "$0")" && pwd)

api() {
  local method=$1 path=$2 body=${3:-}
  local args=(-sS -X "$method" -H "Authorization: Bearer $TOKEN")
  [ -n "$body" ] && args+=(-H 'Content-Type: application/json' --data "$body")
  curl "${args[@]}" "$API$path"
}
detail() { api GET "/api/executions/$1"; }
target_ssh() {
  ssh -T -o BatchMode=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$W/known_hosts" \
    -i "$W/keys/id_deploy" -o IdentitiesOnly=yes -p "$SSH_PORT" deploy@127.0.0.1 "$@"
}
h1() { echo; echo "████ $*"; }
h2() { echo; echo "── $*"; }
die() { echo "✘ $*" >&2; exit 1; }

# 某步最近一次尝试的日志（带类型标记），可选只显示前/后 N 行
step_log() {
  local x=$1 s=$2 mode=${3:-all} n=${4:-0}
  local lines
  lines=$(api GET "/api/executions/$x/logs?stepId=$s&limit=20000" | jq -r '.lines[] | "  [\({out:"输出",err:"stderr",sys:"命令",info:"说明",ok:"成功",warn:"警告",fail:"失败"}[.s] // .s)] \(.m)"')
  case "$mode" in
    head) printf '%s\n' "$lines" | head -n "$n" ;;
    tail) printf '%s\n' "$lines" | tail -n "$n" ;;
    *) printf '%s\n' "$lines" ;;
  esac
}

# 等待当前步骤结束；遇到执行前确认时打印将执行的命令并批准
wait_idle() {
  local x=$1 d waiting active
  for _ in $(seq 1 1800); do
    d=$(detail "$x")
    waiting=$(jq -r '.execution.waitingStepId' <<<"$d")
    active=$(jq -r '.execution.active' <<<"$d")
    if [ -n "$waiting" ]; then
      api GET "/api/executions/$x/preview" | jq -r --arg s "$waiting" '.items[] | select(.stepId == $s) | .commands[] | "     ⏸ 确认执行：\(.cmd)"'
      api POST "/api/executions/$x/confirm" "{\"stepId\":\"$waiting\",\"approve\":true}" >/dev/null
    elif [ "$active" = false ]; then
      return 0
    fi
    sleep 0.3
  done
  die "等待执行 $x 超时"
}

# 一直点「执行下一步」，直到全部完成；每步打印结果摘要
release() {
  local x=$1 n=0
  while :; do
    local d next name
    d=$(detail "$x")
    next=$(jq -r '.execution.nextStepId' <<<"$d")
    [ -z "$next" ] && break
    name=$(jq -r --arg s "$next" '.pipeline.steps | to_entries[] | select(.value.id == $s) | "\(.key + 1). \(.value.name)"' <<<"$d")
    api POST "/api/executions/$x/run-next" | jq -e .ok >/dev/null || die "执行下一步失败"
    wait_idle "$x"
    local r
    r=$(detail "$x" | jq -r --arg s "$next" '[.runs[] | select(.stepId == $s)] | max_by(.attempt) | [.status, (.durationMs | tostring), (if .status == "succeeded" then .summary else .error end)] | @tsv')
    IFS=$'\t' read -r st ms msg <<<"$r"
    printf '   ▶ %-16s %-9s %6ss  %s\n' "$name" "$st" "$(awk -v ms="$ms" 'BEGIN { printf "%.1f", ms / 1000 }')" "$msg"
    [ "$st" = succeeded ] || { step_log "$x" "$next" tail 20; die "「$name」失败"; }
    n=$((n + 1))
  done
  echo "   共执行 $n 步，结果：$(detail "$x" | jq -r '.execution | "\(.status)，版本 \(.version)，\(if .closed then "已结束" else "未结束" end)"')"
}

# 点一次「自动执行」：后端每步成功后倒计时 5 秒执行下一步；需要确认的步骤倒计时后仍等待确认，这里打印命令并批准
release_auto() {
  local x=$1 d r waiting active next_at next shown="" printed=" " n=0 done_ok=false
  r=$(api POST "/api/executions/$x/run-auto")
  jq -e .ok >/dev/null <<<"$r" || die "自动执行失败：$r"
  for _ in $(seq 1 3600); do
    d=$(detail "$x")
    while IFS=$'\t' read -r id name st ms ign msg; do
      [ -n "$id" ] || continue
      case "$printed" in *" $id "*) continue ;; esac
      printed="$printed$id "
      n=$((n + 1))
      printf '   ▶ %-16s %-9s %6ss  %s\n' "$name" "$st" "$(awk -v ms="$ms" 'BEGIN { printf "%.1f", ms / 1000 }')" "$msg"
      [ "$st" = succeeded ] || [ "$ign" = true ] || { step_log "$x" "$(jq -r --arg id "$id" '.runs[] | select((.id | tostring) == $id) | .stepId' <<<"$d")" tail 20; die "「$name」失败，自动执行已结束"; }
    done < <(jq -r '.runs | sort_by(.id) | .[] | select(.status != "running") |
      [(.id | tostring), "\(.stepIndex + 1). \(.stepName)", .status, (.durationMs | tostring), (.ignoredFailure | tostring),
       (if .status == "succeeded" then .summary else .error end)] | @tsv' <<<"$d")
    next_at=$(jq -r '.execution.autoNextAt // empty' <<<"$d")
    next=$(jq -r '.execution.autoNextStepId' <<<"$d")
    if [ -n "$next_at" ] && [ "$next" != "$shown" ]; then
      shown=$next
      echo "     ⏱ 倒计时 5 秒后自动执行：$(jq -r --arg s "$next" '.pipeline.steps | to_entries[] | select(.value.id == $s) | "\(.key + 1). \(.value.name)\(if .value.confirm then "（执行前需要确认）" else "" end)"' <<<"$d")"
    fi
    waiting=$(jq -r '.execution.waitingStepId' <<<"$d")
    active=$(jq -r '.execution.active' <<<"$d")
    if [ -n "$waiting" ]; then
      api GET "/api/executions/$x/preview" | jq -r --arg s "$waiting" '.items[] | select(.stepId == $s) | .commands[] | "     ⏸ 确认执行：\(.cmd)"'
      api POST "/api/executions/$x/confirm" "{\"stepId\":\"$waiting\",\"approve\":true}" >/dev/null
    elif [ "$active" = false ]; then
      done_ok=true
      break
    fi
    sleep 0.3
  done
  [ "$done_ok" = true ] || die "等待自动执行 $x 超时"
  d=$(detail "$x")
  [ "$(jq -r .execution.status <<<"$d")" = succeeded ] || die "自动执行没有完成：$(jq -r '.execution | "\(.status) \(.note)"' <<<"$d")"
  echo "   共执行 $n 步，结果：$(jq -r '.execution | "\(.status)，版本 \(.version)，\(if .closed then "已结束" else "未结束" end)"' <<<"$d")"
  # 时间戳形如 2026-12-21T15:04:05.123456+08:00，同一次执行的时区相同，直接相减
  echo "   相邻两步的间隔（倒计时 5 秒；需要确认的步骤另含确认耗时）：$(jq -r '
    def ts: (.[0:19] + "Z" | fromdateiso8601) + (((.[19:] | capture("^(?<f>\\.[0-9]+)") | "0" + .f) // "0") | tonumber);
    [.runs | sort_by(.id) | .[] | select(.status != "skipped")] as $r
    | [range(1; $r | length) | (($r[.].startedAt | ts) - ($r[. - 1].endedAt | ts)) * 10 | round / 10 | "\(.)s"] | join("、")' <<<"$d")"
}

h1 "设置"
api PUT /api/settings "$(jq -n --arg listen "${API#http://}" '{listenAddr: $listen, sshConnectTimeout: 10, defaultTimeoutSec: 600, credentials: []}')" \
  | jq -r '"   工作目录：\(.info.effectiveWorkRoot)（每个流程保留最近 \(.info.keepWorkDirs) 次执行的目录）"'

h1 "服务器：添加 app01（账号密码登录）并核对主机指纹"
SRV=$(api POST /api/servers "$(jq -n --argjson port "$SSH_PORT" --arg pw "$DEPLOY_PASSWORD" \
  '{name: "app01", host: "127.0.0.1", port: $port, user: "deploy", authType: "password", password: $pw, description: "演练环境：Ubuntu 24.04 + systemd"}')")
SID=$(jq -r .id <<<"$SRV")
[ "$SID" != null ] || die "添加服务器失败：$SRV"
echo "   已添加 $(jq -r '"\(.name)（\(.user)@\(.host):\(.port)），密码已加密保存：\(.hasPassword)"' <<<"$SRV")"
T=$(api POST "/api/servers/$SID/test" '{}')
echo "   首次测试连接：$(jq -r '.hostKey.status' <<<"$T")，服务器出示 $(jq -r '"\(.hostKey.keyType) \(.hostKey.fingerprint)"' <<<"$T")"
[ "$(jq -r .hostKey.fingerprint <<<"$T")" = "$HOST_FP" ] || die "指纹与 ssh-keyscan 的结果不一致"
echo "   与 ssh-keyscan 得到的指纹一致，信任该主机"
api POST "/api/servers/$SID/trust" "$(jq -n --arg k "$(jq -r .hostKey.key <<<"$T")" '{hostKey: $k}')" >/dev/null
api POST "/api/servers/$SID/test" '{}' | jq -r '"   再次测试：\(.message)", (.results[] | "     [\(.status)] \(.name)：\(.detail | gsub("\n"; "；"))")'

h1 "代码仓库：添加 SVN 仓库 myapp/trunk（账号密码）"
REPO=$(api POST /api/repositories "$(jq -n --arg user "$SVN_USER" --arg pw "$SVN_PASSWORD" \
  --arg url "svn://$PX-svn/myapp/trunk" '{type: "svn", url: $url, authType: "password", username: $user, password: $pw, description: "演练环境的 svnserve"}')")
RID=$(jq -r .id <<<"$REPO")
[ "$RID" != null ] || die "添加代码仓库失败：$REPO"
echo "   已添加 $(jq -r '"\(.name)（\(.url)），账号 \(.username)，密码已加密保存：\(.hasPassword)"' <<<"$REPO")"
api POST "/api/repositories/$RID/test" '{}' | jq -r '"   测试连接：\(.message)", (.details[] | "     \(.)")'

h1 "从模板「Linux .NET 发布（SVN）」创建流程：只需选择服务器和代码仓库"
P=$(api POST "/api/pipelines?template=linux-dotnet")
PID=$(jq -r .id <<<"$P")
P=$(jq --arg sid "$SID" --arg rid "$RID" --arg rt "$TARGET_RID" '
  .name = "MyApp 发布（app01）"
  | .description = "演练：SVN → dotnet publish → app01（Docker 中的 Ubuntu 24.04 + systemd）"
  | .target.serverId = $sid
  | (.steps[] | select(.id == "checkout") | .params.repo) = $rid
  | (.steps[] | select(.id == "dotnet-publish") | .params.runtime) = $rt
  | (.steps[] | select(.id == "health") | .enabled) = true
' <<<"$P")
api PUT "/api/pipelines/$PID" "$P" >/dev/null
api GET /api/pipelines | jq -r --arg id "$PID" '.[] | select(.id == $id) | "   \(.name)：\(.enabledStepCount)/\(.stepCount) 个步骤启用，服务器 \(.server.name)"'
api GET "/api/pipelines/$PID" | jq -r '"   流程变量：\([.variables[] | "\(.name)=\(.value)"] | join("、"))",
  "   步骤中的设置：覆盖到 \(.steps[] | select(.id == "overwrite") | .params.appDir)，服务 \(.steps[] | select(.id == "stop") | .params.service)，解压时保留 \(.steps[] | select(.id == "extract") | .params.keep | gsub("\n"; "、"))",
  "   步骤产生的变量：\([.steps[] | select(.output) | "\(.output)（\(.name)）"] | join(" → "))"'

h1 "校验"
V=$(api POST "/api/pipelines/$PID/validate")
jq -r '"   错误 \([.issues[] | select(.level == "error")] | length) 个，警告 \([.issues[] | select(.level == "warning")] | length) 个", (.issues[] | "   [\(.level)] \(.message)")' <<<"$V"
[ "$(jq '[.issues[] | select(.level == "error")] | length' <<<"$V")" = 0 ] || die "校验有错误"

h1 "试运行（每步将执行的命令）"
api POST "/api/pipelines/$PID/dry-run" | jq -r '.items[] | select(.enabled) | "   \(.name)", (.commands[] | "       [\({local:"本机",remote:"app01",builtin:"内置"}[.where])] \(.cmd)\(if .note then "    # " + .note else "" end)")'

h1 "预检"
PF=$(api POST "/api/pipelines/$PID/preflight")
jq -r '.results[] | "   [\(.status)] \(.name)：\(.detail | gsub("\n"; "\n            "))"' <<<"$PF"
[ "$(jq -r .ok <<<"$PF")" = true ] || die "预检未通过"

h2 "发布前：目标机上应用未运行"
target_ssh 'echo "   myapp.service：$(systemctl is-active myapp.service)；/var/www/myapp：$(ls /var/www/myapp | tr "\n" " ")"'

# ---------------------------------------------------------------------------
h1 "第一次发布：r1 首次部署（逐步执行）"
X1=$(api POST /api/executions "{\"pipelineId\":\"$PID\"}" | jq -r .id)
echo "   执行 ID：$X1"
release "$X1"
echo "   本次执行的工作目录：$(detail "$X1" | jq -r .execution.workDir)"
h2 "拉取代码";        step_log "$X1" checkout
h2 "dotnet 发布";     step_log "$X1" dotnet-publish
h2 "备份（首次部署）"; step_log "$X1" backup tail 3
h2 "健康检查";        step_log "$X1" health
target_ssh 'echo "   核对：$(curl -s http://127.0.0.1:5000/api/info)"'

# ---------------------------------------------------------------------------
h1 "开发者提交 r2：版本 2.0.0，新增前端脚本"
docker exec -i "$PX-tools" bash -s <<EOF
set -euo pipefail
auth=(--username "$SVN_USER" --password "$SVN_PASSWORD" --non-interactive --no-auth-cache)
rm -rf /root/dev-wc
svn checkout -q svn://$PX-svn/myapp/trunk /root/dev-wc "\${auth[@]}"
cd /root/dev-wc/src/MyApp
sed -i 's/AppVersion = "1.0.0"/AppVersion = "2.0.0"/' Program.cs
sed -i 's#<h1>MyApp 1.0.0</h1>#<h1>MyApp 2.0.0</h1>#; s#</body>#  <script src="js/app.js"></script>\n</body>#' wwwroot/index.html
mkdir -p wwwroot/js
echo 'document.title = "MyApp 2.0.0";' > wwwroot/js/app.js
svn add -q wwwroot/js
svn commit -q -m "MyApp 2.0.0：新增前端脚本" "\${auth[@]}"
svn log -l 1 -q svn://$PX-svn/myapp "\${auth[@]}" | grep '^r' | sed 's/^/   已提交 /'
EOF

h1 "第二次发布：r2 升级（自动执行）"
X2=$(api POST /api/executions "{\"pipelineId\":\"$PID\"}" | jq -r .id)
echo "   执行 ID：$X2"
release_auto "$X2"
echo "   本次执行的工作目录：$(detail "$X2" | jq -r .execution.workDir)"
ls -d "$W"/data/work/*/ | sed "s#^$W/#     #"
for s in checkout package upload extract preview backup stop overwrite start status; do
  h2 "$(detail "$X2" | jq -r --arg s "$s" '.pipeline.steps[] | select(.id == $s) | .name')"
  step_log "$X2" "$s"
done
h2 "查看服务日志（最后 6 行）"; step_log "$X2" logs tail 6

h2 "独立核对：直接登录目标机"
target_ssh '
  echo "   $(curl -s http://127.0.0.1:5000/api/info)"
  echo "   首页：$(curl -s http://127.0.0.1:5000/ | grep -o "<h1>.*</h1>")；js/app.js：HTTP $(curl -s -o /dev/null -w "%{http_code}" http://127.0.0.1:5000/js/app.js)"
  echo "   保留文件 appsettings.Production.json：$(tr -d "\n " < /var/www/myapp/appsettings.Production.json)"
  for b in /var/backups/myapp-*; do echo "   备份 $b → $(grep -o "<h1>.*</h1>" "$b/wwwroot/index.html" 2>/dev/null || echo "（首次部署前，无程序文件）")"; done
'

h1 "执行历史、日志下载与敏感信息检查"
api GET "/api/executions?pipelineId=$PID" | jq -r '.items[] | "   \(.id)  \(.status)  版本 \(.version)  \(.doneSteps)/\(.totalSteps) 步  \(if .closed then "已结束" else "未结束" end)"'
curl -sS -H "Authorization: Bearer $TOKEN" -o "$W/execution-$X2.log" "$API/api/executions/$X2/logs?download=1"
echo "   已下载第二次发布日志：$W/execution-$X2.log（$(wc -l < "$W/execution-$X2.log" | tr -d ' ') 行）"
for name in SVN_PASSWORD DEPLOY_PASSWORD; do
  if grep -rqaF "${!name}" "$W/data" "$W/execution-$X2.log"; then die "$name 的明文出现在数据目录或下载日志中"; fi
done
echo "   SVN 密码与服务器登录密码均未以明文出现在数据库、日志文件和下载内容中"

echo
echo "完成。浏览器查看："
echo "  登录：$API/api/auth/enter?token=$TOKEN"
echo "  第二次发布：$API/executions/$X2"
