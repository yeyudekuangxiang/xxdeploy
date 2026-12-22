#!/usr/bin/env bash
# 模拟开发者向 SVN 提交新版本：修改示例应用的版本号后提交（需先执行 up.sh）。
# 用法：bash scripts/real-env/commit.sh 2.1.0
set -euo pipefail

W=${XXREAL_DIR:-/tmp/xxdeploy-real}
[ -s "$W/env" ] || { echo "请先执行 scripts/real-env/up.sh" >&2; exit 1; }
# shellcheck disable=SC1091
source "$W/env"

VER=${1:-}
[[ "$VER" =~ ^[0-9A-Za-z.+-]{1,32}$ ]] || { echo "用法：commit.sh <版本号>，例如 commit.sh 2.1.0" >&2; exit 1; }

P=${PREFIX:-xxreal}

docker exec -i "$P-tools" bash -s <<EOF
set -euo pipefail
auth=(--username "$SVN_USER" --password "$SVN_PASSWORD" --non-interactive --no-auth-cache)
rm -rf /root/dev-wc
svn checkout -q svn://$P-svn/myapp/trunk /root/dev-wc "\${auth[@]}"
cd /root/dev-wc/src/MyApp
sed -i -E 's/AppVersion = "[^"]+"/AppVersion = "$VER"/' Program.cs
sed -i -E 's#<h1>MyApp [^<]+</h1>#<h1>MyApp $VER</h1>#' wwwroot/index.html
if [ -f wwwroot/js/app.js ]; then sed -i -E 's/MyApp [^"]+/MyApp $VER/' wwwroot/js/app.js; fi
svn commit -q -m "MyApp $VER" "\${auth[@]}"
svn log -l 1 -q svn://$P-svn/myapp "\${auth[@]}" | grep '^r' | sed 's/^/已提交 /'
EOF
