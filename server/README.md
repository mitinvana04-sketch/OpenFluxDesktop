# Standalone OpenFlux L4 exit · DNS and Volga

A phone may send DNS packets to a private resolver that only works on its original network. The L4 exit normally dials that same address from the server. With this build the operator can map **an explicit list of private IPv4 addresses on UDP/TCP port 53** to one reachable DNS server. The client still sees replies from the original endpoint.

## Build from this fork

Use Git, Bash (Git Bash on Windows), tar and Go matching the version in `OpenFlux/go.mod` or newer. From the repository root run

```bash
git submodule update --init OpenFlux
bash scripts/build-exit.sh windows amd64
```

The script exports the pinned commit into a temporary directory, applies `server/core.patch`, copies the Go files, runs local DNS, HTTPS and relay tests and writes `build/server/openflux-exit-windows-amd64.exe`. It leaves both submodules alone. Use `linux amd64` to build for a Linux host. The standard desktop build and upstream downloads do not include this option.

## Volga on the exit

The native `vyandex` exit in this standalone build declares a tunnel MTU of 1280 bytes. With `--negotiate`, the Session uses a 1536-byte budget when grouping packets. The relay uses one worker per exit transport and queues up to 64 records. It groups up to eight small records in one HTTP POST if they fit within 1536 bytes including the length fields. Small packets can still share a record. The phone retains its own MTU. No physical adapter settings change.

These defaults reduce the risk of HTTP 413 at the cost of more requests per byte. A single oversized packet can still go alone. The HTTP body includes additional encoding and metadata. The 1536-byte budget does not guarantee a given HTTP size. The test ceiling of 4096 bytes is synthetic. A 413 reports the serialized body size and record count. Existing `OPENFLUX_BATCH_BYTES` and `OPENFLUX_TUNNEL_MTU` settings take precedence. Clear custom overrides to use the defaults.

Outgoing relay requests start at least 250 ms apart. This local limit trades throughput for fewer requests, and does not guarantee a service quota. An HTTP 429 pauses the queue. The exit honors `Retry-After` in seconds or HTTP date form and uses exponential backoff from two seconds to one minute as a minimum. A longer server-specified delay takes precedence. An explicitly rejected POST is retried once with the same operation IDs only for a pause of at most five seconds. Network timeouts and 413 responses are never replayed by this policy. After a successful request the send rate recovers gradually. The Android app and its own outgoing requests are unchanged.

Look for `[VOLGA] exit profile` at startup. When a running tunnel changes MTU it logs `[TUNNEL] MTU`. The client and exit still need the same document, matching keys and valid access to the document. Reconnect the phone after restarting the exit.

## Competing sessions

One negotiated exit serves a single client at a time. If the log repeatedly says `a new client took over the session`, close extra instances using the profile. A reconnect can also produce this message. Give simultaneous clients separate exits, documents and keys.

With `--role=exit --negotiate`, optionally add `--exit-protect-active` to defer new replacement offers while the current client is sending IPv4 data. Each accepted IPv4 packet extends this interval to five seconds. Keepalives, rejected packets and outgoing traffic do not extend it. A handshake already offered can finish normally. After stopping an active client, allow five seconds before reconnecting. The default stays off. This option does not change peer authentication, prevent a replacement during idle time or enable multiple simultaneous clients.

## Configure DNS on an exit

1. Check the DNS address in the client log and confirm unanswered requests to that address on the exit. Check the intended resolver from the exit host with `nslookup example.org 192.168.1.1`. Substitute your own trusted resolver. It will receive the mapped queries.
2. Stop the old exit. Use the new executable with the same profile settings and add one argument as in the example below. The address before the comma is the original destination. The address after it is the resolver reachable from the exit. All addresses below are examples.

   ```text
   --exit-dns-map=10.1.2.3,192.168.1.1
   ```

   If the phone uses different DNS addresses across networks, join only those observed addresses with `+`. The same process can then serve both. A different private resolver stays on its normal route and logs an occasional `[EXIT-DNS] unmapped private resolver` notice. The exit never adds it automatically.

   ```text
   --exit-dns-map=10.1.2.3+192.168.3.2,192.168.1.1
   ```

