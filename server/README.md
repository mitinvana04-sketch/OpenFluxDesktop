# OpenFlux · standalone L4 exit v9

This build preserves the client protocol and the pinned core. Changes apply to the standalone exit. The desktop app's built-in executable and its downloads remain separate.

## Windows 11 x64

1. Отключи OpenFlux на телефоне. Останови старый сервер в CMD через Ctrl+C. Сохрани прежние файлы для отката.
2. Положи `Start-OpenFlux-v9.cmd`, `Start-OpenFlux-v9-TCP.cmd` и `openflux-exit-v9-windows-amd64.exe` рядом с `secret.txt`, `yandex_cookies.txt` и `document.txt` действующего профиля. Если последнего файла нет, скрипт запросит ссылку на документ и сохранит её локально.
3. Запусти `Start-OpenFlux-v9.cmd`. Проверка Windows запрашивает адрес docs.yandex.ru по TCP/53 у каждого из двух серверов Яндекс DNS. Если оба результата `[DNS-CHECK]` показывают `FAILED`, проверь доступность DNS с ПК. Проверка носит справочный характер. Запуск продолжается и при ошибке.
4. Дождись `[EXIT-WEB] fair queue active` и успешного входа. На одном телефоне подключи прежний профиль. Без звонка открой в Chrome https://example.org/?test=1, затем https://example.org/?test=2 и ещё один сайт. Разные адреса уменьшают вероятность попадания в кэш браузера. После отключения подожди пять секунд перед повторным подключением.
5. Если страницы зависают, отключи телефон от OpenFlux, останови обычный сервер через Ctrl+C и запусти только `Start-OpenFlux-v9-TCP.cmd`. Снова подключи телефон, открой новые вкладки с другими значениями `test`. Этот режим отклоняет UDP на порт 443 для **всех** приложений туннеля, чтобы браузер мог попробовать HTTPS по TCP. Переход на TCP зависит от браузера. Приложения и звонки, которым нужен UDP/443, могут перестать работать. Другие порты UDP остаются доступны. Для возврата останови процесс и запусти обычный CMD.
6. Чтобы проверить влияние фонового трафика, на Android с поддержкой раздельного туннелирования выбери «Настройки → VPN → Раздельное туннелирование → Только выбранные → Приложения» и оставь только Chrome. Переподключись. При таком тесте остальные приложения идут мимо OpenFlux или блокируются настройками Android. После проверки верни прежний режим приложений.
7. Если сайт не открывается, запиши код ошибки браузера и сравни строки `[EXIT-WEB]`, `[EXIT-QUEUE]`, `[EXIT-DNS]`, `[EXIT-TCP]` и `[VOLGA-STATS]` за одну минуту. Рост `replies` и `down_bytes` подтверждает передачу в стек туннеля на ПК. В строке `[EXIT-WEB]` рост `first_acked` показывает, что телефон подтвердил получение первого сегмента с данными по TCP на порту 80 или 443. Это может быть ответ TLS на любом из подключений. Сам факт загрузки страницы проверяй в браузере. Полный журнал, ключ, QR-код, ссылку и cookies оставь у себя.

Скрипт включает Яндекс DNS Базовый для процесса сервера и всех обычных запросов IPv4 на порт 53 из туннеля. Участок от сервера до резолвера использует DNS по TCP без шифрования. Яндекс видит запрашиваемые имена. Настройки Windows и Android сохраняются. Защищённый DNS в браузере или ОС может идти отдельно. Для отката останови v9 через Ctrl+C и запусти старый CMD.

## Build from this fork

Use Git, Bash, tar and the Go version in `OpenFlux/go.mod` or newer. From the repository root run

```bash
git submodule update --init OpenFlux
bash scripts/build-exit.sh windows amd64
cp build/server/openflux-exit-windows-amd64.exe openflux-exit-v9-windows-amd64.exe
cp server/Start-OpenFlux-v9*.cmd .
```

The script exports the pinned commit to a temporary directory, applies `server/core.patch`, copies the Go files, tests DNS, L4 streams, HTTPS, Session and the relay, then builds the executable. It leaves the submodules untouched. Use `linux amd64` for a Linux exit. Keep private runtime files outside the checkout.

