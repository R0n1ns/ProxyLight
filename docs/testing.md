# Тестирование, метрики и количественная верификация

## Корректность

Unit: match semantics, порядок кандидатов, config validation, sampling, token bucket, health transitions, fallback cycles, ownership буферов и счётчиков.

Integration через httptest и реальные transports: HTTP/1.1, HTTP/2/TLS, заголовки, повторяющиеся query/cookies, chunked/unknown-length body, EOF/error/early response, cancellation, timeout, неполный ответ, reload во время запросов, падение shadow.

Concurrency: `go test -race` для reload, capture Read/Close, workers, runtime retirement и shutdown. Fuzz: URL/path/query, конфигурация, пересекающиеся правила; сравнение optimized router с линейным эталоном. Soak: длительный стабильный прогон с периодическими сбоями и проверкой трендов heap/goroutines/connections.

E2E: Compose и kind; изменение Ingress/EndpointSlice, reconnect API, TLS, отсутствие прав RBAC, удаление политики. Отдельно проверить отсутствие credentials и выхода shadow в production-зависимости.

## Каталог метрик

| Метрика | Тип / смысл |
|---|---|
| `proxylight_requests_total` | Counter основных запросов |
| `proxylight_request_duration_seconds` | Histogram полного времени обработки основного запроса |
| `proxylight_inflight_requests` | Gauge активных основных запросов |
| `proxylight_upstream_errors_total` | Counter ошибок primary по ограниченным причинам |
| `proxylight_mirror_selected_total` | Counter выбранных допустимых запросов |
| `proxylight_mirror_enqueued_total` | Counter поставленных задач |
| `proxylight_mirror_dropped_total` | Counter drops с reason |
| `proxylight_mirror_completed_total` | Counter завершённых HTTP-обменов с shadow, с outcome |
| `proxylight_mirror_errors_total` | Counter transport errors и timeouts |
| `proxylight_mirror_skipped_total` | Counter исключённых до sampling запросов |
| `proxylight_mirror_body_bytes_total` | Counter реально отправленных байтов зеркального body |
| `proxylight_mirror_duration_seconds` | Histogram времени mirror; границы измерения документировать |
| `proxylight_mirror_queue_depth` | Gauge длины очереди |
| `proxylight_mirror_buffer_bytes` | Gauge удерживаемого capture/queue/in-flight бюджета |
| `proxylight_config_reload_total` | Counter попыток с outcome |
| `proxylight_config_last_success_timestamp_seconds` | Gauge времени последней успешной публикации |

Добавить стандартные process/runtime metrics для CPU, RSS, heap, GC, goroutines. Если выбранный collector не предоставляет показатель на целевой ОС, явно указать альтернативный источник контейнерных метрик.

Labels: route_id, upstream, method, status_class, reason — только ограниченные значения. Неизвестные методы группировать. Raw URL, IP, request ID, cookies и произвольные версии конфигурации не использовать как постоянно растущие labels. Частая смена route ID также требует ограничения кардинальности.

RPS = rate(requests_total). Drop rate = увеличение dropped / увеличение selected после учёта незавершённых операций. При нулевом selected доля не определена, dashboard показывает отсутствие данных. Delivery completion и application success различаются. HTTP 500 shadow — завершённый обмен, но не успешная валидация версии.

Для Grafana p99 считать histogram_quantile над rate histogram buckets, объединяя buckets до расчёта квантиля. Не усреднять готовые p99 разных инстансов. Buckets выбирать с достаточным разрешением около целевых задержек. Финальная приёмка опирается на клиентские latency samples или точные гистограммы генератора, поскольку грубые Prometheus buckets могут скрыть изменение в 5%.

## Профиль приёмки

До измерений заполнить: commit SHA, Go/compiler, ОС/kernel, CPU/RAM и container limits, сетевую топологию, версии образов, TLS/HTTP protocol, keep-alive, число соединений, состав маршрутов, regex fraction, body distribution, primary/shadow latency, ratio, workers, queue, memory budget, предлагаемую нагрузку и длительность.

Начальная гипотеза профиля: 100 маршрутов, ratio 10%, конечные тела 0–64 KiB, 50% устойчивой baseline-мощности. Это предложение для старта; точное распределение и RPS необходимо зафиксировать до оптимизации и не менять незаметно ради прохождения критерия.

