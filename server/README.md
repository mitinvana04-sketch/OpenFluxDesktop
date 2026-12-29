# OpenFlux · standalone L4 exit v5

This build preserves the client protocol and the pinned core. Changes apply to the standalone exit. The desktop app's built-in executable and its downloads remain separate.

## Windows 11 x64

1. Отключи OpenFlux на телефоне. Останови старый сервер в CMD через Ctrl+C. Сохрани прежние файлы для отката.
2. Положи `Start-OpenFlux-v5.cmd` и `openflux-exit-v5-windows-amd64.exe` рядом с `secret.txt`, `yandex_cookies.txt` и `document.txt` действующего профиля. Если последнего файла нет, скрипт запросит ссылку на документ и сохранит её локально.
3. Запусти `Start-OpenFlux-v5.cmd`. Проверка Windows запрашивает адрес docs.yandex.ru по TCP/53 у каждого из двух серверов Яндекс DNS. Если оба результата `[DNS-CHECK]` показывают `FAILED`, проверь доступность DNS с ПК. Проверка носит справочный характер. Запуск продолжается и при ошибке.
4. Дождись `[VOLGA] exit profile` и успешного входа. На одном телефоне подключи прежний профиль, открой https://example.org и проверь результат в браузере. После отключения подожди пять секунд перед повторным подключением.
5. Если сайт не открывается, сравни строки `[EXIT-DNS]`, `[EXIT-TCP]` и `[VOLGA-STATS]` за одну минуту. Рост `replies` и `down_bytes` подтверждает передачу в стек туннеля на ПК. Получение этих данных на телефоне проверяется отдельно. Полный журнал, ключ, QR-код, ссылку и cookies оставь у себя.

Скрипт включает Яндекс DNS Базовый для процесса сервера и всех обычных запросов IPv4 на порт 53 из туннеля. Участок от сервера до резолвера использует DNS по TCP без шифрования. Яндекс видит запрашиваемые имена. Настройки Windows и Android сохраняются. Защищённый DNS в браузере или ОС может идти отдельно. Для отката останови v5 через Ctrl+C и запусти старый CMD.

## Build from this fork

Use Git, Bash, tar and the Go version in `OpenFlux/go.mod` or newer. From the repository root run

```bash
git submodule update --init OpenFlux
bash scripts/build-exit.sh windows amd64
cp build/server/openflux-exit-windows-amd64.exe openflux-exit-v5-windows-amd64.exe
cp server/Start-OpenFlux-v5.cmd .
```

The script exports the pinned commit to a temporary directory, applies `server/core.patch`, copies the Go files, tests DNS, L4 streams, HTTPS, Session and the relay, then builds the executable. It leaves the submodules untouched. Use `linux amd64` for a Linux exit. Keep private runtime files outside the checkout.

For the slower offline loss test run `OPENFLUX_TEST_RELAY=1 bash scripts/build-exit.sh windows amd64`. It serves 60,395 deterministic bytes over HTTPS on loopback. A local HTTP transport on the return path enforces a synthetic 4096-byte body limit, returns one 429 and loses one data submission. The test checks the entire response, split and retry counters, the unconfirmed record count and TCP retransmission. The test adapter is excluded from the executable.

## Resolver choices

DNS redirection is opt-in and requires `--role=exit --mode=l4`. Existing external profiles can continue to use their normal DNS destinations by omitting the new flags.

* `--exit-dns-yandex` routes all tunneled IPv4 UDP and TCP port 53 traffic to Yandex DNS Basic over TCP. It also sets the process resolver for core lookups. The primary is 77.88.8.8 and the backup is 77.88.8.1. The backup is tried on a failed TCP dial. A DNS error or a timeout after connecting does not trigger a replay. Process bootstrap uses the literal addresses directly. Client TCP dials follow the configured upstream proxy policy. The launcher clears `OPENFLUX_DNS` only within its own process tree. The flag conflicts with that variable and with the two flags below.
* `--exit-dns-map=10.1.2.3+192.168.3.2,192.168.1.1` maps only listed private IPv4 addresses on port 53. Replace these examples with the phone's resolver addresses before the comma and one reachable resolver after it. One address before the comma also works. Unlisted resolvers keep their original destination.
* Add `--exit-dns-tcp` to an explicit map to forward UDP DNS questions over TCP. Test a resolver from Windows with `Resolve-DnsName example.org -Server 77.88.8.8 -Type A -TcpOnly -DnsOnly`.

For UDP questions forwarded over TCP, each upstream exchange has a three-second budget. Errors return SERVFAIL for valid queries. Replies over the UDP limit (512 bytes by default, up to 1232 with EDNS) set TC for a TCP retry. The phone still sees its original DNS endpoint. These options leave DNS over TLS/HTTPS, physical network settings and system routes unchanged. A VPN on the host can affect reachability.

## Return traffic and Session

A clean TCP EOF closes only the corresponding write side where supported. The opposite direction can drain, with a 90-second idle check after half-close. Hard errors and tunnel shutdown close both endpoints. The server continues to use L4 TCP and UDP.

An exit serves one negotiated client at a time. With `--exit-protect-active` and `--negotiate`, accepted inbound IPv4 traffic defers new replacement offers for five seconds. Keepalives do not extend the interval. An offer already made can finish normally. This optional setting leaves authentication intact.

## Volga on the exit

The native `vyandex` exit advertises MTU 1280. Negotiated Session groups target at most 1536 bytes before encryption, even with a larger batch override. A single packet can travel alone. Leave MTU and batching overrides unset for the tested defaults. The exit uses one worker and an eight-record queue. While waiting to send, it can group up to eight independent records within 4608 framed bytes before Base64 and JSON. These are local budgets. The service's actual limits are unknown.

* POSTs start at least 500 ms apart. HTTP 429 pauses sending for the longer of Retry-After (seconds or HTTP date) and exponential backoff from two seconds to one minute. At most two retries reuse the same request and operation IDs, each only for a pause of at most five seconds. Longer pauses still apply to subsequent traffic. The rate recovers gradually. Allow the worker to wait.
* HTTP 413 splits a rejected group in order at whole-record boundaries. Subsequent grouping falls back to 1536 framed bytes. A single rejected record is counted as unconfirmed. Ambiguous network errors never trigger automatic replay by the worker.
* A saturated queue waits up to 500 ms for space before reporting a failed enqueue to the sender. Outer layers can retry. Throughput may remain low under service limits.

## Reading the counters

| Log | Meaning |
| --- | --- |
| `[EXIT-DNS]` | `sent` counts UDP questions written upstream. `replies` counts valid upstream responses handed to the tunnel. `failed` and `truncated` track errors and TC responses in TCP forwarding mode. |
| `[EXIT-TCP]` | `opened` counts successful connections, including `dns_tcp` on port 53. `up_bytes` and `down_bytes` count bytes written to the next socket. Check `dial_fail`, `copy_fail`, `retrans` and `udp_limit` for connection errors, retransmissions and UDP flow saturation. |
| `[VOLGA-STATS]` | The first four fields cover five seconds. Bytes include overhead. `posts` counts accepted submissions and `fail` counts failed worker groups. Other counters accumulate except the current `queued` depth. |
| `total_429`, `recovered_429` | Rejections and successful retries. Multiple rejections can belong to a single POST. |
| `total_413`, `split_413`, `unconfirmed` | Oversize responses, group splits and records lacking confirmation after delivery errors. A record can carry several IP packets. |
| `waits`, `queue_full`, `request_errors` | Enqueue waits, failed enqueue attempts and HTTP client errors. None measures end-to-end packet loss directly. |
