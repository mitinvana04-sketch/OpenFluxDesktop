@echo off
setlocal EnableExtensions DisableDelayedExpansion
cd /d "%~dp0" || exit /b 1
if not exist ".\Start-OpenFlux-v8.cmd" (
  echo Missing v8 launcher. Extract the Windows zip in full.
  pause
  exit /b 1
)
call ".\Start-OpenFlux-v8.cmd" tcp
exit /b %errorlevel%
