#!/usr/bin/env bash
# 启动真实演练环境（全部在本机 Docker 中）：
#   xxreal-svn     SVN 服务器（svnserve，账号密码认证）
#   xxreal-tools   运维工具机：本机没有 svn / dotnet，bin/ 下的转发脚本在此容器中执行真实命令
#   xxreal-target  客户 Linux 服务器：systemd + sshd + journald + ASP.NET Core 运行时，最小 sudo 授权
# 然后在本机启动 xxdeploy。deploy 用户可以用随机生成的密码登录（演示 xxdeploy 的密码登录），
# 本机另有一把私钥只用于把应用端口转发到本机，方便在浏览器里查看部署结果。
# 同时运行第二套环境时设置 XXREAL_PREFIX（容器名前缀）、XXREAL_DIR 和各端口。
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
HERE=$ROOT/scripts/real-env
W=${XXREAL_DIR:-/tmp/xxdeploy-real}
P=${XXREAL_PREFIX:-xxreal}
export XXREAL_PREFIX=$P
NET=$P-net
SSH_PORT=${XXREAL_SSH_PORT:-2224}
API_PORT=${XXREAL_API_PORT:-5088}
APP_PORT=${XXREAL_APP_PORT:-15000}
SVN_USER=deployer
DOCKER=$(command -v docker)

case "$W" in
  /tmp/*|*/xxdeploy-real) ;;
  *) echo "XXREAL_DIR 必须位于 /tmp 下或以 xxdeploy-real 结尾：$W" >&2; exit 1 ;;
esac

step() { echo "== $*"; }

step "清理旧环境"
"$HERE/down.sh" >/dev/null 2>&1 || true
rm -rf "$W"
mkdir -p "$W"/{bin,keys,data}
chmod 700 "$W/keys"
SVN_PASSWORD=$(openssl rand -hex 12)
DEPLOY_PASSWORD="Deploy-$(openssl rand -hex 6)"

step "构建镜像（已存在则复用缓存）"
for n in svn tools target; do
  docker build -q -t "xxreal-$n" "$HERE/$n" >/dev/null
done

step "启动容器"
docker network create "$NET" >/dev/null
docker run -d --name "$P-svn" --network "$NET" -e SVN_USER="$SVN_USER" -e SVN_PASSWORD="$SVN_PASSWORD" xxreal-svn >/dev/null
docker run -d --name "$P-tools" --network "$NET" -v "$W:$W" xxreal-tools >/dev/null
# systemd 需要 --privileged 与 /run 的 tmpfs；只把 sshd 映射到本机回环地址
docker run -d --name "$P-target" --hostname app01 --privileged --cgroupns=private \
  --tmpfs /run --tmpfs /run/lock -p "127.0.0.1:$SSH_PORT:22" xxreal-target >/dev/null

step "等待目标服务器 systemd 启动"
for _ in $(seq 1 60); do
  state=$(docker exec "$P-target" systemctl is-system-running 2>/dev/null || true)
  case "$state" in running|degraded) break ;; esac
  sleep 1
done
echo "   systemd 状态：$state"
[ "$state" = degraded ] && docker exec "$P-target" systemctl --failed --no-legend --plain | sed 's/^/   失败单元：/'

step "设置 deploy 用户的登录密码与隧道用的私钥"
printf 'deploy:%s\n' "$DEPLOY_PASSWORD" | docker exec -i "$P-target" chpasswd
ssh-keygen -q -t ed25519 -N '' -C xxdeploy-real -f "$W/keys/id_deploy"
docker exec -i "$P-target" sh -c 'cat > /home/deploy/.ssh/authorized_keys && chown deploy:deploy /home/deploy/.ssh/authorized_keys && chmod 600 /home/deploy/.ssh/authorized_keys' < "$W/keys/id_deploy.pub"
for _ in $(seq 1 50); do
  ssh-keyscan -p "$SSH_PORT" 127.0.0.1 2>/dev/null > "$W/known_hosts" || true
  [ -s "$W/known_hosts" ] && break
  sleep 0.3
done
[ -s "$W/known_hosts" ] || { echo "sshd 未就绪" >&2; exit 1; }
# 供核对：xxdeploy 首次连接时显示的指纹应与这里一致
ssh-keygen -l -f "$W/known_hosts" | sed 's/^/   主机指纹：/'
ssh-keygen -l -f "$W/known_hosts" -E sha256 | awk '$NF == "(ED25519)" {print $2}' > "$W/host_fp"

