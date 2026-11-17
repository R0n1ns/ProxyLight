# План этапа: Kubernetes Ingress Controller

Статус на 16 ноября 2026: Kubernetes source, Go-тесты API/reconciliation и манифесты проверены реальным kind E2E на Kubernetes 1.34.0. Пройдены RBAC/readiness, IngressClass, Exact/Prefix, EndpointSlice, ProxyPolicy, потеря API/reconnect и TLS/HTTP2 с ротацией Secret без рестарта. Автоматизация и артефакты: [E2E-инструкция](e2e.md), [результаты](e2e-results.md).

1. Выделить публикацию готовой конфигурации из файлового reload, сохранить действующий snapshot при ошибках. Добавить readiness до первой синхронизации.
2. Реализовать Kubernetes REST list/watch для IngressClass, Ingress, Service, EndpointSlice, Secret и ProxyPolicy. После обрыва пересоздавать list/watch; при 410 очищать resourceVersion через новый list. Аутентификация in-cluster: service account token и CA. Внешний доступ — явный URL API, token file и CA file.
3. Детерминированно преобразовать ресурсы своей IngressClass: именованные/числовые Service ports, ready endpoints IPv4/IPv6, Exact/Prefix, wildcard hosts и default backend. Отсутствующие endpoints дают 503, удалённые Ingress убираются.
4. Добавить same-namespace ProxyPolicy с header/query/cookie predicates и mirror service; Secrets типа kubernetes.io/tls обновляют сертификаты без рестарта.
5. Добавить ограниченный повтор reconciliation, метрики source, CRD/RBAC/Deployment/IngressClass и пример fixtures. Не записывать Ingress status, поэтому leader election не требуется.
6. Проверить перевод ресурсов, конфликты, удаления, потерю API, list/watch reconnect, invalid policy/TLS, существующий файловый режим; выполнить race/vet/build и подготовить инструкцию kind.

Адаптер использует стандартный HTTP-клиент вместо client-go: в окружении нет его локального кэша и ограничен сетевой доступ. Контракт list/watch и reconnect проверяется HTTP API fixtures. Это сохраняет воспроизводимую сборку без добавления недоступных зависимостей.

Конфликты одинакового host/path: старейший Ingress по creationTimestamp, затем namespace/name. Приоритет Kubernetes: длиннейший path, затем Exact. ImplementationSpecific трактуется как Prefix и явно документируется. Legacy ingress.class annotation не поддерживается; требуется spec.ingressClassName и соответствующая IngressClass с controller `proxylight.io/ingress-controller`.

## Реализованный интерфейс

CLI: `-source=file|kubernetes` (по умолчанию file), `-ingress-class=proxylight`, `-kube-api`, `-kube-token-file`, `-kube-ca-file`, `-kube-tls`. Последний флаг включает TLS на основном listener вместо HTTP, сертификаты берутся из Ingress Secrets. Второго публичного listener эта версия не создаёт.

Bootstrap `configs/kubernetes.yaml` содержит только static server/admin/mirror runtime. Маршруты, upstreams и файловые сертификаты при Kubernetes source запрещены. `-check-config` проверяет bootstrap, но не соединяется с API и не подтверждает RBAC/CRD.

Внутри Pod используются `KUBERNETES_SERVICE_HOST/PORT`, service account token и CA. При явно заданном API URL требуются соответствующие файлы credentials/CA либо доверенная системная CA; kubeconfig и exec-auth плагины не читаются. Разрешён только HTTPS, redirects запрещены, token перечитывается на каждом list/watch request.

Все шесть коллекций должны успешно пройти начальный list. CRD обязателен даже при отсутствии политик. Затем выполняется watch; после любого обрыва выполняется полный list и новый watch. Поддержаны pagination, bookmarks и HTTP/watch 410. Каждая коллекция имеет независимый цикл retry с ограниченным backoff и jitter. Кэши разных коллекций согласуются eventually; межресурсной транзакции Kubernetes API не предоставляет.

Readiness до первой публикации — 503, затем 200. При потере API обслуживается последняя конфигурация; readiness остаётся 200, устаревание отслеживается через метрики. Валидная конфигурация без Ingress также считается успешно синхронизированной. Ошибка TLS/policy отклоняет целый кандидат и сохраняет предыдущий snapshot. Snapshot применяется только при изменении конфигурации или сертификатов, а не resourceVersion несвязанных объектов.

