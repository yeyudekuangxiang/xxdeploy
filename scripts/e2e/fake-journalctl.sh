#!/bin/sh
# 最小 journalctl 模拟：journalctl -u <unit> -n <N> --no-pager
unit=""; n=10
while [ $# -gt 0 ]; do
  case "$1" in -u) shift; unit="$1" ;; -n) shift; n="$1" ;; esac
  shift
done
case "$unit" in *.service) ;; *) unit="$unit.service" ;; esac
f="/var/log/fakesvc/$unit.log"
if [ -f "$f" ]; then tail -n "$n" "$f"; else echo "-- No entries --"; fi