step "初始化 SVN 仓库（r1）"
svn_auth=(--username "$SVN_USER" --password "$SVN_PASSWORD" --non-interactive --no-auth-cache)
for _ in $(seq 1 30); do
  docker exec "$P-tools" svn info "svn://$P-svn/myapp" "${svn_auth[@]}" >/dev/null 2>&1 && break
  sleep 0.5
done
docker exec "$P-tools" rm -rf /root/import
docker cp "$HERE/sample-app" "$P-tools:/root/import"
docker exec "$P-tools" svn import -q /root/import "svn://$P-svn/myapp" -m "初始导入 MyApp 1.0.0" "${svn_auth[@]}"
docker exec "$P-tools" svn info --show-item revision "svn://$P-svn/myapp/trunk" "${svn_auth[@]}" | sed 's/^/   仓库版本：r/'

step "生成本机 svn / dotnet 转发脚本"
for tool in svn dotnet; do
  cat > "$W/bin/$tool" <<EOF
#!/bin/sh
# 本机未安装 ${tool}：转发到 Docker 工具容器 $P-tools 执行（$W 以相同路径挂载；-i 转发标准输入，svn 经它读取密码）
case "\$PWD" in "$W"|"$W"/*) wd=\$PWD ;; *) wd="$W" ;; esac
exec "$DOCKER" exec -i -w "\$wd" -e MSBUILDDISABLENODEREUSE -e DOTNET_CLI_TELEMETRY_OPTOUT -e DOTNET_NOLOGO $P-tools $tool "\$@"
EOF
  chmod 755 "$W/bin/$tool"
done

step "启动 xxdeploy（127.0.0.1:${API_PORT}）"
(cd "$ROOT" && go build -o bin/xxdeploy .)
PATH="$W/bin:$PATH" nohup "$ROOT/bin/xxdeploy" -data "$W/data" -listen "127.0.0.1:$API_PORT" -no-browser > "$W/xxdeploy.log" 2>&1 &
echo $! > "$W/xxdeploy.pid"
for _ in $(seq 1 100); do
  [ -s "$W/data/token" ] && curl -s -o /dev/null "http://127.0.0.1:$API_PORT/api/auth/check" && break
  sleep 0.1
done
TOKEN=$(tr -d '\n' < "$W/data/token")

step "建立 SSH 隧道：本机 127.0.0.1:${APP_PORT} → 目标服务器上的应用（127.0.0.1:5000）"
nohup ssh -N -o ExitOnForwardFailure=yes -o BatchMode=yes -o StrictHostKeyChecking=yes \
  -o UserKnownHostsFile="$W/known_hosts" -i "$W/keys/id_deploy" -o IdentitiesOnly=yes -o ServerAliveInterval=30 \
  -L "127.0.0.1:${APP_PORT}:127.0.0.1:5000" -p "$SSH_PORT" deploy@127.0.0.1 > "$W/tunnel.log" 2>&1 &
echo $! > "$W/tunnel.pid"

case "$(docker exec "$P-target" uname -m)" in
  aarch64|arm64) RID=linux-arm64 ;;
  *) RID=linux-x64 ;;
esac

umask 077
cat > "$W/env" <<EOF
W='$W'
PREFIX='$P'
API='http://127.0.0.1:$API_PORT'
TOKEN='$TOKEN'
SSH_PORT='$SSH_PORT'
SVN_USER='$SVN_USER'
SVN_PASSWORD='$SVN_PASSWORD'
DEPLOY_PASSWORD='$DEPLOY_PASSWORD'
HOST_FP='$(cat "$W/host_fp")'
TARGET_RID='$RID'
APP_URL='http://127.0.0.1:${APP_PORT}'
EOF

echo
echo "环境已就绪"
echo "  xxdeploy：http://127.0.0.1:$API_PORT/api/auth/enter?token=$TOKEN"
echo "  目标服务器：deploy@127.0.0.1:${SSH_PORT}（$(docker exec "$P-target" uname -sm)，运行时 ${RID}），登录密码 ${DEPLOY_PASSWORD}"
echo "  已部署的应用：http://127.0.0.1:${APP_PORT}（经 SSH 隧道转发，首次发布前无响应）"
echo "  共享目录：$W"
