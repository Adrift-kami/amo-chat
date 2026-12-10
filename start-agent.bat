@echo off
chcp 65001 >nul
cd /d %~dp0

rem 启动墨聊 AI 机器人（阿墨）。token 放在 %USERPROFILE%\amo-agent.env 里，只有一行。
if not exist "%USERPROFILE%\amo-agent.env" (
  echo 找不到 %USERPROFILE%\amo-agent.env
  echo 请把 agent 的 token 写进那个文件（只有一行）
  pause
  exit /b 1
)

set /p TOKEN=<"%USERPROFILE%\amo-agent.env"
echo 启动机器人... 日志: dist\agent-bot.log
python examples\agent_bot_llm.py --base http://127.0.0.1:8443 --token %TOKEN% --name 阿墨 --log dist\agent-bot.log
pause
