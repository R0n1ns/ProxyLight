# proxyLight

Проект прототипа L7 Ingress Controller на Go: маршрутизация по содержимому HTTP-запросов, асинхронное зеркалирование трафика, горячая конфигурация и количественная проверка производительности.

Текущий статус: реализованы локальный прототип и Kubernetes source: HTTP reverse proxy, content routing, YAML/JSON, reload, bounded mirror, rate limiting, health checks, Prometheus, Ingress/EndpointSlice reconciliation и TLS Secrets. Реальные Compose/kind E2E и Linux race-проверка пройдены. Серия из 136 нагрузочных сценариев завершена; HTTP/2 прошёл критерий overhead в локальном профиле. Валидная приёмка HTTP/1.1, повторные измерения на стабильном стенде и материалы сдачи остаются открытыми.

Начать работу следует с [оглавления документации](docs/README.md) и [плана разработки](docs/development-plan.md).

Инструкция запуска и фактические ограничения: [локальный прототип](docs/local-prototype.md). Исходное задание находится в файле `task`. Module: `proxylight`, Go: 1.27.

Kubernetes: [план, запуск и проверка](docs/kubernetes-stage.md).

Автоматическая проверка настоящих стендов: [Compose и kind E2E](docs/e2e.md).

Нагрузочные измерения и профили: [этап 10](docs/benchmark-stage.md), [результаты серии](docs/benchmark-results.md). HTTP/2 прошёл локальный критерий overhead; приёмка HTTP/1.1 и валидный soak остаются открытыми.

```powershell
go test ./...
go run -buildvcs=false ./cmd/proxylight -config configs/minimal.yaml -check-config
go run -buildvcs=false ./cmd/proxylight -config configs/minimal.yaml
```

Минимальная конфигурация ожидает backend на `127.0.0.1:8081`. Полный стенд: `docker compose up --build`.

Финальная подготовка: [матрица F01–F11 и результаты целевой приёмки](docs/acceptance.md). Серия 20261117T160449Z остановлена на калибровке из-за CPU генератора; новые пары и soak не запускались. Локальный комплект сдачи формируется в `delivery/`.