3. If mapped UDP requests keep going unanswered, test the chosen resolver over TCP from the exit host. On Windows, use `Resolve-DnsName example.org -Server 192.168.1.1 -TcpOnly -DnsOnly`. If it works, add `--exit-dns-tcp` alongside `--exit-dns-map`. The client continues to use UDP. The exit sends each mapped UDP question in a separate DNS-over-TCP exchange on port 53. DNS on this hop is unencrypted. Only use a resolver you trust. No alternate provider is selected automatically.
4. Check for `udp-via-tcp=true` when TCP forwarding is enabled. In `[EXIT-DNS] mapped UDP`, `sent` counts questions written upstream and `replies` counts responses written back to the tunnel. In TCP forwarding mode, `failed` counts local errors and `truncated` counts replies with the TC bit. Outbound TCP exchanges have a three-second budget. Errors return SERVFAIL for valid queries. Replies above the UDP limit (512 bytes by default, up to 1232 with EDNS) set TC so the client can retry over TCP. Verify an actual page load. Keep debug logs private.
5. The native Volga exit shows `sent_bytes` and `recv_bytes` for each five-second interval without `-dd`. The counters refer to relay traffic, including protocol overhead. With detailed debugging the rates are rounded down to whole KB/s. The statistics line shows failed submissions over the last five seconds in `fail`. It also gives the cumulative HTTP 413 count and HTTP client errors. In detailed mode a previous HTTP status can remain visible after recovery. Compare successive values of `total_429`, `recovered_429` and `queue_full` for rate limits, successful retries and full-queue events. A recovered 429 adds to the first two counters without counting as a failed submission.
6. Omit `--exit-dns-tcp` to restore UDP forwarding. To disable the mapping entirely, omit both flags. Review the list before the comma if the phone starts using another private resolver.

The option requires `--role=exit --mode=l4`. Without this option, DNS destination mapping stays off. Other destinations, DNS over TLS/HTTPS and the host’s DNS settings are unaffected by the mapping. The existing upstream proxy policy and OS routes still apply. A VPN on the exit host can change resolver reachability.

## Запуск в Windows

Сборка из корня репозитория в Git Bash описана выше. Скопируй `openflux-exit-windows-amd64.exe` в папку старого сервера. Останови старый процесс. В своей команде PowerShell замени имя программы и добавь аргумент `--exit-dns-map=10.1.2.3,192.168.1.1`. Подставь свои адреса из журнала телефона и из проверки DNS на сервере. Сохрани ключ и ссылку действующего профиля.

При смене сети телефон может использовать другой DNS. Чтобы обслуживать обе сети без перезапуска, перечисли нужные частные адреса через `+` до запятой. После запятой оставь один адрес выбранного резолвера. Пример для двух сетей — `--exit-dns-map=10.1.2.3+192.168.3.2,192.168.1.1`. Перенаправление применяется только к указанным адресам на порту 53. Для другого частного адреса появится предупреждение `unmapped private resolver`, его маршрут сохранится.

Для `--transport=vyandex --negotiate` сервер автоматически предлагает MTU 1280 и ограничивает размер группы пакетов до 1536 байт. Volga объединяет до восьми небольших записей, если они помещаются в 1536 байт с учётом полей длины. Запросы к сервису выполняются по одному, с интервалом от 250 мс. Это ограничивает скорость, особенно на больших страницах. Точный предел сервиса неизвестен. При HTTP 413 журнал покажет размер запроса. Для ссылки на документ можно использовать `--url-file=.\document.txt`. Сохрани в этом файле ссылку из профиля без кавычек, в кодировке UTF-8.

При HTTP 429 сервер выдерживает паузу `Retry-After`. При последовательных отказах минимальная пауза увеличивается с 2 до 60 секунд. Если сервис указал более долгую паузу, она сохраняется. При паузе не больше 5 секунд сервер один раз повторяет явно отклонённый запрос. При сетевой ошибке или HTTP 413 повтора нет. Поле `total_429` считает отказы, `recovered_429` — успешные повторы, `queue_full` — попытки отправить запись в заполненную очередь. Сравни значения за несколько интервалов. Не перезапускай процесс во время паузы.

Если `sent` растёт, а `replies` остаётся нулевым, проверь выбранный DNS по TCP командой `Resolve-DnsName example.org -Server 192.168.1.1 -TcpOnly -DnsOnly`. Замени адрес на свой. Если ответ приходит, добавь к команде сервера `--exit-dns-tcp` вместе с `--exit-dns-map`. Телефон продолжит отправлять запросы по UDP, а сервер передаст их по TCP на порт 53 выбранного DNS. Этот участок не шифруется. Выбранный сервер DNS видит запрашиваемые имена. Автоматического переключения на другого провайдера нет.

При запуске проверь строки `[VOLGA] exit profile` и `udp-via-tcp=true`. В строке `[EXIT-DNS] mapped UDP` поля `sent` и `replies` показывают число запросов к выбранному DNS и ответов, переданных обратно в стек туннеля. Рост `replies` сам по себе не подтверждает доставку на телефон. В режиме TCP поле `failed` учитывает локальные ошибки, а `truncated` — ответы, которые клиент может повторно запросить по TCP. По умолчанию в строке `[VOLGA-STATS]` поля `sent_bytes`, `recv_bytes` и `fail` относятся к последним пяти секундам. Учтены и служебные данные. Поля `total_413` и `request_errors` накапливаются с запуска. В подробном журнале (`-dd`) показаны округлённые скорости и последний неожиданный код HTTP в `last_bad_status`.

Не публикуй полный журнал, в нём могут быть ссылки на документы. Для отката запусти прежнюю команду. Если приложение сменит DNS после переключения сети, проверь список перед запятой в параметре. Изменения системных маршрутов, DNS Windows и настроек телефона не требуются.
