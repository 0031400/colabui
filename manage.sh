#!/usr/bin/env bash
set -euo pipefail

BASE_DIR="/home/lxz/service/colabui"
BIN="$BASE_DIR/colabui"
PID_FILE="$BASE_DIR/colabui.pid"
LOG_FILE="$BASE_DIR/server.log"

is_running() {
  if [ -f "$PID_FILE" ]; then
    local pid
    pid=$(cat "$PID_FILE" 2>/dev/null || true)
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
      return 0
    fi
  fi
  return 1
}

cmd_stop() {
  if is_running; then
    local pid
    pid=$(cat "$PID_FILE")
    echo "Stopping colabui (PID $pid)..."
    kill -TERM "$pid" 2>/dev/null || true
    for _ in $(seq 1 20); do
      if ! kill -0 "$pid" 2>/dev/null; then
        break
      fi
      sleep 0.25
    done
    kill -KILL "$pid" 2>/dev/null || true
    rm -f "$PID_FILE"
    echo "Stopped."
  else
    # Fallback: stop any stray colabui binary
    pkill -x colabui 2>/dev/null || true
    rm -f "$PID_FILE"
    echo "Not running."
  fi
}

cmd_start() {
  if is_running; then
    echo "Already running (PID $(cat "$PID_FILE"))."
    return 0
  fi
  cd "$BASE_DIR"
  setsid -f bash -c "echo \$\$ > '$PID_FILE'; exec '$BIN' >> '$LOG_FILE' 2>&1" </dev/null >/dev/null 2>&1
  sleep 1
  if is_running; then
    echo "Started colabui (PID $(cat "$PID_FILE"))."
  else
    echo "Failed to start. Check $LOG_FILE"
    tail -n 20 "$LOG_FILE" || true
    exit 1
  fi
}

cmd_status() {
  if is_running; then
    echo "Running (PID $(cat "$PID_FILE"))"
  else
    echo "Stopped"
  fi
}

case "${1:-status}" in
  start) cmd_start ;;
  stop) cmd_stop ;;
  restart) cmd_stop; cmd_start ;;
  status) cmd_status ;;
  *) echo "Usage: $0 {start|stop|restart|status}"; exit 1 ;;
esac
