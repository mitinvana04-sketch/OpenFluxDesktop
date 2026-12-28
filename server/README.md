# Standalone OpenFlux L4 exit · DNS

A phone may send DNS packets to a private resolver that only works on its original network. The L4 exit normally dials that same address from the server. With this build the operator can map **one exact private IPv4 address on UDP/TCP port 53** to a reachable DNS server. The client still sees replies from the original endpoint.

## Build from this fork

Use Git, Bash (Git Bash on Windows), tar and Go matching the version in `OpenFlux/go.mod` or newer. From the repository root run

```bash
git submodule update --init OpenFlux
bash scripts/build-exit.sh windows amd64
```

The script exports the pinned commit into a temporary directory, applies `server/core.patch`, copies the Go files, runs local DNS tests and writes `build/server/openflux-exit-windows-amd64.exe`. It leaves both submodules alone. Use `linux amd64` to build for a Linux host. The standard desktop build and upstream downloads do not include this option.

## Configure an exit

1. Check the DNS address in the client log and confirm unanswered requests to that address on the exit. Check the intended resolver from the exit host with `nslookup example.org 192.168.1.1`. Substitute your own trusted resolver. It will receive the mapped queries.
2. Stop the old exit. Use the new executable with the same profile settings and add one argument as in the example below. The first IP is the original destination and the second is the resolver reachable from the exit. Both IPs are examples.

   ```text
   --exit-dns-map=10.1.2.3,192.168.1.1
   ```

3. With `-dd`, look for an `[EXIT-DNS]` mapping on a new DNS flow, then a DNS response from the original IP in the tunnel and a successful page load. The startup line alone confirms configuration only. Keep debug logs private.
4. To revert, omit the flag or restart the previous executable. If the phone changes networks and its DNS address changes, review the first IP.

The option requires `--role=exit --mode=l4`. Default behavior is unchanged. Other destinations, DNS over TLS/HTTPS, tunnel negotiation and the host's DNS settings are unaffected. The existing upstream proxy policy and OS routes still apply. A VPN on the exit host can change resolver reachability.

## Запуск в Windows

Сборка из корня репозитория в Git Bash описана выше. Скопируй `openflux-exit-windows-amd64.exe` в папку старого сервера. Останови старый процесс. В своей команде PowerShell замени имя программы и добавь аргумент `--exit-dns-map=10.1.2.3,192.168.1.1`. Подставь свои адреса из журнала телефона и из проверки DNS на сервере. Сохрани ключ и ссылку действующего профиля.

При запуске с `-dd` проверь строки `[EXIT-DNS]` и обратные пакеты с порта 53. Для отката запусти прежнюю команду. Если приложение сменит DNS после переключения сети, проверь первый адрес в параметре. Изменения системных маршрутов, DNS Windows и настроек телефона не требуются.
