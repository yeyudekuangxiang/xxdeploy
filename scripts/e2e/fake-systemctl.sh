#!/bin/sh
# 最小 systemctl 模拟（容器内没有 systemd）：
#   start/stop/restart 需要 root；is-active 返回 0(active)/3(inactive)；show 输出 Key=Value（支持 -p 与 --value）。
#   存在 /etc/fakesvc/<unit>.crash 时，start 后服务立即进入 failed，并写入异常日志。
STATE_DIR=/run/fakesvc
LOG_DIR=/var/log/fakesvc
cmd="$1"; shift
quiet=0; value=0; props=""; unit=""
while [ $# -gt 0 ]; do
  case "$1" in
    --quiet|-q) quiet=1 ;;
    --value) value=1 ;;
    -p|--property) shift; props="$1" ;;
    -n|--lines) shift ;;
    -*) ;;
    *) unit="$1" ;;
  esac
  shift
done
case "$unit" in *.service|"") ;; *) unit="$unit.service" ;; esac
state_file="$STATE_DIR/$unit.state"
pid_file="$STATE_DIR/$unit.pid"
log() { echo "$(date '+%b %d %H:%M:%S') target $unit[$$]: $*" >> "$LOG_DIR/$unit.log"; }
need_root() { [ "$(id -u)" = 0 ] || { echo "Failed to $cmd $unit: Access denied" >&2; exit 4; }; }
exists() { [ -f "/etc/fakesvc/$unit" ]; }
state() { cat "$state_file" 2>/dev/null || echo inactive; }
case "$cmd" in
  start)
    need_root; exists || { echo "Failed to start $unit: Unit $unit not found." >&2; exit 5; }
    if [ -f "/etc/fakesvc/$unit.crash" ]; then
      echo failed > "$state_file"; rm -f "$pid_file"
      log "Unhandled exception. System.IO.FileNotFoundException: Could not load file or assembly 'MyApp.Lib'"
      log "Main process exited, code=dumped, status=6/ABRT"
      exit 0
    fi
    echo active > "$state_file"; echo $$ > "$pid_file"
    log "Started $unit (MyApp.dll=$(cat /var/www/myapp/MyApp.dll 2>/dev/null))." ;;
  stop)
    need_root; exists || { echo "Failed to stop $unit: Unit $unit not loaded." >&2; exit 5; }
    echo inactive > "$state_file"; rm -f "$pid_file"; log "Stopped $unit." ;;
  is-active)
    s=$(state); [ "$quiet" = 1 ] || echo "$s"; [ "$s" = active ] && exit 0 || exit 3 ;;
  status)
    exists || { echo "Unit $unit could not be found." >&2; exit 4; }
    s=$(state); echo "* $unit - Fake .NET App"; echo "     Loaded: loaded (/etc/systemd/system/$unit; enabled)"; echo "     Active: $s"
    [ "$s" = active ] && exit 0 || exit 3 ;;
  show)
    if exists; then load=loaded; else load=not-found; fi
    s=$(state); sub=dead; [ "$s" = active ] && sub=running; [ "$s" = failed ] && sub=failed
    pid=0; [ "$s" = active ] && pid=$(cat "$pid_file" 2>/dev/null || echo 0)
    result=success; [ "$s" = failed ] && result=core-dump
    for p in $(echo "${props:-LoadState,ActiveState,SubState,MainPID}" | tr ',' ' '); do
      case "$p" in
        LoadState) v=$load ;; ActiveState) v=$s ;; SubState) v=$sub ;; MainPID) v=$pid ;; Result) v=$result ;;
        NRestarts) v=0 ;; MemoryCurrent) v="[not set]" ;; ConditionResult) v=yes ;; *) v="" ;;
      esac
      if [ "$value" = 1 ]; then echo "$v"; else echo "$p=$v"; fi
    done ;;
  cat)
    exists || { echo "No files found for $unit." >&2; exit 1; }
    echo "# /etc/systemd/system/$unit"; echo "[Service]"; echo "ExecStart=/usr/bin/dotnet /var/www/myapp/MyApp.dll" ;;
  *)
    echo "fake systemctl: unsupported command $cmd" >&2; exit 1 ;;
esac
