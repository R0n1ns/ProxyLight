# Архитектура

Фактические модули и компромиссы проверены 17 ноября 2026 года. Публикация snapshot выполняется под mutex; слово atomic обозначает целостную смену поколения, а не использование atomic.Pointer. Матрица доказательств: [приёмка](acceptance.md).

## Общая модель

Один бинарный файл содержит data plane и control plane. Data plane обрабатывает запросы; control plane читает конфигурацию, валидирует и публикует snapshot. Разделение логическое: микросервисы для прототипа не требуются.

```text
YAML/JSON ──┐
            ├─> Source -> Validate -> Compile -> atomic Snapshot
Kubernetes ─┘                                     |
                                                  v
Client -> HTTP/TLS -> Router -> Limits -> ReverseProxy -> Primary
                        |                    |
                        |              bounded capture
                        v                    |
                    Mirror policy <──────────┘
                        |
                 nonblocking queue -> Workers -> Shadow

             Metrics / Logs / Admin / Health
```

Режимы источника `file` и `kubernetes` взаимоисключающие. Правила слияния нескольких источников не входят в первую версию.

## Модули

| Пакет | Ответственность |
|---|---|
| `internal/app` | Создание зависимостей и lifecycle |
| `internal/config` | DTO, YAML/JSON, валидация и компиляция snapshot |
| `internal/app` | Polling файла, стабилизация, запуск reload |
| `internal/controller/kubernetes` | REST list/watch, reconciliation и перевод ресурсов во внутреннюю модель |
| `internal/router` | Индексы кандидатов и проверка условий |
| `internal/app` | ReverseProxy, Rewrite, основной ответ, ошибки |
| `internal/app` | Endpoints, transports, балансировка и health checks |
| `internal/mirror` | Sampling, capture, ownership, очередь и workers |
| `internal/app` | Fallback, разрешённые методы и ограничения |
| `internal/app` | Локальный token bucket |
| `internal/observability` | Метрики, структурированные логи, измерения |
| `internal/app` | Health/readiness/reload и закрытая диагностика |

Интерфейсы вводятся на границах источников конфигурации, transport и тестируемого времени. Не требуется интерфейс для каждой структуры.

## Модель I/O

Основа: `net/http.Server`, `httputil.ReverseProxy`, переиспользуемые `http.Transport`, goroutines и `context.Context`. Сетевой poller предоставляет runtime Go. Самостоятельная реализация epoll/io_uring/event loop не оправдана для данного объёма проекта.

Проверенный toolchain — Go 1.27.0. HTTP/2 поверх TLS проверен в обоих направлениях; h2c не заявлен.

Primary и shadow имеют отдельные transports. Их не создают на каждый запрос. Задать dial, TLS handshake, response header, idle и connection limits. Универсальный жёсткий timeout всего primary-ответа нельзя бездумно применять к потоковым ответам; политики для конечных ответов и streaming должны различаться.

## Обработка запроса

1. Server разбирает HTTP и ограничивает размер/время чтения заголовков.
2. Handler один раз загружает snapshot и удерживает его ресурсы.
3. Router получает кандидатов и проверяет условия в установленном порядке.
4. Rate limiter допускает запрос или возвращает 429.
5. Upstream выбирает здоровый endpoint либо разрешённый fallback.
6. Mirror policy проверяет пригодность и sampling; при необходимости резервирует capture budget.
7. ReverseProxy отправляет основной запрос. Capture читает только вместе с основным transport.
8. После полного захвата создаётся самостоятельная зеркальная задача.
9. Неблокирующая постановка либо передаёт владение очереди, либо освобождает память.
10. Основной ответ передаётся клиенту; mirror выполняется независимо.
11. Фиксируются отдельные результаты primary и shadow; ресурсы освобождаются после фактического завершения их использования.

Порядок завершения primary и shadow не гарантируется. Worker не должен обращаться к исходному Request или ResponseWriter.

## Router

Exact path индексируется map списков кандидатов; prefix — сегментным trie; regex заранее компилируются. Host проверяется в правиле, отдельного host-индекса нет. Header/query/cookie применяются к кандидатам. Сложность regex-поиска зависит от количества оставшихся выражений, поэтому их количество и длина ограничиваются.

Приоритет: больший `priority`, затем exact/prefix/regex, затем более длинный prefix, затем лексикографический `route_id`. Сначала применяется глобальный приоритет, а не порядок обхода индексов. Несовпадение дополнительных условий exact-кандидата не должно прекращать поиск prefix/regex-кандидатов.

