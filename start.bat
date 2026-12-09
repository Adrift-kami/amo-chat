@echo off
chcp 65001 >nul
setlocal enabledelayedexpansion
title 墨聊 amo-chat
cd /d "%~dp0"

if not exist "data\local" mkdir "data\local"

rem 只取有默认网关的真实网卡（排除 WSL / VirtualBox / Hyper-V 那些虚拟网卡）
set "IPS="
for /f "usebackq delims=" %%i in (`powershell -NoProfile -Command "(Get-NetIPConfiguration).Where({$_.IPv4DefaultGateway -ne $null -and $_.NetAdapter.Status -eq 'Up'}).IPv4Address.IPAddress"`) do (
  set "IPS=!IPS! http://%%i:8443"
)

echo.
echo   墨聊正在启动...
echo   本机访问： http://127.0.0.1:8443
if defined IPS (
  echo   手机访问：!IPS!
  echo             把这个地址填进 App 首次启动时的"服务器地址"
) else (
  echo   手机访问： 没检测到局域网地址，检查是否连着 WiFi
)
echo.
echo   关掉这个窗口就是停止服务。
echo.

start "" http://127.0.0.1:8443
dist\amo-chat.exe -addr 0.0.0.0:8443 -data data\local -web server\web

pause
