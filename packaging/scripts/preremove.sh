#!/bin/sh
case "$1" in
    0|remove|purge)
        systemctl disable --now packaged.timer >/dev/null 2>&1 || true
        ;;
esac