Начать с линейного эталонного router. Оптимизированную реализацию сравнивать с ним на одинаковых и случайно сгенерированных наборах. Query/cookies разбирать лениво и не более одного раза за запрос.

## Snapshot и изменяемое состояние

Snapshot содержит неизменяемые маршруты, ссылки на upstream runtime и compiled policies. Health state, счётчики round-robin и token buckets изменяемы отдельно и имеют свою синхронизацию. Неизменяемость snapshot не означает отсутствия синхронизации в этих объектах.

Каждое новое поколение создаёт новые transports и token buckets; повторного использования совместимых runtime-объектов между поколениями нет. Для удалённых ресурсов необходим учёт активных пользователей, включая mirror tasks. После retirement закрываются idle connections и прекращаются health checks; активные запросы не обрываются. Число и память удерживаемых поколений ограничиваются политикой admission reload, без принудительного разрушения работающих запросов.

## HTTP-корректность

Использовать `ReverseProxy.Rewrite`; определить политику Host и Forwarded отдельно для primary и shadow. Внешним `X-Forwarded-*` нельзя доверять без списка доверенных proxy. Согласовать интерпретацию RawPath/Path/RawQuery между router и backend, не вводить скрытого повторного decoding.

Проверять hop-by-hop headers, повторяющиеся headers/query, trailers, отмену, chunked bodies и ранний ответ backend. Middleware измерений не должен ломать возможности ResponseWriter, необходимые streaming и Upgrade.

## Отказы

| Ситуация | Реакция |
|---|---|
| Маршрут отсутствует | 404 или явно настроенный default backend |
| Rate limit превышен | 429 |
| Все endpoints нездоровы | Разрешённый fallback до отправки либо 503 |
| Ошибка соединения primary | 502 |
| Timeout primary до начала ответа | 504 |
| Ошибка после начала ответа | Прервать поток; уже отправленный статус не менять |
| Shadow недоступен | Только shadow error/drop |
| Некорректный reload | Сохранить последний рабочий snapshot |

Автоматический повтор основной операции после неоднозначной сетевой ошибки отключён: backend мог выполнить запрос. Health checks работают в фоне, имеют jitter, timeout и пороги healthy/unhealthy. Fallback-граф должен быть ацикличным и явно разрешённым конфигурацией.

Rate limit локальный по маршруту, token bucket. Несколько реплик имеют независимые buckets. Не использовать неограниченную map клиентов.

Shutdown: readiness снимается, приём новых запросов прекращается, текущие завершаются в пределах grace period, mirror получает ограниченный drain, оставшиеся задачи отменяются и освобождают ресурсы. Upgrade-соединения при их реализации учитывать отдельно от обычного Server.Shutdown.

## Kubernetes

Наблюдать за IngressClass, Ingress, Service, EndpointSlice и TLS Secret при TLS termination. Обрабатывать только свою IngressClass. Через Service разрешать backend port, через EndpointSlice получать готовые endpoints. Удаления и изменение готовности должны попадать в reconciliation.

Внутренняя модель та же, что для файла. Правила Ingress Exact/Prefix переводятся с сохранением Kubernetes-семантики; конфликтующие ресурсы разрешаются документированно, а не случайным порядком событий.

Header/query/cookie и mirror описываются небольшим CRD `ProxyPolicy`, привязанным к Ingress в том же namespace. У CRD нужны версия, OpenAPI-схема и валидация ссылок. Межпространственные ссылки по умолчанию запрещены.

Минимальный RBAC: list/watch/get нужных ресурсов. Права записи status добавляются отдельно; при нескольких репликах нужен единственный status-writer либо согласованная схема обновления. После reconnect выполняется сверка состояния. При недоступности API сохраняется рабочий snapshot, при этом метрики показывают устаревание.

## Планируемое дерево

```text
cmd/proxylight/main.go
internal/{app,config,controller,router,proxy,upstream,mirror,policy,ratelimit,observability,admin}/
configs/{minimal.yaml,mirroring.yaml}
deploy/{compose,kubernetes,prometheus,grafana}/
test/{integration,e2e,fixtures}/
bench/{routing,load,results}/
docs/
Dockerfile
compose.yaml
go.mod
README.md
```

Дерево описывает будущую реализацию; наличие документации не означает наличие перечисленных компонентов.
