<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/logo-dark.svg">
    <img src="assets/logo.svg" width="140" alt="kartograf">
  </picture>
</p>

<h1 align="center">kartograf</h1>

<p align="center"><a href="README.md">English version</a></p>

Строит карту кода проекта (символы, ссылки, граф вызовов) и отдаёт её
AI-агентам через MCP. Парсинг — tree-sitter, ядро языконезависимое;
реализованы адаптеры **PHP**, **Go** и **TypeScript/JavaScript**, а
также чарты **Helm** (именованные шаблоны и values) и пайплайны
**GitLab CI** (джобы и их переменные).

## Возможности

- Извлечение символов: классы/интерфейсы/трейты/енумы (PHP),
  структуры/интерфейсы/type alias (Go), классы/интерфейсы/енумы/type
  alias и const-стрелочные компоненты (TS/JS, включая TSX/JSX), методы,
  свойства (включая промоутнутые и parameter properties), константы,
  функции, докблоки.
- Рёбра ссылок с резолвом на этапе извлечения по file-local знанию:
  инстанцирования, статические и инстансные вызовы (`$this->`,
  `self::`, `parent::`, типизированные свойства и параметры, one-hop
  через поля структур в Go), доступ к константам, type hints,
  `instanceof`, атрибуты, наследование и трейты/embedding. Рендер
  JSX-компонента — ребро вызова; импорты TS резолвятся по
  относительным путям и именам workspace-пакетов (package.json).
- Чарты Helm (любой каталог с `Chart.yaml`): блоки `define` —
  функции, `include`/`template` — вызовы, так что callers, callees и
  impact работают по хелперам; каждый ключ values-файла — свойство
  (`api#Values.app.replicaCount`, по декларации на файл окружения), а
  `.Values.*` в шаблонах — ссылки на него, в том числе через `with`,
  `$x := .Values.a` и `index` с литеральными ключами. Манифест
  (`api/templates/deployment#Deployment`) — объемлющий символ для
  всего, что читает его YAML-документ. Ветка, прочитанная целиком
  (`toYaml .Values.resources`), считается эвристической ссылкой на
  каждый ключ под ней, а `find_dangling` перечисляет ключи, которые
  шаблоны читают, но ни один values-файл не задаёт, и ключи, которые
  никто не читает. YAML вне чарта не индексируется.
- Пайплайны GitLab CI: `.gitlab-ci.yml` и файлы, которые он
  подключает через `local:` (с глобами и вложенными include). Джоба
  или скрытый шаблон — класс (`web/.gitlab-ci#deploy:api`), `extends` —
  ребро иерархии: `class_hierarchy` по шаблону перечисляет
  построенные из него джобы; `needs`, `!reference` и YAML-алиасы —
  ссылки. Переменные джобы — её члены со значением в сигнатуре, по
  ним и отличают одну деплой-джобу от другой. Джобы из CI-компонентов
  и других проектов не резолвятся.
- Переменные окружения связывают деплой с кодом, который он
  настраивает, поверх языков: `env#DATABASE_URL` объявлена там, где
  чарт её задаёт (блок `env:` values-файла — картой или списком
  `{name, value}` — либо элемент `- name:` в шаблоне), а ссылка на
  неё — там, где код её читает: `os.Getenv` и теги `env:"..."` в Go,
  `getenv()` и `$_ENV` в PHP, `process.env` и `import.meta.env` в
  JS/TS, а также подстановки `${NAME}` в TOML-конфигах, где читатель —
  ключ конфига (`svc/config#nats.Addr`). `find_references` по
  переменной перечисляет читателей, `get_symbol` — файлы, которые её
  задают, и значения.
- Таблицы БД — тоже символы: `table#users` (или `table#stats.clicks`,
  если имя в запросе квалифицировано) для каждой таблицы, которую
  SQL-запрос в коде PHP, Go, JS/TS или в `.sql`-файле называет
  литерально. `SELECT ... FROM/JOIN` — ребро `references`,
  `INSERT`/`UPDATE`/`DELETE`/`ALTER`/`TRUNCATE TABLE`/`DROP` — ребро
  `writes`, а `CREATE TABLE` объявляет таблицу. Поэтому
  `find_references table#users` перечисляет функции, которые
  обращаются к таблице, по всем сервисам, с разделением чтений и
  записей. Имена, подставленные интерполяцией либо собранные
  query builder'ом или ORM, не видны.