For the three slower offline tests run `OPENFLUX_TEST_RELAY=1 bash scripts/build-exit.sh windows amd64`. The load test runs both HTTP/1.1 and HTTP/2 over TLS while 30 TCP downloads share the same paced return path on port 443. It verifies an initial page, two requests on the existing connection including an 8250-byte response, and another page over a fresh connection. An additional HTTP/2 case queues 90 small synthetic IPv4 UDP responses while 68 background TCP downloads are active. The loss test serves 60,395 deterministic bytes over HTTPS on loopback. A local HTTP transport on the return path enforces a synthetic 4096-byte body limit, explicitly rejects the first multi-record batch with 413, returns one 429 and loses one data submission. The test checks the entire response, split and retry counters, the unconfirmed record count and TCP retransmission. The rate test verifies 128 KiB of HTTPS responses over one and four parallel connections and measures wall time including TCP and TLS setup. The test adapter is excluded from the executable.

## Resolver choices

DNS redirection is opt-in and requires `--role=exit --mode=l4`. Existing external profiles can continue to use their normal DNS destinations by omitting the new flags.

* `--exit-dns-yandex` routes all tunneled IPv4 UDP and TCP port 53 traffic to Yandex DNS Basic over TCP. It also sets the process resolver for core lookups. The primary is 77.88.8.8 and the backup is 77.88.8.1. The backup is tried on a failed TCP dial. A DNS error or a timeout after connecting does not trigger a replay. Process bootstrap uses the literal addresses directly. Client TCP dials follow the configured upstream proxy policy. The launcher clears `OPENFLUX_DNS` only within its own process tree. The flag conflicts with that variable and with the two flags below.
* `--exit-dns-map=10.1.2.3+192.168.3.2,192.168.1.1` maps only listed private IPv4 addresses on port 53. Replace these examples with the phone's resolver addresses before the comma and one reachable resolver after it. One address before the comma also works. Unlisted resolvers keep their original destination.
* Add `--exit-dns-tcp` to an explicit map to forward UDP DNS questions over TCP. Test a resolver from Windows with `Resolve-DnsName example.org -Server 77.88.8.8 -Type A -TcpOnly -DnsOnly`.

For UDP questions forwarded over TCP, each upstream exchange has a three-second budget. Errors return SERVFAIL for valid queries. Replies over the UDP limit (512 bytes by default, up to 1232 with EDNS) set TC for a TCP retry. The phone still sees its original DNS endpoint. These options leave DNS over TLS/HTTPS, physical network settings and system routes unchanged. A VPN on the host can affect reachability.

## Return traffic and Session

A clean TCP EOF closes only the corresponding write side where supported. The opposite direction can drain, with a 90-second idle check after half-close. Hard errors and tunnel shutdown close both endpoints. The server continues to use L4 TCP and UDP.

An exit serves one negotiated client at a time. With `--exit-protect-active` and `--negotiate`, accepted inbound IPv4 traffic defers new replacement offers for five seconds. Keepalives do not extend the interval. An offer already made can finish normally. This optional setting leaves authentication intact.

### Sharing a paced return path

In a negotiated Volga exit, queued IP packets are scheduled per flow before framing. DNS responses and TCP control packets get early service. Connections on ports 80 and 443 get an initial head start for 6144 bytes. When the reverse TCP ACK advances, the scheduler can favor the next 24 KiB of response data, including on an established connection. This is a hint that the client sent more data. It requires no inspection of application content. A duplicate ACK cannot renew the allowance. The scheduler allows a burst of short packets, then provides turns for interactive traffic and round-robin service. A small ACK in front of an interactive reply can be selected on that reply's turn. Order within each flow is preserved.

The pre-framing queue admits up to 256 regular packets with room for an additional 96 short priority packets. The overall byte budget still applies. Under saturation the sender returns a counted queue error immediately, keeping the TCP stack free to process incoming ACKs. TCP can retransmit a dropped packet. UDP does not provide that guarantee. A redundant TCP retransmission can be combined with a matching unsent segment in the same flow. An advancing cumulative ACK may replace only a matching tail ACK. A matching client reset can retire queued packets only after address, port, session, checksum and sequence checks. No change is made to packets already framed.

For L4 exits with a single paced carrier each TCP send buffer starts at 3600 bytes. Up to four simultaneous large writes on ports 80 and 443 can temporarily use 7200 bytes each. The exit restores the base limit on return from the write. A client with a small receive window may have room for just one full segment after window scaling. For initial IPv4 SYN packets on those two ports advertising 1800–4096 bytes, the exit can lower the MSS on a private copy before passing it to the local TCP stack. It checks both checksums first. This leaves the client receive window, tunnel MTU, UDP and wire format unchanged.

