# Архитектурные решения и источники

Решения ниже приняты как исходный проектный подход; их эффективность ещё предстоит подтвердить. При изменении сохранять причину и последствия.

| ID | Решение | Причина и компромисс |
|---|---|---|
| ADR-001 | Стандартный net/http и ReverseProxy | Меньше самостоятельной HTTP-логики; остаются расходы универсального стека |
| ADR-002 | Один процесс, разделённые модули | Удобство прототипирования; CPU/GC остаются общими для primary/shadow |
| ADR-003 | Immutable snapshot и atomic publication | Короткий request path; требуется отдельный lifecycle mutable resources |
| ADR-004 | Линейный oracle и indexed router | Проверяемая оптимизация; нельзя нарушать глобальный приоритет индексами |
| ADR-005 | Bounded best-effort mirror | Защита primary; доставка копий не гарантируется |
| ADR-006 | Capture при чтении primary body | Нет предварительной буферизации; зеркало ждёт полный body и иногда пропускается |
| ADR-007 | Отдельный shadow transport и worker pool | Ограничение конкурентности; общие системные ресурсы не изолированы полностью |
| ADR-008 | Без автоматических неоднозначных retries | Снижение риска повторных side effects; больше явных ошибок при сбое |
| ADR-009 | File/Kubernetes как альтернативные sources | Нет неявного merge; переключение режима требует отдельного управления |
| ADR-010 | ProxyPolicy CRD для расширений | Структурированная валидация; дополнительная Kubernetes-схема |
| ADR-011 | Локальный token bucket | Простой прототип; не обеспечивает общий лимит кластера |
| ADR-012 | Приёмка по измеренному p99 и drop одновременно | Нельзя получить хороший overhead за счёт отказа от полезного mirror |

## Официальные источники

- [Go ReverseProxy](https://pkg.go.dev/net/http/httputil): интерфейс прокси, Rewrite и правила forwarding.
- [Go net/http](https://pkg.go.dev/net/http): Server, Transport, timeout и shutdown; сверять API с выбранной версией Go.
- [Go regexp](https://pkg.go.dev/regexp): синтаксис и свойства используемого regex engine.
- [Kubernetes Ingress](https://kubernetes.io/docs/concepts/services-networking/ingress/): семантика Ingress, path types, статус API. Ingress API заморожен; Kubernetes рекомендует Gateway для дальнейшего развития.
- [Kubernetes Ingress Controllers](https://kubernetes.io/docs/concepts/services-networking/ingress-controllers/): отличие ресурса Ingress от реализующего его controller.
- [Envoy RequestMirrorPolicy](https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/route/v3/route_components.proto.html): fire-and-forget подход к shadow, при котором основной ответ не ожидает shadow.
- [HTTP Semantics, RFC 9110](https://www.rfc-editor.org/rfc/rfc9110): методы, intermediaries и семантика HTTP.
- [HTTP/1.1, RFC 9112](https://www.rfc-editor.org/rfc/rfc9112): framing и обработка сообщений.
- [HTTP/2, RFC 9113](https://www.rfc-editor.org/rfc/rfc9113): протокол HTTP/2.
- [TLS 1.3, RFC 8446](https://www.rfc-editor.org/rfc/rfc8446): TLS.
- [WebSocket, RFC 6455](https://www.rfc-editor.org/rfc/rfc6455): Upgrade и WebSocket.
- [Prometheus instrumentation](https://prometheus.io/docs/practices/instrumentation/): проектирование метрик и ограничение labels.

Источники задают протокольную и API-основу. Лимиты, параметры и прогноз overhead в документации proxyLight являются проектными решениями, а не опубликованными результатами этих источников.

## Что уточнить при реализации

1. Точный Go toolchain и набор версий библиотек/образов.
2. Строгую политику path encoding, повторяющихся cookies и неоднозначных headers.
3. Начальный профиль приёмки с абсолютным RPS и распределением тел.
4. Размер buckets и точность клиентских измерений p99.
5. Конфликты нескольких Ingress и владение status при нескольких репликах.
6. Поддержку trailers и WebSocket primary в пределах доступного времени.

Уточнения не блокируют каркас, но должны быть закрыты до соответствующего этапа и его приёмки.
