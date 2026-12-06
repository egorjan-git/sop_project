# Импорт ведомостей

Выполни [настройку PostgreSQL](../README.md#postgresql-через-docker-compose), затем перейди из корня репозитория в модуль.

```sh
cd sop_project
```

## Импорт

Google Таблицы, из терминала zsh:

```zsh
read -rs 'GOOGLE_SHEETS_API_KEY?Ключ Sheets API: '
echo
export GOOGLE_SHEETS_API_KEY
go run . import-snapshots -sheet 'URL_ИЛИ_ID_КНИГИ'
```

Для закрытой книги с доступом у сервисного аккаунта:

```sh
unset GOOGLE_SHEETS_API_KEY
export GOOGLE_APPLICATION_CREDENTIALS='/путь/к/ключу.json'
go run . import-snapshots -sheet 'URL_ИЛИ_ID_КНИГИ'
```

Excel и локальные снимки:

```sh
go run . import-snapshots -xlsx 'book.xlsx' -id 'stable-book-id'
go run . import-snapshots -dir 'snapshots'
```

При повторном импорте Excel используй прежний `-id`.

## Выгрузка

```sh
go run . export-snapshots -format json -out sheets.json
go run . export-snapshots -format csv -out sheets.csv
```

Для повторной выгрузки укажи новые имена файлов.

## Каталог ресурсов

Импорт и выгрузка каталога выполняются отдельными командами. Формат CSV показан в [примере](examples/resources.csv).

```sh
go run . import -file resources.csv -source denis
go run . export -format json -out catalog.json
```

Для извлечения ссылок из импортированных ведомостей сначала выгрузи кандидатов. После проверки заполни название, дисциплину, поток, доступность и вопросы по содержанию. Импорт проверенного файла заменяет ранее сохранённый набор ссылок с указанным `-source`. При повторе передавай полный проверенный набор для этого источника.

```sh
go run . catalog-links -sources resources.csv -candidates-out candidates.csv
go run . catalog-links -sources resources.csv -review reviewed.csv -source denis-reviewed-links
```

## Учебная история студента

Найди ID аккаунта, книги и листа:

```sh
psql "$DATABASE_URL" -c 'SELECT user_id, display_name FROM zulip.users ORDER BY display_name;'
psql "$DATABASE_URL" -c 'SELECT spreadsheet_id, spreadsheet_title, sheet_id, sheet_title FROM public.sheet_snapshots ORDER BY spreadsheet_title, sheet_index;'
```

После сверки личности подставь подтверждённые ID и значение из выбранного столбца:

```sh
student_id=$(go run . student-history create -cohort 'БИВ24')
go run . student-history link-zulip -student "$student_id" -user 12345
go run . student-history link-sheet -student "$student_id" \
  -book 'BOOK_ID' -sheet 0 -column 3 -value 'student@example.org' -header-row 1
go run . student-history show -student "$student_id" -out student-history.json
```

Нумерация столбцов начинается с 1. `-header-row` задаёт последнюю строку заголовка или `0` для листа без заголовка. Повтори `link-sheet` для каждого нужного листа. Для повторной выгрузки используй тот же `student_id` и новое имя файла.

### Пакетный импорт подтверждённых связей

Команды этого раздела выполняй из корня `SOP`. Если `DATABASE_URL` уже задан в локальном `zulip-collector/.env`, загрузи файл в том же терминале и проверь подключение.

```sh
set -a
. ./zulip-collector/.env
set +a
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -c 'SELECT current_database();'
```

Для локальной конфигурации проекта запрос должен вернуть `sop_db`. Если `DATABASE_URL` ещё не задан, используй [инструкцию по PostgreSQL](../README.md#postgresql-через-docker-compose).

Для уже развёрнутой базы примени миграцию из корня репозитория. При создании схемы через `database/bootstrap.sql` она применяется автоматически.

```sh
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f database/migrations/002_student_registry_ids.sql
```

Сохрани проверенные соответствия в локальном `data/student-links.json` в корне репозитория. Этот каталог исключён из Git. В примере условные значения. `registry` и `external_id` вместе обозначают устойчивый ID студента в реестре. `value` — значение ровно в том виде, в каком оно отображается в выбранном столбце ведомости. `sheet_id` берётся из PostgreSQL, а `header_row` указывает последнюю строку заголовка или `0` для листа без заголовка.

```json
{
  "registry": "miem-roster",
  "students": [
    {
      "external_id": "STUDENT-123",
      "cohort": "БИВ24",
      "zulip_user_ids": [12345],
      "sheets": [
        {
          "book_id": "denis-kg24",
          "sheet_id": 1,
          "column": 3,
          "value": "student@example.org",
          "header_row": 2
        }
      ]
    }
  ]
}
```

Укажи `student_id`, если запись студента уже была создана вручную. Для студента, у которого пока есть только ведомость, можно опустить `zulip_user_ids`. Повторный импорт с теми же `registry` и `external_id` использует прежний внутренний ID и дополняет связи. В файл должны попадать только подтверждённые соответствия.

Сначала проверь файл пробным запуском, затем выполни импорт. Для просмотра истории подставь фактический `author_id` вместо условного `12345`.

```sh
go run ./sop_project student-history import-links -file data/student-links.json -dry-run
go run ./sop_project student-history import-links -file data/student-links.json
go run ./sop_project student-history show -user 12345
```

`-dry-run` выполняет те же проверки, после чего откатывает транзакцию. Конфликт с существующей привязкой, отсутствующая строка или неоднозначное значение в ведомости отменяют весь пакет. В `show -user` передавай `author_id` из выгрузки Zulip. Команда вернёт сообщения и подтверждённые строки ведомостей для общего `student_id`.

Если импорт сообщает `open data/student-links.json: no such file or directory`, проверь путь к локальному файлу соответствий. Если команда сообщает `set DATABASE_URL`, загрузи настройки в текущем терминале. Из корня репозитория указывай пакет `./sop_project` после `go run`.

В локальном пилоте `miem-email-pilot` импортировано 235 связей по однозначным совпадениям вузовских адресов `@edu.hse.ru` из Zulip и ведомостей. Это 38 студентов БИВ22 по проектированию веб-приложений и 197 студентов БИВ24 по компьютерной графике. В пилотный файл записи БИВ23 пока не вошли. Ключ `external_id` в этом пилоте — хеш нормализованного адреса. Для импорта из официального реестра используй устойчивый идентификатор студента из этого реестра.