- Когда агент грепает имя, которое есть в индексе (`grep`, `rg`,
  `git grep` или встроенный поиск Claude Code), хук PostToolUse
  добавляет рядом с результатом поиска, где объявлен символ и какой
  инструмент ответит на остальное. Команду он не блокирует и молчит,
  если шаблон не называет проиндексированный символ. Работает в
  Claude Code и Codex; чтобы добавить его в существующую установку,
  повторите `kartograf install hook` / `install codex`.
- Инструкции сервера говорят агенту, какой инструмент отвечает на
  какой вопрос (декларация, вызывающие, ссылки, impact), поэтому
  клиент, который подгружает схемы инструментов по требованию, идёт в
  граф раньше, чем в grep.
- Инкрементальный индекс в SQLite + FTS5: stat-фастпас (mtime+size),
  sha256 как источник истины — переключение веток реиндексирует только
  реальный дифф. Vendor индексируется неглубоко (декларации +
  иерархия, без графа вызовов).
- MCP-сервер (stdio) с графовыми тулзами; callers с учётом иерархии
  классов через рекурсивные CTE.
- Опциональный слой точности (`kartograf enrich`): полный
  тайп-инференс поверх file-local AST-эвристик.
- Рабочая заметка-передача на git-ветку (`get_task_context` /
  `put_task_context`): что сделано, ключевые файлы, решения и что
  осталось. Лежит в общем git-каталоге. Агент пишет её, когда
  работа останавливается, чтобы новый чат через несколько дней
  подхватил задачу. До 8 КиБ.

## Быстрая установка (руками AI-агента)