Цели штатного профиля: overhead p99 <5%, drop rate <1% и отсутствие ухудшения primary error rate. Допустимый primary error rate и статистический допуск устанавливаются до прогона. Fault-сценарии имеют отдельные цели: ограниченные ресурсы, сохранение корректности primary и объяснимые mirror drops.

## Эксперименты

| Фактор | Уровни |
|---|---|
| Router | Линейный; map + trie + compiled regex |
| Правила | 10 / 100 / 1000 |
| Ratio | 0 / 1 / 10 / 50 / 100% |
| Body | 0 B / 1 KiB / 16 KiB / 64 KiB / выше лимита |
| Нагрузка | 25 / 50 / 75 / 90% baseline sustainable RPS |
| Shadow | Норма / delay / timeout / 5xx / connection failure |
| Reload | Нет / периодическое обновление |
| HTTP | HTTP/1.1 / HTTP/2 поверх TLS |

Сначала варьировать факторы отдельно, затем критические сочетания. Не требуется полное декартово произведение. Дополнительно сравнить capture без отправки и отправку без тела, чтобы локализовать overhead; эти диагностические режимы не подменяют итоговое end-to-end сравнение.

## Порядок прогона

1. Найти устойчивую baseline-мощность при соблюдении заранее выбранного latency/error SLO.
2. Зафиксировать абсолютный offered RPS для пары baseline/mirror. Не пересчитывать его от мощности каждой конфигурации отдельно.
3. Выделить генератору независимый ресурсный запас; предпочтительна отдельная машина.
4. Прогреть соединения и runtime; например, 60 секунд, затем 5 минут измерений, увеличивая длительность при редких хвостовых событиях.
5. Использовать open-loop нагрузку с фиксированной интенсивностью, например k6 constant-arrival-rate или корректно настроенную Vegeta.
6. Сделать минимум пять повторов, чередуя порядок baseline/mirror; при высокой неопределённости увеличить число повторов.
7. Сохранять achieved/offered RPS, ошибки и dropped iterations самого генератора. Насыщенный генератор делает сравнение непригодным.
8. Записать client latency, server metrics и параметры окружения. Профилировочные прогоны отделить от чистых измерений overhead.
9. При завершении дождаться/учесть незавершённые mirror задачи перед вычислением итоговых долей.

wrk полезен для дополнительных проверок throughput, но closed-loop режим не заменяет основной эксперимент с фиксированной интенсивностью. tcpdump/Wireshark применяются для диагностики протокола, pprof — CPU/heap/block/mutex; perf/strace — при необходимости на Linux.

## Расчёт

```text
overhead_p99 = (p99_mirror - p99_baseline) / p99_baseline * 100%
```

Baseline — тот же proxy, routing, логирование, метрики и стенд, только mirror выключен. Рядом с относительным overhead показывать абсолютную разницу в миллисекундах. Очень малый baseline делает относительный показатель чувствительным к шуму.

Оценить доверительный интервал по парным независимым повторам. Если анализируются зависимые во времени samples, использовать блочный bootstrap, а не считать каждый запрос независимым наблюдением. Не усреднять p99 без объяснения статистики: показывать значения повторов и выбранный способ агрегации.

Для строгого подтверждения цели верхняя граница 95% интервала overhead должна быть ниже 5%. При широкой границе результат считать неопределённым, увеличить объём данных. Низкий overhead при почти полном drop не считается выполнением цели.

## Артефакты

Каталог `bench/results/<run-id>/` должен содержать manifest окружения, конфигурацию, команду запуска, сырые данные, summaries и графики. Не хранить credentials и production request bodies.

Обязательные графики: p50/p95/p99 от RPS; overhead от ratio; throughput и allocations от числа правил; CPU/RSS от нагрузки; queue/drop при медленном shadow; latency/errors во время reload. Для каждой линии указать условия, единицы, число повторов и uncertainty.

Шаблон строки итогов: scenario, commit, offered_rps, achieved_rps, p50_ms, p95_ms, p99_ms, primary_error_rate, mirror_ratio, selected, dropped, mirror_success_rate, cpu, rss, overhead_p99, interval. До реальных прогонов значения не заполнять вымышленными числами.
