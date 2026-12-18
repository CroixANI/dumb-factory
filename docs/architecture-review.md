# Архитектурное ревью dumb-factory

**Статус:** отчёт для обсуждения. Реализация не начата.

**Дата:** 18 декабря 2026 года.

## Область и методика ревью

На момент ревью при изучении репозитория обнаружилось важное различие между текущей рабочей копией и состоянием основной ветки, уже доступным в локальной истории Git.

| Версия | Коммит | Состояние |
|---|---|---|
| Локальная `main` | `94f6b30` | Архитектура релиза 0.0.5 |
| Локальная ссылка `origin/main` | `d01b897` | На 14 коммитов впереди, частично реализован 0.0.6 |

Я рассмотрел обе версии. Это существенно для оценки архитектуры, поскольку между ними появились `internal/store`, `internal/dashboard`, блокировка экземпляра фабрики, потоковая обработка вывода агентов и управление квотами провайдеров.

Основные ссылки на файлы и номера строк относятся к `94f6b30`. Для изменений из `d01b897` явно указываю версию и даю ссылки на соответствующий коммит.

Изучены правила проекта, README, архитектурная документация, roadmap, девять действующих спецификаций OpenSpec, относящиеся к архитектуре активные изменения OpenSpec, исходный код, тесты, workflow публикации релизов и интеграционные контракты агентов.

**Ограничения проверки.** Это статическое архитектурное ревью. Я не запускал тесты, сборку, фабрику и внешние CLI агентов, поскольку вы потребовали не изменять файлы. Подтверждённые ниже дефекты установлены по достижимым путям исполнения кода. Риски, требующие экспериментального воспроизведения, отмечены отдельно.

Во время анализа рабочая копия оставалась чистой. Ветки, файлы, Issues и PR не создавались.

---

# 1. Executive Summary

## 1.1. Общая оценка

**dumb-factory имеет хорошую техническую основу, но начинает перерастать текущую организацию прикладной логики.**

Для проекта такого масштаба архитектура выглядит вполне зрелой. В ней уже присутствуют многие решения, которые я рекомендовал бы при проектировании аналогичной системы с нуля:

- Один координатор, владеющий состоянием планирования.
- Изолированные рабочие каталоги.
- Ограниченная конкуренция.
- Явная передача `context.Context`.
- Проверка результатов AI-агентов средствами хоста.
- Разделение автоматической работы и человеческого решения о merge.
- Повторная проверка внешнего состояния перед ответственными действиями.
- Значительный объём тестов, включая реальные локальные Git-репозитории.
- Отсутствие инфраструктурных зависимостей, несоразмерных задаче.

Основной недостаток заключается в том, что **правила принятия решений, выполнение внешних операций, управление жизненным циклом и представление результатов распределены между несколькими крупными процедурами без достаточно явных границ владения**.

Это уже заметно в трёх областях:

1. Управление PR при первоначальной публикации, последующем review, конфликте и восстановлении.
2. Обработка частично завершённых операций, отмены и повторных попыток.
3. Подключение новых сквозных возможностей, в частности quota pause и телеметрии.

При дальнейшем развитии проекта именно здесь будет расти стоимость изменений.

### Оценка по направлениям

Оценки экспертные и отражают поддерживаемость текущей реализации.

| Направление | Оценка | Комментарий |
|---|---:|---|
| Простота эксплуатации | 9/10 | Один бинарник, минимальные требования |
| Идиоматичность Go | 8/10 | Хорошая композиция функций и структур |
| Управление конкурентностью | 8/10 | Удачное владение состоянием scheduler |
| Изоляция инфраструктуры | 6/10 | `runner` объединяет несколько независимых областей |
| Разделение бизнес-правил | 5/10 | Существенная часть правил встроена в I/O |
| Оркестрация workflow | 6/10 | Хорошие локальные решения, сложные межкомпонентные переходы |
| Восстановление после сбоев | 5/10 | Внешнее состояние восстанавливается частично |
| Тестируемость | 8/10 | Хорошая база, есть глобальные подмены и пробелы между компонентами |
| Расширяемость | 6/10 | Новые сценарии затрагивают слишком много точек |
| Соответствие масштабу проекта | 8/10 | Пока удаётся обходиться без тяжёлых механизмов |

**Общая оценка — 7/10.**

Это хороший кандидат для эволюционного рефакторинга. Полное переписывание экономически и технически не оправдано.

---

## 1.2. Пять главных рекомендаций

| Приоритет | Рекомендация | Ожидаемый результат |
|---:|---|---|
| 1 | Устранить пробелы в проверке идентичности репозитория, PR и результатов Git | Предотвращение ошибочных внешних изменений |
| 2 | Выделить явные прикладные сценарии Issue, PR и Release из `package main` | Локализация изменений и упрощение навигации |
| 3 | Формализовать результаты операций и правила переходов между состояниями | Предсказуемые retry, cancellation, handoff и recovery |
| 4 | Отделить принятие решений от GitHub, Git и subprocess I/O | Простые табличные тесты и переиспользуемые правила |
| 5 | Разделить телеметрию, оперативное состояние и данные восстановления workflow | Надёжная интеграция 0.0.6 и будущего resume |

---

## 1.3. Главный вывод об оркестрации

Я рекомендую сочетание четырёх механизмов:

- **Explicit Workflow Orchestrator** для выполнения Issue и PR.
- **Небольшие конечные автоматы или чистые функции переходов** для review, conflict recovery и quota pause.
- **Reconciliation Loop** для Feature, Milestone и восстановления наблюдения за PR.
- **Обычный `defer` и явное владение ресурсами** для worktrees, регистраций, команд и остановки процесса.

**Chain of Responsibility для действий после завершения PR применять не рекомендую.**

Значительная часть этих действий относится к разным жизненным циклам, имеет разные условия запуска и разные гарантии выполнения. Их объединение в цепочку сделает архитектуру менее точной.

---

# 2. Current Architecture

## 2.1. Масштаб проекта

Количество строк Go-кода с комментариями и пустыми строками, без тестовых файлов.

| Package | `94f6b30` | `d01b897` |
|---|---:|---:|
| `main` | 3 458 | 3 987 |
| `internal/runner` | 2 616 | 4 345 |
| `internal/github` | 1 178 | 1 178 |
| `internal/git` | 377 | 377 |
| `internal/config` | 358 | 358 |
| `internal/hostcmd` | 126 | 126 |
| `internal/store` | — | 2 404 |
| `internal/dashboard` | — | 835 |
| **Всего** | **8 113** | **13 610** |

Количество тестового кода также велико — около 9,8 тысячи строк в первой версии и 16,3 тысячи во второй.

Размер сам по себе проблемой не является. Показательна концентрация изменений в `main` и `runner`.

В `94f6b30` эти два пакета содержат около 75% production-кода. В новой версии значительная часть роста приходится на отдельно выделенные store и dashboard, что я считаю правильным направлением.

---

## 2.2. Фактическая архитектура компонентов

```mermaid
flowchart TD
    CLI["main.run<br/>CLI · startup · wiring"]
    Pool["pool<br/>scheduler"]
    Worker["issueWorker"]
    Review["reviewLoop"]
    Monitor["mergeMonitor"]
    Repair["conflictRepairer"]
    Resume["conflictReconciler<br/>publishedRepair"]
    Lifecycle["lifecycleManager"]
    Archive["archiveRunner"]

    Config["internal/config"]
    Git["internal/git"]
    GH["internal/github"]
    Runner["internal/runner"]
    Host["internal/hostcmd"]

    CLI --> Config
    CLI --> Pool
    CLI --> Worker
    CLI --> Resume
    CLI --> Lifecycle

    Pool --> Worker
    Pool --> Resume
    Pool --> Lifecycle

    Worker --> Review
    Worker --> Monitor
    Worker --> Repair
    Worker --> Git
    Worker --> Runner

    Review --> Repair
    Review --> Runner
    Monitor --> Repair
    Resume --> Review
    Resume --> Repair
    Resume --> Git

    Lifecycle --> GH
    Lifecycle --> Archive
    Lifecycle --> Monitor
    Archive --> Repair
    Archive --> Git
    Archive --> Runner

    Pool --> GH
    Resume --> GH
    Runner --> Host
    GH --> Host
    Git --> Host

    Host --> GitCLI["git"]
    Host --> GHCLI["gh"]
    Runner --> Agents["claude · agy · codex"]

    Store["internal/store<br/>0.0.6"]
    Dashboard["internal/dashboard<br/>0.0.6"]
    Gate["providerGate<br/>0.0.6"]

    CLI -->|ownership| Store
    CLI --> Gate
    Gate --> Runner
    Dashboard --> Store

    Worker -. интеграция запланирована .-> Store
    Store -. snapshots .-> Dashboard
```

Основная архитектура — процедурный модульный монолит с элементами Ports and Adapters.

Формально большая часть прикладного слоя находится в `package main`. Функционально внутри него уже существуют самостоятельные компоненты.

### Реальные компоненты

| Компонент | Ответственность |
|---|---|
| `run` | CLI, загрузка конфигурации, сигналы, создание зависимостей |
| `pool` | Выбор, распределение и завершение заданий |
| `issueWorker` | Выполнение конкретного Issue |
| `reviewLoop` | Ограниченный цикл review и исправлений |
| `conflictRepairer` | Проверка и устранение конфликтов |
| `mergeMonitor` | Наблюдение за опубликованным PR |
| `prRegistry` | Локальная эксклюзивность наблюдения |
| `conflictReconciler` | Поиск конфликтующих Ready PR при простое |
| `publishedRepair` | Восстановление рабочего контекста опубликованного PR |
| `lifecycleManager` | Проверка Feature и Milestone |
| `archiveRunner` | Выполнение OpenSpec archive |
| `WorktreeManager` | Управление Git worktrees |
| `SubprocessCoder` / `SubprocessReviewer` | Запуск harness и разбор результатов |
| `providerGate` | Допуск вызовов провайдера с учётом квоты |
| `store.Writer` | Последовательная запись общей телеметрии |
| `dashboard.Server` | Представление снимков состояния |

Основная проблема видна уже в таблице: компоненты существуют, но их границы в коде выражены неравномерно.

---

## 2.3. Запуск фабрики

Основная точка входа — [main.go:36–197](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L36-L197).

Последовательность:

1. Чтение CLI flags.
2. Настройка `slog`.
3. Проверка CLI override количества slots.
4. Создание signal-aware context.
5. Загрузка конфигурации или интерактивный setup.
6. Вычисление эффективного количества slots.
7. Разбор `owner/repo`.
8. Определение корня Git-репозитория.
9. Создание runtime directory.
10. `git worktree prune`.
11. Создание registry, worker, repair и lifecycle.
12. Запуск coordinator loop.
13. Остановка и удаление runtime directory.

В `d01b897` между разбором репозитория и созданием runtime directory добавлено получение эксклюзивной блокировки.

