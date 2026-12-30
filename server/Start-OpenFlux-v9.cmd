@echo off
setlocal EnableExtensions DisableDelayedExpansion
cd /d "%~dp0" || exit /b 1
echo OpenFlux L4 exit v9. Keep this window open. Press Ctrl+C to stop.
set "OPENFLUX_DNS="
set "WEB_OPT="
if /i "%~1"=="tcp" set "WEB_OPT=--exit-tcp-web"
if defined WEB_OPT echo Browser test mode. UDP port 443 is disabled for all apps on this tunnel.
if not defined WEB_OPT echo Normal mode. TCP and UDP are enabled.
echo Yandex Basic DNS over TCP 53 for the exit and tunneled DNS.
if not exist ".\openflux-exit-v9-windows-amd64.exe" (
  echo Missing v9 EXE. Extract the entire OpenFlux-Exit-v9-Windows-x64.zip into the profile folder.
  echo Launch this CMD from the same folder as the v9 EXE.
  goto failed
)
echo Use one phone only. Reconnect after 5 seconds if restarting.
echo If HTTP 429 appears, leave this window open and respect the service pause.
echo Do not share full logs. They can contain the document link.
powershell.exe -NoLogo -NoProfile -Command "$ErrorActionPreference='Stop'; if (Get-Process -Name 'openflux-windows-amd64','openflux-exit-windows-amd64','openflux-exit-v2-windows-amd64','openflux-exit-v3-windows-amd64','openflux-exit-v4-windows-amd64','openflux-exit-v4.1-windows-amd64','openflux-exit-v5-windows-amd64','openflux-exit-v6-windows-amd64','openflux-exit-v7-windows-amd64','openflux-exit-v8-windows-amd64','openflux-exit-v9-windows-amd64' -ErrorAction SilentlyContinue) {throw 'Stop the previous OpenFlux server with Ctrl+C, then retry.'}; foreach ($f in 'openflux-exit-v9-windows-amd64.exe','secret.txt','yandex_cookies.txt') {if (!(Test-Path -LiteralPath $f -PathType Leaf) -or (Get-Item -LiteralPath $f).Length -eq 0) {throw ('Missing or empty file in this folder: '+$f)}}; $p=Join-Path $PWD 'document.txt'; $new=!(Test-Path -LiteralPath $p); if ($new) {$doc=(Read-Host 'Paste the Yandex document URL from your current profile').Trim()} else {$doc=[string]([IO.File]::ReadAllLines($p) | ForEach-Object {$_.Trim()} | Where-Object {$_ -and !$_.StartsWith('#')} | Select-Object -First 1)}; if ($doc -notmatch '^https://docs[.]yandex[.]ru/edit/d/[a-zA-Z0-9_-]+([?][^ ]*)?$') {throw 'Check the link in document.txt. Use https://docs.yandex.ru/edit/d/... without quotes.'}; if ($new) {[IO.File]::WriteAllText($p,$doc)}; foreach ($server in '77.88.8.8','77.88.8.1') {try { $a=Resolve-DnsName -Name docs.yandex.ru -Server $server -Type A -TcpOnly -DnsOnly -QuickTimeout -ErrorAction Stop; if (!($a | Where-Object {$_.IPAddress})) {throw 'No A record'}; Write-Host ('[DNS-CHECK] '+$server+' OK') } catch { Write-Host ('[DNS-CHECK] '+$server+' FAILED') }}; exit 0"
if errorlevel 1 goto failed
".\openflux-exit-v9-windows-amd64.exe" --role=exit --mode=l4 --negotiate --transport=vyandex --url-file=.\document.txt --yandex-cookies-file=.\yandex_cookies.txt --encryption-key-file=.\secret.txt --exit-dns-yandex --exit-protect-active %WEB_OPT%
if errorlevel 1 goto failed
exit /b 0
:failed
echo OpenFlux v9 could not start or stopped. See the message above.
pause
exit /b 1
