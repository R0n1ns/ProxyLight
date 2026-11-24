# proxyLight

**L7 reverse proxy и прототип Ingress Controller на Go с маршрутизацией по содержимому и асинхронным зеркалированием HTTP-трафика.**

proxyLight направляет запросы в backend-сервисы по path, заголовкам, query-параметрам и cookies, а выбранную долю трафика копирует в shadow-сервис для проверки новой версии. Основной ответ возвращает primary; ошибки shadow учитываются отдельно.

**Проект принят в VK.** Успешное завершение практического проекта «Легкий специализированный прокси» подтверждено [сертификатом VK Education](<Сертификат - Легкий специализированный прокси.pdf>).

[Возможности](#возможности) · [Архитектура](#архитектура) · [Запуск](#быстрый-запуск) · [Измерения](#проверки-и-измерения) · [Сертификат](#сертификат-vk-education)

## Задача проекта

Разработать сетевой компонент для проверки новых версий сервисов на копиях HTTP-запросов. Для этого требовалось совместить динамическую маршрутизацию, горячую конфигурацию, ограничение ресурсов mirror и количественную оценку его влияния на latency.

Проект охватывает проектирование архитектуры, реализацию reverse proxy и Kubernetes-адаптера, наблюдаемость, автоматические проверки и нагрузочные эксперименты с сохранением исходных данных.

## Возможности

| Область | Реализация |
|---|---|
| HTTP | HTTP/1.1, HTTPS и HTTP/2 поверх TLS; потоковая передача основного ответа |
| Routing | Host, method, path, headers, query, cookies; exact, segment prefix, regex и проверка наличия значения |
| Поиск маршрута | Exact map, prefix trie, заранее скомпилированные regex; линейный router для сравнения |
| Mirroring | Ratio от 0 до 100%, отдельные workers и transport, неблокирующая очередь |
| Ограничение ресурсов | Лимит тела, общий memory budget, deadlines и освобождение ресурсов при ошибках |
| Конфигурация | Строгий YAML/JSON, валидация и hot reload с сохранением рабочего snapshot при ошибке |
| Устойчивость | Round-robin, health checks, fallback, локальный rate limit и ограничение primary concurrency |
| Наблюдаемость | Prometheus, Grafana, структурированные логи и защищённая диагностика pprof |
| Kubernetes | IngressClass, Ingress, Service, EndpointSlice, ProxyPolicy CRD и обновление TLS Secrets |

**Стек:** Go 1.27 · net/http · httputil.ReverseProxy · Prometheus · Grafana · Docker Compose · Kubernetes/kind · k6 · pprof.

## Архитектура

```mermaid
flowchart LR
    File["YAML / JSON"] --> Validate["Валидация и компиляция"]
    Kube["Kubernetes list/watch"] --> Validate
    Validate --> Snapshot["Публикация snapshot"]
    Snapshot -.-> Router
    Client["HTTP / TLS клиент"] --> Router["Router и limits"]
    Router --> Proxy["Reverse proxy"]
    Proxy --> Primary["Primary backend"]
    Proxy -. "Захват выбранных запросов" .-> Capture["Bounded capture"]
    Capture --> Queue["Неблокирующая очередь"]
    Queue --> Workers["Workers и deadline"]
    Workers --> Shadow["Shadow backend"]
    Proxy -.-> Metrics["Prometheus / Grafana"]
    Workers -.-> Metrics
```

Primary и shadow используют отдельные transports. Тело захватывается по мере чтения основным transport; полная копия передаётся в очередь. Переполнение очереди или бюджета приводит к пропуску копии. Основной handler не ожидает завершения запроса в shadow.

Новое поколение конфигурации публикуется целиком. Активные запросы удерживают старый snapshot до завершения, поэтому ошибочный reload не заменяет рабочие маршруты.

Подробнее: [архитектура](docs/architecture.md), [устройство mirror](docs/mirroring.md), [формат конфигурации](docs/configuration.md).

## Быстрый запуск

Нужны Docker Engine с Linux-контейнерами и Docker Compose. Команды выполняются из корня репозитория.

```sh
docker compose up --build -d
```

Проверка primary и маршрута canary по заголовку:

```sh
curl http://localhost:8080/api/orders
curl -H "X-Release: canary" http://localhost:8080/api/orders
```

В Windows PowerShell используйте `curl.exe`. В ответах тестовых backend-сервисов поле `service` содержит `primary-v1` или `canary-v2`.

В [конфигурации стенда](configs/mirroring.yaml) включён mirror 10% для основного маршрута. Sampling вероятностный: на короткой серии запросов доля копий может отличаться от 10%.

```sh
docker compose logs --tail=30 shadow
docker compose stop shadow
curl http://localhost:8080/api/orders
docker compose start shadow
```

При остановленном shadow primary продолжает отвечать. Для проверки hot reload измените `mirror.ratio` у маршрута `primary` в `configs/mirroring.yaml`, например с `0.1` на `1.0`. Файловый source обнаруживает изменение автоматически; события видны в `docker compose logs proxy`.

| Сервис | Адрес |
|---|---|
| Proxy | http://localhost:8080 |
| Prometheus | http://localhost:9091 |
| Grafana | http://localhost:3000 |

Grafana получает datasource и dashboard **proxyLight** из файлов `deploy/grafana/`. В чистом локальном стенде первый вход выполняется через `admin` / `admin` с предложением сменить пароль. Admin API proxy доступен внутри контейнерной сети и не публикуется на хост.

Остановка и удаление стенда:

```sh
docker compose down
```

<details>
<summary>Локальный запуск без Docker</summary>

Нужен Go 1.27. Минимальная конфигурация ожидает HTTP backend на `127.0.0.1:8081`.

```sh
go mod download
go run ./cmd/proxylight -config configs/minimal.yaml -check-config
go run ./cmd/proxylight -config configs/minimal.yaml
```

</details>

## Наблюдаемость

Dashboard показывает primary RPS, p99, события mirror и зарезервированную память. Экспортируемые метрики также позволяют рассчитать p50/p95, error rate, mirror success/drop rate и наблюдать CPU, RSS и heap.

![Работающий стенд proxyLight с Grafana и метриками primary и mirror](docs/assets/grafana-demo.png)

Скриншот из демонстрации с синтетическим трафиком, сменой ratio и отказом shadow. [Dashboard JSON](deploy/grafana/dashboards/proxylight.json) хранится в репозитории.

## Проверки и измерения

Выполнены модульные и интеграционные тесты, Linux race, настоящие Compose и kind E2E. Проверяются streaming и response trailers, отмена клиента, доверенный и недоверенный TLS, HTTP/2, reload, отказ shadow, неполное тело и освобождение mirror budget при завершении.

```sh
go test ./... -timeout 180s
go vet ./...
go build ./...
```

Linux race: `go test -race ./... -timeout 180s`. Контейнерные E2E включаются отдельно по [инструкции](docs/e2e.md); обычный `go test` их пропускает. [GitHub Actions workflow](.github/workflows/go.yaml) настроен на vet, race и build.

Для оценки производительности реализованы k6-сценарии, калибровка нагрузки, чередующиеся baseline/mirror пары, CPU/heap-профили и анализ доверительных интервалов.

| Измерение | Подтверждённый результат |
|---|---|
| HTTP/2, первая полная серия | Средний overhead p99 +1,442%; 95% интервал [0,228%; 2,656%], пять пар |
| HTTP/1.1, следующая полная серия | +4,011%; интервал [−1,615%; 10,469%] — цель <5% не подтверждена |
| Финальная целевая серия | Остановлена на калибровке из-за CPU генератора; основные пары и soak не запускались |

Результаты относятся к записанным локальным профилям Docker Desktop/WSL2. Приёмка проекта в VK подтверждена сертификатом; условия и границы экспериментальных выводов приведены в [результатах измерений](docs/benchmark-results.md) и [матрице требований](docs/acceptance.md).

## Ограничения

- Mirror работает best effort: доставка каждой копии не гарантируется. Shadow не участвует в выборе основного ответа, но capture, CPU и GC имеют измеримую стоимость.
- По умолчанию разрешены GET/HEAD; другие методы включаются явно. Authorization и Cookie исключены из копии. Query и body автоматически не обезличиваются — shadow должен использовать изолированные тестовые зависимости.
- WebSocket, gRPC и request trailers не заявлены как гарантированные сценарии mirror. HTTP/2 поддерживается поверх TLS; h2c не заявлен.
- Listener и mirror runtime требуют рестарта. Reload создаёт новые transports и локальные rate-limit buckets.
- Это учебный прототип. Валидный длительный soak и подтверждение HTTP/1.1 overhead остаются отдельными задачами.

## Структура репозитория

```text
cmd/                    CLI proxy, fixtures и benchmark runner
internal/app/           Обработка запросов, snapshots, upstreams и lifecycle
internal/router/        Индексы маршрутов и линейный router для сравнения
internal/mirror/        Capture, очередь, workers и учёт памяти
internal/config/        YAML/JSON и валидация
internal/controller/    Kubernetes source
internal/observability/ Prometheus metrics
integration/e2e/        Compose и kind проверки
configs/                Примеры конфигурации
deploy/                 Kubernetes, Prometheus и Grafana
bench/                  Нагрузочные сценарии, анализ и сохранённые отчёты
scripts/                Формирование отчёта, демо и комплекта сдачи
docs/                   Архитектура, методика, результаты и иллюстрации
```

[Документация](docs/README.md) · [Kubernetes](docs/kubernetes-stage.md) · [Нагрузочная методика](docs/benchmark-stage.md) · [Результаты E2E](docs/e2e-results.md)

## Сертификат VK Education

Практический проект **«Легкий специализированный прокси» принят в VK**. Сертификат VK Education подтверждает успешное завершение работы над проектом.

**Участник:** Коробов Вадим · **Год:** 2026 · **Номер сертификата:** 947-476324.

[![Сертификат VK Education об успешном завершении практического проекта «Легкий специализированный прокси», Коробов Вадим](docs/assets/vk-certificate.png)](<Сертификат - Легкий специализированный прокси.pdf>)

[Открыть оригинал сертификата PDF](<Сертификат - Легкий специализированный прокси.pdf>)

## Лицензия

Исходный код распространяется по [MIT License](LICENSE). Сертификат VK Education приложен как подтверждение завершения проекта. Права на бренд и оформление сертификата принадлежат их правообладателям.
