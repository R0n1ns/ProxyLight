"""Build the Russian submission report from preserved experiment artifacts."""
import argparse
import hashlib
import json
from pathlib import Path

from docx import Document
from docx.shared import Inches, Pt, RGBColor
from docx.oxml import OxmlElement
from docx.oxml.ns import qn


def read(path):
    return json.loads(path.read_text(encoding="utf-8-sig"))


def build(root, series, output):
    output.mkdir(parents=True, exist_ok=True)
    current = root / "bench/results" / series
    analysis, manifest = read(current / "analysis.json"), read(current / "manifest.json")
    previous = [(name, read(root / "bench/results" / name / "analysis.json"))
                for name in ("20261116T132530Z", "20261117T071402Z")]
    cases = [read(p) for p in sorted(current.glob("*/result.json"))]
    charts = output / "charts"
    charts.mkdir(exist_ok=True)
    calibration = sorted([r for r in cases if r["scenario"]["Group"] == "calibration"], key=lambda r:r["scenario"]["RPS"])

    doc = Document()
    sec = doc.sections[0]
    sec.page_width, sec.page_height = Inches(8.5), Inches(11)
    sec.top_margin = sec.bottom_margin = Inches(.7)
    sec.left_margin = sec.right_margin = Inches(.8)
    sec.header_distance = sec.footer_distance = Inches(.3)
    for name in ["Normal", "Title", "Subtitle", "Heading 1", "Heading 2"]:
        st = doc.styles[name]; st.font.name="Calibri"; st.font.color.rgb=RGBColor(0,0,0)
    normal=doc.styles["Normal"]; normal.font.size=Pt(11)
    normal.paragraph_format.space_after=Pt(7); normal.paragraph_format.line_spacing=1.12
    doc.styles["Title"].font.size=Pt(26)
    doc.styles["Heading 1"].font.size=Pt(19)
    doc.styles["Heading 2"].font.size=Pt(13)
    header=sec.header.paragraphs[0]; header.text="proxyLight   /   Технический отчёт"; header.style="Caption"
    for run in header.runs: run.font.color.rgb=RGBColor(0,0,0)
    footer=sec.footer.paragraphs[0]; footer.alignment=2
    footer.add_run("Страница ")
    field=OxmlElement("w:fldSimple"); field.set(qn("w:instr"),"PAGE"); footer._p.append(field)

    def p(text): return doc.add_paragraph(text)
    def page(title): doc.add_page_break(); doc.add_heading(title,0 if False else 1)
    def table(head, rows, widths=None):
        t=doc.add_table(rows=1, cols=len(head)); t.style="Table Grid"
        if widths:
            t.autofit=False
            for col,width in zip(t.columns,widths): col.width=Inches(width)
        for c,label in zip(t.rows[0].cells,head):
            c.text=label
            shade=OxmlElement("w:shd");shade.set(qn("w:fill"),"DCE6EC");c._tc.get_or_add_tcPr().append(shade)
            for run in c.paragraphs[0].runs: run.bold=True
        repeat=OxmlElement("w:tblHeader");t.rows[0]._tr.get_or_add_trPr().append(repeat)
        for row in rows:
            for c,value in zip(t.add_row().cells,row): c.text=str(value)
        for row in t.rows:
            for idx,c in enumerate(row.cells):
                if widths: c.width=Inches(widths[idx])
                for para in c.paragraphs:
                    para.paragraph_format.space_after=Pt(4);para.paragraph_format.space_before=Pt(4)
                    para.paragraph_format.line_spacing=1.05
                    for run in para.runs:run.font.size=Pt(10)
        p("")
    def picture(path,caption):
        doc.add_picture(str(path),width=Inches(6.8)); q=p(caption)
        for run in q.runs:run.italic=True;run.font.size=Pt(9)

    doc.add_heading("proxyLight",0)
    doc.add_heading("Разработка и проверка HTTP прокси с зеркалированием трафика",1)
    p("Технический отчёт о локальной поставке • 17 ноября 2026 года")
    p("Разработан прототип L7 Ingress Controller на Go с маршрутизацией по содержимому HTTP-запросов, атомарным обновлением конфигурации и асинхронной отправкой копий в shadow. Функциональные тесты, Linux race, Compose и kind подтверждают реализованный объём. Количественная приёмка HTTP/1.1 и валидный длительный soak остаются открытыми.")
    p("Целевая финальная серия остановлена на калибровке: генератор не обеспечил необходимый запас CPU в точке уточнения мощности. Предварительная проверка и основные пары не запускались. Этот результат сохранён как ограничение измерительного стенда; он не заменён выбором более удачных повторов.")
    table(["Проверяемый результат","Состояние"],[
        ["Функциональность F01–F11","Подтверждена тестами в заявленных границах"],
        ["Финальная серия "+series,"8 калибровочных точек; основная серия не начата"],
        ["Качество финальных измерений","4 точки валидны, 4 невалидны; raw data проверены"],
        ["HTTP/1.1 overhead <5%","Не подтверждён"],
        ["HTTP/2","Прежние серии — отдельное положительное свидетельство"],
        ["Среда","Docker Desktop / WSL2, 8 vCPU, 8193212416 байт RAM"]],[3.4,3.4])
    p("Отчёт описывает постановку задачи, выбранный подход, фактическую архитектуру, методы проверки и результаты. Он предназначен для технического рассмотрения учебного прототипа. Данные автора и учебного заведения не предоставлены и не подставлены автоматически.")
    p("Измеренный кандидат: "+manifest["base_commit"]+". Образ совпадает с предыдущими сериями; новые изменения исполняемого кода приложения при финальной подготовке не вносились.")

    page("Задача и выбор подхода")
    p("Задача — направлять основной HTTP-запрос в выбранный backend и с заданной вероятностью отправлять независимую копию в тестовую среду. Клиент должен получать ответ primary независимо от ошибок shadow. Требуется ограничить удерживаемые копиями ресурсы, сохранить детерминированный routing и проверить цену зеркалирования по клиентскому p99.")
    table(["Подход","Характерная организация","Вывод для проекта"],[
        ["Envoy","HTTP connection manager, фильтры и upstream pools [1]","Разделить маршрутизацию, transport и mirror lifecycle"],
        ["HAProxy","Правила frontend/backend и балансировка [2]","Явно определить выбор endpoints и политику отказа"],
        ["Traefik","Routers, middlewares, services и providers [3]","Отделить источник конфигурации от обработки запросов"],
        ["Nginx","Конфигурируемый proxy module и buffering [4]","Отдельно определить потоковую передачу и ограничения копии"]],[1.0,2.9,2.9])
    p("Это сравнение способов организации, а не соревнование производительности. Сопоставимых измерений этих продуктов на данном стенде нет. proxyLight сознательно реализует небольшой проверяемый набор функций; он не претендует на полноту зрелых ingress-продуктов.")
    doc.add_heading("Почему Go",2)
    p("Go выбран для использования стандартных net/http.Server, http.Transport и httputil.ReverseProxy, goroutines, context cancellation и встроенного профилирования. Сетевой I/O и HTTP framing остаются в стандартном стеке. Версия проекта — Go 1.27.0; зависимости закреплены в go.mod и go.sum.")
    p("Один процесс упрощает сборку, контейнеризацию и функциональную проверку. Компромисс — общие CPU, память и сборщик мусора для primary и mirror. Отдельный transport и worker pool уменьшают связи между запросами, но не дают физической изоляции ресурсов. Поэтому небольшой overhead должен подтверждаться измерениями, а не выводиться из архитектуры.")

    page("Архитектура реализации")
    p("Data plane и control plane находятся в одном бинарном файле. Файловый источник либо Kubernetes-адаптер формирует конфигурацию, валидирует её и публикует новое поколение snapshot. Выбор источника задаётся при запуске; неявного слияния источников нет.")
    p("Клиент → HTTP/TLS → router → admission и rate limit → upstream → primary. При выбранном mirror основной transport одновременно наполняет bounded capture; полная копия передаётся в неблокирующую очередь → workers → shadow.")
    table(["Модуль","Фактическая ответственность"],[
        ["cmd/proxylight","CLI, listeners, сигналы и завершение"],
        ["internal/app","Snapshots, file polling, reverse proxy, upstreams, fallback, admin"],
        ["internal/config","YAML/JSON DTO, строгая валидация"],
        ["internal/router","Exact map, prefix trie, compiled regex, линейный oracle"],
        ["internal/mirror","Capture, резервирование памяти, очередь, workers"],
        ["internal/controller/kubernetes","REST list/watch, перевод ресурсов, TLS Secrets"],
        ["internal/observability","Prometheus counters, histograms и gauges"],
        ["cmd/bench и bench/analyze.py","Изолированные эксперименты и проверка доказательств"]],[2.5,4.3])
    p("Snapshot защищён блокировками и счётчиком активных пользователей. Публикация заменяет указатель под mutex; старое поколение закрывает transports после ухода пользователей. Mutable health state, round-robin counters и token buckets имеют отдельную синхронизацию.")
    p("Приложение не реализует собственный event loop. Upstream transport переиспользуется между запросами одного поколения. Повторное использование соединений снижает стоимость запросов, но reload создаёт новые transports, поэтому последующее прогревание является наблюдаемой частью поведения.")

    page("Маршрутизация и обновление конфигурации")
    p("Условия host, method, path, headers, query и cookies соединяются логическим AND. Альтернативы выражаются отдельными маршрутами. Поддерживаются exact, prefix, regex и present для значений; present для path отклоняется. Regex компилируется заранее и закрепляется по границам строки.")
    p("Индексированный router получает кандидатов из exact map и сегментного prefix trie; regex проверяются отдельно. Дополнительные предикаты применяются к кандидатам. Host фильтруется внутри правила, отдельного hash-индекса host нет. Результат сравнивается с линейным oracle на табличных и fuzz seed-тестах.")
    table(["Правило","Контракт"],[
        ["Приоритет","priority по убыванию, exact/prefix/regex, длина prefix, route ID"],
        ["Prefix","/api совпадает с /api и /api/x, но не с /apix"],
        ["Query и headers","Хотя бы одно повторяющееся значение должно совпасть"],
        ["Cookies","Условие требует ровно одного cookie с данным именем"],
        ["Upstream","Round-robin по healthy endpoints; fallback до отправки запроса"]],[1.5,5.3])
    p("Файловый source проверяет содержимое раз в секунду и использует 200 ms стабилизации. Для обновления рекомендуется атомарная замена файла. Admin POST /reload защищён Bearer-токеном. Ошибка разбора, ссылок или regex сохраняет рабочий snapshot; счётчик reload фиксирует исход.")
    p("Reload сериализован. Listener, admin и mirror runtime относятся к статическим настройкам и требуют рестарта. При каждом успешном изменении создаются новые upstream transports и token buckets; лимиты маршрутов начинают новое поколение. Не более восьми старых поколений могут оставаться занятыми, после чего очередной reload отклоняется.")
    p("Полная диагностика пересечений предикатов не реализована: конфликт разрешается детерминированным порядком. Сетевые ошибки уже отправленного primary-запроса не вызывают автоматический повтор POST. Это ограничивает риск повторного выполнения прикладной операции.")

    page("Зеркалирование и управление ресурсами")
    p("Mirror работает best effort. Сначала проверяется пригодность запроса и ratio, затем без ожидания резервируется body budget. По умолчанию допускаются GET и HEAD; POST включается явно. Upgrade и request trailers исключаются. Authorization и Cookie не передаются в shadow; дополнительные заголовки требуют allowlist.")
    p("Capture читает тело только вместе с основным transport. Предварительное вычитывание всего body не требуется. Known-length тело считается полным после заявленного числа байтов, unknown-length — после EOF. Неполное тело, ошибка чтения, переполнение или досрочное закрытие прекращают копирование и освобождают резерв.")
    table(["Параметр профиля","Значение","Смысл"],[
        ["Mirror ratio","10%","Независимый случайный selection"],
        ["Максимальная копия","64 KiB","Предел тела одного запроса"],
        ["Body budget","32 MiB","Capture, очередь и отправляемые копии"],
        ["Очередь","256","Неблокирующий enqueue; при заполнении drop"],
        ["Workers","16","Ограничение одновременно отправляемых копий"],
        ["Deadline","500 ms","От selection до завершения shadow"]],[2.0,1.2,3.6])
    p("Успешный enqueue передаёт владение задачей очереди. Worker не использует исходный ResponseWriter и имеет контекст жизненного цикла пула. Deadline включает ожидание полной копии и очереди. Redirect не выполняются; ответ shadow читается с пределом 64 KiB и закрывается. Копия освобождается на каждом терминальном пути.")
    p("Body budget не равен RSS: дополнительно существуют metadata, HTTP buffers, stacks и runtime. Primary admission, ограничения заголовков и контейнерная память дополняют его. Отдельного mirror RPS limiter нет. При shutdown очередь дренируется до deadline, затем активные отправки отменяются. Тест с занятым worker и полной очередью проверяет возврат бюджета к нулю.")

    page("Kubernetes и наблюдаемость")
    p("Kubernetes source использует стандартный REST HTTP-клиент и list/watch вместо client-go informers. Адаптер читает IngressClass, Ingress, Service, EndpointSlice, ProxyPolicy и TLS Secret. После обрыва выполняет новый list/watch; при ошибке API сохраняет последний рабочий snapshot.")
    p("Проверяются IngressClass и same-namespace ссылки. Именованные Service ports преобразуются в ready endpoints. Пустой EndpointSlice даёт 503. Exact и Prefix имеют проверяемую семантику; ImplementationSpecific трактуется как Prefix. Конфликты одинакового host/path разрешаются по возрасту Ingress и namespace/name.")
    p("TLS Secret публикует сертификат без перезапуска listener. Неверный Secret не заменяет действующий сертификат. В kind E2E проверены доверенный TLS, HTTP/2, ротация, отказ и восстановление Secret. Ingress status не записывается; leader election для этой операции отсутствует. Gateway API не входит в объём прототипа.")
    table(["Наблюдение","Интерпретация"],[
        ["requests_total, request_duration_seconds","Primary ответы и время handler по route ID"],
        ["mirror_events_total{event,reason}","Selection, enqueue, drop, transport error и completion"],
        ["mirror_buffer_bytes, mirror_queue_depth","Зарезервированное тело и очередь задач"],
        ["mirror_body_bytes_total","Фактически прочитанные transport байты тела shadow"],
        ["config_reload_total, last_success_timestamp","Принятые и отклонённые обновления"],
        ["Go/process metrics","Heap, goroutines, CPU и RSS"]],[3.1,3.7])
    p("В коротком окне selected и completed не обязаны совпадать: существуют незавершённые capture и отправки. Приёмка дожидается drain и проверяет accounting. Drop rate без selected не определён. HTTP completion с 5xx не считается успешным shadow. Логи семплируют обычные маршруты и сохраняют все 5xx без вывода секретов и raw URL.")

    page("Функциональная проверка")
    p("Проверены Windows Go tests/vet/build, Linux race, настоящий Compose и kind. Обычный go test пропускает E2E без явного флага; доказательством E2E являются отдельные журналы и result.json. Первая попытка Compose выявила недостаточный grace period Grafana: после увеличения с 20 до 60 s повтор прошёл со строгой проверкой exit code 0.")
    table(["ID","Функция","Конкретное подтверждение"],[
        ["F01","HTTP и TLS HTTP2","ConcurrentReloadAndHTTP2, HTTP2UpstreamTrust, streaming/trailer"],
        ["F02–03","Предикаты и приоритет","IndexedEqualsLinear, FuzzRouter seed corpus"],
        ["F04","Endpoints и health","UpstreamRoundRobinHealthRecovery"],
        ["F05","Асинхронный mirror","ProxyMirrorReload, SlowShadowDoesNotBlockResponse"],
        ["F06","Body и budget","IncompleteAndEarlyResponseReleaseMirrorBudget, Capture"],
        ["F07","Reload","ConcurrentReloadAndHTTP2, Compose valid/invalid reload"],
        ["F08","Fallback и limit","UnavailableUpstreamFallback, RateLimitAndAdmin"],
        ["F09","Метрики и dashboard","Compose Prometheus scrape и Grafana provisioning"],
        ["F10","Kubernetes","Kind RBAC, EndpointSlice, policy, reconnect, TLS rotation"],
        ["F11","Завершение","GracefulShutdownPreservesActivePrimary, full mirror queue"]],[.65,1.65,4.5])
    p("Новые регрессии проверяют сохранение раннего ответа primary, отсутствие зеркалирования неполного тела, возврат memory budget, завершение активного primary и отмену mirror при заполненной очереди. Для сетевых ожиданий заданы deadlines; общие команды тестирования также имеют timeout.")
    p("Тесты runner проверяют 22 сценария обычной acceptance-серии и 38 при изменении приложения, чередование пар, длительности, CPU quota и несовместимый resume. Python-тесты проверяют старые manifests, десять пар, дубликаты, пропуски, невалидные пары, незапланированный протокол и запрет pass при пропуске raw validation.")
    p("Успешный функциональный тест не доказывает отсутствие любых гонок или утечек. Race detector покрывает выполненные пути; fuzz здесь использует сохранённый seed corpus. Длительная эксплуатация и отдельный аудит публичного ingress остаются за пределами этой проверки.")

    page("Методика нагрузочной приёмки")
    p("Изолированные Docker-контейнеры задают offered load через k6. Proxy закреплён на CPU 0–1 с квотой 2 CPU и 512 MiB; primary на CPU 4, shadow на CPU 5, observer на CPU 6. В финальной серии генератор получил CPU 2,3,7, квоту 3 CPU и 3 GiB RAM. CPU sets разделены внутри общей VM, но физический хост остаётся общим с другими приложениями.")
    p("Профиль использует 100 смешанных маршрутов; тела 0/1/16/64 KiB в долях 50/25/15/10%. Backend возвращает фиксированный ответ после 10 ms. Измеряется http_req_duration клиента: отправка, ожидание и получение. DNS, ожидание соединения и TLS setup сохраняются отдельно в raw data и не включаются в этот p99.")
    p("Сначала калибруется baseline при mirror 0: offered load удваивается от 100 RPS, затем граница уточняется до 10%. Требуется валидное нарушение SLO p99 >50 ms или ошибок >0,1% выше устойчивой точки. Generator saturation не считается пределом proxy. Основная нагрузка равна 50% новой мощности.")
    p("План acceptance: 10 минут preflight при mirror 10%, затем десять независимых пар HTTP/1.1 с чередованием baseline/mirror. Каждая сторона имеет 60 s отдельного прогрева и 300 s измерений. Soak длится час; перед и после выполняются одинаковые 3 минуты покоя и GC. При изменении приложения добавляются новая H2-калибровка, пять H2-пар, пять fault-сценариев и reload.")
    table(["Критерий","Граница"],[
        ["Средний парный p99 overhead","Верхняя граница 95% bootstrap interval <5%"],
        ["Mirror drop / healthy success","<1% / ≥99%"],
        ["Primary error rate / прирост","≤0,1% / ≤0,05 процентного пункта"],
        ["Генератор","0 dropped iterations; peak CPU <80% квоты"],
        ["Качество","Пригодный observer, drain и сверка raw samples/p99"]],[2.7,4.1])
    p("Bootstrap выполняется по независимым парам, 10000 resamples, seed 42. Запросы внутри запуска не считаются независимыми повторениями. Версии, профили, разные протоколы и разные серии не объединяются. Отсутствие пары или проверенных raw data исключает положительное решение.")

    page("Предыдущие измерения")
    p("Две предыдущие серии сохранены без изменения. Их manifests фиксируют тот же runtime image ID, что и финальный кандидат. Поэтому они дают отдельное свидетельство для неизменённого приложения. Новая acceptance-серия использует другой CPU-профиль генератора; объединять её статистику с прежней нельзя.")
    rows=[]
    for name,a in previous:
        for proto,d in a["acceptance"].items():
            ci=d.get("overhead_percent")
            rows.append([name,proto,d["status"],f"{ci['estimate']:.3f}% [{ci['lower']:.3f}; {ci['upper']:.3f}]" if ci else "Не публикуется: невалидная пара"])
    table(["Серия UTC","Протокол","Решение","Overhead и 95% интервал"],rows,[1.65,.8,1.0,3.35])
    picture(charts/"previous-intervals.png","Рисунок 1. Отдельные 95% интервалы по пяти парам, 300 s на сторону. Генератор 2 CPU; HTTP/1.1 первой серии исключён из численной оценки из-за невалидной пары.")
    p("В серии 20261117T071402Z устойчивые точки составили 1900 RPS для H1 и 1100 RPS для H2; основные пары выполнялись при 950 и 550 RPS. HTTP/1.1 дал средний overhead 4,011%, но интервал пересёк 5%. HTTP/2 прошёл совместные критерии в измеренном профиле. Отрицательная оценка overhead не означает универсального ускорения.")
    p("Первый часовой soak был невалиден по generator/observer, второй — по dropped iterations и CPU генератора. Завершение часа нагрузки само по себе не подтверждает качество измерений. Невалидные результаты не удалялись и не заменялись удачными повторами.")

    page("Финальная целевая серия")
    p(f"Серия {series} измеряла неизменённый runtime image на генераторе с квотой 3 CPU. Завершены {len(cases)} калибровочных точек. Raw data сверены с summaries; очистка контейнеров, сети и volume подтверждена. Основной запланированный объём не начат.")
    picture(charts/"final-calibration.png","Рисунок 2. Финальная H1-калибровка: по одному 60 s измерению на точку после 30 s прогрева. Пунктир: SLO 50 ms и CPU limit 240%. Это разведочная калибровка без интервалов повторяемости.")
    table(["RPS","p99 ms","CPU %","Dropped","Качество"],[[r["scenario"]["RPS"],f"{r['P99']:.3f}",f"{r['MaxGeneratorCPU']:.1f}",int(r["DroppedIterations"]),"valid" if r["valid"] else "invalid"] for r in calibration],[.7,1.2,1.2,1.2,2.5])
    p("Последняя устойчивая нижняя точка — 400 RPS. При 450 RPS измерение валидно, но p99 выше SLO; уточняющая точка 425 RPS нарушила запас CPU генератора. Поэтому алгоритм не получил допустимую границу в заявленной точности и остановился до preflight. Выбор иной нагрузки задним числом не выполнялся.")
    p("Итог: завершение серии — false; качество — inconclusive; H1 performance — inconclusive; H2 — not_measured. Новых пар mirror и нового soak нет. Эти статусы намеренно разделены: наличие проверенных raw data не превращает невалидную нагрузку в положительный результат.")

    page("Профили и пределы выводов")
    p("Сохранённые CPU/heap/block/mutex профили относятся к прежним сериям и хранятся с их manifest. При финальной подготовке новая оптимизация приложения не проводилась. Профильные запуски исключены из чистых измерений overhead, поскольку sampling и запись профиля изменяют нагрузку.")
    p("Ранее heap-профиль выявил значительную долю аллокаций ReverseProxy.copyBuffer; был добавлен pool response buffers. Capture выделяет буфер по известной длине тела при консервативном резервировании бюджета. Регрессии для пустого HTTP/2 body и concurrent Read/Close сохранены и прошли Linux race.")
    micro=root/"bench/reports/20261116T132530Z/charts/router-microbenchmarks.png"
    if micro.exists(): picture(micro,"Рисунок 3. Сохранённый Linux matcher microbenchmark: CPU 7, GOMAXPROCS=1, пять повторов по 2 s; среднее и SD. Это не end-to-end RPS и не интервал overhead.")
    table(["Маршрутов","Indexed ns/op","Linear ns/op"],[[10,"312,50","174,36"],[100,"532,86","1061,24"],[1000,"2816,40","12591,20"]],[2.0,2.4,2.4])
    p("Индекс полезен при более крупных наборах правил, но на десяти правилах линейный обход быстрее. Этот результат объясняет выбор проверяемого oracle и переключаемого router_mode; он не доказывает ускорение сетевого прокси в любой конфигурации.")
    p("Общая VM и изменяющаяся доступность физического CPU ограничивают внешнюю применимость данных. Разница мощности между сериями не доказывает регрессию приложения: runtime image одинаков, а условия измерения различались. Причину фонового замедления отдельно не изолировали. Следующая исследовательская работа потребует выделенного стабильного стенда; в этой поставке повторная длительная серия не запускается.")

    page("Эксплуатация и воспроизводимость")
    p("Локальная поставка содержит исходники, Git bundle, Dockerfile/Compose, конфигурации, Kubernetes CRD/RBAC, Grafana dashboard, инструкции и отдельный архив измерений. Delivery manifest связывает финальный commit, измеренный candidate commit, runtime image ID и SHA-256 архивов. Он находится вне коммита, который описывает.")
    p("Для проверки требуется Go 1.27, Docker с Linux-контейнерами и Python с зависимостями bench/requirements.txt. Сначала выполнить тесты и проверить конфигурацию через -check-config, затем поднять Compose. Демонстрация использует синтетические запросы, изменение ratio, остановку shadow и Grafana. Точные команды и журналы входят в комплект.")
    p("Admin не следует публиковать как открытый ingress. Reload и pprof требуют токен; pprof выключен по умолчанию. Shadow должен иметь отдельные зависимости и тестовые credentials. Произвольные query/body не анонимизируются. WebSocket, gRPC и request trailers не заявлены как гарантированно поддержанные mirror-сценарии.")
    p("Перед эксплуатацией за пределами учебного стенда нужны аудит HTTP ambiguity, limits для медленных клиентов, управление сертификатами и секретами, egress-политики shadow и проверка отказоустойчивого развёртывания. Локальные token buckets не обеспечивают общий кластерный лимит. Эти рекомендации не являются заявлением о готовности публичного production ingress.")
    doc.add_heading("Источники",2)
    for text in [
        "[1] Envoy HTTP connection management — https://www.envoyproxy.io/docs/envoy/latest/intro/arch_overview/http/http_connection_management",
        "[2] HAProxy Configuration Manual — https://www.haproxy.com/documentation/haproxy-configuration-manual/latest/",
        "[3] Traefik Routing overview — https://doc.traefik.io/traefik/v2.8/routing/overview/",
        "[4] Nginx proxy module — https://nginx.org/en/docs/http/ngx_http_proxy_module.html",
        "[5] Исходники и тесты proxyLight; docs/acceptance.md; manifests, analysis.json и raw data трёх сохранённых серий. Внешние источники описывают подходы, а численные выводы основаны только на локальных артефактах."
    ]:
        q=p(text)
        for run in q.runs:run.font.size=Pt(9)
    for parent in (doc.styles.element, doc.element):
        for border in list(parent.iter(qn("w:pBdr"))):
            border.getparent().remove(border)
    doc.save(output/"proxyLight-report.docx")
    inputs={str(p.relative_to(root)):hashlib.sha256(p.read_bytes()).hexdigest() for p in [current/"manifest.json",current/"analysis.json"]+[root/"bench/results"/name/"analysis.json" for name,_ in previous]}
    (output/"report-inputs.json").write_text(json.dumps(inputs,indent=2)+"\n",encoding="utf-8")


if __name__=="__main__":
    parser=argparse.ArgumentParser()
    parser.add_argument("--root",type=Path,default=Path.cwd())
    parser.add_argument("--series",default="20261117T160449Z")
    parser.add_argument("--out",type=Path,default=Path("delivery/report"))
    args=parser.parse_args();build(args.root,args.series,args.out)
