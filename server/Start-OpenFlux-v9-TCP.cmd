@echo off
setlocal EnableExtensions DisableDelayedExpansion
cd /d "%~dp0" || exit /b 1
if not exist ".\Start-OpenFlux-v9.cmd" (
  echo Missing v9 launcher. Extract the Windows zip in full.
  pause
  exit /b 1
)
call ".\Start-OpenFlux-v9.cmd" tcp
exit /b %errorlevel%