См. [main.go:87–126, d01b897](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/main.go#L87-L126).

Это правильное место для блокировки. Она приобретается до discovery и запуска workers, удерживается до завершения процесса.

При этом в новой версии `run()` уже приближается к роли большого composition root, который одновременно выполняет операции запуска, создаёт зависимости, определяет политики и управляет завершением.

---

## 2.4. Выбор Issue

Основная логика находится в:

- [main.go:517–613](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L517-L613) — `pool.dispatch`.
- [issues.go:116–190](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/issues.go#L116-L190) — `NextWorkableIssues`.
- [issues.go:242–343](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/issues.go#L242-L343) — `OpenPRClaimedIssues`.
- [issues.go:408–448](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/issues.go#L408-L448) — `BlockingIssues`.
- [pagination.go:66–239](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/pagination.go#L66-L239) — REST и GraphQL pagination.

### Порядок принятия решения

Сначала scheduler определяет количество свободных слотов.

Затем получает открытые PR и строит множество занятых Issue из трёх источников:

- GitHub `closingIssuesReferences`.
- `Closes`, `Fixes`, `Resolves` в теле PR.
- Номер Issue в имени ветки.

К этому множеству добавляются:

- Issue, уже выполняемые текущим процессом.
- Issue на cooldown после ошибки.

Далее из GitHub загружаются открытые Issue, исключаются PR, результат сортируется по номеру.

Для каждого кандидата проверяются:

1. Отсутствие в списке исключений.
2. Отсутствие `type:feature`.
3. Наличие обязательного label, если он задан.
4. Текстовые зависимости.
5. Нативные зависимости GitHub, включая другие репозитории.

Обработка прекращается после получения достаточного количества кандидатов.

### Поведение при ошибках

| Сбой | Фактическая реакция |
|---|---|
| Не удалось получить открытые PR | Отмена всего dispatch |
| Не удалось получить список Issue | Отмена всего dispatch |
| Ошибка получения blockers конкретного Issue | Пропуск этого Issue |
| Нативное отношение явно не поддерживается | Используются текстовые зависимости |
| Отменён context | Новые workers не запускаются |
| Достигнут лимит pagination | Возвращается ошибка неполного результата |

Это разумная стратегия. Особенно хорошо, что ошибка определения claims не приводит к оптимистичному повторному выполнению задач.

---

## 2.5. Жизненный цикл Issue и PR

```mermaid
flowchart TD
    Discover["Issue найден"]
    Eligible{"Доступен?"}
    Skip["Пропустить"]
    Claim["Занять slot и зарегистрировать Issue"]
    Prompt["Собрать prompt"]
    Prepare["Создать worktree"]
    Code["Запустить coder"]
    Verify["Проверить checkout и supplied PR"]
    Gate{"Сливается с main?"}
    Repair["Исправить конфликт"]
    Published{"PR уже существует?"}
    Publish["Push и создание PR"]
    Register["Зарегистрировать наблюдение"]
    ReviewEnabled{"Reviewer включён?"}

    Review["Review проверенного SHA"]
    Verdict{"Verdict"}
    Fix["Coder fix и push"]
    Ready["Повторная проверка и Ready"]
    Monitor["Наблюдение за PR"]
    State{"Состояние PR"}
    Conflict["Проверка ownership и repair"]
    Escalate["Передача человеку"]
    Merged["Merged"]
    Failed["Failure"]
    Cancel["Cancellation"]
    Cleanup["Release registry и cleanup"]
    Finish["workerDone → освобождение slot"]

    Discover --> Eligible
    Eligible -->|Нет| Skip
    Eligible -->|Да| Claim
    Claim --> Prompt --> Prepare --> Code
    Code -->|Успех| Verify
    Code -->|Ошибка| Failed
    Verify --> Gate
    Verify -->|Ошибка| Failed
    Gate -->|Конфликт| Repair
    Repair -->|Исправлен| Gate
    Repair -->|Невозможно| Failed
    Gate -->|Да| Published
    Published -->|Нет| Publish
    Published -->|Да| Register
    Publish --> Register
    Register --> ReviewEnabled
    ReviewEnabled -->|Нет| Monitor
    ReviewEnabled -->|Да| Review
    Review --> Verdict
    Verdict -->|Approve| Ready
    Verdict -->|Request changes| Fix
    Fix --> Review
    Verdict -->|Лимит или ошибка| Escalate
    Ready --> Monitor
    Monitor --> State
    State -->|Open| Monitor
    State -->|Unknown| Monitor
    State -->|Conflict| Conflict
    Conflict -->|С review| Review
    Conflict -->|Без review| Monitor
    Conflict -->|Unsafe| Escalate
    State -->|Merged| Merged
    State -->|Closed| Failed

    Merged --> Cleanup
    Failed --> Cleanup
    Escalate --> Cleanup
    Cancel --> Cleanup
    Cleanup --> Finish
```

Диаграмма показывает основные переходы. Отдельные технические ошибки и выходы при cancellation в коде обрабатываются на каждом этапе.

### Подготовка worktree

[worktree.go:135–171](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/git/worktree.go#L135-L171).

`WorktreeManager`:

- Сериализует изменение служебных данных Git собственным mutex.
- Обновляет `origin/main`.
- Удаляет прежний worktree с тем же именем при необходимости.
- Создаёт detached worktree.
- Не использует основной checkout для выполнения Issue.

Есть fallback на `HEAD`, если `origin/main` отсутствует.

Это соответствует действующей спецификации [runtime-workspace](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/openspec/specs/runtime-workspace/spec.md).

### Запуск coder

[main.go:646–710](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L646-L710), [coder.go:111–207](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/coder.go#L111-L207).

Основной worker читает workflow skill, дополняет его данными Issue и запускает выбранного агента.

Результат проходит проверку структурированного JSON.

Наличие `success` само по себе публикацию не разрешает. Хост дополнительно проверяет фактическое состояние Git.

Это один из наиболее сильных архитектурных принципов проекта.

### Публикация

[identity.go:69–110](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/identity.go#L69-L110), [publish.go:72–150](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/publish.go#L72-L150).

Существует два пути:

1. Агент возвращает локальную ветку, хост публикует PR.
2. Агент возвращает URL существующего PR, хост проверяет его.

Во втором случае проверяются:

- Репозиторий.
- Открытое состояние PR.
- Base branch.
- Source repository.
- Head branch.
- Head SHA.
- Draft при включённом reviewer.

Перед публикацией проверяется mergeability.

Добавление label `agent:<provider>` выполняется best-effort.

### Автоматическое review

[review_loop.go:104–224](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go#L104-L224).

Перед каждым раундом:

1. Проверка конфликтов.
2. Проверка локального и опубликованного SHA.
3. Построение review prompt.
4. Запуск reviewer.
5. Повторная проверка SHA.
6. Публикация комментария.

При `approve` выполняются ещё одна проверка конфликтов и повторная проверка head перед `gh pr ready`.

Если после approval потребовалось исправление конфликта, review повторяется для нового SHA.

При `request_changes` запускается coder fix в том же worktree, затем push и следующий раунд.

При исчерпании лимита PR остаётся Draft и передаётся человеку.

### Мониторинг

[merge_monitor.go:116–242](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/merge_monitor.go#L116-L242).

| Состояние | Действие |
|---|---|
| Merged | Завершение с успехом |
| Closed без merge | Завершение с ошибкой |
| Unknown mergeability | Повторное чтение с backoff |
| Ошибка запроса | Повторное чтение с backoff |
| Open, mergeable | Продолжение ожидания |
| Conflict | Проверка ownership и попытка восстановления |
| Conflict + human label | Ожидание без автоматического исправления |
| Cancellation | Завершение ожидания |

Это уже фактически конечный автомат, выраженный через цикл `for` и `switch`.

Такая реализация для Go вполне уместна.

### Исправление конфликтов

[conflict.go:151–321](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict.go#L151-L321).

Текущая стратегия:

- До трёх попыток проверки mergeability при технической ошибке.
- До трёх автоматических исправлений конфликта в рамках используемого repairer.
- Проверка через `git merge-tree`.
- Проверка опубликованного head до начала исправления.
- Проверка ancestry относительно предыдущего head и актуальной базы.
- Проверка отсутствия конфликтных маркеров.
- Контроль сохранения выполненных задач OpenSpec.
- Push без force.

При наличии reviewer опубликованный Ready PR сначала возвращается в Draft, затем исправляется и проходит review повторно.

Для опубликованного PR без выполняющегося worker создаётся отдельный worktree.

---

## 2.6. Фактическое завершение Issue

В [main.go:646–809](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L646-L809) итог работы преобразуется в один из четырёх `workResult`.

| Результат | Значение | `--once` | Cooldown |
|---|---|---:|---|
| `workMerged` | PR merged | Успех | Нет |
| `workHandoff` | Штатная передача человеку после лимита review | Успех | Нет |
| `workEscalated` | Техническая проблема, переданная человеку | Ошибка | Нет |
| `workFailed` | Остальная ошибка, включая closed PR | Ошибка | В continuous mode |

Особенность — отмена в нескольких местах представлена `workFailed`, а затем координатор проверяет состояние общего context.

Это создаёт неоднозначность между фактической ошибкой и отменой.

### Что происходит с Issue в GitHub

Фабрика обычно не закрывает обрабатываемый Issue непосредственно после merge.

При публикации в тело PR добавляется `Closes #N`, а закрытие Issue выполняется внешним механизмом GitHub.

Для архитектуры это принципиально:

**Merged PR и Closed Issue являются разными наблюдаемыми фактами.**

Между ними возможна задержка или отсутствие ожидаемой связи.

---

## 2.7. Жизненный цикл Feature и Milestone

```mermaid
flowchart TD
    Idle["Idle reconciliation"]
    FeatureFlag{"auto_close_features?"}
    LoadIssues["Загрузить Issue всех состояний"]
    Children["Checklist + Part of + subIssues"]
    Complete{"Есть дети и все закрыты?"}
    CloseFeature["Закрыть Feature с комментарием"]

    MilestoneFlag{"auto_close_milestone?"}
    ListMS["Загрузить release/* Milestones"]
    Eligible{"Open=0, Closed>0,<br/>нет cooldown?"}
    ArchiveFlag{"auto_archive_openspec?"}
    References["Определить OpenSpec changes"]
    Active{"Есть активные changes<br/>на origin/main?"}
    Existing{"Есть archive PR?"}
    Archive["Named worktree и archive coder"]
    Publish["Публикация archive PR"]
    Wait["Ожидание и исправление конфликтов"]
    Merged{"Merged?"}
    Verify["Обновить Milestone, Issue и origin/main"]
    Valid{"Условия выполнены?"}
    CloseMS["Закрыть Milestone"]
    Defer["Оставить открытым"]
    Cooldown["Ошибка и cooldown"]
    End["Завершить проход"]

    Idle --> FeatureFlag
    FeatureFlag -->|Да| LoadIssues --> Children --> Complete
    Complete -->|Да| CloseFeature --> MilestoneFlag
    Complete -->|Нет| MilestoneFlag
    FeatureFlag -->|Нет| MilestoneFlag

    MilestoneFlag -->|Нет| End
    MilestoneFlag -->|Да| ListMS --> Eligible
    Eligible -->|Нет| Defer
    Eligible -->|Да| ArchiveFlag
    ArchiveFlag -->|Нет| Verify
    ArchiveFlag -->|Да| References --> Active
    Active -->|Нет| Verify
    Active -->|Да| Existing
    Existing -->|Да| Wait
    Existing -->|Нет| Archive --> Publish --> Wait
    Wait --> Merged
    Merged -->|Нет| Cooldown
    Merged -->|Да| Verify
    Verify --> Valid
    Valid -->|Да| CloseMS --> End
    Valid -->|Нет| Defer
    Defer --> End
    Cooldown --> End
```

Основная реализация находится в [lifecycle.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go).

### Feature

`closeCompletedFeatures` — [lifecycle.go:127–211](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L127-L211).

Используются три источника дочерних задач:

- Checklist родительского Issue.
- `Part of #F` в теле других Issue.
- Нативные GitHub sub-issues.

Feature закрывается при наличии хотя бы одной найденной локальной дочерней задачи, подтверждённом закрытии локальных задач и отсутствии открытых внешних sub-issues.

Неизвестный локальный дочерний Issue препятствует закрытию.

### Milestone

`closeCompletedMilestones` — [lifecycle.go:232–271](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L232-L271).

Проверяется:

- Открытый Milestone.
- Префикс `release/`.
- Нулевое количество открытых Issue.
- Ненулевое количество закрытых.
- Отсутствие действующего cooldown.

После этого запускается `reconcileMilestone`.

### OpenSpec

[lifecycle.go:283–370](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L283-L370).

При включённом архивировании:

1. Загружаются Issue Milestone.
2. Из описания Milestone и тел Feature извлекаются ссылки на changes.
3. Обновляется `origin/main`.
4. Проверяется наличие соответствующих каталогов через `git ls-tree`.
5. При наличии активных changes ищется открытый archive PR.
6. Если его нет, запускается archive coder.
7. Выполняется ожидание merge.
8. Повторно проверяются Milestone и его Issue.
9. Проверяется отсутствие первоначальных и вновь обнаруженных changes.
10. Выполняется финальная проверка перед закрытием.

Это один из наиболее зрелых участков проекта. Особенно удачно, что первоначальное решение об eligibility не считается действительным после потенциально долгого ожидания.

### Особенность archive PR

Archive PR не проходит автоматический `reviewLoop`.

Он публикуется для человеческого review и merge.

Archive worktree удаляется после публикации, до завершения ожидания merge. Если позднее возникает конфликт, создаётся отдельный repair worktree.

Это отличается от обычного Issue worker, который сохраняет worktree и slot до завершения работы с PR.

---

## 2.8. Взаимодействие workers и lifecycle automation

```mermaid
sequenceDiagram
    participant P as Coordinator
    participant W1 as Worker 1
    participant W2 as Worker 2
    participant GH as GitHub
    participant RC as Conflict reconciler
    participant LC as Release lifecycle
    participant A as Archive runner

    P->>GH: Claims и available issues
    P->>W1: Issue 10
    P->>W2: Issue 11

    par Первый worker
        W1->>GH: Создать PR
        W1->>GH: Дождаться merge
        W1->>W1: Release registry и cleanup
        W1-->>P: workerDone
    and Второй worker
        W2->>GH: Создать PR и review
        W2->>GH: Дождаться результата
    end

    P->>P: Освободить первый slot
    P->>GH: Попытаться найти следующую задачу

    W2->>W2: Cleanup
    W2-->>P: workerDone
    P->>P: Освободить второй slot

    alt Continuous mode
        P->>GH: Discovery
        GH-->>P: Нет доступных задач
    else Once mode
        P->>P: Batch завершён
    end

    P->>RC: Проверить Ready PR
    RC->>GH: Найти конфликты
    RC-->>P: changed / failed

    P->>LC: Reconcile
    LC->>GH: Проверить Feature
    LC->>GH: Проверить Milestone

    opt Требуется архивирование
        LC->>A: Подготовить archive PR
        A->>GH: Опубликовать PR
        A->>A: Cleanup
        A-->>LC: PR URL
        LC->>GH: Ожидать merge
        LC->>GH: Повторно проверить eligibility
    end

    LC->>GH: Закрыть eligible Milestone
    LC-->>P: changed / failed
```

Ключевой факт:

**Lifecycle automation вызывается координатором, когда соблюдены условия простоя. Завершение отдельного PR не запускает эту автоматику непосредственно.**

Это подтверждается [main.go:397–462](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L397-L462).

В continuous mode необходимы одновременно:

- Успешный discovery.
- Ноль запущенных новых workers.
- Ноль активных workers.

В `--once`:

- Выполняется максимум один batch.
- После успешного discovery и завершения всех workers выполняется один idle pass.
- При ошибке discovery idle pass пропускается.

`combineIdle` выполняет несколько независимых проверок и агрегирует `changed` и `failed`.

[main.go:489–513](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L489-L513).

Ошибка одного reconciler не обязательно препятствует следующему.

Это осмысленная семантика, которую необходимо сохранить.

---

## 2.9. Карта фактических триггеров

| Действие | Триггер | Владелец |
|---|---|---|
| Поиск Issue | Наличие свободных slots и разрешение dispatch | `pool` |
| Получение claim | Решение о запуске Issue | `pool` |
| Подготовка worktree | Начало выполнения Issue | `issueWorker` |
| Запуск coder | Готовый prompt и worktree | `issueWorker` |
| Публикация PR | Успешный coder и пройденные проверки | `issueWorker` / `archiveRunner` |
| Review | Настроенный reviewer для Issue PR | `reviewLoop` |
| Исправление review | `request_changes` и оставшийся budget | `reviewLoop` |
| Исправление конфликта | Подтверждённый конфликт | `conflictRepairer` |
| Перевод Ready | Approval актуального SHA | `reviewLoop` |
| Прекращение наблюдения | Terminal state, escalation или cancellation | `mergeMonitor` |
| Снятие регистрации PR | Выход из выполняющегося сценария | `defer` |
| Удаление Issue worktree | Выход из worker | `defer` |
| Освобождение slot | Получение `workerDone` | `pool` |
| Cooldown Issue | `workFailed` в continuous mode | `pool` |
| Закрытие обычного Issue | Внешняя обработка связи PR и Issue | GitHub |
| Возобновление наблюдения Ready PR | Idle pass | `conflictReconciler` |
| Проверка Feature | Idle pass и включённый флаг | `lifecycleManager` |
| Проверка Milestone | Idle pass и включённый флаг | `lifecycleManager` |
| Запуск archive coder | Eligible Milestone, active changes, нет archive PR | `archiveRunner` |
| Удаление archive worktree | Завершение archive publication | `archiveRunner` |
| Закрытие Milestone | Повторно подтверждённая готовность | `lifecycleManager` |
| Публикация релиза | Событие Milestone или tag | GitHub Actions |
| Удаление runtime directory | Завершение процесса | `run` |

Эта таблица должна стать основой будущей архитектуры workflow.

---

# 3. Domain Model and Boundaries

## 3.1. Что является предметной областью dumb-factory

Предметная область проекта — **управляемая автоматизация выполнения задач разработки с сохранением человеческого контроля над интеграцией изменений**.

Фабрика принимает решение:

- Какую задачу можно выполнять.
- Можно ли начать её сейчас.
- Кто отвечает за её выполнение.
- Можно ли доверять результату.
- Можно ли его опубликовать.
- Нужно ли исправить результат.
- Когда следует прекратить автоматизацию.
- Когда более крупная единица работы считается завершённой.

Git, GitHub и AI harness предоставляют инструменты для исполнения этих решений.

---

## 3.2. Карта доменов

| Область | Категория | Почему |
|---|---|---|
| Work Selection and Scheduling | Core Domain | Определяет доступность и порядок работы |
| Issue Delivery | Core Domain | Основной пользовательский сценарий фабрики |
| PR Acceptance and Recovery | Core Domain | Условия публикации, review, исправлений и передачи человеку |
| Release Lifecycle | Supporting Domain | Автоматизирует завершение Feature и Milestone |
| OpenSpec Archiving | Supporting Domain | Специализированная часть release workflow |
| Agent Execution | Supporting / Generic | Реализует вызов выбранного исполнителя |
| Workspace Management | Generic Subdomain | Управляет техническими ресурсами |
| Process Ownership | Generic Subdomain | Обеспечивает эксклюзивность экземпляра |
| Telemetry and Reporting | Generic Subdomain | Предоставляет историю и наблюдаемость |
| CLI and Dashboard | Presentation | Представляет состояние пользователю |

Я бы не делал девять отдельных Bounded Contexts.

Для текущего проекта достаточно **трёх логических предметных границ**.

```mermaid
flowchart LR
    Scheduling["Scheduling<br/>Выбор и допуск работы"]
    Delivery["Delivery<br/>Issue и PR"]
    Release["Release<br/>Feature, Milestone, OpenSpec"]

    Scheduling -->|Назначенное Issue| Delivery
    Delivery -->|Результат попытки| Scheduling

    Scheduling -->|Idle reconciliation| Release
    Release -->|Работа с archive PR| Delivery

    Agents["Agent execution"]
    Workspace["Workspace"]
    GitHub["GitHub"]
    Telemetry["Telemetry"]

    Delivery --> Agents
    Delivery --> Workspace
    Delivery --> GitHub
    Scheduling --> GitHub
    Release --> GitHub
    Release --> Workspace

    Scheduling -.-> Telemetry
    Delivery -.-> Telemetry
    Release -.-> Telemetry
```

Отдельный контекст следует выделять, только когда он имеет собственные правила и причины для изменения.

Review и conflict recovery изменяют один и тот же PR и используют общие инварианты. Их разделение на полностью независимые домены создаст лишние согласования.

---

## 3.3. Ubiquitous Language

В проекте уже существует хорошая терминология, но некоторые понятия имеют несколько значений.

Я рекомендую формально закрепить следующие определения.

| Термин | Предлагаемое значение |
|---|---|
| Repository | Целевой GitHub-репозиторий фабрики |
| Issue | Внешняя единица работы |
| Candidate | Issue, рассматриваемый для выполнения |
| Eligible Issue | Issue, прошедший правила выбора |
| Claim | Причина, запрещающая повторный запуск Issue |
| Assignment | Назначение Issue конкретному slot |
| Slot | Единица доступной конкурентности |
| Attempt | Одна попытка выполнения работы |
| Run | Наблюдаемый запуск workflow с идентификатором |
| Worktree | Технический ресурс выполнения |
| Published PR | Проверенный существующий PR |
| Review Round | Один логический раунд проверки конкретного SHA |
| Repair Attempt | Одна попытка устранения конфликта |
| Handoff | Штатная передача человеку |
| Escalation | Передача человеку из-за технической или содержательной проблемы |
| Cooldown | Временное ограничение повторного выбора |
| Provider Pause | Временная недоступность провайдера для новых вызовов |
| Reconciliation | Сопоставление наблюдаемого состояния с требуемым |
| Checkpoint | Подтверждённая точка безопасного продолжения workflow |

Особенно важно различать:

- Issue и попытку его выполнения.
- Worker и slot.
- PR и наблюдателя PR.
- Handoff и ошибку.
- Review round и повторный технический вызов reviewer.
- Provider pause и failure.
- Статус телеметрии и разрешение на выполнение действий.

---

## 3.4. Entities и Value Objects

### Entity — Issue

Идентичность:

```go
type IssueID struct {
    Repo   string
    Number int
}
```

Сам Issue существует в GitHub. Создавать полноценную локальную модель его жизненного цикла с собственным хранилищем пока не требуется.

Фабрике достаточно наблюдаемого снимка.

### Entity — Pull Request

Идентичность PR определяется репозиторием и номером.

SHA является версией проверяемого содержимого.

```go
type PRRef struct {
    Repo   string
    Number int
}

type PRHead struct {
    Branch string
    SHA    string
}
```

Это позволяет избежать распространённой ошибки, когда URL, branch и SHA используются взаимозаменяемо для разных проверок.

Существующие `PRExpectation`, `VerifiedCheckout` и `PRSnapshot` уже являются хорошим началом такой модели.

### Entity — Attempt

Фабрика владеет жизненным циклом попытки выполнения.

```go
type Attempt struct {
    ID    string
    Issue IssueID
    Slot  int
}
```

Не нужно помещать в эту структуру worktree manager, logger, config, GitHub client и все зависимости.

### Value Objects

Оправданные кандидаты:

- `RepositoryID`.
- `PRRef`.
- `PRHead`.
- `ReviewDecision`.
- `RepairBudget`.
- `AttemptResult`.
- `MilestoneEligibility`.
- `ProviderID`.

Типы следует вводить там, где они исключают некорректное состояние или ошибочное использование параметров.

Оборачивать каждый `string` и `int` в отдельную структуру не потребуется.

---

## 3.5. Aggregates и владение инвариантами

Здесь агрегаты полезны как способ определить владельца согласованности состояния. Реализовывать классическую DDD-инфраструктуру для них не нужно.

| Логический агрегат | Инварианты | Владелец |
|---|---|---|
| Scheduler state | Один Issue на slot, уникальность активных Issue, предел slots | Coordinator |
| Issue attempt | Один текущий исполнитель, корректное освобождение ресурсов | Issue workflow |
| PR execution | Проверенная ветка, допустимый SHA, ограниченные repair/review | PR workflow |
| Provider availability | Один recovery probe, согласованная пауза | Pause coordinator |
| Release decision | Milestone закрывается только после всех проверок | Release reconciler |
| Telemetry snapshot | Последовательная запись, согласованное представление | Store writer |

Не следует создавать локальный Aggregate, включающий Repository → Milestone → Feature → Issue → PR.

Такая структура подразумевала бы транзакционную согласованность, которой фабрика не обладает.

---

## 3.6. Domain Services и Application Services

### Domain Services

Это небольшие функции, выражающие самостоятельные правила:

```go
func EligibleIssue(i Candidate, policy SelectionPolicy) bool
func DecideReview(s ReviewState, verdict Verdict) ReviewAction
func DecideConflict(s ConflictState) ConflictAction
func FeatureComplete(children []ChildState) bool
func MilestoneEligible(m MilestoneState) bool
```

Они не должны:

- Запускать `git`.
- Вызывать `gh`.
- Записывать телеметрию.
- Читать конфигурационные файлы.
- Выполнять `time.Sleep`.
- Создавать горутины.

### Application Services

Это сценарии с I/O и управлением временем жизни:

```go
func (s *Scheduler) Run(ctx context.Context) Report
func (w *IssueWorkflow) Run(ctx context.Context, a Assignment) Result
func (p *PullWorkflow) Monitor(ctx context.Context, pr PRRef) Result
func (r *Reconciler) Reconcile(ctx context.Context) PassResult
```

Подобное разделение даст большую часть преимуществ DDD с минимальной структурной стоимостью.

---

## 3.7. Границы транзакций

У фабрики нет единой транзакции, охватывающей:

- Локальную файловую систему.
- Локальные Git refs.
- Удалённый репозиторий Git.
- GitHub API.
- AI-провайдера.
- Телеметрию.

Поэтому целевая модель согласованности должна строиться на следующих механизмах:

1. Проверка предусловий.
2. Выполнение одного внешнего действия.
3. Получение подтверждения или обнаружение неопределённого результата.
4. Повторное чтение затронутого внешнего состояния.
5. Продолжение только при подтверждённой безопасности.

Пример — timeout при `gh pr create`.

Timeout не доказывает, что PR не был создан. Перед повторной публикацией необходимо проверить существующие PR по репозиторию, ветке и ожидаемому head.

Это фундаментальное свойство всего проекта.

---

# 4. Architecture Findings

## 4.1. Классификация

- **Дефект** — существует конкретный путь исполнения с некорректным результатом.
- **Риск** — архитектура допускает проблему при определённых условиях.
- **Улучшение** — текущее решение работоспособно, но повышает стоимость изменений.
- **Незавершённая функция** — возможность предусмотрена активной спецификацией и ещё реализуется.

Оценка стоимости:

| Размер | Ориентировочная работа |
|---|---|
| S | До одного инженерного дня |
| M | 1–3 дня |
| L | 3–7 дней |
| XL | Более недели, желательно разбить |

Оценки включают тестирование и сделаны для инженера, знакомого с кодовой базой.

## 4.2. Сводка

| ID | Проблема | Тип | Приоритет | Цена |
|---|---|---|---|---|
| A01 | Checkout не связывается с целевым repo при запуске | Дефект | High | M |
| A02 | Ошибки чтения Git маскируются отсутствием файла | Дефект | High | M |
| A03 | Неполные GitHub-данные могут считаться полными | Дефект | High | M |
| A04 | Отмена способна скрыть уже случившуюся ошибку | Дефект | High | M |
| A05 | Недостаточная проверка ownership при idle repair | Риск | High | M |
| A06 | Разрозненное состояние и бюджеты PR | Риск | High | L |
| A07 | Неопределённый результат внешних операций | Риск | High | L |
| A08 | Нет полноценного восстановления Draft workflow | Ограничение | High | XL |
| A09 | Финальная строка `--once` выводится до cleanup | Дефект | Medium | S |
| A10 | Lifecycle блокирует scheduler | Риск | Medium | L |
| A11 | Неоднозначное обнаружение archive PR | Риск | High | M |
| A12 | Слишком много ответственностей в `main` | Улучшение | Medium | L |
| A13 | `runner` объединяет несвязанные обязанности | Улучшение | Medium | L |
| A14 | Правила отбора смешаны с GitHub I/O | Улучшение | Medium | M |
| A15 | Дублирование конфигурации и создания harness | Улучшение | Medium | M |
| A16 | Глобальные изменяемые зависимости тестов | Риск | Medium | M |
| A17 | Неполная сериализация изменений Git | Риск | Medium | M |
| A18 | Недостаточно точная семантика ошибок review | Риск | Medium | M |
| A19 | Последнее обновление телеметрии можно потерять | Риск | High | M |
| A20 | Незавершённая интеграция квот провайдеров | Незавершённая функция | High | L |
| A21 | Смешение mutable state и результата reconciliation | Улучшение | Medium | S |
| A22 | Рост стоимости обработки истории телеметрии | Риск | Low | M |

Подтверждённых проблем категории Critical по результатам статического ревью я не обнаружил.

---

## A01. Checkout не связывается с целевым репозиторием при запуске

**High · Дефект · M**

### Код

- [main.go:85–108](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L85-L108).
- [main.go:940–947](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L940-L947) — `gitRepoRoot`.
- [lifecycle.go:568–571](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L568-L571).
- [lifecycle.go:631–637](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L631-L637).
- [identity.go:213–243](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/identity.go#L213-L243) — `verifyOrigin`.

### Проблема

Конфигурация определяет GitHub-репозиторий. Локальный Git-репозиторий определяется из текущей директории процесса.

На startup эти идентичности не сверяются.

При публикации PR проверка выполняется, но некоторые действия lifecycle происходят без неё.

### Сценарий

1. Пользователь запускает фабрику в checkout репозитория B.
2. Config указывает репозиторий A.
3. GitHub возвращает eligible Milestone репозитория A.
4. Фабрика проверяет `openspec/changes/...` через `origin/main` репозитория B.
5. Изменения отсутствуют в B.
6. Фабрика может закрыть Milestone в A.

Дополнительная проблема — `gitRepoRoot` при ошибке Git возвращает текущую директорию, маскируя невозможность определить checkout.

### Архитектурная причина

Идентичность репозитория проверяется как частное условие публикации PR. Фактически это инвариант всего экземпляра фабрики.

### Рекомендация

На startup создать проверенный repository scope.

```go
type Repository struct {
    Name string
    Root string
}
```

Перед discovery и lifecycle проверить:

- Формат GitHub repository.
- Наличие Git checkout.
- Соответствие fetch remote.
- Соответствие push remote там, где требуется публикация.

Проверки публикации сохранить, поскольку агент может изменить локальное состояние после startup.

**Альтернатива:** проверять repository identity перед каждой операцией lifecycle. Это дороже и легче пропустить новый путь исполнения.

**Риск рефакторинга:** изменение поведения локальных тестовых checkout и конфигураций с нестандартными remote. Требуются characterization tests для поддерживаемых URL.

---

## A02. Ошибки Git могут интерпретироваться как отсутствие файла

**High · Дефект · M**

### Код

[mergeability.go:199–286](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/mergeability.go#L199-L286).

В частности, `showFile`:

```go
out, err := gitRunner(ctx, workDir, "show", rev+":"+p)

if cerr := ctx.Err(); cerr != nil {
    return "", false, fmt.Errorf("verify resolution: %w", cerr)
}

if err != nil {
    return "", false, nil
}
```

### Проблема

Любая ошибка `git show`, кроме отмены родительского context, считается отсутствием файла.

Это включает ошибки Git, повреждённые объекты и timeout внутренней команды.

Дополнительно `verifyTaskCompletions` считает потерей завершения только переход из `taskDone` в `taskOpen`. Исчезнувшая строка возвращает нулевое состояние и проверку не нарушает.

### Сценарий

Две ветки завершают соседние задачи OpenSpec. При разрешении конфликта агент удаляет одну строку полностью.

Проверка может разрешить push, хотя информация о завершённой задаче потеряна.

Аналогичная ситуация возникает при ошибке чтения файла.

### Причина

Смешаны три состояния:

- Файл подтверждённо отсутствует.
- Файл существует.
- Состояние файла установить не удалось.

### Рекомендация

Разделить проверку наличия пути и чтение объекта.

```go
type FileState struct {
    Exists  bool
    Content string
}

func ReadTrackedFile(
    ctx context.Context,
    revision string,
    path string,
) (FileState, error)
```

Отдельно определить политику удаления и перемещения `tasks.md`, включая корректную архивацию.

Если выполненный task исчез из сохранившегося файла без подтверждённого основания, результат считать неоднозначным.

**Альтернатива:** передавать человеку любой конфликт, затрагивающий перемещение OpenSpec tasks.

**Риск:** слишком строгая проверка способна заблокировать легитимное архивирование или переименование задач. Нужны отдельные тесты этих случаев.

---

## A03. Неполные GitHub-данные могут считаться полными

**High · Дефект · M**

### Код

- [pagination.go:66–93](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/pagination.go#L66-L93).
- [pagination.go:157–167](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/pagination.go#L157-L167).
- [pagination.go:221–237](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/pagination.go#L221-L237).
- [issues.go:223–234](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/issues.go#L223-L234).
- [issues.go:242–306](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/issues.go#L242-L306).

### Проблема

Внешние структуры GraphQL частично декодируются в Go value types.

Например, отсутствующий `pageInfo` превращается в:

```go
pageInfo{
    HasNextPage: false,
    EndCursor:   "",
}
```

Отсутствующий `closingIssuesReferences` на первой странице PR также может выглядеть как пустая связь.

REST helper принимает пустой успешный вывод и JSON `null` как завершившийся пустой список.

### Сценарий

Ответ содержит connection, но не содержит ожидаемых полей пагинации или списка `nodes`.

Фабрика считает, что больше данных нет, и может:

- Пропустить блокирующий Issue.
- Не увидеть существующий PR claim.
- Преждевременно закрыть Feature.

Это расходится с требованиями полноты данных.

### Рекомендация

Внутри GitHub-адаптера различать отсутствующие значения и подтверждённые пустые результаты.

```go
type connection[T any] struct {
    PageInfo *pageInfo `json:"pageInfo"`
    Nodes    *[]T      `json:"nodes"`
}
```

После декодирования выполнять явную проверку обязательных полей.

Некорректное состояние должно возвращать `ErrIncomplete`.

**Альтернатива:** валидировать только критические соединения claims, blockers и sub-issues.

**Риск:** часть существующих fake fixtures, вероятно, потребуется дополнить реальными обязательными полями.

---

## A04. Отмена может скрыть уже произошедшую ошибку

**High · Дефект · M**

### Код

- [main.go:372–395](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L372-L395).
- [main.go:646–809](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L646-L809).
- [once_exit_test.go:149–175](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/once_exit_test.go#L149-L175).

Координатор определяет неуспех примерно так:

```go
canceled := ctx.Err() != nil

switch {
case !d.result.failed():
    report.succeeded++
case !canceled:
    report.failed++
}
```

### Сценарий

1. Первый worker завершил работу технической ошибкой.
2. Его `workerDone` уже находится в buffered channel.
3. Пользователь отправляет SIGTERM.
4. Coordinator получает результат после отмены context.
5. Ошибка не учитывается в итоговом отчёте.

В зависимости от порядка выполнения `--once` может вернуть `0`, хотя операционная ошибка произошла до отмены.

### Причина

Причина завершения определяется по состоянию окружающей среды в момент обработки результата.

### Рекомендация

Передавать окончательный результат из worker явно.

```go
type Outcome uint8

const (
    OutcomeUnknown Outcome = iota
    Merged
    HandedOff
    Escalated
    Failed
    Canceled
)
```

В coordinator:

```go
switch result.Outcome {
case Merged, HandedOff:
    report.Succeeded++
case Failed, Escalated:
    report.Failed++
case Canceled:
    report.Canceled++
}
```

Сохранять текущий пользовательский контракт exit codes.

**Альтернатива:** добавить к `workerDone` отдельный флаг отмены. Это дешевле, но допускает противоречивые комбинации.

**Риск:** потребуется внимательно классифицировать ситуации, когда отмена происходит одновременно с ошибкой внешнего процесса.

---

## A05. Ownership опубликованного PR недостаточно защищён при idle recovery

**High · Риск · M**

### Код

- [conflict_resume.go:270–310](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L270-L310).
- [conflict_resume.go:315–397](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L315-L397).
- [conflict_resume.go:161–229](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L161-L229).
- [merge_monitor_test.go:383–430](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/merge_monitor_test.go#L383-L430).

### Проблема

Первичный список PR проверяется через `tracked`.

Свежий snapshot проверяется через `candidate`.

Набор проверок различается.

В частности, повторная проверка не требует наличия `agent:*`. Первоначальный SHA и head branch из списка также не сопоставляются явно со свежим snapshot до передачи его repairer.

После restart отсутствует долговременное знание последнего SHA, подтверждённого фабрикой.

### Сценарий

Между получением списка открытых PR и подробным запросом пользователь меняет состояние PR или снимает label.

Фабрика может принять новое состояние за исходный контекст своей работы.

Проверка `PrepareBranch` защищает от части подобных проблем, но не подтверждает происхождение удалённого SHA.

### Рекомендация

Создать единую функцию проверки допуска к автоматическому repair:

```go
func CanRepair(
    expected Ownership,
    current PRSnapshot,
) RepairDecision
```

Она должна различать:

- Разрешено.
- Временно недостаточно данных.
- Изменено человеком.
- Требуется ручное вмешательство.
- PR уже завершён.

Повторно проверять все значимые признаки перед изменением GitHub и push.

**Альтернатива:** после restart разрешать только наблюдение за PR без автоматической модификации, если происхождение head установить невозможно. Это более консервативная политика и потребует согласования с OpenSpec.

**Риск:** слишком строгий контроль может заблокировать существующий сценарий восстановления Ready PR без старых checkpoints.

---

## A06. Бюджеты и состояние PR распределены между разными объектами

**High · Риск · L**

### Код

- [conflict.go:78–123](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict.go#L78-L123).
- [conflict_resume.go:112–153](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L112-L153).
- [conflict_resume.go:220–229](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L220-L229).
- [conflict_resume.go:239–256](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L239-L256).
- [lifecycle.go:717–750](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L717-L750).
- [merge_monitor.go:246–293](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/merge_monitor.go#L246-L293).

### Проблема

Состояние работы над PR распределено между:

- `conflictRepairer.repairs`.
- `publishedRepair.used`.
- `conflictReconciler.attempted`.
- `mergeMonitor.head`.
- `reviewLoop.escalation`.
- `reviewLoop.writeFailed`.
- `prRegistry.active`.

Внутри обычного Issue workflow значительная часть состояния используется согласованно.

Но при смене владельца PR информация передаётся неполно.

### Конкретный пример

Архивная ветка может израсходовать несколько попыток исправления до публикации.

После публикации archive worktree удаляется, дальнейшие исправления выполняются через другой `publishedRepair`.

Счётчик первоначального `conflictRepairer` туда не передаётся.

Документация описывает общий лимит исправлений на ветку.

См. [docs/architecture.md:261–269](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/docs/architecture.md#L261-L269).

### Рекомендация

Сделать состояние и границы бюджета явными.

```go
type RepairBudget struct {
    Limit int
    Used  int
}

type PRExecution struct {
    PR       PRRef
    Head     PRHead
    Repairs  RepairBudget
    Review   ReviewState
}
```

Владельцем состояния должен быть выполняющийся PR workflow.

При передаче работы состоянием обмениваются явно.

Отдельно определить, что означает budget:

- На одну попытку workflow.
- На одну ветку.
- На PR в пределах процесса.
- На PR между перезапусками.

Действующий контракт необходимо уточнить, прежде чем сохранять счётчик между процессами.

**Альтернатива:** общий процессный registry с бюджетами. Проще внедрить, но он увеличивает объём разделяемого mutable state.

**Риск:** случайное объединение review budget и conflict budget изменит существующее поведение.

---

## A07. Неопределённый результат внешних операций не выделен как отдельное состояние

**High · Риск · L**

### Код

- [publish.go:93–149](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/publish.go#L93-L149).
- [review_loop.go:175–210](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go#L175-L210).
- [review_loop.go:267–305](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go#L267-L305).
- [lifecycle.go:507–525](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L507-L525).
- [hostcmd.go:55–93](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/hostcmd/hostcmd.go#L55-L93).

### Проблема

Текущая модель оперирует в основном `success/error`.

Но внешние операции могут закончиться в трёх состояниях:

| Состояние | Пример |
|---|---|
| Подтверждён успех | GitHub вернул URL созданного PR |
| Подтверждён отказ | GitHub отверг запрос |
| Результат неизвестен | Соединение оборвалось после отправки запроса |

### Сценарии

- Push выполнен, создание PR завершилось ошибкой.
- PR создан, но URL не получен.
- Комментарий опубликован, ответ потерян.
- Ready установлен, команда завершилась timeout.
- Milestone закрыт, ответ не дошёл до клиента.

При последующем выполнении возможны дублирование комментариев, повторные агенты или лишняя escalation.

### Рекомендация

Для операций записи ввести явную семантику `unknown outcome`.

```go
type WriteState uint8

const (
    WriteUnknown WriteState = iota
    WriteConfirmed
    WriteRejected
)
```

Применить её только к действительно значимым внешним операциям.

После неопределённого результата выполнять ограниченное повторное чтение.

**Альтернатива:** оставлять существующий `error`, но документировать внутри каждой операции обязательную проверку postcondition.

Для текущего масштаба второй вариант вполне достаточен.

**Риск:** слишком агрессивная автоматическая проверка может принять чужое действие за собственное. Нужна проверка identity, branch, SHA и при необходимости идентификатора операции.

---

## A08. Незавершённый Draft workflow не восстанавливается полностью

**High · Ограничение · XL**

### Код

- [conflict_resume.go:304–310](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L304-L310).
- [issues.go:242–343](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/issues.go#L242-L343).
- [review_loop.go:104–224](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go#L104-L224).

### Сценарий

1. Создан Draft PR.
2. Reviewer вернул `request_changes`.
3. Комментарий опубликован.
4. Процесс аварийно завершился.
5. После restart открытый PR продолжает занимать Issue.
6. `conflictReconciler` пропускает Draft.
7. Исполнение review автоматически не продолжается.

Это восстанавливаемое вручную состояние.

В `d01b897` уже существует предложение [resume-pr-review](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/openspec/changes/resume-pr-review/specs/pr-review-resume/spec.md).

Оно предусматривает явный `resume`, проверку history и долговременную запись состояния. Направление соответствует обнаруженной архитектурной потребности.

### Рекомендация

Отдельное восстановление PR workflow вводить по этой спецификации.

Минимальная полезная запись:

```go
type ReviewCheckpoint struct {
    Version     int
    PR          PRRef
    Issue       int
    HeadSHA     string
    Round       int
    MaxRounds   int
    PendingStep Step
}
```

Для реального resume также нужны подтверждения уже совершённых действий, сведения об ownership и необходимые результаты review.

Не следует автоматически возобновлять любой обнаруженный Draft.

**Альтернатива:** восстановление исключительно из GitHub comments. Это возможно только при доказуемой полноте и подлинности истории.

**Риск:** ошибочное восстановление способно повторить push или затронуть изменения человека. Поэтому рекомендую отдельную функциональную инициативу после стабилизации PR workflow.

---

## A09. Финальная строка `--once` выводится раньше cleanup

**Medium · Дефект · S**

### Код

- [main.go:101–107](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L101-L107).
- [main.go:402–425](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L402-L425).
- [main.go:468–486](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L468-L486).
- [once_exit_test.go:120–138](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/once_exit_test.go#L120-L138).

### Проблема

`pool.run` записывает финальный отчёт.

После возврата из него срабатывает `defer wm.Close()`, который выводит ещё одну строку.

README обещает, что последней строкой будет:

```text
completed single-batch run (--once); exiting
```

На уровне полного процесса это обещание не выполняется.

Существующий тест проверяет последнюю строку `pool`, а не всего CLI.

### Рекомендация

Координатор возвращает структурированный отчёт. CLI публикует его после завершения cleanup.

```go
report := app.Run(ctx)
app.Shutdown()
printFinalReport(logger, report)
return report.ExitCode()
```

Защитные `defer` для аварийных выходов сохранить.

**Альтернатива:** зарегистрировать финальный `defer` раньше остальных cleanup, соблюдая порядок LIFO. Дешевле, но менее очевидно.

**Риск:** повторное логирование при ошибках startup или cancellation.

Эта проблема уже предусмотрена задачей D4.3 активного изменения `progress-and-cost-dashboard`.

---

## A10. Продолжительные lifecycle-операции блокируют scheduler

**Medium · Риск · L**

### Код

- [main.go:434–439](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L434-L439).
- [lifecycle.go:507–525](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L507-L525).
- [lifecycle.go:591–626](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L591-L626).
- [conflict_resume.go:278–299](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L278-L299).

### Сценарий

Фабрика завершила предыдущий релиз и создала archive PR.

Пользователь не выполняет merge несколько часов.

В это время появляются задачи следующего релиза.

Все slots свободны, но coordinator находится внутри `waitForArchiveMerge`.

Аналогично последовательные проверки Ready PR с неизвестной mergeability могут задерживать discovery.

При четырёх чтениях с backoff 5, 10 и 20 секунд один PR способен добавить 35 секунд ожидания, не считая времени GitHub-запросов.

### Рекомендация

Сейчас сохранить синхронный lifecycle, поскольку это явно задокументированное поведение.

Сделать границу ожидания видимой:

```go
type ArchiveStatus struct {
    PR      PRRef
    Pending bool
    Merged  bool
}
```

Если появится реальная необходимость параллельно выполнять следующий релиз, перейти к периодическому наблюдению archive PR в отдельных проходах reconciliation.

**Альтернатива:** отдельная горутина для archive workflow. Она создаст дополнительные условия синхронизации, ограничения слотов и конкуренцию за Git.

**Риск:** изменение поведения нарушит текущую семантику `--once`, idle-only и ожидания архива. Требуется отдельное изменение OpenSpec.

---

## A11. Обнаружение существующего archive PR имеет недостаточно строгие условия

**High · Риск · M**

### Код

- [internal/github/lifecycle.go:231–258](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/lifecycle.go#L231-L258).
- [lifecycle.go:248–267](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L248-L267).
- [lifecycle.go:591–626](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L591-L626).
- [conflict_resume.go:103–105](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L103-L105).
- [lifecycle_test.go:353–371](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle_test.go#L353-L371).

### Проблема

`FindOpenArchivePR` проверяет имя ветки и частично репозиторий источника.

При этом:

- Отсутствующий head repository может быть принят.
- Base branch не проверяется.
- Принадлежность PR ожидаемому Milestone не проверяется.
- `isArchiveBranch` распознаёт префикс без строгого разбора номера.
- `mergeMonitor` проверяет identity преимущественно в ветке конфликта.

Дополнительно поиск существующего archive PR вызывается после первичной проверки `OpenIssues == 0`.

Если внешний счётчик открытых элементов Milestone учитывает прикреплённый archive PR, путь reuse может не выполняться до его закрытия. Это необходимо проверить на реальных сохранённых ответах API. Существующий fake test задаёт готовый Milestone отдельно от открытого archive PR.

### Рекомендация

Сделать поиск archive PR возвращающим проверенную структуру вместо одного URL.

```go
type ArchivePR struct {
    Ref       PRRef
    Head      PRHead
    Base      string
    Milestone int
}
```

Перед reuse подтвердить все необходимые признаки.

Разделить два вопроса:

1. Можно ли начинать новое архивирование?
2. Нужно ли продолжать наблюдение уже начатого архивирования?

**Альтернатива:** использовать существующий `FetchPRSnapshot`, дополнив его недостающими данными.

**Риск:** более строгая проверка может потребовать ручного решения для старых PR без корректного Milestone.

---

## A12. `package main` имеет слишком много причин для изменения

**Medium · Улучшение · L**

### Код

- [main.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go).
- [lifecycle.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go).
- [review_loop.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go).
- [merge_monitor.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/merge_monitor.go).
- [conflict.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict.go).
- [conflict_resume.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go).

Изменение любого из перечисленных аспектов затрагивает центральный пакет:

- CLI.
- Scheduling.
- Agent configuration.
- Review.
- Conflict recovery.
- Release automation.
- Quota pause.
- Exit reporting.
- Будущая телеметрия.

Сам размер `main.go` в 947 строк вторичен. Функция `issueWorker.run` объединяет большую часть прикладного сценария с конкретными адаптерами.

### Рекомендация

Сначала структурировать файлы по сценариям внутри существующего пакета.

Затем выделить устойчивые границы в `internal/factory`, `internal/delivery`, `internal/release`.

**Альтернатива:** сохранить весь прикладной код в `main`, но разбить на небольшие файлы. Это подходящий первый этап.

**Риск:** преждевременное выделение пакетов приведёт к экспорту слишком большого числа типов и появлению интерфейсов только ради компиляции.

---

## A13. `internal/runner` объединяет независимые ответственности

**Medium · Улучшение · L**

### Код

| Файл | Текущая ответственность |
|---|---|
| [coder.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/coder.go) | AI coder |
| [reviewer.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/reviewer.go) | AI reviewer |
| [harness.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/harness.go) | Subprocess и JSON |
| [identity.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/identity.go) | Git и GitHub identity |
| [publish.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/publish.go) | Push, создание PR, labels, форматирование |
| [mergeability.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/mergeability.go) | Git merge, OpenSpec checks и GitHub snapshot |
| [pr_watcher.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/pr_watcher.go) | Политика ожидания PR |

В 0.0.6 добавляются обработка quota, потоков, метрик и pause coordination.

### Проблема

При добавлении нового AI-провайдера разработчик работает в пакете, который также содержит бизнес-правила PR и детальную обработку Git.

В `mergeability.go` соседствуют проверка локальных Git-объектов и декодирование `gh pr view`.

### Рекомендация

Постепенно распределить ответственность:

- `runner` — AI harness, subprocess, structured output, provider-specific transport.
- `git` — checkout, ancestry, merge checks, refs.
- `github` — запросы GitHub, PR snapshot, создание PR, comments и labels.
- `delivery` — управление публикацией, verification policy, review и ожидание.

**Альтернатива:** оставить `runner` единым пакетом и разделить файлы на тематические группы. Краткосрочно допустимо.

**Риск:** циклические зависимости при механическом переносе функций. Сначала необходимо выделить прикладные операции и их входные типы.

---

## A14. Решения о выборе Issue смешаны с GitHub I/O

**Medium · Улучшение · M**

### Код

[issues.go:116–190](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/issues.go#L116-L190).

`NextWorkableIssues` одновременно:

- Загружает Issue.
- Выполняет фильтрацию.
- Обращается за зависимостями.
- Применяет правила допуска.
- Обрабатывает ошибки.
- Формирует сообщения логирования.
- Ограничивает выдачу.

### Сценарий

Для добавления приоритета по label или предпочтения определённого Milestone придётся изменять GitHub-адаптер.

Новые тесты политики будут зависеть от подготовки ответов `gh`.

### Рекомендация

Оставить загрузку в GitHub-адаптере, а последовательность применения правил перенести в scheduling.

```go
func DecideCandidate(c Candidate) Decision {
    switch {
    case c.Active || c.Claimed:
        return SkipClaimed
    case c.OnCooldown:
        return SkipCooldown
    case c.Feature:
        return SkipParent
    case !c.LabelMatches:
        return SkipLabel
    case !c.BlockersKnown:
        return DeferUnknown
    case c.Blocked:
        return SkipBlocked
    default:
        return Select
    }
}
```

Сохранить ленивый запрос blockers. Не нужно загружать граф всех зависимостей, если для заполнения slots достаточно двух кандидатов.

**Альтернатива:** выделить только чистую функцию ранжирования и оставить остальное в текущем API.

**Риск:** неосторожный рефакторинг увеличит число запросов GitHub.

---

## A15. Дублирование правил AI-провайдеров и создания агентов

**Medium · Улучшение · M**

### Код

- [config.go:63–149](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/config/config.go#L63-L149).
- [harness.go:20–63](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/harness.go#L20-L63).
- [coder.go:91–141](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/coder.go#L91-L141).
- [reviewer.go:93–138](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/reviewer.go#L93-L138).
- [main.go:857–910](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L857-L910).
- [lifecycle.go:760–770](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L760-L770).
- [review_loop.go:140–143](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go#L140-L143).

### Проблема

Правила нормализации провайдера находятся в нескольких местах.

`config.knownProvider` и `runner.normalizeProvider` имеют разные fallback-правила. Например, обработка суффикса `.exe` находится в runner.

Существует специальное поведение Antigravity непосредственно в review workflow.

Фабрики coder для Issue и archive повторяют большую часть конфигурации.

### Рекомендация

Выделить одну функцию разрешения Effective Agent и один объект создания исполнителей.

```go
type Agents struct {
    Coder    AgentSettings
    Reviewer AgentSettings
    LogDir   string
}

func (a Agents) NewCoder(run RunInfo) runner.Coder
func (a Agents) NewReviewer(run RunInfo) runner.Reviewer
```

Provider-specific подготовку evidence перенести ближе к соответствующему адаптеру или специализированному preparer.

**Альтернатива:** небольшая функция `newSubprocessCoder` с общей конфигурацией. Для начала этого достаточно.

**Риск:** нельзя случайно потерять поддержку legacy string coder, custom executable и нормализацию `agy`.

---

## A16. Изменяемые глобальные зависимости ограничивают тестируемость

**Medium · Риск · M**

### Код

- [issues.go:96](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/issues.go#L96).
- [publish.go:19–22](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/publish.go#L19-L22).
- [mergeability.go:77–80](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/mergeability.go#L77-L80).
- [publish_test.go:30–40](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/publish_test.go#L30-L40).
- [pagination_test.go:18–25](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/pagination_test.go#L18-L25).

В тестах подменяются package-level функции:

```go
var ghRunner = hostcmd.GH
var gitRunner = hostcmd.Git
```

Текущие тесты используют `t.Cleanup`, что помогает восстановить состояние.

Однако новый `t.Parallel()` способен создать гонку или взаимное влияние тестов.

### Рекомендация

Ввести конкретный клиент с function field.

```go
type Client struct {
    Run func(context.Context, ...string) (string, error)
}

func (c Client) ListOpenPRs(
    ctx context.Context,
    repo string,
) ([]PullRequest, error)
```

Production-конструктор устанавливает `hostcmd.GH`.

Каждый тест имеет собственный экземпляр.

**Альтернатива:** интерфейс transport с одним методом. Имеет смысл, если появится несколько реализаций транспорта.

**Риск:** большой механический diff. Переносить по одному семейству операций.

---

## A17. Mutex WorktreeManager не покрывает все изменения Git

**Medium · Риск · M**

### Код

- [worktree.go:37–43](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/git/worktree.go#L37-L43).
- [worktree.go:148–171](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/git/worktree.go#L148-L171).
- [publish.go:58–66](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/publish.go#L58-L66).
- [conflict.go:229–245](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict.go#L229-L245).

### Проблема

`WorktreeManager` сериализует вызовы своего `fetch` и операций worktree.

Одновременно `runner.SyncOriginMain` вызывает другой `git fetch` вне этого mutex.

Разные worktrees используют общую Git object database и часть refs.

### Сценарий

Один worker создаёт новый worktree и обновляет `origin/main`, другой проверяет mergeability перед Ready.

Оба выполняют Git fetch независимо.

Возможны временные ошибки обновления refs и получение разных снимков base.

### Рекомендация

Иметь одну точку обновления `origin/main` для данного локального checkout.

```go
func (r *Repository) RefreshMain(
    ctx context.Context,
) (CommitID, error)
```

Операция возвращает конкретный SHA, который используется в последующих проверках.

Сериализовать только пересекающиеся изменения общего состояния.

**Альтернатива:** оставить параллельные fetch и явно классифицировать временные конфликты Git refs как retryable.

**Риск:** общий mutex вокруг всех Git-команд сведёт на нет часть преимуществ slots. Его следует избегать.

---

## A18. Ошибки записи review имеют неоднозначную семантику

**Medium · Риск · M**

### Код

- [review_loop.go:175–215](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go#L175-L215).
- [review_loop.go:327–350](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go#L327-L350).
- [conflict.go:392–410](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict.go#L392-L410).

### Проблема

При ошибке публикации review comment выставляется `writeFailed`, но выполнение продолжается.

Если verdict — `approve`, PR может перейти в Ready даже при отсутствии опубликованного комментария.

`writeFailed` участвует в классификации handoff, но не влияет на успешное approval.

Отдельно `escalateConflict` возвращает `bool`, который во многих вызовах игнорируется.

### Сценарий

Reviewer одобрил изменение, GitHub временно не принял сообщение review, но принял `gh pr ready`.

История опубликованного review отсутствует, хотя PR считается автоматически одобренным.

Это особенно существенно для будущего `resume-pr-review`, который опирается на проверяемую историю.

### Рекомендация

Явно классифицировать внешние записи.

| Запись | Рекомендуемая семантика |
|---|---|
| Agent attribution label | Best-effort |
| Необязательная диагностика | Best-effort |
| Подтверждённая история review | Явная контрактная политика |
| Ready | Обязательная операция |
| Escalation comment и label | Отдельный результат доставки handoff |

До изменения политики approval сохранить текущее поведение characterization-тестом и согласовать требование OpenSpec.

**Альтернатива:** разрешать Ready с предупреждением и хранить локальное подтверждение review.

**Риск:** превращение comment в обязательную операцию изменит существующие сценарии и exit codes.

---

## A19. Последнее обновление общей телеметрии может быть потеряно

**High · Риск · M · 0.0.6**

### Код

- [writer.go:288–325](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/writer.go#L288-L325).
- [writer.go:379–450](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/writer.go#L379-L450).
- [writer.go:552–594](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/writer.go#L552-L594).
- [writer_test.go:344–389](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/writer_test.go#L344-L389).

### Проблема

`Writer.Update` неблокирующий.

```go
select {
case w.ch <- update{sum: r, ev: ev}:
    return true
default:
    w.dropped.Add(1)
    return false
}
```

Для промежуточного состояния это разумно. Следующее обновление содержит полный snapshot.

Но у terminal update может не быть следующего обновления.

В тесте перегрузки последнее состояние отправляется повторно до успешного принятия.

Это подтверждает необходимость отдельного контракта для финализации.

### Сценарий

1. Writer перегружен.
2. PR merged.
3. Последнее обновление со статусом `succeeded` отклонено.
4. Worker завершился.
5. В памяти или на диске запуск остаётся `running`.
6. При restart он может быть классифицирован как `interrupted`.

### Рекомендация

Разделить семантику сообщений:

```go
func (w *Writer) Progress(id string, note string, turn int)

func (w *Writer) Update(summary RunSummary, event *Event) bool

func (w *Writer) Finish(summary RunSummary) bool
```

Для `Finish` предусмотреть отдельное ограниченное хранение последнего состояния активных запусков или резервирование места для terminal updates.

Worker не должен бесконечно ждать медленный диск.

Ошибка persistence не должна превращать merged PR в failed Issue.

**Альтернатива:** ограниченная повторная попытка отправки на завершении с явной диагностикой потери terminal state.

**Риск:** нарушить требование о неблокирующей телеметрии или создать неограниченную очередь.

---

## A20. Неполная интеграция quota pause с workflow

**High · Незавершённая функция · L · 0.0.6**

### Код

- [quota_pause.go:142–165](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/quota_pause.go#L142-L165).
- [quota_pause.go:317–429](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/quota_pause.go#L317-L429).
- [pause.go:287–384](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/runner/pause.go#L287-L384).
- [harness-rate-limit-pause/tasks.md](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/openspec/changes/harness-rate-limit-pause/tasks.md).

### Фактическое состояние

Уже реализованы:

- Определение quota failure.
- Общая пауза провайдера.
- Единственный recovery probe.
- Остановка нового dispatch.
- Сохранение worktree при прерванной реализации Issue.
- Повторная проверка открытого Issue и claims.
- Поведение `--once`.

Для остальных ролей gate пока способен пропустить вызов с ошибкой. Полноценное продолжение review, fix, archive и conflict recovery остаётся в последующих задачах.

### Архитектурный риск

Если реализовать для каждой роли отдельный аналог `issueWorker.implement`, появятся несколько похожих циклов ожидания, повторной проверки и восстановления.

При этом правила повторной проверки действительно различаются.

### Рекомендация

Разделить общий механизм и предметное решение.

Общий механизм:

- Получение разрешения провайдера.
- Ожидание.
- Cancellation.
- Recovery probe.
- Учёт результата вызова.

Предметная логика:

- Проверка Issue перед возобновлением.
- Проверка Draft и SHA для review.
- Проверка branch и partial merge при repair.
- Проверка Milestone и существующего PR для archive.

Общую часть можно реализовать обычной функцией или декоратором.

Состояние конкретного шага должно оставаться у workflow.

**Альтернатива:** оставить отдельные циклы до завершения Q2.2–Q2.4 и извлечь общую часть после выявления реального дублирования.

Это безопасный вариант, если объём общего кода пока мал.

**Риск:** универсальная retry-обёртка может повторно выполнять уже совершённые внешние действия.

---

## A21. Mutable state одного прохода reconciliation хранится в менеджере

**Medium · Улучшение · S**

### Код

- [lifecycle.go:61–76](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L61-L76).
- [lifecycle.go:102–122](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L102-L122).
- [lifecycle.go:529–534](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L529-L534).

Поле `passFailed` очищается в начале прохода и изменяется несколькими вложенными функциями.

```go
m.passFailed = false
changed := m.reconcile(ctx)
return idleResult{
    changed: changed,
    failed:  m.passFailed && ctx.Err() == nil,
}
```

### Проблема

Сигнатуры вложенных функций возвращают `bool`, но часть результата передаётся через скрытое изменение объекта.

Это усложняет тестирование, анализ отмены и возможное повторное использование.

### Рекомендация

```go
type PassResult struct {
    Changed bool
    Failed  bool
}

func (r PassResult) Combine(other PassResult) PassResult {
    return PassResult{
        Changed: r.Changed || other.Changed,
        Failed:  r.Failed || other.Failed,
    }
}
```

Cooldown оставить состоянием reconciler.

**Альтернатива:** локальный объект прохода с методами записи ошибок.

**Риск:** минимальный, если сохранить существующую семантику частичных успехов.

---

## A22. Стоимость обновления телеметрии растёт с историей запусков

**Low · Риск · M · 0.0.6**

### Код

- [writer.go:611–667](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/writer.go#L611-L667).
- [recover.go:30–65](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/recover.go#L30-L65).
- [aggregate.go:149–208](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/aggregate.go#L149-L208).

### Проблема

Writer хранит историю runs в памяти.

При публикации snapshot проходит по всем runs, формирует список завершённых запусков, сортирует его и ограничивает количество видимых записей. При изменении агрегатов выполняется их пересчёт.

Восстановление загружает историю summaries.

Для небольшого проекта это приемлемо.

При десятках тысяч запусков стоимость публикации snapshot может начать влиять на задержки writer и частоту dropped updates.

### Рекомендация

Пока добавить benchmark с репрезентативным объёмом истории.

Переходить к incremental aggregates и ограниченному набору recent runs только после измерений.

**Альтернатива:** периодическая ротация истории с сохранением агрегатов.

**Риск:** оптимизация до измерений усложнит восстановление и создаст риск двойного подсчёта метрик.

---

# 4.3. Расхождения реализации, документации и OpenSpec

| Область | Контракт | Реализация | Оценка |
|---|---|---|---|
| Single factory | [README](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/README.md#L5), AGENTS | В 0.0.5 нет блокировки, в `d01b897` есть | Планомерная реализация |
| Последняя строка `--once` | [README:43–48](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/README.md#L43-L48) | Следом логируется cleanup | Подтверждённое расхождение |
| Полнота GitHub data | [issue-claim-tracking:66–75](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/openspec/specs/issue-claim-tracking/spec.md#L66-L75) | Некоторые отсутствующие поля принимаются пустыми | Дефект A03 |
| Сохранение выполненных OpenSpec tasks | [architecture:265](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/docs/architecture.md#L265) | Исчезнувшие строки могут пройти проверку | Дефект A02 |
| Общий repair budget | [architecture:265](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/docs/architecture.md#L265) | Возможен новый счётчик при смене workflow | Риск A06 |
| Комментарий каждого review | [automated-pr-review:39–51](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/openspec/specs/automated-pr-review/spec.md#L39-L51) | Ошибка комментария не всегда препятствует Ready | Неоднозначная политика |
| Внешние sub-issues | [feature-auto-close:21–44](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/openspec/specs/feature-auto-close/spec.md#L21-L44) | Только закрытые внешние дети без локальных приводят к skip | Требуется уточнение |
| Archive PR reuse | [milestone-auto-release:32–49](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/openspec/specs/milestone-auto-release/spec.md#L32-L49) | Проверки identity и eligibility требуют уточнения | Риск A11 |
| Codex stdout fallback | [multi-harness-coder:19–22](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/openspec/specs/multi-harness-coder/spec.md#L19-L22) | В 0.0.6 результат берётся только из output file | Активное изменение контракта |
| Формат Claude и agy | Действующие спецификации описывают JSON | В 0.0.6 используется streaming JSON | Активная миграция |
| Telemetry writer и heartbeat | Активный `progress-and-cost-dashboard` | Компоненты реализованы, основной CLI ещё не подключён | D4.1 |
| Dashboard | Roadmap 0.0.6 | Пакет существует, `--ui` ещё не подключён | D4.2 |
| Quota resume для всех ролей | Активный `harness-rate-limit-pause` | Полностью интегрирована только implementation | Q2.2–Q2.4 |
| Release eligibility | `release/*` в lifecycle | GitHub Actions дополнительно требует допустимый формат версии | Разные уровни контракта |

Последняя строка важна для понимания границ ответственности.

Фабрика может закрыть Milestone с префиксом `release/`, который затем не пройдёт проверку формата версии в [release.yml:28–57](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/.github/workflows/release.yml#L28-L57).

Я бы не переносил SemVer validation в фабрику автоматически. Это изменение политики release, которое следует сначала закрепить в спецификации.

---

# 5. Design Pattern Recommendations

## 5.1. Сводная таблица

| Область | Текущая проблема | Паттерн | Альтернативы | Выгода | Цена усложнения | Вердикт |
|---|---|---|---|---|---|---|
| Issue workflow | Много обязанностей в `run` | Explicit Orchestrator | Набор функций | Видимый порядок шагов | Низкая | Применить сейчас |
| Review | Циклы, повторные проверки, разные исходы | Локальный FSM | `for` и `switch` | Проверяемые переходы | Низкая | Применить сейчас |
| Conflict recovery | Бюджеты и повторные проверки | Policy + state | Текущий repairer | Единые правила | Низкая | Применить сейчас |
| Feature и Milestone | Состояние меняется извне | Reconciliation Loop | События merge | Восстановление и идемпотентность | Уже реализован | Сохранить |
| Cleanup | Ресурсы должны освобождаться при любом выходе | Scoped resource ownership | Finalizer chain | Надёжность | Минимальная | Сохранить |
| Действия после PR | Разные владельцы и гарантии | Chain of Responsibility | Явная последовательность | Мало пользы | Высокая | Отказаться |
| Последовательная подготовка данных | Повторяемые преобразования | Pipeline | Обычные функции | Ясность отдельных преобразований | Низкая | Локально |
| Выбор Issue | Политика встроена в GitHub | Strategy / Policy | Function parameter | Локальность выбора | Низкая | Применить частично |
| AI providers | Разные CLI и форматы | Adapter | Provider switch | Изоляция интеграций | Уже реализован частично | Усилить |
| Создание агентов | Повторяется wiring | Factory function | Общий constructor | Устранение дублирования | Низкая | Применить сейчас |
| Provider quota | Повторяющаяся проверка допуска | Decorator | Явная обёртка функции | Один механизм допуска | Средняя | Применить локально |
| Правила eligibility | Условия распределены по I/O | Specification / Policy | Чистые функции | Табличные тесты | Низкая | Применить сейчас |
| GitHub access | Глобальные функции | Consumer-owned ports | Function fields | Тестируемость | Низкая | Постепенно |
| Хранение checkpoint | Требуется восстановление | Узкий Repository | Конкретный FileStore | Изоляция persistence | Средняя | При реализации resume |
| GitHub Issues | Внешний источник истины | Generic Repository | Клиент GitHub | Незначительная | Средняя | Отказаться |
| Телеметрия | Несколько потребителей | Observer / snapshots | Callback | Независимость UI | Низкая | Сохранить |
| Бизнес-оркестрация | Много последовательных действий | Pub/Sub | Прямые вызовы | Небольшая | Высокая | Отказаться |
| Внешние частичные изменения | Невозможна общая транзакция | Saga principles | Reconciliation | Безопасное продолжение | Средняя | Использовать принципы |
| Команды workflow | Возможные будущие blueprints | Command | Functions | Расширяемость | Средняя | Отложить |
| Общая архитектура | Правила смешаны с I/O | Functional Core, Imperative Shell | Procedural services | Предсказуемые тесты | Низкая | Применить сейчас |
| Универсальный workflow engine | Будущий рост сценариев | Graph execution | Встроенные сценарии | Пока ограниченная | Очень высокая | Отложить |

---

## 5.2. Почему Chain of Responsibility здесь не подходит

Классический Chain of Responsibility предполагает, что обработчик получает запрос и решает:

- Обработать его самостоятельно.
- Передать следующему.
- Завершить обработку.

Пример гипотетического решения:

```go
type Handler interface {
    Handle(ctx context.Context, result Result) error
}
```

```go
handlers := []Handler{
    UpdateIssue{},
    CleanupWorktree{},
    ReleaseSlot{},
    CheckFeatures{},
    CheckMilestones{},
    ArchiveOpenSpec{},
}
```

На первый взгляд это выглядит расширяемо.

Но такая цепочка выражает неправильную модель системы.

### Проблема 1. Разные условия запуска

`CleanupWorktree` требуется даже при ошибке coder.

`UpdateIssue` зависит от внешнего состояния.

`CheckFeatures` разрешён только при idle.

`ArchiveOpenSpec` применим только к конкретному eligible Milestone.

Эти операции не имеют общего входного события.

### Проблема 2. Разная семантика ошибок

Если `UpdateIssue` завершился ошибкой, worktree всё равно необходимо убрать.

Если `CleanupWorktree` завершился ошибкой, coordinator должен получить результат и освободить slot либо применить отдельно определённую политику неисправного ресурса.

Если Feature не удалось обработать, другие независимые Milestone иногда всё равно можно проверить.

Один механизм остановки цепочки не описывает эти правила.

### Проблема 3. Разные владельцы

Worker не должен изменять внутреннюю карту `active` scheduler.

Scheduler не должен знать, как формируется archive prompt.

Release reconciler не должен владеть ресурсами завершившегося Issue worker.

### Проблема 4. Частичное выполнение

При аварийном завершении процесса восстановление позиции внутри цепочки само по себе не доказывает возможность повторного выполнения следующего шага.

Нужно повторно проверить внешнее состояние.

### Когда Chain of Responsibility был бы полезен

Например, при поиске skill из нескольких источников:

1. Явный путь.
2. Локальный путь проекта.
3. Legacy agent skill.
4. Embedded default.

Это соответствует будущей инициативе `repo-init-and-embedded-skills`.

Даже здесь достаточно простой функции:

```go
for _, source := range sources {
    skill, found, err := source.Lookup(name)
    if err != nil {
        return nil, err
    }
    if found {
        return skill, nil
    }
}
```

Специальные классы обработчиков для этого не нужны.

---

## 5.3. Pipeline

Уместен для последовательных преобразований, где каждый шаг получает результат предыдущего.

Например:

```text
stdout
 → stream decoder
 → envelope validation
 → structured payload
 → result validation
 → typed result
```

В `internal/runner` это уже реализовано концептуально.

Другой пример:

```text
Снимок Issue
 → исключение родителей
 → проверка label
 → проверка claims
 → проверка blockers
 → ранжирование
```

Однако сетевые запросы внутри selection следует оставить явными. Общий pipeline с middleware, reflection и универсальными типами здесь избыточен.

---

## 5.4. Finite State Machine

Самые подходящие места:

- Review.
- Conflict recovery.
- Provider pause.
- В будущем — PR resume.

Не рекомендую превращать весь процесс фабрики в единый FSM.

Количество состояний быстро станет произведением независимых измерений:

```text
Issue state × PR state × Review state ×
Conflict state × Quota state × Slot state
```

Вместо этого лучше иметь несколько локальных моделей.

Пример для review.

До рефакторинга решение встроено в [review_loop.go:184–221](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go#L184-L221).

После:

```go
type ReviewAction uint8

const (
    ReviewInvalid ReviewAction = iota
    VerifyApproval
    ApplyFix
    HandOff
)

func DecideReview(
    verdict Verdict,
    round, limit int,
) ReviewAction {
    switch {
    case round < 1 || round > limit:
        return ReviewInvalid
    case verdict == Approve:
        return VerifyApproval
    case verdict != RequestChanges:
        return ReviewInvalid
    case round == limit:
        return HandOff
    default:
        return ApplyFix
    }
}
```

`VerifyApproval` означает необходимость финальных проверок. Сам verdict не разрешает безусловный переход Ready.

Добавление нового решения требует:

1. Нового значения action.
2. Изменения чистой функции.
3. Табличного теста.
4. Реализации соответствующего действия в orchestrator.

Для этого не нужна специализированная библиотека FSM.

---

## 5.5. Saga и compensating actions

Реальный workflow уже содержит частичные компенсации.

| Выполненное действие | Допустимая компенсация |
|---|---|
| Создан worktree | Удалить worktree |
| Занят slot | Освободить slot |
| Получена регистрация PR | Снять регистрацию |
| Создан временный schema file | Удалить файл |
| Опубликован review comment | Обычно сохранить |
| Выполнен push | Не откатывать автоматически |
| Создан PR | Не закрывать автоматически без специальной политики |
| PR merged | Автоматический rollback не предусмотрен |
| Закрыт Milestone | Не переоткрывать автоматически |

Полноценная Saga с журналом компенсаций здесь опасна.

Откат опубликованных человечески значимых действий способен привести к потере информации или нарушить требования проекта.

Следует использовать:

- Компенсацию локальных ресурсов.
- Идемпотентность внешних действий.
- Повторную проверку postconditions.
- Явную передачу человеку при неопределённости.

---

## 5.6. Domain Events и Observer

Подходящие события:

```go
type StageChanged struct {
    RunID string
    Stage Stage
    At    time.Time
}
```

```go
type AttemptFinished struct {
    RunID   string
    Outcome Outcome
    At      time.Time
}
```

```go
type ProviderPaused struct {
    Provider string
    RetryAt  time.Time
}
```

Их потребителями могут быть:

- Telemetry writer.
- Локальная диагностика.
- Dashboard projection.
- Будущий экспорт метрик.

Для текущего масштаба достаточно переданного callback или объекта с несколькими методами.

Я бы избегал следующего:

```go
bus.Publish(PRMerged{})
```

с независимыми подписчиками:

```text
CleanupWorktree
ReleaseSlot
CloseFeature
CloseMilestone
```

Такой механизм скрывает порядок действий и затрудняет определение момента завершения `--once`.

---

# 6. Target Architecture

## 6.1. Выбор архитектурного подхода

| Подход | Применимость | Решение |
|---|---|---|
| Layered Architecture | Средняя | Использовать логическое разделение, без обязательных слоёв |
| Clean Architecture | Частичная | Использовать направление зависимостей и изоляцию правил |
| Hexagonal Architecture | Высокая на внешних границах | Уместна для Git, GitHub, agents и persistence |
| Vertical Slice Architecture | Высокая | Хорошо соответствует сценариям Issue, PR и Release |
| Modular Monolith | Очень высокая | Основная рекомендуемая модель |
| Package by Feature | Высокая | Для прикладных сценариев и политик |
| Сохранение текущего устройства | Высокая как первый этап | Начать с локальных изменений и тестов |

Моя рекомендация:

**Модульный монолит с пакетами по предметным сценариям, небольшим функциональным ядром и явными инфраструктурными адаптерами.**

Один Go module. Один процесс. Один бинарник.

---

## 6.2. Целевое дерево каталогов

Это конечный ориентир рефакторинга. Создавать все перечисленные файлы одновременно не следует.

```text
dumb-factory/
├── main.go
├── cli.go
├── wiring.go
├── shutdown.go
│
├── internal/
│   ├── factory/
│   │   ├── scheduler.go
│   │   ├── selection.go
│   │   ├── dispatch.go
│   │   ├── results.go
│   │   ├── idle.go
│   │   └── *_test.go
│   │
│   ├── delivery/
│   │   ├── issue.go
│   │   ├── publication.go
│   │   ├── review.go
│   │   ├── review_policy.go
│   │   ├── monitor.go
│   │   ├── conflict.go
│   │   ├── recovery.go
│   │   ├── registry.go
│   │   ├── outcome.go
│   │   ├── prompts.go
│   │   └── *_test.go
│   │
│   ├── release/
│   │   ├── reconcile.go
│   │   ├── feature.go
│   │   ├── milestone.go
│   │   ├── archive.go
│   │   ├── policy.go
│   │   └── *_test.go
│   │
│   ├── runner/
│   │   ├── coder.go
│   │   ├── reviewer.go
│   │   ├── harness.go
│   │   ├── providers.go
│   │   ├── transcript.go
│   │   ├── stream.go
│   │   ├── quota.go
│   │   ├── pause.go
│   │   └── *_test.go
│   │
│   ├── git/
│   │   ├── repository.go
│   │   ├── worktree.go
│   │   ├── checkout.go
│   │   ├── merge.go
│   │   ├── resolution.go
│   │   └── *_test.go
│   │
│   ├── github/
│   │   ├── client.go
│   │   ├── issues.go
│   │   ├── claims.go
│   │   ├── pulls.go
│   │   ├── milestones.go
│   │   ├── labels.go
│   │   ├── pagination.go
│   │   └── *_test.go
│   │
│   ├── hostcmd/
│   │   └── hostcmd.go
│   │
│   ├── config/
│   │   ├── config.go
│   │   ├── agent.go
│   │   └── setup.go
│   │
│   ├── store/
│   │   ├── lock.go
│   │   ├── state.go
│   │   ├── model.go
│   │   ├── writer.go
│   │   ├── recover.go
│   │   ├── aggregate.go
│   │   └── ...
│   │
│   └── dashboard/
│       ├── dashboard.go
│       ├── server.go
│       ├── static.go
│       └── template.html
│
├── docs/
├── openspec/
├── .agents/
└── go.mod
```

Пакеты `store` и `dashboard` в этом дереве соответствуют уже существующему направлению разработки 0.0.6.

Я не предлагаю добавлять `domain`, `application`, `infrastructure`, `entities`, `services`, `repositories`, `usecases`, `common` и `utils`.

Для данного проекта такое количество технических слоёв усложнит навигацию.

Корневой `main.go` также рекомендую сохранить. Перенос единственного исполняемого приложения в `cmd/dumb-factory` пока не даёт существенной выгоды и меняет привычную команду `go build .`.

---

## 6.3. Целевая диаграмма зависимостей

```mermaid
flowchart TD
    Main["main<br/>CLI и composition root"]

    Factory["internal/factory<br/>Scheduling и batch"]
    Delivery["internal/delivery<br/>Issue и PR workflow"]
    Release["internal/release<br/>Feature и Milestone"]

    Config["internal/config"]
    Git["internal/git"]
    GH["internal/github"]
    Runner["internal/runner"]
    Host["internal/hostcmd"]
    Store["internal/store"]
    Dashboard["internal/dashboard"]

    Main --> Config
    Main --> Factory
    Main --> Delivery
    Main --> Release
    Main --> Runner
    Main --> Store
    Main --> Dashboard

    Factory -->|Вызов work| Delivery
    Factory -->|Idle callback| Release
    Factory --> GH

    Release -->|Publication и наблюдение PR| Delivery
    Release --> GH
    Release --> Git
    Release --> Runner

    Delivery --> Git
    Delivery --> GH
    Delivery --> Runner

    Git --> Host
    GH --> Host
    Runner --> Host

    Dashboard --> Store

    Delivery -. События через callback .-> Store
    Factory -. События через callback .-> Store
    Release -. События через callback .-> Store
```

Пунктирные стрелки обозначают поток данных. Прямой импорт `store` из всех прикладных сценариев не обязателен.

Можно передать адаптирующие callbacks из composition root.

Также не обязательно импортировать `release` из `factory`. Текущий подход с `onIdle` уже позволяет связывать их через композицию.

### Правило зависимостей

- `delivery` ничего не знает о scheduler.
- `delivery` ничего не знает о Feature и Milestone lifecycle.
- `release` использует общие операции работы с PR.
- `runner` не знает, какой Issue запустил агента, кроме необходимых идентификаторов выполнения.
- `git` не знает о review rounds.
- `github` не определяет, какой Issue фабрика должна выбрать.
- `store` не определяет, какой шаг workflow выполнять следующим.
- `dashboard` не управляет scheduler.

---

## 6.4. Ответственность пакетов

| Пакет | Основные типы и функции | Что переносится | Обоснование |
|---|---|---|---|
| `main` | `run`, `parseFlags`, `wire`, `shutdown` | CLI и сборка зависимостей | Единственная точка композиции |
| `factory` | `Scheduler`, `Assignment`, `BatchReport`, `Select` | `pool`, `dispatch`, cooldowns, `combineIdle` | Собственные инварианты конкурентности |
| `delivery` | `IssueWorkflow`, `PullWorkflow`, `ReviewState`, `RepairBudget`, `Result` | `issueWorker`, review, monitor, conflict, published repair | Общий жизненный цикл PR |
| `release` | `Reconciler`, `FeatureDecision`, `MilestoneDecision`, `Archiver` | `lifecycleManager`, `archiveRunner` | Независимая семантика idle reconciliation |
| `runner` | `Coder`, `Reviewer`, `Invocation`, `PauseCoordinator` | Существующие AI-адаптеры | Изоляция внешних AI CLI |
| `git` | `Repository`, `WorktreeManager`, `Checkout`, `MergeCheck` | Git-части identity, mergeability, push | Общие Git-инварианты |
| `github` | `Client`, `Issue`, `PullRequest`, `MilestoneInfo` | GitHub-части publish, snapshot, labels | Один владелец GitHub transport |
| `hostcmd` | `Run`, `Git`, `GH`, `CleanupContext` | Сохранить | Единые ограничения host commands |
| `config` | `Config`, `AgentConfig`, `Load`, `Validate` | Существующая config и setup | Совместимость пользовательских настроек |
| `store` | `Store`, `Writer`, `Snapshot`, `Recovery`, `RepoLock` | Существующая реализация 0.0.6 | Единый владелец локального состояния и телеметрии |
| `dashboard` | `Server`, `Static`, `Render` | Существующая реализация 0.0.6 | Независимое представление snapshots |

Поскольку GitHub является единственным поддерживаемым внешним issue tracker, допустимо продолжать использовать `github.Issue` в части прикладного кода.

Полное дублирование каждой структуры API в отдельную доменную модель окупится только при появлении другого источника задач или существенном расхождении моделей.

---

## 6.5. Пример целевого composition root

Сейчас создание workflow распределено между `run`, `issueWorker.newReviewLoop`, `newPublishedRepair`, `newLifecycleManager` и `archiveRunner.newCoder`.

Целевой вариант может выглядеть так.

```go
func buildFactory(
    cfg config.Config,
    repo *git.Repository,
    gh *github.Client,
    agents *runner.Agents,
    logger *slog.Logger,
) *factory.Scheduler {
    deliveryService := delivery.New(delivery.Options{
        Git:    repo,
        GitHub: gh,
        Agents: agents,
        Logger: logger,
    })

    releases := release.New(release.Options{
        Git:      repo,
        GitHub:   gh,
        Delivery: deliveryService,
        Logger:   logger,
    })

    return factory.New(factory.Options{
        Slots:    cfg.EffectiveSlots(),
        Work:     deliveryService.RunIssue,
        Discover: gh.ListOpenIssues,
        Idle: factory.CombineIdle(
            deliveryService.ReconcileConflicts,
            releases.Reconcile,
        ),
        Logger: logger,
    })
}
```

Это иллюстрация границ API. Финальные сигнатуры должны определяться после выделения существующих зависимостей.

Смысл решения — одна точка видит полную структуру приложения.

---

## 6.6. Интерфейсы на стороне потребителя

Сейчас `lifecycleDeps` содержит около двенадцати function fields.

[lifecycle.go:27–54](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L27-L54).

Function fields являются нормальным идиоматичным способом DI. Проблема возникает, когда объект зависимостей объединяет несколько сценариев.

Вместо одного большого интерфейса GitHub:

```go
type GitHub interface {
    // Несколько десятков методов.
}
```

предпочтительнее небольшие интерфейсы в соответствующем consumer package.

```go
type FeatureSource interface {
    ListIssues(context.Context) ([]github.Issue, error)

    SubIssues(
        context.Context,
        int,
    ) ([]github.RelatedIssue, error)
}
```

```go
type FeatureCloser interface {
    CloseIssue(context.Context, int, string) error
}
```

Но если для тестирования требуется только одна операция:

```go
type CloseIssueFunc func(
    context.Context,
    int,
    string,
) error
```

этого достаточно.

Мой критерий выделения интерфейса — наличие поведения, которое действительно нужно заменять независимо от остального компонента.

---

# 7. Workflow Redesign

Это центральная часть предлагаемой архитектуры.

## 7.1. Семь независимых жизненных циклов

| Жизненный цикл | Владелец | Начало | Завершение |
|---|---|---|---|
| Операция | Adapter | Вызов Git, GitHub или agent | Результат, timeout или cancellation |
| Issue attempt | Delivery | Assignment | Merged, failed, handoff, escalation, cancellation |
| Slot | Scheduler | Резервирование | Принятие итогового результата |
| Pull Request | GitHub и PR workflow | Публикация | Merge или closure |
| Feature | Release reconciler | Обнаружение открытой Feature | Закрытие |
| Milestone | Release reconciler | Обнаружение release Milestone | Подтверждённое закрытие |
| Factory | Composition root | Получение ownership | Завершение cleanup и освобождение ownership |

Особенно важно, что время жизни Pull Request может превышать и время жизни worker, и время жизни процесса.

Это уже происходит при:

- Handoff.
- Escalation.
- Отмене.
- Restart.
- Прерванном Draft review.
- Archive PR.

---

## 7.2. Рекомендуемая модель Issue workflow

Основная процедура должна показывать порядок обязательных этапов без деталей выполнения Git и GitHub-команд.

```go
func (w *IssueWorkflow) Run(
    ctx context.Context,
    issue github.Issue,
) Result {
    prompt, err := w.buildPrompt(issue)
    if err != nil {
        return failed(StagePrepare, err)
    }

    dir, cleanup, err := w.prepare(ctx, issue.Number)
    if err != nil {
        return failed(StagePrepare, err)
    }
    defer cleanup()

    change, err := w.implement(ctx, issue, dir, prompt)
    if err != nil {
        return classify(StageCoding, err)
    }

    pr, err := w.publish(ctx, issue, dir, change)
    if err != nil {
        return classify(StagePublishing, err)
    }

    return w.pulls.Process(ctx, pr, dir)
}
```

Здесь `prepare` обязан очищать частично созданный worktree при собственной ошибке.

Необходимо сохранить сегодняшнюю гарантию cleanup при неуспешном `Prepare`.

### Что даст такой уровень оркестрации

- Порядок этапов виден целиком.
- Каждый этап отдельно тестируется.
- Легче добавить новые обязательные действия.
- Ожидание quota локализуется в соответствующем этапе.
- Очистка остаётся независимой от результата.
- Работа с PR становится переиспользуемой.

---

## 7.3. Рекомендуемая модель PR workflow

У PR есть две независимые характеристики.

### Внешнее состояние

```go
type PRState uint8

const (
    PRUnknown PRState = iota
    PROpen
    PRMerged
    PRClosed
)
```

### Состояние автоматизации

```go
type Phase uint8

const (
    PhaseUnknown Phase = iota
    Reviewing
    Fixing
    CheckingMergeability
    Repairing
    WaitingForMerge
    AwaitingHuman
    Finished
)
```

Draft, head SHA, labels и mergeability можно хранить как свойства наблюдаемого snapshot.

Не следует кодировать все комбинации через единую большую enum.

Например, `Open + Draft + AwaitingHuman` является допустимым состоянием.

### Таблица переходов

| Текущая фаза | Событие | Действие | Следующая фаза |
|---|---|---|---|
| Publishing | PR создан без reviewer | Начать мониторинг | WaitingForMerge |
| Publishing | Создан Draft | Проверить SHA | Reviewing |
| Reviewing | Approve | Повторно проверить head и base | CheckingMergeability |
| Reviewing | Request changes | Проверить budget | Fixing |
| Reviewing | Исчерпан budget | Опубликовать handoff | AwaitingHuman |
| Fixing | Исправление опубликовано | Подтвердить новый SHA | Reviewing |
| CheckingMergeability | Clean и approved | Ready | WaitingForMerge |
| CheckingMergeability | Conflict | Выполнить repair | Repairing |
| WaitingForMerge | Conflict | Подтвердить ownership | Repairing |
| Repairing | Новый SHA, reviewer включён | Повторить проверку | Reviewing |
| Repairing | Новый SHA без reviewer | Продолжить мониторинг | WaitingForMerge |
| Любая активная | Provider quota | Сохранить текущий шаг | Та же логическая фаза |
| Любая активная | External unsafe change | Прекратить автоматические записи | AwaitingHuman |
| Наблюдение | Merged | Зафиксировать результат | Finished |
| Наблюдение | Closed | Зафиксировать отсутствие merge | Finished |
| Любая активная | Cancellation | Остановить выполнение и очистить ресурсы | Finished для попытки |

Пауза провайдера является свойством доступности исполнителя, поэтому отдельная фаза `PausedReviewFixAfterConflictDuringArchive` не понадобится.

---

## 7.4. Разделить наблюдение и решение

Текущий `mergeMonitor.run` выполняет сразу несколько функций:

- Получает snapshot.
- Обрабатывает ошибки.
- Вычисляет backoff.
- Определяет допустимые действия.
- Запускает repair.
- Записывает лог.
- Выполняет sleep.

Часть логики можно выразить чистой функцией.

```go
type MonitorAction uint8

const (
    MonitorRetry MonitorAction = iota
    MonitorWait
    MonitorRepair
    MonitorHandOff
    MonitorMerged
    MonitorClosed
)

func DecideMonitor(
    snapshot PRSnapshot,
    ownership Ownership,
) MonitorAction {
    switch {
    case snapshot.IsMerged():
        return MonitorMerged
    case snapshot.IsClosed():
        return MonitorClosed
    case !snapshot.MergeableKnown():
        return MonitorRetry
    case !snapshot.Conflicting():
        return MonitorWait
    case snapshot.HumanHold:
        return MonitorWait
    case !ownership.Matches(snapshot):
        return MonitorHandOff
    default:
        return MonitorRepair
    }
}
```

Сам monitor сохраняет I/O:

```go
snapshot, err := m.read(ctx, pr)

if err != nil {
    return m.retry(ctx, err)
}

switch DecideMonitor(snapshot, ownership) {
case MonitorMerged:
    return merged()
case MonitorClosed:
    return closed()
case MonitorRepair:
    return m.repair(ctx, snapshot)
}
```

Это позволит отдельно протестировать десятки комбинаций состояний обычным `table-driven test`.

---

## 7.5. Модель завершения PR

Рекомендуемая последовательность:

```mermaid
flowchart TD
    Outcome["Получен результат наблюдения"]
    Classify["Классифицировать результат"]
    Merged{"Подтверждён merge?"}
    Mandatory["Обязательные действия после merge"]
    Result["Сформировать итог попытки"]
    Registry["Снять регистрацию PR"]
    Workspace["Попытаться очистить worktree"]
    Done["Отправить workerDone"]
    Slot["Освободить slot"]
    Report["Обновить batch report и cooldown"]
    Optional["Необязательная телеметрия"]
    Schedule["Следующее решение scheduler"]
    Idle{"Выполнены условия idle?"}
    Reconcile["Conflict и Release reconciliation"]

    Outcome --> Classify --> Merged
    Merged -->|Да| Mandatory --> Result
    Merged -->|Нет| Result
    Result --> Registry --> Workspace --> Done --> Slot
    Slot --> Report --> Schedule
    Report -.-> Optional
    Schedule --> Idle
    Idle -->|Да| Reconcile
    Idle -->|Нет| Schedule
```

Обратите внимание, что обязательные действия после merge пока в проекте практически отсутствуют как самостоятельная стадия.

Я бы не создавал пустой механизм `postMergeHandlers` заранее.

Добавить конкретную функцию следует одновременно с появлением первого реального обязательного действия.

---

## 7.6. Как добавить новое обязательное действие после merge

Предположим, появляется требование подтвердить новый внешний результат после merge.

Текущая логика:

```go
switch outcome {
case monitorMerged:
    return workMerged
case monitorHandoff:
    return workHandoff
case monitorEscalated:
    return workEscalated
}

return workFailed
```

Целевая:

```go
func (p *PullWorkflow) finish(
    ctx context.Context,
    pr PRRef,
    observed Observation,
) Result {
    switch observed.State {
    case PRMerged:
        return p.afterMerge(ctx, pr)
    case PRClosed:
        return closedWithoutMerge(pr)
    default:
        return unexpectedState(pr)
    }
}
```

```go
func (p *PullWorkflow) afterMerge(
    ctx context.Context,
    pr PRRef,
) Result {
    if err := p.confirmIntegration(ctx, pr); err != nil {
        return Result{
            PR:      pr,
            State:   PRMerged,
            Outcome: Failed,
            Err:     err,
        }
    }

    return Result{
        PR:      pr,
        State:   PRMerged,
        Outcome: Merged,
    }
}
```

Важно сохранить два независимых факта:

- PR merged.
- Обязательное последующее действие завершилось ошибкой.

В противном случае scheduler может повторно запустить реализацию уже интегрированной задачи.

Если новое действие должно гарантированно выполниться даже после restart, потребуется сохраняемый checkpoint или отдельная периодическая reconciliation policy.

Одного добавления вызова функции будет недостаточно для такой гарантии.

---

## 7.7. Как добавить опциональное действие после завершения worker

Предположим, необходимо записать дополнительную статистику.

```go
func (s *Scheduler) finish(done WorkerDone) {
    s.release(done.Slot, done.Issue)
    s.report.Record(done.Result)
    s.applyCooldown(done)

    if s.onFinished != nil {
        s.onFinished(done)
    }
}
```

`onFinished` должен иметь определённый контракт:

- Принимает данные о завершении.
- Не изменяет исход работы.
- Не владеет slot.
- Не блокирует scheduler на длительное время.

Текущий `store.Writer` подходит для получения таких обновлений.

Если действие требует сети и может выполняться несколько минут, его принадлежность к необязательному callback уже сомнительна. Нужно отдельное решение о времени жизни и повторных попытках.

---

## 7.8. Гарантированная очистка ресурсов

Для ресурсов я рекомендую сохранить `defer`.

```go
dir, release, err := workspaces.Acquire(ctx, issue)
if err != nil {
    return failed(StagePrepare, err)
}

defer func() {
    if err := release(); err != nil {
        logger.Warn("workspace cleanup failed", "err", err)
    }
}()
```

Для регистрации PR:

```go
if !registry.Acquire(pr) {
    return alreadyOwned(pr)
}

defer registry.Release(pr)
```

Порядок LIFO полезен:

1. Снять регистрацию PR.
2. Освободить workspace.
3. Вернуть `Result`.
4. Отправить его координатору.

Сейчас аналогичный порядок обеспечивается существующим [main.go:669–776](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L669-L776).

### Что означает гарантия cleanup

`defer` гарантирует попытку выполнения cleanup при штатном выходе функции.

Он не гарантирует:

- Успешность Git-команды.
- Успешность filesystem deletion.
- Выполнение при SIGKILL.
- Выполнение при потере питания.
- Остановку всех потомков стороннего subprocess.

Существующая реализация использует независимый cleanup context и fallback `os.RemoveAll`, что правильно.

Дополнительно следует наблюдать ошибки cleanup отдельно от исхода PR.

---

## 7.9. Политика ошибок и повторных попыток

| Операция | Ошибка | Реакция |
|---|---|---|
| Discovery claims | Неполные данные | Не запускать batch |
| Получение blockers | Неизвестное состояние | Отложить конкретное Issue |
| Worktree prepare | Ошибка Git | Cleanup и failure |
| Coder | Некорректный результат | Прекратить попытку |
| Agent execution | Подтверждённая quota | Pause с сохранением текущего шага |
| Mergeability | Техническая ошибка | Ограниченный retry |
| Mergeability | Подтверждённый конфликт | Repair с отдельным budget |
| Git push | Неизвестный результат | Проверить remote head |
| PR create | Неизвестный результат | Искать существующий совпадающий PR |
| Review | SHA изменился | Прекратить автоматическое продвижение |
| Ready | Неизвестный результат | Проверить `isDraft` и SHA |
| PR monitoring | Временная недоступность | Backoff |
| Feature closure | Неполные children | Оставить Feature открытой |
| Milestone closure | Изменились условия | Повторная reconciliation |
| Archive failure | Техническая ошибка | Milestone cooldown |
| Telemetry | Ошибка диска | Предупреждение и продолжение основной работы |
| Cancellation | Остановка процесса | Drain и независимый cleanup |

Главное правило:

**Повторять следует конкретную безопасную операцию с известными предусловиями.**

Автоматический retry всей последовательности `implement → publish → review` после любой ошибки создаст дублирующие побочные эффекты.

---

## 7.10. Восстановление после restart

### Текущее поведение

| Состояние на момент остановки | Что происходит после restart |
|---|---|
| Issue ещё не обработан | Будет найден при discovery |
| Coder работал, PR отсутствует | Issue может быть запущен повторно |
| Локальная ветка содержит неопубликованные коммиты | Ветка может сохраниться, автоматическое продолжение не гарантируется |
| Push выполнен, PR не создан | Открытого PR claim может не быть |
| Draft PR создан | Issue исключается из выбора, review автоматически не продолжается |
| Ready PR открыт | Возможна проверка конфликтов через idle recovery |
| PR merged | Дальнейшее состояние определяется GitHub и release reconciliation |
| PR closed без merge | Issue может снова стать eligible |
| Archive PR открыт | Возможен reuse при прохождении eligibility |
| OpenSpec уже архивирован | Отсутствие active change позволяет закрыть Milestone |
| Процесс убит жёстко | Runtime directory может сохраниться |
| Активная запись телеметрии | `Store.Recover` в 0.0.6 способен отметить её interrupted |

### Целевой алгоритм

```mermaid
flowchart TD
    Start["Startup"]
    Lock["Получить repository lock"]
    Verify["Проверить checkout и repo"]
    Recover["Восстановить историю телеметрии"]
    Observe["Прочитать GitHub и Git"]
    Check["Проверить незавершённые checkpoints"]
    Safe{"Можно доказать безопасное продолжение?"}
    Resume["Продолжить разрешённый шаг"]
    Human["Оставить claim и сообщить оператору"]
    Normal["Обычный scheduler"]

    Start --> Lock --> Verify --> Recover --> Observe
    Observe --> Check --> Safe
    Safe -->|Да, при разрешённом resume| Resume
    Safe -->|Нет| Human
    Resume --> Normal
    Human --> Normal
```

Внедрение последнего механизма необходимо согласовывать с активным предложением `resume-pr-review`.

Автоматическое продолжение всех незавершённых workflows я не рекомендую.

---

# 8. State, Persistence и Observability

## 8.1. Категории состояния

| Категория | Примеры | Владелец | Источник истины | Срок жизни | Восстановление |
|---|---|---|---|---|---|
| Доменное состояние | Issue open, PR merged, Milestone closed | GitHub | GitHub API | Долговременное | Повторное чтение |
| Git-состояние | Commit, branch, ancestry | Git | Локальные и remote refs | До изменения refs | Fetch и verification |
| Scheduling state | Active issues, slots, cooldowns | Scheduler | Память coordinator | Процесс | Пересоздание |
| Workflow state | Review round, текущий шаг, repair count | Workflow | Память или checkpoint | Попытка / PR | Частично необходимо сохранять |
| Provider state | Pause deadline, recovery probe | PauseCoordinator | Память процесса | Процесс | По текущей спецификации пересоздание |
| Resource state | Worktree, subprocess, registration | Resource owner | ОС и работающий процесс | Операция | Cleanup и revalidation |
| Factory ownership | Lock | ОС | Действующая блокировка | Процесс | Повторное получение |
| Audit | Review decisions, подтверждённые действия | GitHub и локальная запись | Проверенная история | Долговременное | При необходимости |
| Logs | Диагностика, ошибки | Logger | Лог-файлы | По retention policy | Не требуется для исполнения |
| Transcript | Stdout/stderr агента | Runner | Transcript file | По retention policy | Диагностика |
| Telemetry | Cost, tokens, duration, stages | Store writer | Run summaries | Долговременное | Scan summaries |
| Presentation | Dashboard, status API | Dashboard | Immutable snapshot | Производное | Перегенерация |

---

## 8.2. Используются ли логи как хранилище состояния

В рассмотренной реализации основная бизнес-логика не зависит от разбора лог-файлов.

Это хорошо.

Transcript сохраняется для диагностики, а scheduler не читает прежние transcript для восстановления.

В то же время ожидаемые публичные сообщения review потенциально становятся доказательством выполнения шага при будущей реализации resume.

Поэтому важно различать:

- Диагностический текст.
- Публичный комментарий для человека.
- Машинно проверяемое подтверждение выполненной операции.

Если `resume` будет распознавать прежде опубликованные комментарии, необходимо считать их формат версионируемым контрактом и проверять автора, PR и SHA.

Обычный `slog` не должен становиться такой зависимостью.

---

## 8.3. Оценка существующего `internal/store`

В версии `d01b897` уже реализовано много правильных решений.

### Сильные стороны

- Одна writer goroutine.
- Ограниченная очередь.
- Coalescing промежуточного progress.
- Immutable snapshots.
- Atomic publication.
- Раздельные run summaries и JSONL events.
- Отдельное состояние процесса.
- Учёт отсутствующих метрик.
- Защита от двойного подсчёта при recovery.
- Изоляция проблем storage.
- Отдельный механизм OS ownership.

Особенно удачно, что [Recover](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/recover.go#L30-L65) восстанавливает агрегаты из summaries, а не переигрывает JSONL поверх уже подсчитанных данных.

### Почему telemetry store не является workflow store

Writer сознательно допускает потерю обновлений.

Это допустимо для observability при наличии диагностических счётчиков.

Для checkpoint, разрешающего повторный push, такой контракт неприемлем.

Поэтому я рекомендую две разные семантики внутри файлового persistence:

```go
type Telemetry interface {
    Progress(runID string, note string)
    Record(event Event)
}
```

```go
type Checkpoints interface {
    Load(pr PRRef) (Checkpoint, error)
    Save(Checkpoint) error
}
```

Вводить интерфейсы следует только при наличии потребителя. Обе реализации могут оставаться в файловом store.

Если checkpoints записываются через общий writer, им нужен отдельный путь с подтверждением записи и явным результатом ошибки.

---

## 8.4. Рекомендуемая структура локального состояния

```text
<stateDir>/
└── dumb-factory/
    └── <owner>/
        └── <repo>/
            ├── factory.lock
            ├── state.json
            ├── dashboard.html
            ├── runs/
            │   └── <run-id>/
            │       ├── summary.json
            │       └── events.jsonl
            └── checkpoints/
                └── pr-<number>.json
```

Это концептуальная схема. Реальные имена уже существующих файлов `store` следует сохранить.

`checkpoints` добавлять только при реализации recovery.

Временные worktrees остаются в отдельной директории cache.

### Источники истины

- `factory.lock` определяет владение процессом через OS lock.
- `state.json` показывает последнее известное состояние.
- `summary.json` хранит телеметрию запуска.
- `events.jsonl` обеспечивает диагностическую историю.
- `checkpoint` подтверждает последнюю известную безопасную позицию workflow.
- GitHub и Git подтверждают фактическое внешнее состояние.

Устаревший heartbeat никогда не должен давать право захватить ещё действующую блокировку.

---

## 8.5. Рекомендуемый shutdown

В 0.0.6 завершение приложения стоит сделать явным сценарием.

```mermaid
flowchart TD
    Signal["SIGINT / SIGTERM / normal exit"]
    Stop["Прекратить admission и dispatch"]
    Cancel["Отменить активные операции"]
    Drain["Получить результаты workers"]
    Cleanup["Завершить cleanup worktrees"]
    UI["Остановить HTTP server"]
    Flush["Завершить writer и записать stopped"]
    Lock["Освободить repository ownership"]
    Summary["Вывести финальный отчёт при normal once"]
    Exit["Exit"]

    Signal --> Stop
    Stop --> Cancel
    Cancel --> Drain --> Cleanup --> UI --> Flush --> Lock --> Summary --> Exit
```

При нормальном завершении batch отменять уже завершённую работу необязательно. На диаграмме показан общий путь остановки.

Отдельное внимание следует уделить [Writer.Close](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/writer.go#L379-L399).

Если `Close(ctx)` возвращает ошибку deadline, writer goroutine ещё может выполнять запись. Будущий composition root не должен считать такой возврат доказательством завершения writer.

Иначе возможно освобождение ownership при продолжающейся записи.

---

# 9. Go-specific Architecture Review

## 9.1. Что сделано хорошо

### Coordinator как единственный владелец mutable state

[main.go:349–463](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L349-L463).

```go
active := make(map[int]int)
busy := make([]bool, slots+1)
cooldowns := make(map[int]time.Time)
doneCh := make(chan workerDone, slots)
```

Карты и массив принадлежат coordinator goroutine.

Workers возвращают результат через channel.

Это простой и правильный способ управления конкурентностью. Добавлять mutex к `active`, `busy` и `cooldowns` не требуется.

### Buffered completion channel

Размер `doneCh` равен количеству slots.

При выполнении действующих инвариантов каждый worker отправляет один результат.

Такой channel предоставляет достаточную ёмкость для завершения текущего набора workers, даже если coordinator занят discovery.

Закрывать channel ради соблюдения формальности не нужно.

### Корректная обработка отмены coordinator

После получения сигнала cancellation отключается повторный выбор закрытого `ctx.Done()` посредством присвоения `nil`.

Это позволяет продолжать drain активных workers без busy loop.

### Ограничение команд

[hostcmd.go:18–35](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/hostcmd/hostcmd.go#L18-L35).

| Операция | Ограничение |
|---|---|
| Обычный host command | 2 минуты |
| Git fetch и push | 10 минут |
| Cleanup | 2 минуты |
| WaitDelay | 5 секунд |
| Coder | 30 минут |
| Reviewer | 15 минут |

Централизованный `hostcmd` следует сохранить.

---

## 9.2. Что улучшить в обработке ошибок

Сейчас встречаются:

- Sentinel errors.
- Типизированный `HeadMismatchError`.
- `context.Canceled`.
- `hostcmd.ErrTimeout`.
- `escalationReason` как строка.
- `workResult` как enum.
- Несколько различных outcome enums.

Уместно добавить небольшую модель результата выполнения.

```go
type Result struct {
    Outcome Outcome
    Stage   Stage
    PR      PRRef
    Reason  Reason
    Err     error
}
```

`Reason` должен представлять стабильную категорию, пригодную для телеметрии и формирования публичного сообщения.

```go
type Reason string

const (
    ReasonHeadChanged Reason = "head_changed"
    ReasonPushFailed  Reason = "push_failed"
    ReasonQuota       Reason = "quota_exhausted"
)
```

Публичное сообщение следует формировать отдельно:

```go
func PublicMessage(reason Reason) string
```

Техническую ошибку можно оборачивать через `%w` и анализировать `errors.Is` / `errors.As`.

Текущие `escalationReason` уже защищают от публикации произвольного вывода subprocess. Эту гарантию следует сохранить.

---

## 9.3. Управление context

Рекомендации:

1. Передавать `ctx` первым аргументом.
2. Не хранить request context в долгоживущих сервисах.
3. Не использовать context как контейнер config и клиентов.
4. Давать независимый deadline операциям cleanup.
5. Не считать timeout одной команды отменой всего workflow без отдельного решения.
6. Прекращать retry немедленно после отмены.
7. Проверять context перед каждой новой внешней записью.

Большая часть этих правил уже соблюдается.

### Дополнительный риск

Вызовы `exec.CommandContext` и `WaitDelay` ограничивают ожидание непосредственной команды и её pipes.

Это само по себе не является гарантией прекращения всех дочерних процессов внешнего AI CLI.

Я бы добавил интеграционный тест с имитатором harness, запускающим дочерний процесс и удерживающим pipe.

Реализовывать платформенные process groups и Windows Job Objects стоит только при подтверждении проблемы.

---

## 9.4. Чистые функции с максимальной отдачей

| Функция | Что принимает | Что возвращает |
|---|---|---|
| `DecideCandidate` | Labels, claims, blockers, cooldown | Select / Skip / Defer |
| `RankCandidates` | Список доступных Issue | Выбранный порядок |
| `ClassifyOutcome` | Исход шага и причина | Итог попытки |
| `DecideReview` | Verdict и round budget | Fix / Verify / Handoff |
| `DecideMonitor` | PR snapshot и ownership | Wait / Retry / Repair / Finish |
| `CanRepair` | Expected head и actual head | Допуск к repair |
| `FeatureDecision` | Набор дочерних состояний | Close / Keep / Unknown |
| `MilestoneDecision` | Counters, state, title | Eligible / Keep |
| `ArchiveDecision` | References, active changes, PR state | Create / Wait / Verify / Close |
| `ClassifyRecovery` | Checkpoint и внешнее состояние | Resume / Stop / Human |

Важное ограничение — не создавать «чистое ядро» путём загрузки всего GitHub-репозитория в память перед каждым решением.

Чистой должна быть проверка уже полученных фактов. Сбор этих фактов остаётся в последовательном сценарии.

---

## 9.5. Тестовая архитектура

Существующая база тестов хорошая.

Особенно полезны:

- [main_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main_test.go) — scheduling и cancellation.
- [once_exit_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/once_exit_test.go) — aggregate results.
- [lifecycle_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle_test.go) — изменение внешнего состояния.
- [review_loop_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop_test.go) — SHA binding и review outcomes.
- [merge_monitor_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/merge_monitor_test.go) — различные варианты conflict recovery.
- [conflict_git_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_git_test.go) — реальные локальные конфликты Git.
- [worktree_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/git/worktree_test.go) — реальные worktree operations.
- [pagination_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/pagination_test.go) — pagination и неполные ответы.
- [provider_wiring_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/provider_wiring_test.go) — согласованность провайдеров между сценариями.

Главные недостающие проверки находятся между компонентами.

### Рекомендуемые characterization tests

| Тест | Что фиксирует |
|---|---|
| `TestCLIOnceSummaryAfterCleanup` | Последняя строка реального CLI |
| `TestWorkerFailureBeforeCancellation` | Ошибка не теряется при последующей отмене |
| `TestWorkerCleanupBeforeSlotReuse` | Порядок resource release |
| `TestWrongCheckoutCannotCloseMilestone` | Repository identity |
| `TestMissingConnectionIsIncomplete` | Строгая проверка GitHub data |
| `TestRepairRejectsUnreadableTasks` | Git error не считается отсутствием |
| `TestRepairRejectsDeletedCompletion` | Исчезновение выполненной строки |
| `TestIdleRepairRejectsChangedOwnership` | Повторная проверка свежего PR |
| `TestArchiveRepairBudgetAcrossPublication` | Общий repair budget |
| `TestArchiveReuseWithRealisticMilestoneCounters` | Реалистичная модель API |
| `TestAmbiguousPRCreationReconciles` | Timeout после создания PR |
| `TestTelemetryTerminalUpdateUnderPressure` | Перегруженный writer |
| `TestLifecyclePartialFailureThenCancellation` | Сохранение ранее зарегистрированной ошибки |
| `TestTwoSlotQuotaReviewAndMerge` | Независимость конкурентных workflows |

Все перечисленные проверки можно выполнить средствами стандартной библиотеки Go и локального Git.

---

# 10. Проверка расширяемости

## 10.1. Девять сценариев развития

| Сценарий | Что придётся менять сейчас | После предлагаемого рефакторинга |
|---|---|---|
| Новый AI-провайдер | `config`, `harness`, `coder`, `reviewer`, provider-specific review, streaming, quota, wiring | Provider adapter, нормализация и соответствующие fixtures |
| Новое обязательное действие после merge | `issueWorker.run`, возможно monitor outcomes и отдельный archive path | Явный `afterMerge` соответствующего PR workflow |
| Опциональное действие после worker | `pool.run`, `finish`, возможно worker | Один callback или telemetry projection |
| Новое условие закрытия Milestone | Первичный фильтр, `refreshMilestone`, `reconcileMilestone`, GitHub helpers | Одна policy и загрузка необходимого нового факта |
| Другой механизм архивации | `lifecycleManager`, `archiveRunner`, именование веток, recovery | Реализация специализированной операции `Archive` |
| Новый telemetry backend | Store writer, recovery, чтение состояния и композиция | Storage adapter и composition root |
| Web dashboard | В 0.0.5 большая новая функциональность, в 0.0.6 пакет уже существует | Привязка отображения к immutable snapshot |
| Восстановление workflow | Сбор данных из множества локальных полей и GitHub | Checkpoint, reconciliation и явные переходы |
| Новая стратегия выбора Issue | GitHub listing, встроенная сортировка и фильтры | Функция ранжирования scheduler |

### Важное уточнение по AI-провайдерам

Целевая архитектура не сможет сделать новый провайдер изменением в одном файле во всех случаях.

Новый harness может иметь:

- Другой способ передачи prompt.
- Другой контракт permissions.
- Иной streaming format.
- Другую семантику quota.
- Другую структуру usage.

Это настоящая сложность интеграции.

Цель рефакторинга — локализовать её в `runner` и не допустить появления новых provider-specific условий в scheduling, release и review orchestration.

---

## 10.2. Пример добавления новой стратегии выбора

```go
type RankFunc func([]Candidate)

func ByIssueNumber(items []Candidate) {
    slices.SortFunc(items, func(a, b Candidate) int {
        return cmp.Compare(a.Number, b.Number)
    })
}
```

Scheduler:

```go
rank := s.rank
if rank == nil {
    rank = ByIssueNumber
}

rank(candidates)
```

В будущем можно заменить порядок на:

```go
func ByPriorityThenNumber(items []Candidate)
```

При этом обязательные условия eligibility должны остаться независимыми от стратегии ранжирования.

Стратегия не должна получать возможность выбрать заблокированную задачу или обойти claim.

Сейчас, пока существует единственная стратегия, достаточно обычной функции сортировки без отдельного интерфейса.

---

## 10.3. Пример добавления условия закрытия Milestone

Текущее правило присутствует в нескольких формах:

- [lifecycle.go:252–258](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L252-L258).
- [lifecycle.go:406–435](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L406-L435).

После:

```go
func EligibleMilestone(m MilestoneFacts) bool {
    return m.Open &&
        strings.HasPrefix(m.Title, "release/") &&
        m.OpenIssues == 0 &&
        m.ClosedIssues > 0
}
```

Эта функция применяется и при первоначальном выборе, и при повторной проверке.

Прочие проверки, например соответствие исходному названию, остаются отдельными:

```go
func StillEligible(
    original, current MilestoneFacts,
) bool {
    return original.Number == current.Number &&
        original.Title == current.Title &&
        EligibleMilestone(current)
}
```

Если появится дополнительное условие, оно добавляется в policy и используется обоими путями.

Это реальная выгода функционального ядра без специализированного Specification framework.

---

# 11. Refactoring Roadmap

Ниже — предлагаемые задачи, пригодные для последующего оформления в GitHub Issues.

Это план. Никаких Issues я не создавал.

Оценки рассчитаны на работу поверх актуальной версии разработки с учётом уже существующих задач 0.0.6.

## Этап 0. Зафиксировать поведение

### R01. Characterization tests жизненного цикла фабрики

**Сложность:** M\
**Зависимости:** отсутствуют.

**Мотивация:** защитить существующую семантику перед перемещением кода.

**Scope:**

- Полный запуск CLI с fake `gh` и harness.
- Пустой и успешный batch.
- Частичная ошибка нескольких slots.
- Cancellation.
- Последовательность cleanup.
- Idle reconciliation.

**Компоненты:** `main`, `once_exit_test`, `lifecycle_test`, `provider_wiring_test`.

**Acceptance criteria:**

- Проверены реальные exit codes.
- Зафиксирован порядок worker completion, release и idle.
- Подтверждено отсутствие второго batch в `--once`.
- Не используются реальные GitHub-запросы.
- Выявленные ошибки отделены от поведения, которое требуется сохранить.

**Тесты:** subprocess helper, fake CLI, локальные Git fixtures.

**Риски:** нестабильность тестов при использовании реального времени. Предпочтительны управляемые каналы и fake clock.

---

### R02. Зафиксировать поведение на границах Git и GitHub

**Сложность:** M\
**Зависимости:** отсутствуют.

**Мотивация:** проверить наиболее опасные случаи до изменения адаптеров.

**Scope:**

- Несовпадающий checkout.
- Отсутствующие поля GraphQL.
- Неопределённый результат публикации.
- Ошибка чтения Git object.
- Изменение head между запросами.

**Компоненты:** `internal/git`, `internal/github`, `internal/runner`, lifecycle и conflict recovery.

**Acceptance criteria:**

- Каждый сценарий имеет воспроизводимый fixture.
- Подтверждена текущая реакция.
- Для дефектов добавлены regression tests вместе с последующими исправлениями.

**Риски:** чрезмерное моделирование GitHub API через упрощённые mocks.

---

## Этап 1. Quick wins и корректность

### R03. Проверять идентичность репозитория при startup

**Сложность:** M\
**Зависимости:** R02.\
**Связано:** A01.

**Scope:**

- Устранить неявный fallback `gitRepoRoot` при ошибке.
- Переиспользовать проверку remote identity.
- Проверять checkout до discovery и lifecycle.
- Сохранить повторную проверку перед push.

**Acceptance criteria:**

- Неверный checkout прекращает запуск.
- GitHub не изменяется.
- Не создаются workers.
- Ownership освобождается корректно.

**Тесты:** правильный repo, несовпадение fetch/push URL, отсутствие Git checkout, cancellation.

**Риск:** несовместимость со старыми конфигурациями remote.

---

### R04. Исправить проверки сохранения OpenSpec tasks

**Сложность:** M\
**Зависимости:** R02.\
**Связано:** A02.

**Scope:**

- Разделить подтверждённое отсутствие файла и ошибку Git.
- Проверять исчезновение выполненных строк.
- Определить допустимое перемещение в архив.

**Acceptance criteria:**

- Ошибка чтения не разрешает push.
- Потерянная выполненная задача обнаруживается.
- Корректная архивация сохраняет работоспособность.
- Existing merge tests остаются зелёными.

**Тесты:** real Git merge, удаление строки, ошибка `git show`, timeout, перемещение файла.

**Риск:** ложные срабатывания при легитимных изменениях текста tasks.

---

### R05. Валидировать полноту GitHub responses

**Сложность:** M\
**Зависимости:** R02.\
**Связано:** A03.

**Scope:**

- Проверить `pageInfo`, `nodes`, обязательные connections.
- Различать пустой массив, `null` и отсутствующее значение.
- Сохранить `ErrUnsupported` исключительно для явно неподдерживаемых отношений.

**Acceptance criteria:**

- Неполные claims запрещают dispatch.
- Неполные blockers откладывают затронутое Issue.
- Неполные children запрещают закрытие Feature.
- Поддерживается существующая pagination.

**Тесты:** malformed fixtures, missing field, null, empty list, later page failure.

**Риск:** потребуется обновление части старых тестов.

---

### R06. Разделить cancellation и failure

**Сложность:** M\
**Зависимости:** R01.\
**Связано:** A04.

**Scope:**

- Добавить `workCanceled` или эквивалентный outcome.
- Классифицировать отмену в источнике результата.
- Сохранить ошибки, произошедшие до сигнала.
- Не смешивать cancellation с cooldown.

**Acceptance criteria:**

- Только cancellation возвращает `0` согласно текущему контракту.
- Реальная ошибка перед cancellation сохраняет `1`.
- Все workers завершены до выхода.
- Ранее полученные результаты не теряются.

**Тесты:** детерминированная последовательность send, signal и receive, mixed batch, отмена при review и repair.

**Риск:** неправильная классификация timeout.

---

### R07. Перенести финальный `--once` report в CLI shutdown

**Сложность:** S\
**Зависимости:** R01 и желательно R06.\
**Связано:** A09.

**Scope:**

- Возвращать отчёт из scheduler.
- Логировать summary после cleanup и shutdown diagnostics.
- Сохранить формат и exit codes.

**Acceptance criteria:**

- Последняя строка полного CLI соответствует README.
- Отчёт выводится один раз.
- Cancellation не создаёт ложного успешного summary.

**Тесты:** реальный subprocess helper с успешным и неуспешным batch.

**Риск:** дублирование работы с запланированной D4.3. Следует выполнить в рамках этой существующей задачи.

---

### R08. Возвращать явный результат lifecycle pass

**Сложность:** S\
**Зависимости:** R01.\
**Связано:** A21.

**Scope:**

- Заменить `passFailed` локальным `PassResult`.
- Сохранить объединение `changed` и `failed`.
- Сохранить cooldown как долговременное состояние менеджера.

**Acceptance criteria:**

- Один проход не влияет на результат следующего.
- Частичная ошибка и частичное изменение одновременно представимы.
- Поведение `--once` сохраняется.

**Тесты:** существующие `TestLifecycleOnIdle...`, ошибки нескольких независимых объектов и cancellation.

**Риск:** низкий.

---

## Этап 2. Установить границы прикладных сценариев

### R09. Выделить чистые scheduling policies

**Сложность:** M\
**Зависимости:** R05.

**Scope:**

- Разделить загрузку Issue и принятие решения.
- Оставить ленивый запрос blockers.
- Выделить правила exclusion и упорядочивания.

**Компоненты:** `main.go`, `internal/github/issues.go`.

**Acceptance criteria:**

- Все текущие правила выбора выражены чистыми функциями.
- Низший доступный номер сохраняет приоритет.
- Число GitHub-запросов не увеличивается без обоснования.
- Логи содержат прежние причины пропуска.

**Тесты:** table-driven tests, contract tests discovery.

**Риск:** изменение порядка выборки или лишние GraphQL-вызовы.

---

### R10. Выделить чистые Feature и Milestone policies

**Сложность:** M\
**Зависимости:** R05, R08.

**Scope:**

- Общее правило Milestone eligibility.
- Явное представление пустых, неизвестных и закрытых children.
- Разделение загрузки references и решения о необходимости archive.

**Acceptance criteria:**

- Начальная и финальная проверки используют общую policy.
- Пустая Feature защищена.
- Unknown child не разрешает закрытие.
- Повторное чтение после archive сохранено.

**Тесты:** foreign children, no children, changed title, new Issue, new reference.

**Риск:** необходимость уточнить поведение Feature, состоящей только из внешних sub-issues.

---

### R11. Унифицировать создание и конфигурацию агентов

**Сложность:** M\
**Зависимости:** R01.

**Scope:**

- Единый effective provider resolver.
- Общая фабрика coder и reviewer.
- Устранение дублирования Issue и archive.
- Сохранение специальных требований read-only reviewer.

**Acceptance criteria:**

- Legacy config работает.
- `agy` и `antigravity` разрешаются одинаково.
- Все роли используют один согласованный provider identity.
- Provider-specific параметры не теряются.

**Тесты:** `provider_wiring_test`, Windows executable names, custom executables, swapped providers.

**Риск:** изменение fallback для legacy coder.

---

### R12. Выделить PR execution state и единые repair budgets

**Сложность:** L\
**Зависимости:** R01, R06.

**Scope:**

- Явный PR reference и expected head.
- Общий repair budget при передаче между стадиями.
- Единая классификация terminal outcome.
- Разделение retry attempt и review round.

**Компоненты:** `review_loop`, `conflict`, `conflict_resume`, `merge_monitor`, `lifecycle`.

**Acceptance criteria:**

- Лимит исправлений нельзя незаметно сбросить на переходе между публикацией и мониторингом.
- Review budget и repair budget остаются независимыми.
- После исправления проверяется новый SHA.
- Cancellation не расходует новый логический review round без необходимости.

**Тесты:** pre-publication repair → review → monitoring, archive publication → conflict, repeated repair.

**Риск:** самый чувствительный участок текущей оркестрации.

---

### R13. Унифицировать допуск к изменению опубликованного PR

**Сложность:** M\
**Зависимости:** R03, R12.\
**Связано:** A05, A11.

**Scope:**

- Единая проверка ownership.
- Повторное подтверждение labels и head.
- Строгий разбор archive branch.
- Проверка связи archive PR с Milestone.

**Acceptance criteria:**

- Недостаточные данные не разрешают автоматическое изменение branch.
- Изменение head между запросами обнаруживается.
- Human hold соблюдается.
- Существующие безопасные recovery paths сохраняются.

**Тесты:** changed label, foreign PR, wrong base, changed head, deleted repo, archive PR reuse.

**Риск:** требуется аккуратная совместимость со старыми PR.

---

### R14. Выделить единый сценарий публикации Issue и archive PR

**Сложность:** L\
**Зависимости:** R11–R13.

**Scope:**

- Общая последовательность checkout verification.
- Проверка conflicts.
- Обработка supplied PR.
- Host-side publication.
- Явные параметры Draft, Issue association, Milestone.

**Acceptance criteria:**

- Issue и archive используют единые технические проверки.
- Archive не получает `Closes #N`.
- Archive не входит в автоматический review без изменения требований.
- Сохраняется различное время жизни worktrees.

**Тесты:** matrix Issue/Archive × supplied/created × clean/conflict.

**Риск:** попытка сделать одинаковыми два сценария, которые различаются по предметной семантике.

---

## Этап 3. Модульные границы

### R15. Выделить `internal/factory`

**Сложность:** M\
**Зависимости:** R06–R09.

**Scope:**

- Перенести scheduler, dispatch, selection, report, idle coordination.
- Оставить configuration и terminal output в `main`.

**Acceptance criteria:**

- Scheduler запускается в тестах без CLI.
- Владение channels и mutable state сохраняется.
- Нет новых горутин ради архитектурного разделения.

**Тесты:** перенести текущие pool tests без ослабления утверждений.

**Риск:** слишком широкий экспорт внутренних типов.

---

### R16. Выделить `internal/delivery`

**Сложность:** L\
**Зависимости:** R12–R14.

**Scope:**

- Issue workflow.
- PR publication.
- Review.
- Monitoring.
- Conflict recovery.
- Registry.

**Acceptance criteria:**

- `main` не содержит правил review и repair.
- Delivery не импортирует factory и release.
- Workflow можно запускать независимо через явные зависимости.

**Тесты:** существующий набор review, monitor и conflict tests.

**Риск:** перенос большого числа тесно связанных типов. Желательно разбить на несколько последовательных изменений.

---

### R17. Выделить `internal/release`

**Сложность:** M\
**Зависимости:** R10, R14, R16.

**Scope:**

- Feature reconciliation.
- Milestone reconciliation.
- Archive orchestration.
- Cooldowns.

**Acceptance criteria:**

- Release не управляет worker slots.
- Повторно использует общие PR operations.
- Idle-only и shutdown semantics сохранены.

**Тесты:** lifecycle suite, archive conflicts и cancellation.

**Риск:** циклическая зависимость при неправильном размещении общих типов.

---

### R18. Разделить Git, GitHub и Agent adapters

**Сложность:** L\
**Зависимости:** R14, R16.

**Scope:**

- Перенос Git-операций из runner в git.
- Перенос GitHub запросов в github.
- Постепенный переход с глобальных подмен к клиентам.
- Единая точка refresh общего Git state.

**Acceptance criteria:**

- Runner перестаёт владеть GitHub publication policy.
- Изолированные тестовые клиенты не меняют package globals.
- Независимые тесты допускают параллельное исполнение.
- Нет циклических импортов.

**Тесты:** `go test -race`, локальные Git fixtures, параллельные fake clients.

**Риск:** большой механический diff. Разбивать по операциям, не совмещать с изменением поведения.

---

## Этап 4. Надёжность, telemetry и recovery

### R19. Разделить промежуточные и терминальные обновления telemetry

**Сложность:** M\
**Зависимости:** существующий store 0.0.6.\
**Связано:** A19.

**Scope:**

- Определить контракт `Finish`.
- Обеспечить ограниченное хранение terminal update.
- Проверить writer shutdown и ownership release.

**Acceptance criteria:**

- Перегрузка progress не создаёт бесконечного ожидания worker.
- Принятые terminal outcomes не перезаписываются устаревшим progress.
- Потери final update диагностируются.
- Ошибка записи не изменяет исход Issue.

**Тесты:** blocked backend, заполненная очередь, canceled shutdown, interrupted recovery.

**Риск:** нарушение bounded memory.

---

### R20. Завершить quota integration без дублирования orchestration

**Сложность:** L\
**Зависимости:** R11, желательно R12.

Привязать к существующим Q2.2–Q2.4.

**Scope:**

- Review и fix resume.
- Archive resume.
- Conflict repair resume.
- Проверка внешнего состояния перед продолжением.

**Acceptance criteria:**

- Пауза не создаёт новый review round.
- Не дублируются комментарии и push.
- Сохраняются partial edits.
- Остальные доступные провайдеры продолжают работу.
- При cancellation новые вызовы не запускаются.
- `--once` не ждёт восстановления квоты.

**Тесты:** fake clock, два slots, shared provider, разные providers, human push во время паузы.

**Риск:** наиболее вероятный источник роста сложности в ближайшем релизе.

---

### R21. Подключить telemetry и dashboard через composition root

**Сложность:** L\
**Зависимости:** R19, R20.

Использовать существующие D4.1–D4.3.

**Scope:**

- `Store.Recover`.
- Writer startup.
- Notification callbacks.
- Progress и quota transitions.
- Static dashboard.
- Optional HTTP UI.
- Shutdown.

**Acceptance criteria:**

- Единственная writer goroutine.
- JSON и JSONL вне worktrees.
- Без `--ui` HTTP server не слушает порт.
- Dashboard получает immutable snapshots.
- Ошибка dashboard не влияет на основной workflow.
- Lock освобождается после завершения работы с общим состоянием.

**Тесты:** full CLI, fake agents, interrupted runs, degraded disk, unavailable port.

**Риск:** проникновение telemetry-specific DTO в каждую прикладную функцию.

---

### R22. Добавить reconciliation неопределённых внешних записей

**Сложность:** L\
**Зависимости:** R13, R14.

**Scope:**

- PR creation.
- Git push.
- Ready transition.
- Публичные review comments.
- Milestone closure.

**Acceptance criteria:**

- Timeout после успешного внешнего изменения не вызывает безусловного повторения.
- Расхождение identity прекращает автоматическое продолжение.
- Не дублируются подтверждённые действия.

**Тесты:** fake transport, который применяет операцию и возвращает ошибку ответа.

**Риск:** возможное принятие чужого действия за собственное при недостаточной проверке.

---

### R23. Реализовать явный restart-safe PR resume

**Сложность:** XL\
**Зависимости:** R12, R13, R19, R22.

Следовать активному предложению `resume-pr-review`.

**Scope:**

- Admission под repository ownership.
- Durable checkpoints.
- Восстановление review history.
- Проверка состояния GitHub.
- Продолжение первого безопасного незавершённого шага.

**Acceptance criteria:**

- Сохранён текущий PR.
- Проверены SHA, branch, ownership и human hold.
- Выполненные review и fix не повторяются.
- Неполная история приводит к безопасному отказу.
- Существует явное различие standalone resume и admission через работающий scheduler.

**Риск:** изменение опубликованных данных человека. Не объединять с механическим переносом пакетов.

---

## Этап 5. Отложенные улучшения

| Задача | Когда возвращаться | Критерий готовности |
|---|---|---|
| R24. Неблокирующий archive reconciliation | Если ожидание archive реально мешает следующему релизу | Согласована новая семантика idle и `--once` |
| R25. Incremental telemetry aggregates | Если benchmarks показывают деградацию | Измерения на репрезентативной истории |
| R26. Persistent slot worktrees | В рамках roadmap 0.0.7 | Стабильны ownership и cleanup |
| R27. Настраиваемые стратегии selection | При появлении второго реального алгоритма | Есть конкретные правила приоритета |
| R28. Declarative blueprints | В рамках roadmap 0.1.0 | Стабильны встроенные workflow и контракты шагов |

Для R24–R28 на текущем этапе достаточно зафиксировать границы будущих изменений. Отдельная реализация сейчас преждевременна.

---

## 11.1. Рекомендуемый порядок выполнения

```mermaid
flowchart TD
    R1["R01–R02<br/>Characterization tests"]

    R2["R03–R05<br/>Git и GitHub correctness"]
    R3["R06–R08<br/>Results и cleanup"]
    R4["R09–R11<br/>Policies и agents"]
    R5["R12–R14<br/>PR workflow"]

    R6["R15–R17<br/>Factory, Delivery, Release"]
    R7["R18<br/>Infrastructure boundaries"]

    R8["R19<br/>Telemetry semantics"]
    R9["R20<br/>Quota integration"]
    R10["R21<br/>Store и dashboard wiring"]
    R11["R22<br/>Uncertain writes"]
    R12["R23<br/>Explicit PR resume"]

    R1 --> R2
    R1 --> R3
    R2 --> R4
    R3 --> R4
    R4 --> R5
    R5 --> R6
    R6 --> R7

    R4 --> R9
    R8 --> R10
    R9 --> R10
    R5 --> R11
    R11 --> R12
    R8 --> R12
```

Это граф логических зависимостей. Он не означает, что весь рефакторинг должен предшествовать текущему релизу.

### Что я рекомендую для 0.0.6

Не останавливать разработку релиза ради масштабной реструктуризации.

Включить в текущую работу:

- R01–R08 в разумном объёме.
- R11 при необходимости для quota integration.
- Минимальную часть R12 для сохранения состояния.
- R19–R21 в рамках уже запланированных изменений.

Перенос прикладных пакетов выполнять отдельными небольшими PR после стабилизации текущих пользовательских контрактов.

---

## 11.2. Общие критерии готовности каждого этапа

Каждая задача должна оставлять приложение работоспособным.

Обязательные проверки проекта:

```bash
gofmt -l .
golangci-lint run ./...
go vet ./...
go test -race ./...
CGO_ENABLED=0 go build ./...
```

Дополнительно для архитектурных изменений:

- Не добавлены внешние Go dependencies.
- Сохранён единый бинарник.
- Не появилась автоматическая операция merge.
- Не изменён CLI без соответствующей спецификации.
- Нет нового глобального mutable state.
- Сохраняется cancellation.
- Все приобретённые ресурсы имеют явного владельца.
- Новые внешние операции обладают определённой семантикой повторения.
- Сохранены существующие platform targets.
- Независимые изменения поведения отделены от механических перемещений файлов.

---

# 12. What Should Stay As Is

## 12.1. Один процесс на репозиторий

Принцип проекта правильный.

Не нужен распределённый scheduler, Redis lock, внешний coordination service или база данных для синхронизации workers.

Реализация OS lock в 0.0.6 соответствует задаче.

Следует документировать границу гарантии — общий локальный state directory. Разные машины такая блокировка не координирует.

---

## 12.2. Один coordinator с локальным состоянием

Текущий `pool` удачно реализует ownership.

Я не рекомендую заменять его:

- Отдельным actor framework.
- Универсальным worker-pool package.
- Конкурентными картами.
- Очередью с брокером сообщений.
- Независимыми scheduler goroutines для каждого slot.

Coordinator должен оставаться единственным владельцем назначения и освобождения slots.

---

## 12.3. Удержание slot до завершения работы над PR

Это осознанное продуктовое решение.

Можно было бы освобождать slot сразу после публикации PR и поддерживать отдельные observers, но это изменит:

- Верхнюю границу одновременно выполняемых работ.
- Нагрузку GitHub.
- Количество активных worktrees.
- Потребление квот.
- Правила conflict recovery.
- Семантику текущего `slots`.

Такое изменение требует отдельного продуктового решения.

---

## 12.4. Host-side verification

Сохранить обязательность:

- Чистого checkout.
- Проверенной ветки.
- Безопасного refspec.
- Правильного remote.
- Verified PR identity.
- Соответствия SHA.
- Проверки mergeability.
- Проверки разрешения конфликта.

AI-агент предоставляет результат и предлагает изменения. Решение о публикации остаётся за детерминированным кодом хоста.

Это особенно важно в перспективе declarative blueprints.

---

## 12.5. Reconciliation для Feature и Milestone

Текущий выбор механизма правильный.

Закрытие Feature и Milestone невозможно надёжно привязать исключительно к событию merge, поскольку пользователь может:

- Закрыть Issue вручную.
- Изменить зависимости.
- Добавить дочернее Issue.
- Переоткрыть Feature.
- Изменить описание Milestone.
- Выполнить архивацию другим способом.
- Закрыть или смержить PR вне процесса фабрики.

Периодическое получение текущего состояния естественно решает эти задачи.

---

## 12.6. Обычные функции и небольшие структуры Go

Сохранить:

- `context.Context`.
- `errors.Is` / `errors.As`.
- `defer`.
- `slog`.
- Function fields для простых точек подмены.
- Конкретные структуры для services.
- Табличные тесты.
- Реальные локальные Git fixtures.
- Fake clock для времени и квот.

Отдельный DI container не нужен.

---

## 12.7. JSON и JSONL вне worktrees

При существующем масштабе файловое хранилище достаточно.

Встроенная база данных, миграционный framework и полноценный Event Sourcing не оправданы.

Преимущества текущего подхода:

- Читаемость.
- Возможность ручного анализа.
- Отсутствие дополнительных зависимостей.
- Простое резервное копирование.
- Хорошая совместимость с одним writer.

---

## 12.8. Единый бинарник и embedded dashboard

[Пакет dashboard в d01b897](https://github.com/CroixANI/dumb-factory/tree/d01b897ad951f922142f539ac0568591085ffce4/internal/dashboard) соответствует архитектурным требованиям проекта.

Нет оснований внедрять:

- React.
- Отдельный frontend build.
- WebSocket framework.
- Внешний web server.
- Отдельный dashboard process.

Read-only HTTP API и embedded HTML с обычным JavaScript являются достаточным решением.

---

# 13. Какие рефакторинги сейчас не окупятся

| Предложение | Почему я против |
|---|---|
| Полная Clean Architecture с обязательными четырьмя слоями | Увеличит количество переходов между файлами и типов |
| Отдельный доменный пакет для каждого существительного | Границы станут мельче реальных сценариев |
| Универсальный Chain of Responsibility | Скроет обязательные зависимости и семантику отказов |
| Собственный workflow engine | Появится второй продукт внутри фабрики |
| Event Sourcing | Сложная модель replay внешних побочных эффектов |
| CQRS | Текущие immutable snapshots уже решают задачу чтения |
| Generic repository для GitHub | Потеряются особенности pagination и внешних связей |
| Полная абстракция GitHub ради будущего GitLab | Второго поддерживаемого backend пока нет |
| Интерфейс для каждой структуры | Увеличит публичный API без пользы |
| Plugin system для AI providers | Встроенных адаптеров и фабрик пока достаточно |
| Отдельный процесс для каждого slot | Усложнит управление ресурсами и ownership |
| Независимые асинхронные lifecycle workers | Потребуют новых правил конкурентности |
| Внедрение базы данных | Противоречит текущему минималистичному дизайну без доказанной необходимости |
| Немедленная оптимизация всех telemetry aggregates | Сначала нужны measurements |

---

# 14. Итоговый архитектурный вердикт

dumb-factory уже обладает несколькими ключевыми свойствами хорошей системы оркестрации:

- Явное управление конкурентностью.
- Изоляция исполнения.
- Ограниченные автоматические исправления.
- Верификация внешнего состояния.
- Возможность повторной reconciliation.
- Разделение полномочий между AI-агентом, хостом и человеком.

Вероятный источник будущих проблем — рост числа пересечений между существующими сценариями.

Уже сегодня review может вызвать conflict repair, conflict repair может вызвать повторный review, опубликованный PR может восстанавливаться отдельным сценарием, archive использует часть общей PR-логики, а quota pause должна приостанавливать каждую из этих операций по разным правилам.

Добавление универсальной цепочки обработчиков увеличит количество неявных зависимостей.

Вместо этого необходимо сделать видимыми:

- Владельца каждого состояния.
- Предусловия каждого внешнего действия.
- Границу между наблюдением и решением.
- Семантику завершения.
- Причину и место повторной попытки.
- Правила продолжения после restart.

---

# 15. Ответ на главный вопрос

## Какой минимальный набор архитектурных изменений даст максимальное улучшение поддерживаемости dumb-factory?

Я бы ограничил первый архитектурный рефакторинг **пятью изменениями**.

### 1. Ввести единый структурированный результат выполнения

Разделить:

```text
Merged
HandedOff
Escalated
Failed
Canceled
```

Сохранять отдельно этап ошибки, состояние PR и причину завершения.

Это упростит scheduler, `--once`, telemetry, retry и shutdown.

### 2. Выделить явный PR workflow

Сосредоточить в одном прикладном модуле:

- Publication.
- Review.
- Conflict recovery.
- Merge monitoring.
- Ownership.
- Repair budgets.
- Terminal outcomes.

Сохранить обычные функции и локальные циклы.

### 3. Отделить чистые правила от внешнего I/O

Начать с пяти решений:

```go
DecideCandidate(...)
DecideReview(...)
CanRepair(...)
FeatureComplete(...)
MilestoneEligible(...)
```

Это даст значительное увеличение тестируемости при небольшом объёме изменений.

### 4. Сохранить независимую idle reconciliation

Разделить Feature, Milestone и Archive внутри `internal/release`.

Не связывать их напрямую с завершением каждого worker.

Не вводить общий механизм post-PR handlers.

### 5. Разделить telemetry и recovery

Подключить существующий single writer через явные callbacks.

Для безопасного продолжения PR предусмотреть отдельный подтверждаемый checkpoint в рамках `resume-pr-review`.

Не использовать логи, dashboard и потенциально потерянные telemetry events как основание для выполнения внешних операций.

---

**Моя целевая архитектура для dumb-factory состоит из трёх прикладных модулей — `factory`, `delivery`, `release` — поверх существующих специализированных адаптеров.**

Остальные изменения должны быть следствием реальной необходимости.

Если выбирать между крупной архитектурной перестройкой и несколькими точечными изменениями, максимальную отдачу сейчас дадут исправление проверок A01–A05, явная модель результатов, единый PR workflow и чистые функции принятия решений.

Этого достаточно, чтобы существенно снизить стоимость дальнейшего развития проекта, сохранить простоту Go-кода и подготовить архитектуру к telemetry, quota recovery, persistent worktrees и будущим blueprints без создания собственного универсального workflow framework.
