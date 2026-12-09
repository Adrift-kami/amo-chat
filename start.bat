@echo off
chcp 65001 >nul
title 墨聊 amo-chat
cd /d "%~dp0"

if not exist "data\local" mkdir "data\local"

echo.
echo   墨聊正在启动...
echo   本机访问：http://127.0.0.1:8443
echo   手机访问：http://本机IP:8443  ^(需要同一 WiFi 且防火墙放行^)
echo.
echo   关掉这个窗口就是停止服务。
echo.

start "" http://127.0.0.1:8443
dist\amo-chat.exe -addr 0.0.0.0:8443 -data data\local -web server\web

pause