Ingress resource backends и ExternalName DNS-разрешение не поддерживаются. Service backend использует готовые IP из EndpointSlice. Для отсутствующих Service/port/endpoints создаётся upstream с `allow_empty: true`: маршрут возвращает 503. Default backend имеет меньший приоритет, чем обычные маршруты. Status Ingress не записывается.

ProxyPolicy: `spec.ingressName`, необязательные `headers`, `query`, `cookies` (формат Predicate из общей конфигурации) и `mirror` с `service`, числовым `port`, `ratio`, `timeout`, `maxBodyBytes`, `allowedHeaders`, `methods`. Все условия добавляются AND ко всем маршрутам связанного Ingress. Ссылки на Service и TLS Secret разрешаются только в namespace Ingress. Несколько политик на один Ingress отклоняют кандидат. Методы mirror по умолчанию GET/HEAD, как в файловом режиме.

## Запуск в kind

Требуются установленный kind, работающий Docker Engine, kubectl и доступ к build images. Выполнять из корня репозитория. Ниже приведён ручной запуск; автоматический проверенный сценарий с временным kubeconfig и очисткой описан в [E2E-инструкции](e2e.md).

```powershell
kind create cluster --name proxylight
docker build -t proxylight:local .
kind load docker-image proxylight:local --name proxylight
kubectl apply -f deploy/kubernetes/crd.yaml
kubectl wait --for=condition=Established crd/proxypolicies.proxylight.io --timeout=60s
kubectl apply -f deploy/kubernetes/controller.yaml
kubectl apply -f deploy/kubernetes/demo.yaml
kubectl rollout status deployment/proxylight -n proxylight --timeout=120s
kubectl rollout status deployment/primary -n proxylight --timeout=120s
kubectl port-forward -n proxylight service/proxylight 8080:80
```

В другом терминале:

```powershell
curl.exe -H "Host: demo.example.test" http://localhost:8080/api/orders
kubectl logs -n proxylight deployment/shadow
kubectl scale deployment/primary -n proxylight --replicas=0
curl.exe -H "Host: demo.example.test" http://localhost:8080/api/orders
kubectl scale deployment/primary -n proxylight --replicas=1
kubectl delete ingress/demo -n proxylight
curl.exe -H "Host: demo.example.test" http://localhost:8080/api/orders
```

Ожидается primary response и shadow log, затем 503 после удаления ready endpoints, затем 404 после удаления Ingress. Дождаться обновления source между действиями. Для восстановления — `kubectl apply -f deploy/kubernetes/demo.yaml`. Удаление изолированного стенда: `kind delete cluster --name proxylight`.

TLS: создать Secret `kubectl create secret tls demo-tls -n proxylight --cert=<cert.pem> --key=<key.pem>`, добавить `spec.tls` с hosts/secretName в demo Ingress и `-kube-tls` в args Deployment. Сертификат должен соответствовать host. При TLS listener port-forward остаётся тем же, URL становится HTTPS; использовать `curl --resolve` и доверенный CA вместо отключения проверки. Замена Secret должна обновлять сертификат без рестарта.

## Проверки и метрики

`go test -race ./...`, `go vet ./...`, `go build -buildvcs=false ./cmd/...`. Tests включают strict bootstrap compatibility, initial readiness, external apply, недоступный upstream, удаление маршрута, TLS selection/rotation/rollback; API pagination, token reload, delete/error events, reconnect и suppression одинаковых snapshots; ready/IPv6 endpoints, политики и TLS host mismatch.

Метрики: `proxylight_kubernetes_errors_total{operation,resource}`, `proxylight_kubernetes_last_contact_timestamp_seconds{resource}`, `proxylight_kubernetes_last_sync_timestamp_seconds`. Last sync — время последней успешной публикации изменённого snapshot; для контроля доступности API использовать last contact всех коллекций, а не только last sync. Readiness не является индикатором свежести API.

Манифесты предоставляют read-only cluster-wide list/watch Secrets: использовать этот прототип только в доверенном тестовом кластере. Namespace-scoped source и выборочный Secret watch — дальнейшее ограничение полномочий. Значения Secrets/token не логируются. Обработка коллекций ограничена 50000 объектами, list page — 32 MiB, watch event — 4 MiB.

Реальный kind E2E подтвердил Kubernetes admission, CRD structural schema, RBAC и доступ к backend Pod IP. После этого этапа остаются нагрузочные эксперименты, отчёт и видео; длительные soak/fault-прогоны не заменяются функциональными E2E.
