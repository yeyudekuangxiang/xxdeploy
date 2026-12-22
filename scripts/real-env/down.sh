#!/usr/bin/env bash
# 停止真实演练环境：xxdeploy 进程、三个容器和网络。加 --purge 同时删除共享目录。
W=${XXREAL_DIR:-/tmp/xxdeploy-real}
P=${XXREAL_PREFIX:-}
if [ -z "$P" ] && [ -s "$W/env" ]; then
  P=$(grep "^PREFIX=" "$W/env" | cut -d"'" -f2)
fi
P=${P:-xxreal}
if [ -s "$W/xxdeploy.pid" ]; then
  kill "$(cat "$W/xxdeploy.pid")" 2>/dev/null && echo "已停止 xxdeploy"
fi
if [ -s "$W/tunnel.pid" ]; then
  kill "$(cat "$W/tunnel.pid")" 2>/dev/null && echo "已关闭 SSH 隧道"
fi
docker rm -f "$P-svn" "$P-tools" "$P-target" 2>/dev/null | sed 's/^/已删除容器 /'
docker network rm "$P-net" >/dev/null 2>&1 && echo "已删除网络 $P-net"
if [ "${1:-}" = --purge ]; then
  case "$W" in
    /tmp/*|*/xxdeploy-real) rm -rf "$W" && echo "已删除 $W" ;;
  esac
fi
exit 0