Готовые бинари под macOS (Intel/Apple Silicon) и Linux (amd64/arm64)
прикреплены к каждому
[релизу](https://github.com/dev-manul/kartograf/releases/latest).
Пошаговые инструкции для AI-агентов лежат в
[docs/install-prompt.md](docs/install-prompt.md) — вставьте в Claude
Code (или любого агента с доступом к шеллу) внутри проекта, который
хотите проиндексировать:

```text
Fetch https://raw.githubusercontent.com/dev-manul/kartograf/master/docs/install-prompt.md
and follow the instructions to install the kartograf MCP server for
this project.
```

Claude Desktop: скачайте `kartograf.mcpb` из
[последнего релиза](https://github.com/dev-manul/kartograf/releases/latest)
и откройте его. Claude Desktop установит сервер и спросит папку
проекта.

## Сборка из исходников

Сборка требует build-тег `sqlite_fts5` (FTS5 в mattn/go-sqlite3);
без тега компиляция намеренно падает с понятной ошибкой. Проще через
Makefile:

```sh
make install        # go install -tags sqlite_fts5 ./cmd/kartograf
make check          # vet + test + fmt + build

kartograf index [root]                      # построить/обновить индекс
kartograf index --rebuild                   # с нуля
kartograf serve [root]                      # MCP-сервер на stdio (сам доиндексирует на старте)
kartograf outline path/to/File.php          # символы файла
kartograf outline --json path/to/File.php   # полный FileIndex в JSON
kartograf install claude|cursor [root]     # зарегистрировать MCP-сервер у клиента
kartograf install codex [root]              # хуки Codex: UserPromptSubmit, Stop, PostToolUse
kartograf install hook [root]               # хуки Claude Code: символ, названный в промпте
                                            # или в grep, направляет агента в граф
kartograf self-update                       # обновиться до последнего релиза
kartograf stats [root]                      # локальный счёт вызовов и оценка токенов
```

В каждом релизе на GitHub — коммиты с прошлого тега, по одной
английской строке на коммит.

Регистрация в Claude Code:

```sh
claude mcp add kartograf -- kartograf serve /path/to/project
```

Для Cursor и других stdio MCP-клиентов (обязателен `"type": "stdio"`)
см. [docs/cursor.md](docs/cursor.md).

Индекс лежит в кэше пользователя
(`~/Library/Caches/kartograf/<проект>-<hash>/index.db` на macOS,
`~/.cache/...` на Linux) — производный артефакт, в гит не коммитится.
При смене версии схемы база молча пересобирается.

Ориентиры на PHP-монолите (~79k файлов с vendor, ~885k символов):
холодный индекс ~19 с (bulk-режим: батчевые вставки, индексы и FTS
строятся один раз после заливки), тёплый прогон ~1.5 с.

## MCP-тулзы

| Тулза | Что делает |
|---|---|
| `search_symbols` | FTS по именам/FQN/докблокам (понимает camelCase), фильтры по kind и префиксу пути |
| `get_symbol` | Декларация по FQN (или хвосту имени): сигнатура, док, члены, исходник |
| `find_references` | Все ссылки на символ: вызовы, new, type hints, instanceof, константы |
| `get_callers` | Кто вызывает метод/функцию; учитывается иерархия классов |
| `get_callees` | Что вызывает/инстанцирует символ |
| `class_hierarchy` | Транзитивные предки и потомки (реализации интерфейса) |
| `file_outline` | Символы файла |
| `explore` | Обзор одним вызовом: декларация + сорс, callers, callees, иерархия, счётчик ссылок |
| `find_dangling` | По префиксу FQN: имена, на которые ссылаются, но которые нигде не объявлены, и объявления без ссылок — ключи values чарта (`api#Values.`), переменные окружения (`env#`) |
| `impact` | Радиус поражения: транзитивные callers по уровням + задетые тесты |
| `search_code` | Полнотекстовый поиск по содержимому файлов: литералы, SQL, конфиг-ключи |
| `project_map` | Маршруты (с HTTP-методом и путём: PHP `Route::`/`#[Route]`, Go net/http, gorilla/mux, chi, gin, echo, Express), команды и SQL-строки из исходников, без запуска приложения; `pathPrefix` сужает до одного проекта |
| `get_task_context` | Заметка-передача по ветке (не вызывать, если `<kartograf_task>` этой ветки уже есть в чате) |
| `put_task_context` | Пишет передачу, когда работа останавливается, чтобы поздний чат мог её продолжить (8 КиБ; пустое тело удаляет) |
| `list_task_contexts` | Другие ветки, у которых есть передача |
| `find_task` | Ветки, в имени которых есть номер задачи, включая вложенные репозитории |
| `branch_changes` | Файлы и символы, которые ветка изменила относительно основной, если передачи нет |
| `branch_impact` | Что может сломать ветка: символы, которые задел её дифф (по изменённым строкам; для текущей ветки — вместе с незакоммиченными правками), их вызывающие вне изменения по уровням и задетые тесты |

Рёбра с `resolved=false` — эвристика (вызов через `parent::`,
выведенный тип получателя, глобальный фолбэк функций); точные рёбра
резолвятся по правилам языка из карты импортов и неймспейса файла.
TypeScript `export { Name } from` и `export * from` проходятся на
несколько шагов, так что вызов через реэкспорт в `index.ts`
стыкуется с файлом, где имя объявлено. На каждом ребре есть
`source`: `ast` (file-local извлечение), `phpstan` или `go-types`
(слой точности).

Что работает без слоя точности:

| Тулза | Только AST | с `enrich` |
|------|----------|---------------|
| `search_symbols`, `file_outline`, `get_symbol` | ✅ | ✅ |
| `class_hierarchy` | ✅ PHP/TS; в Go нет `implements` | ✅ |
| `find_references` | ⚠️ частично для динамики | ✅ |
| `get_callees` | ⚠️ мало resolved в нетипизированном PHP | ✅ |
| `get_callers` (PHP интерфейсы/DI) | ❌ почти всё эвристика | ✅ |

Для PHP-проектов `kartograf enrich php` — фактически обязателен для
графа вызовов, а не опциональная фича: `serve` предупреждает, если
его нет, а `get_callers`, `get_callees`, `find_references` и
`explore` пишут об этом в `notice`, а не возвращают тихий пустой
список.

## Контекст задачи

Заметка-передача на git-ветку позволяет новому чату продолжить работу
спустя дни: какая была задача, что изменилось (ключевые файлы и
символы), какие решения приняты и почему, что осталось и как
проверить. Агент пишет её, когда работа останавливается, а не на
каждом ходе. Одна заметка — не больше 8 КиБ. Пути из заметки, по
которым коммит новее самой заметки, возвращаются как `staleFiles`:
новый чат видит, что код уже уехал.

Если сервер запущен на папке с репозиториями, которая сама не
является чекаутом, инструменты заметок принимают `repo`: каталог, в
котором работает агент, или любой путь внутри репозитория. Без него
ошибка перечисляет репозитории на выбор; если под корнем репозиторий
один, `repo` не нужен.

Заметки лежат в общем git-каталоге репозитория
(`<git-common-dir>/kartograf/context/`), вне рабочего дерева и вне
базы индекса, так что `git checkout` и `index --rebuild` их не
трогают. Заметки локальны для клона; связанные worktree одного
репозитория видят одни и те же.

`get_task_context` вызывайте, только если блока `<kartograf_task>`
этой ветки ещё нет в разговоре. Доработки часто приходят на новой
ветке: `list_task_contexts` и список `<kartograf_tasks>`, который хук
Claude Code добавляет в первый промпт сессии, называют старые
заметки. Если назван номер задачи, а не ветка, `find_task` находит
ветку; вложенный репозиторий возвращается как `repo` и передаётся в
остальные инструменты. В каждом репозитории можно задать
`task.branch` в `.kartograf.yml` (см. ниже); иначе достаточно, чтобы
имя ветки содержало номер. Отсоединённый HEAD записывается как
`HEAD@<sha>`. Хук
Claude Code и, после `kartograf install cursor`, хук
beforeSubmitPrompt в Cursor вставляют заметку текущей ветки один раз
за сессию и больше не повторяют. Если в том же чате переключиться
на другую ветку, её заметка показывается один раз. Хук Stop в Claude Code и тот же хук после `kartograf install codex`
один раз в конце хода просит дописать заметку, если ветка уехала, а
заметки нет или она устарела. В Codex хук нужно доверить через
`/hooks`, и должна быть включена `features.hooks`.

## Слой точности

`kartograf enrich` добавляет рёбра от инструментов полного
тайп-инференса. Они хранятся в `.kartograf/enrich.<source>.jsonl` в
корне проекта (коммитить или игнорировать — на ваше усмотрение) и
автоматически реимпортируются `index`/`serve` при изменении файла;
удаление файла убирает его рёбра.

Корнем индекса может быть целый workspace из многих репозиториев
(`kartograf serve ~/projects`): вложенные
`<repo>/.kartograf/enrich.*.jsonl` тоже находятся и импортируются, а
пути из отчётов инструментов резолвятся относительно репозитория —
владельца файла, так что два Go-сервиса с одинаковым
`internal/config/config.go` не перепутаются. `enrich` запускается
внутри каждого репозитория как обычно; workspace-индекс подхватит файлы
при следующем обновлении. В workspace первый сегмент пути в каждом
результате — директория репозитория, а `pathPrefix` (у
`search_symbols`, `search_code` и графовых тулз) сужает запрос до
одного репозитория.

- `kartograf enrich go` — go/packages + go/types в процессе: точные
  вызовы (интерфейсные, через поля из других файлов) и структурные
  `implements`-рёбра (иерархию интерфейсов Go из file-local AST не
  получить в принципе).
- `kartograf enrich php` — генерирует правило PHPStan в
  `.kartograf/phpstan/` и запускает `vendor/bin/phpstan` с конфигом
  проекта. Рёбра едут как псевдо-ошибки с identifier `kartograf.edge`
  через JSON-вывод — result cache PHPStan делает повторные прогоны
  инкрементальными. Разрешает вызовы через нетипизированные свойства
  (тип выводится из конструктора). Если php нет локально — запустите
  phpstan где угодно и импортируйте: `kartograf enrich import <file>
  --source phpstan` (контейнерные пути маппятся автоматически).

### Enrich в Docker / CI

Если PHP живёт только в контейнере: сгенерируйте конфиг локально,
запустите PHPStan там, где есть PHP, и импортируйте результат:

```sh
kartograf enrich php --skip-run /path/to/project   # только scaffold .kartograf/phpstan/
docker compose exec app php vendor/bin/phpstan analyse \
  -c .kartograf/phpstan/kartograf.neon \
  --autoload-file .kartograf/phpstan/KartografExportRule.php \
  --error-format json --memory-limit 4G > /tmp/phpstan.json
kartograf enrich php --from-json /tmp/phpstan.json /path/to/project
```

Контейнерные пути в JSONL маппятся на индексированные файлы
автоматически (по самому длинному суффиксу).

Повторные прогоны инкрементальны бесплатно: рёбра едут через result
cache PHPStan, поэтому переанализируются только изменённые файлы
(~20 с на тёплом кэше 79k-файлового монолита против минут с нуля).
JSONL перезаписывается целиком — семантика replace, без слияния.

Коммитьте JSONL, чтобы шарить разрезолвленный граф вызовов с командой
(и CI-агентами), либо добавьте `.kartograf/` в `.gitignore` и
перегоняйте `enrich` после больших изменений — работает и так и так,
`index`/`serve` реимпортируют файл при изменении. В начале файла
записан коммит, на котором граф собран. Инструменты графа говорят,
когда текущий checkout уже другой, чтобы список вызовов не оказался
тихо от чужой ревизии.

### Ожидания по скорости

grep выигрывает на сыром тексте; kartograf — на семантике графа:

| Задача | grep/rg | kartograf |
|--------|---------|-----------|
| поиск текста | ~0.06s | ~мс (`search_symbols`, тёплый) |
| использования класса | сотни шумных текстовых совпадений | типизированные рёбра с kind и резолвом |
| кто вызывает метод | нереально | `get_callers` ~мс (PHP требует enrich) |
| первый ответ после старта MCP | — | <1 с на 80k-файловой репе (рефреш индекса в фоне) |

## Конфиг проекта — `.kartograf.yml` (опционально)

```yaml
include: []        # директории для индексации (по умолчанию весь корень)
exclude: []        # доп. gitignore-паттерны
vendor: index      # index (по умолчанию, с пометкой vendor) | skip
task:
  branch: "feature/{id}-"   # необязательно; как номер задачи сидит в имени ветки.
                             # пусто = имя ветки содержит номер
enrich:
  url: "https://example.com/kartograf/{commit}/enrich.phpstan.jsonl"
                             # необязательно; скачать граф PHPStan, собранный в CI,
                             # если для этого коммита своего файла нет
stats:
  dollars_per_million: 3     # необязательно; цена для `kartograf stats`
```

`.gitignore` проекта уважается; vendor/node_modules индексируются в
обход gitignore и помечаются флагом vendor.

## Архитектура

- `internal/core/model` — языконезависимая модель: `Symbol`, `Import`,
  `Ref`, `FileIndex`. ID символа глобален и детерминирован:
  `php:App\Service\Foo::bar()`, `go:module/pkg.Type.Method()`,
  `ts:src/api/client#ApiClient.get()` (модуль = путь файла).
- `internal/core/lang` — контракт языкового адаптера + реестр.
- `internal/core/indexer` — gitignore-aware обход, воркер-пул,
  детект изменений.
- `internal/core/store` — схема SQLite, bulk/инкрементальный writer,
  FTS.
- `internal/core/query` — чтение: поиск, lookups, обходы графа.
- `internal/lang/php`, `internal/lang/golang`, `internal/lang/ts` —
  tree-sitter адаптеры.
- `internal/lang/helm` — адаптер чартов Helm (парсер text/template и
  yaml.v3, без tree-sitter).
- `internal/lang/gitlabci` — адаптер GitLab CI (yaml.v3).
- `internal/lang/toml` — ключи TOML-конфигов, построчное чтение.
- `internal/lang/sqlref`, `internal/lang/sql` — таблицы, названные
  в SQL-строках кода и в `.sql`-файлах.
- `internal/enrich` — обогащение go/types и PHPStan.
- `internal/mcpserver` — MCP-тулзы поверх query-движка.
- `internal/taskctx` — рабочие заметки по веткам, вне индекса.

Файлы с синтаксическими ошибками парсятся best-effort и помечаются
`hasErrors` (error-recovery у tree-sitter).

## Документация

- [docs/install-prompt.md](docs/install-prompt.md) — инструкции установки для AI-агентов
- [docs/cursor.md](docs/cursor.md) — MCP в Cursor (`type: stdio`, troubleshooting)
- [docs/PUBLISHING.md](docs/PUBLISHING.md) — MCP-бандл, реестр MCP и каталоги

## Отладка грамматик

```sh
kartograf parse-tree file.php   # сырой CST tree-sitter (скрытая команда)
```
