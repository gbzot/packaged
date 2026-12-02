#!/bin/sh
if [ "$1" -eq 0 ]; then
    systemctl disable --now packaged.timer >/dev/null 2>&1 || true
fi