The optional `--exit-tcp-web` diagnostic requires a negotiated L4 exit. It declines destination UDP port 443 using the IP stack's ICMP Port Unreachable response. Both peers need ICMP error support to receive explicit errors. Other UDP ports and TCP handling are unchanged. The default launcher keeps UDP/443 enabled.

## Volga on the exit

The native `vyandex` exit advertises MTU 1280. Negotiated Session groups target at most 1536 bytes before encryption, even with a larger batch override. A single packet can travel alone. Leave MTU and batching overrides unset for the tested defaults. The exit uses one worker and a two-record queue ahead of HTTP serialization. While waiting to send, it can group up to eight independent records within a starting budget of 4608 framed bytes before Base64 and JSON. After three accepted groups with less than 1408 bytes of room for another record, it can increase the budget to 5632 bytes, then to 7040 after three more qualifying groups. The worker always checks actual record sizes. The sender defers selecting another batch until close to the next permitted POST. Per-flow scheduling can respond to new requests while the relay waits. It estimates remaining capacity from both committed bytes and records, so compact ACK groups can share a POST. These are local budgets. The service's actual limits are unknown.

* POSTs start at least 500 ms apart. HTTP 429 pauses sending for the longer of Retry-After (seconds or HTTP date) and exponential backoff from two seconds to one minute. At most two retries reuse the same request and operation IDs, each only for a pause of at most five seconds. Longer pauses still apply to subsequent traffic. The rate recovers gradually. Allow the worker to wait.
* HTTP 413 splits a rejected group in order at whole-record boundaries. The worker reduces the grouping budget to a lower step with headroom below the refused size, or to 1536 bytes for small groups and individual refusals. It disables further growth until the transport is recreated. A single rejected record is counted as unconfirmed. Ambiguous network errors never trigger automatic replay by the worker.
* A saturated relay queue waits up to 500 ms for space before reporting a failed enqueue to the sender. Outer layers can retry. Throughput may remain low under service limits.

## Reading the counters

| Log | Meaning |
| --- | --- |
| `[EXIT-DNS]` | `sent` counts UDP questions written upstream. `replies` counts valid upstream responses handed to the tunnel. `failed` and `truncated` track errors and TC responses in TCP forwarding mode. |
| `[EXIT-QUEUE]` | Before framing. `packets` and `bytes` are current depth. `combined` counts coalesced unsent packets, `retired` is the number of queued packets removed after matching resets, `full` is the number of refused packets at the queue limits. The HTTP worker has a separate queue. |
| `[EXIT-WEB]` | TCP ports 80 and 443 across all apps. `syn` includes attempts and repeats. `opened` counts outbound connections. `first_data` counts first return data at the tunnel stack. `first_acked` observes a peer TCP acknowledgement covering that segment. `rst` counts resets in either direction, `udp443` counts UDP packets from the phone to port 443, and `all_send_errors` covers rejected sends across all ports. `phone_rst` counts resets from the phone. `phone_ack_bytes` estimates acknowledged return TCP data from observed sequence numbers, excluding repeated acknowledgements. It includes TLS traffic. `udp443_down_bytes` counts return payload bytes on unfragmented UDP/443 packets. `udp443_denied` counts rejections in diagnostic mode. `fitted_syn` counts incoming SYN packets with a lowered MSS. The bounded tracker samples at most 1024 flows and logs aggregate counts only. |
| `[EXIT-TCP]` | `opened` counts successful connections, including `dns_tcp` on port 53. `up_bytes` and `down_bytes` count bytes written to the next socket. Check `dial_fail`, `copy_fail`, `retrans` and `udp_limit` for connection errors, retransmissions and UDP flow saturation. |
| `[VOLGA-STATS]` | The first four fields cover five seconds. Bytes include overhead. `posts` counts accepted submissions and `fail` counts failed worker groups. `post_budget` is the current grouping budget in bytes. Other counters accumulate except the current `queued` depth and `last_bad_status`, the most recent HTTP rejection code, possibly already recovered. |
| `total_429`, `recovered_429` | Rejections and successful retries. Multiple rejections can belong to a single POST. |
| `total_413`, `split_413`, `unconfirmed` | Oversize responses, group splits and records lacking confirmation after delivery errors. A record can carry several IP packets. |
| `waits`, `queue_full`, `request_errors` | Enqueue waits, failed enqueue attempts and HTTP client errors. None measures end-to-end packet loss directly. |
