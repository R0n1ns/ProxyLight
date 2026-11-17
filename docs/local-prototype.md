# Локальный прототип: реализация и запуск

Дата: 16 ноября 2026 года. Этот документ описывает фактическую реализацию; остальные документы сохраняют целевую архитектуру полного проекта.

Дополнение: Kubernetes source теперь реализован отдельно; его текущие возможности и проверки описаны в [Kubernetes-этапе](kubernetes-stage.md). Упоминания Kubernetes как оставшейся работы ниже относятся к исходной локальной поставке; открытой остаётся реальная кластерная E2E-проверка.

## Реализовано

- CLI `-config`, `-check-config`; Go 1.27, module `proxylight`.
- Strict YAML/JSON, проверка неизвестных/повторяющихся полей, ссылок, fallback-циклов и regex.
- HTTP/1.1 reverse proxy, TLS listener через `server.cert_file`/`key_file`, HTTP/2 поверх TLS; upstream TLS проверяется стандартным trust store.
- Exact/prefix/regex path, host/method/header/query/cookie; индексированный router и линейный oracle.
- Round-robin, опциональные health checks (`health_path`), два последовательных успеха/отказа для перехода, период около 2 секунд с jitter. До первой проверки endpoint считается здоровым.
- Fallback задаётся именем upstream в `upstreams.<name>.fallback`, выполняется только до отправки при отсутствии здоровых endpoints.
- Rate limit по маршруту; `server.max_inflight` по умолчанию 1024, при насыщении 503.
- Reload через проверку содержимого файла раз в секунду с 200 ms стабилизацией и через защищённый admin POST. Невалидная конфигурация не применяется. Не более восьми удерживаемых старых поколений, затем reload отклоняется до завершения старых запросов.
- Mirror с body-budget, ограниченной очередью и workers, deadline от selection, allowlist headers, без ожидания shadow и redirects. Known-length body считается полным после чтения заявленного количества байтов; unknown-length — после EOF.
- `/healthz`, `/readyz`, `/metrics`, `/reload`; JSON lifecycle-логи, Prometheus registry и Compose/Grafana provisioning.

## Быстрый запуск в Docker

Требуются работающий Docker Engine, Compose и доступ к указанным образам. Команды выполняются из корня проекта:

```powershell
docker compose config --quiet
docker compose up --build -d
curl.exe http://localhost:8080/api/orders
curl.exe -H "X-Release: canary" http://localhost:8080/api/orders
curl.exe -X POST -H "Content-Type: application/json" -d '{"order":1}' http://localhost:8080/api/orders
docker compose logs shadow
docker compose stop shadow
curl.exe http://localhost:8080/api/orders
docker compose start shadow
docker compose down
```

Конфигурация стенда монтирует весь каталог `configs` read-only, чтобы замена файла была видна контейнеру. Изменение ratio в `configs/mirroring.yaml` применяется автоматически. При ratio 0.1 отдельный запрос может не попасть в shadow; для демонстрации временно установить 1.

Prometheus: `http://localhost:9091`, Grafana: `http://localhost:3000` (первоначальные стандартные credentials образа Grafana требуют смены). Admin proxy не публикуется на host. Для ручного reload внутри доверенной сети установить `PROXYLIGHT_ADMIN_TOKEN` до запуска и передать `Authorization: Bearer <token>`. Если токен не задан, `/reload` возвращает 403. Автоматический файловый reload работает независимо.

Пример включает POST только для изолированных fixture-сервисов. В остальных конфигурациях mirror по умолчанию разрешает GET/HEAD. Authorization, Cookie, hop-by-hop и forwarded headers в shadow не передаются даже при включении в allowlist. Query/body не анонимизируются автоматически.

## Запуск без Docker

```powershell
go test ./...
go vet ./...
go test -race ./...
go build -buildvcs=false ./cmd/...
go run -buildvcs=false ./cmd/proxylight -config configs/minimal.yaml -check-config
```

