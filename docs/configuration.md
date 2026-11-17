# Конфигурация и горячая перезагрузка

## Статус формата

Формат реализован в internal/config. YAML и JSON преобразуются в одну DTO-модель; неизвестные и повторяющиеся поля отклоняются. Рабочие примеры находятся в configs/. Пример ниже иллюстрирует схему; адреса orders являются условными и должны разрешаться в вашей сети.

```yaml
version: 1
server:
  listen: ":8080"
  read_header_timeout: 5s
  idle_timeout: 60s
  max_header_bytes: 32768
admin:
  listen: "127.0.0.1:9090"
upstreams:
  orders:
    endpoints:
      - "http://orders-v1:8080"
    response_header_timeout: 2s
  orders-shadow:
    endpoints:
      - "http://orders-shadow:8080"
mirror_runtime:
  workers: 16
  queue_capacity: 256
  memory_budget_bytes: 33554432
routes:
  - id: orders-api
    priority: 100
    match:
      host: "api.example.test"
      path:
        type: prefix
        value: "/api/orders"
      methods: [GET, HEAD]
    upstream: orders
    rate_limit:
      rps: 1000
      burst: 200
    mirror:
      enabled: true
      upstream: orders-shadow
      ratio: 0.10
      timeout: 500ms
      max_body_bytes: 65536
      allowed_headers: [Accept, Content-Type, X-Request-ID]
fallback:
  status: 404
```

Для JSON duration также задаётся строкой, размер — целым числом байтов, ratio — числом от 0 до 1. Не полагаться на неоднозначные преобразования типов YAML.

## Условия

Условия внутри match объединяются AND. OR выражается несколькими маршрутами. Формат дополнительных условий:

```yaml
headers:
  - name: X-Release
    type: exact
    value: canary
query:
  - name: region
    type: exact
    value: eu
cookies:
  - name: experiment
    type: exact
    value: enabled
```

Эти поля располагаются внутри `match`. Для value-предикатов поддерживаются exact/prefix/regex/present; `present` не требует value. Отсутствие и пустая строка различаются. Header names регистронезависимы, значения по умолчанию регистрозависимы. Cookie names и query keys регистрозависимы. Повторяющиеся header/query значения сопоставляются по правилу «хотя бы одно значение», без произвольного объединения запятой. Для cookie-предиката требуется ровно один cookie с данным именем; дубликат не совпадает.

Host нормализуется по регистру и порту согласованно с выбранной HTTP-семантикой. Prefix path сегментный: `/api` совпадает с `/api` и `/api/orders`, но не с `/apix`. Regex path в первой версии сопоставляется со всем выбранным представлением пути; компилятор обеспечивает закрепление границ. Trailing slash и percent-encoding должны покрываться тестами. Исходный URL не переписывается скрыто.

Приоритет: priority по убыванию → exact/prefix/regex → длина prefix по убыванию → route ID лексикографически. Для Ingress используются правила Kubernetes, явно отображённые адаптером во внутреннюю модель.

## Валидация

Проверять версию схемы, неизвестные и повторяющиеся поля, уникальность route ID, наличие upstream-ссылок, схемы URL http/https, порт, отсутствие credentials внутри URL, диапазон ratio, положительные таймауты и лимиты, компиляцию и ограничения regex. Запретить циклы fallback и опасные межпространственные ссылки Kubernetes.

Повторяющиеся route ID отклоняются. Полная диагностика одинаковых и пересекающихся предикатов не реализована: они разрешаются детерминированным приоритетом.

Ошибка содержит путь поля и понятную причину, но не выводит секретное значение. При холодном старте невалидная конфигурация запрещает readiness и запуск обработки трафика. При reload сохраняется рабочая версия.

## Алгоритм reload

1. Прочитать целый файл с ограничением размера.
2. Разобрать, проверить схему и ссылки.
3. Скомпилировать индексы и regex вне request path.
4. Подготовить runtime-ресурсы без воздействия на активный snapshot.
5. Проверить, что результат не устарел относительно более нового reload.
6. Атомарно опубликовать snapshot и обновить метрики версии/времени.
7. Retire старые ресурсы после ухода всех пользователей, включая mirror.

Reload сериализуется либо получает монотонные поколения. Одной атомарной смены указателя недостаточно для безопасного закрытия transports.

Файл рекомендуется обновлять атомарной заменой. Реализован polling содержимого раз в секунду с 200 ms стабилизации, а не OS watcher. Частично записанный файл не должен становиться активной конфигурацией. Дополнительный закрытый admin endpoint позволяет инициировать reload вручную.

## Горячие и статические поля

Горячие: маршруты, endpoints, mirror ratio/enabled/allowlist, policy и параметры маршрутов в пределах доступных runtime-лимитов. Статические для первой версии: listener addresses, число workers, вместимость очереди и общий allocator budget. Изменение статических полей отклоняется целиком с указанием необходимости рестарта.

Kubernetes TLS Secrets обновляются через snapshot и GetCertificate без рестарта; это проверено kind E2E. Сертификаты файлового listener заданы статическими cert_file/key_file и требуют отдельного рестарта.

Admin закрыт от публичного доступа. В Compose loopback внутри контейнера недоступен соседнему Prometheus: для стенда admin может слушать контейнерный интерфейс в закрытой сети без публичного publish; reload и pprof при этом защищаются отдельно либо выносятся на отдельный listener.

## Реализованные диагностические поля этапа 10

`server.router_mode` принимает `indexed` (по умолчанию) или `linear`; поле статическое. Линейный вариант использует тот же скомпилированный набор правил и нужен для воспроизводимого сравнения matcher.

```yaml
server:
  router_mode: indexed
admin:
  token_env: PROXYLIGHT_ADMIN_TOKEN
  pprof: false
  block_profile_rate: 0
  mutex_profile_fraction: 0
```

`admin.pprof` по умолчанию выключен. При включении приложение требует непустой токен из `token_env`; все GET `/debug/pprof/*` доступны только через admin mux с `Authorization: Bearer <token>`. Основной listener диагностические handlers не обслуживает. Block profile rate задаётся в единицах runtime.SetBlockProfileRate, mutex fraction — runtime.SetMutexProfileFraction; значения неотрицательны, ноль выключает сбор. Ненулевые sampling rates без `pprof: true` отклоняются. Все три параметра статические, диагностические прогоны отделяются от чистых измерений overhead.
