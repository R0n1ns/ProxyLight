# Финальная приёмка proxyLight

## Запуск и доказательства

Проверки: `go test ./... -timeout 180s`, `go vet ./...`, `go build ./...`, `python -m unittest discover -s bench -p test_analyze.py`. Linux: `go test -race -count=1 -timeout 180s ./...`. Обычный go test пропускает Compose/kind: включать E2E по [инструкции](e2e.md).

Целевая серия: собрать `docker build -t proxylight:bench .`, затем `go run ./cmd/bench -suite acceptance -build=false`. При изменении исполняемого кода добавить `-application-changed`: пять новых пар HTTP/2, пять fault-сценариев и reload. В этой работе образ совпал с предыдущим измеренным: `sha256:52730df69e68a04ec3b711fbb6967a2a9cbae30712bc73e4e649dcbef41653fa`. Старые результаты остаются отдельным свидетельством.

Генератор acceptance: CPU set 2,3,7, квота 3 CPU, RAM 3 GiB; CPU строго ниже 240%. Остальные режимы: 2 CPU, порог 160%. План: новая калибровка H1, 10 минут preflight при mirror 10%, десять чередующихся пар с 60 s прогрева и 300 s измерений, часовой soak. До и после soak — 3 минуты покоя и GC. RPS равен половине новой мощности. Preflight проверяет также raw data. Его отказ прекращает серию с сохранением причины и очисткой стенда. После начала пар ошибки сценариев сохраняются, оставшийся план продолжается; отмена прерывает работу.

Manifest: planned_scenarios (RPS=0 означает capacity/2), expected_pairs, квота/CPU set, правила адаптивной калибровки, commit, image ID, SHA-256 исходников и генератора. `-resume <directory>` требует совпадения suite, плана, исходников, входного скрипта и image ID. Калибровочные точки адаптивны и сохраняются отдельно. Во время серии нельзя менять исходники и сценарии.

Анализ: `python bench/analyze.py <directory>`. Старые manifests требуют пять пар на протокол. Дубликаты, отсутствующие и невалидные пары, незавершённый план и `--skip-raw` не дают pass. Незапланированный протокол: not_measured. Серии не объединяются. Завершение, качество измерений и performance target отражены отдельно.

## Матрица требований

| Требование | Реализация | Конкретные тесты | Подтверждение | Ограничение |
|---|---|---|---|---|
| F01 HTTP TLS HTTP2 | app/upstream, ReverseProxy | TestConcurrentReloadAndHTTP2, TestHTTP2UpstreamTrust, TestHTTP2EmptyBodyMirrorCompletes, TestStreamingFlushAndResponseTrailer | Windows и Linux race PASS | TLS использует системные CA; fixture trust только в тесте |
| F02 matching | internal/router | TestIndexedEqualsLinear, FuzzRouter | PASS seed corpus | Длительный fuzz отдельно |
| F03 exact prefix regex presence | internal/router | TestIndexedEqualsLinear | PASS | Контракт нормализации в configuration.md |
| F04 round-robin health | app/upstream | TestUpstreamRoundRobinHealthRecovery | Windows и Linux race PASS | Две проверки отказа/восстановления, интервал 2–2,4 s |
| F05 sampling mirror | prepareMirror, Pool | TestProxyMirrorReload, TestSlowShadowDoesNotBlockResponse | PASS | Best effort; статистические критерии отдельно |
| F06 budgets limits | Capture, Pool | TestCapture, TestIncompleteAndEarlyResponseReleaseMirrorBudget, TestShutdownWithActiveAndFullQueue | Windows и Linux race PASS | Неполные тела не копируются, переполнение вызывает drop |
| F07 YAML JSON reload | config, snapshots | TestConcurrentReloadAndHTTP2, TestProxyMirrorReload | PASS | Listener и runtime не меняются hot reload |
| F08 fallback rate limit | ServeHTTP | TestUnavailableUpstreamFallback, TestRateLimitAndAdmin | PASS | Fallback при отсутствии healthy endpoint, без повторного POST |
| F09 metrics dashboard logs | observability, deploy | TestCompose | PASS после увеличения grace Grafana до 60 s | Dashboard не доказывает performance |
| F10 Kubernetes | controller/kubernetes | TestKind, модульные тесты controller | Модульные и kind E2E PASS | Поддерживается описанный subset Ingress |
| F11 shutdown | cmd/proxylight, Pool | TestGracefulShutdownPreservesActivePrimary, TestShutdownWithActiveAndFullQueue | Windows и Linux race PASS | 15 s server drain, затем отмена mirror |

Функциональные результаты не означают выполнения overhead <5%. Статусы финальной серии и комплекта добавляются после измерений. Первая попытка Compose выявила принудительное завершение Grafana при grace 20 s; proxy завершился штатно. Повтор с grace 60 s прошёл без ослабления проверки exit code 0.

## Итог целевой серии 20261117T160449Z

Кандидат `6be46ac6b2ac8026223a7920f02396cc476c698e`. Выполнено 8 калибровочных точек: 100/200/400/450 RPS валидны; 425/500/600/800 невалидны. В точке 450 RPS p99 превысил SLO, но уточнение 425 RPS нарушило запас CPU. В заявленной точности граница мощности не получена. Runner остановился до preflight; 10 пар и soak не начинались. Новая длительная серия не запускалась.

Raw data проверены; cleanup прошёл. Отдельные статусы: completed=false, measurement_quality=inconclusive, H1=inconclusive, H2=not_measured. Прежние серии сохранены и не смешаны с новой. Каталог: `bench/results/20261117T160449Z`. Финальная поставка содержит его в архиве измерений.
