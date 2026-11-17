# Проверка Compose и Kubernetes

E2E-набор запускает настоящий стенд и проверяет HTTP-ответы, метрики и изменения Kubernetes-ресурсов. Он не является нагрузочным экспериментом и не подтверждает целевой overhead p99.

## Требования и запуск

Нужны Go 1.27, Docker Engine с Linux-контейнерами, Compose, kubectl и доступ к реестрам образов. Для запуска kind нужны свободные ресурсы Docker Desktop; проверки используют отдельные имена ресурсов и временный kubeconfig, не меняя текущий Kubernetes context.

Из корня репозитория, PowerShell:

```powershell
go run ./cmd/e2e-tools
docker build -t proxylight:e2e .
$env:PROXYLIGHT_E2E = '1'
$env:PROXYLIGHT_E2E_SKIP_BUILD = '1'
go test -v -count=1 -timeout=25m ./integration/e2e
Remove-Item Env:PROXYLIGHT_E2E
Remove-Item Env:PROXYLIGHT_E2E_SKIP_BUILD
```

Linux:

```sh
go run ./cmd/e2e-tools
docker build -t proxylight:e2e .
PROXYLIGHT_E2E=1 PROXYLIGHT_E2E_SKIP_BUILD=1 go test -v -count=1 -timeout=25m ./integration/e2e
```

Без `PROXYLIGHT_E2E=1` тесты пропускаются. Без `PROXYLIGHT_E2E_SKIP_BUILD=1` каждый набор самостоятельно собирает образ. Для отдельного набора добавить `-run '^TestCompose$'` или `-run '^TestKind$'`.

`cmd/e2e-tools` устанавливает kind v0.30.0 в `.cache/tools`, проверяя закреплённый SHA256. Поддержаны Windows/Linux amd64; существующий бинарник также проверяется. Источник бинарников и контрольных сумм — [официальный релиз kind](https://github.com/kubernetes-sigs/kind/releases/tag/v0.30.0). Стандартный node image закреплён на Kubernetes 1.34.0 с digest этого релиза. `PROXYLIGHT_E2E_NODE_IMAGE` позволяет явно выбрать другой образ; значение записывается в результат. Такая замена требует самостоятельной проверки совместимости.

## Сценарии

Compose: основной/canary маршруты, POST body и повторяющиеся query-параметры, mirror ratio 1, получение запроса shadow, успешные и ошибочные mirror counters, работа primary при выключенном shadow, Prometheus scrape, Grafana dashboard/datasource, корректный и ошибочный файловый reload, штатная остановка процессов. В E2E временная БД Grafana размещена в tmpfs; её готовность ожидается до пяти минут. Рабочий Compose-файл этим не изменяется.

Kubernetes: принятие CRD, начальный отказ RBAC и восстановление readiness, фильтрация IngressClass, Exact/Prefix, именованный Service port, изменение EndpointSlice через scale primary, применение и удаление ProxyPolicy, ошибки admission и regex, сохранение snapshot при потере API, reconciliation после reconnect, обновление/удаление Ingress, проверяемый TLS/HTTP2 и ротация Secret без рестарта.

Потеря API имитируется только в созданном kind-кластере: адресное правило `iptables` блокирует TCP от PodIP контроллера к API endpoint. Остальной трафик, включая primary и соединение kubectl, продолжает работать. Правило удаляется через defer, включая завершение сценария с ошибкой. Для холодного Docker Desktop ожидание готовности control plane kubeadm увеличено до восьми минут через kubeadmConfigPatches; обход проверки готовности не используется.

## Результаты и очистка

Каждый набор сохраняет `.cache/e2e/<run-id>/`: manifest с базовым commit, состоянием рабочего дерева и SHA256 файлов исходников, версии Docker/Kubernetes, image ID, команды и их вывод, метрики и итоговый `result.json`. Отпечаток исходников исключает скрытые каталоги, бинарники и результаты измерений; он дополняет commit для незакоммиченного кода.

Тесты собирают диагностику и удаляют свои Compose-контейнеры, volumes, kind-кластер и фоновые port-forward процессы. Отсутствие оставшихся контейнеров проверяется. Временные конфигурации, kubeconfig и тестовые TLS-материалы находятся в `work` и удаляются; CI дополнительно исключает этот каталог из загрузки артефактов. Kubernetes Secrets в диагностику не экспортируются.

Если процесс тестов был принудительно завершён извне, автоматическая очистка может не выполниться. Имена созданных ресурсов и команды находятся в соответствующем каталоге запуска; удалять следует только ресурсы этого run-id.

CI: `.github/workflows/e2e.yaml`, ручной запуск либо pull request с изменениями приложения/стенда. Workflow выполняет Linux vet/race/build и сохраняет диагностику даже при ошибке. Обычный Go workflow проверяет форматирование также в `integration`.

Фактические результаты принятых прогонов: [результаты E2E](e2e-results.md). Статус Kubernetes-функций указан в [Kubernetes-этапе](kubernetes-stage.md).
