@echo off
cd /d %~dp0

rem 墨聊 AI 机器人（阿墨）
rem 它主动连公网服务器，所以你在外面用手机也能通过服务器跟它说话。
rem 前提：这台电脑开着、联网。电脑一关，阿墨就离线。

if not exist "%USERPROFILE%\amo-agent.env" (
  echo 找不到 %USERPROFILE%\amo-agent.env
  echo 请把 agent 的 token 写进那个文件（只有一行）
  pause
  exit /b 1
)

set /p TOKEN=<"%USERPROFILE%\amo-agent.env"
set BASE=https://118.31.4.118
rem 用绝对路径调 timeout，避免被别的同名命令抢走
set SLEEP=%SystemRoot%\System32\timeout.exe

echo ==========================================
echo   阿墨启动中，连的是 %BASE%
echo   日志：dist\agent-bot.log
echo   关掉这个窗口就停止（阿墨会显示离线）
echo ==========================================

:loop
python examples\agent_bot_llm.py --base %BASE% --token %TOKEN% --name 阿墨 --log dist\agent-bot.log
echo.
echo 机器人退出了，3 秒后自动重启（按 Ctrl+C 可中断）
"%SLEEP%" /t 3 /nobreak >nul
goto loop