Для минимального proxy запустить произвольный HTTP backend на 8081, затем proxy с той же конфигурацией без `-check-config`. Fixture слушает 8080; для его совместного локального запуска изменить proxy listen на 8082 и upstream на 8080, затем в разных терминалах запустить `go run -buildvcs=false ./cmd/fixture` и proxy.

В данном окружении зависимости получены из локального Go cache без отключения проверки контрольных сумм; каталог `.cache` исключён из репозитория. На обычной машине достаточно `go mod download`. `-buildvcs=false` используется из-за недоступных метаданных Git текущего окружения. Для `-race` на Windows требуется поддерживаемый C compiler.

## Метрики

Основные имена соответствуют спецификации. Mirror lifecycle пока экспортируется одним counter vector `proxylight_mirror_events_total{event,reason}` вместо отдельных counters для каждого события:

- event: selected, skipped, enqueued, dropped, error, completed;
- completed reason: success, http_error, body_error;
- dropped/error reason отражает лимит или отказ.

Drop rate: `sum(rate(proxylight_mirror_events_total{event="dropped"}[1m])) / sum(rate(proxylight_mirror_events_total{event="selected"}[1m]))`. При отсутствии selected доля не определена. Основные latency, requests, inflight, queue, budget, sent body bytes, reload и Go/process metrics доступны в `/metrics`. На Windows некоторые process metrics могут отсутствовать.

## Проверено и что ещё требуется

Go integration tests покрывают primary/shadow POST bodies, пустое тело, удаление credentials, недоступный shadow, неверный/успешный reload, одновременные запросы и reload, TLS/HTTP2, rate limit и admin authorization. Отдельно проверяются strict config, capture release/budget, shutdown enqueue, router oracle и benchmark 10/100/1000 правил.

Compose прошёл реальный автоматический E2E 16 ноября 2026: primary/canary, body/query, mirror и отказ shadow, Prometheus/Grafana, корректный и ошибочный reload, штатная остановка и очистка. Добавлены opt-in Go E2E и отдельный CI workflow; команды и артефакты описаны в [инструкции](e2e.md). Linux vet, race-тесты и сборка также прошли в Docker. Microbenchmark router не является end-to-end измерением overhead. Утверждение p99 overhead <5% пока не подтверждено.

Kubernetes controller и CRD реализованы; статус реального E2E указан в [Kubernetes-этапе](kubernetes-stage.md). Оставшаяся работа полного проекта: длительные нагрузочные и fault-прогоны; отчёт с графиками и видео. WebSocket, gRPC и mirror trailers не поддерживаются как гарантированные сценарии. Routing logs семплируют 1% обычных запросов и все 5xx; секретные значения и URL не выводятся. Upstream errors и mirror send duration экспортируются отдельно.

## Известные компромиссы

- Файловый source использует переносимый polling вместо OS watcher; файл следует обновлять атомарной заменой.
- Reload создаёт новые upstream transports и token buckets, а не переиспользует совместимые runtime-объекты. Активные запросы защищены ссылками, но соединения повторно прогреваются, rate buckets сбрасываются.
- Отдельного mirror RPS limiter пока нет: исходящий параллелизм ограничен workers и queue. Deadline и body budget ограничивают удерживаемую работу.
- Pprof выключен по умолчанию; `admin.pprof` включает handlers только на admin listener с обязательным Bearer-токеном. Block/mutex sampling задаются статическими параметрами и выключены в чистых измерениях.
- Символические пересечения правил разрешаются приоритетом; полная диагностика одинаковых конфликтующих предикатов ещё не реализована.
- Размер body бюджетируется консервативно по максимальному разрешённому телу. RSS включает также память HTTP/runtime и ограниченные заголовки/metadata.
- Docker images имеют version tags, но ещё не закреплены digest. Compose предназначен для локального синтетического стенда.
