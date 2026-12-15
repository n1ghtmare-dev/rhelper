<div align="center">

# ⚡ RHelper

**Удалённое управление своими компьютерами через ИИ.**
Claude Code (или любой MCP-клиент) выполняет команды, делает скриншоты, кликает,
печатает и передаёт файлы на ваших устройствах — без открытых портов и VPN.

[![CI](https://github.com/n1ghtmare-dev/rhelper/actions/workflows/release.yml/badge.svg)](https://github.com/n1ghtmare-dev/rhelper/actions/workflows/release.yml)
![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)
![Platforms](https://img.shields.io/badge/Windows%20·%20Linux%20·%20macOS-amd64%20·%20arm64-555)
![MCP](https://img.shields.io/badge/MCP-server-8A2BE2)
[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)

</div>

---

## Как это устроено

```mermaid
flowchart LR
    C["🤖 Claude Code"] -- stdio --> M["rh-mcp"]
    M -- HTTPS --> R["rh-relay<br/>(посредник)"]
    A1["🖥️ rh-agent<br/>Windows"] -- WebSocket --> R
    A2["🐧 rh-agent<br/>Linux"] -- WebSocket --> R
    A3["🍎 rh-agent<br/>macOS"] -- WebSocket --> R
    B["🌐 Веб-пульт<br/>/admin"] -- HTTPS --> R
    T["✈️ Telegram<br/>Mini App"] -- HTTPS --> R
```

| Компонент | Где работает | Что делает |
|---|---|---|
| **rh-agent** | на устройстве (Windows 10/11, Server 2016+, Linux, macOS; amd64 и arm64) | служба; сама подключается к посреднику, входящие порты не нужны |
| **rh-relay** | на сервере за nginx с TLS | связывает контроллеры и устройства, хранит только хеши секретов устройств; веб-пульт `/admin` и Telegram Mini App `/app` |
| **rh-mcp** | на основном ПК | MCP-сервер для Claude Code и других ИИ-клиентов |

Всё написано на Go, без cgo, один бинарник на компонент.

### Возможности

- 💻 команды PowerShell / cmd / bash / sh с таймаутом до часа
- 📸 скриншоты, клики, перетаскивание, прокрутка, ввод текста (в т.ч. кириллицы) и сочетания клавиш
- 📁 передача файлов в обе стороны (до 50 МиБ, частями) и скачивание по URL прямо на устройство
- 🔗 привязка нового устройства одной командой и 6-значным кодом
- ⏸️ пауза из трея на устройстве — ИИ сразу теряет доступ
- 🔄 автообновление агентов с проверкой SHA-256 и пробным запуском
- 🌐 веб-пульт и Telegram Mini App для управления без ИИ

## Установка на устройство

Одна команда, затем код привязки (вида `482-913`, живёт 10 минут) сообщить Claude.

**Windows** — PowerShell **от имени администратора**:

```powershell
irm https://rh.indigosmart.ru/i | iex
```

**Linux / macOS** (нужен root — скрипт сам попросит sudo):

```sh
curl -fsSL https://rh.indigosmart.ru/i.sh | sh
```

Установщик скачивает агент по `/dl/manifest.json`, сверяет sha256, показывает
код и ставит службу. Повторный запуск на уже привязанном устройстве просто
обновляет агент.

Пути: Windows — `C:\Program Files\RHelper\rh-agent.exe`, конфиг
`C:\ProgramData\RHelper\config.json`; Linux — `/usr/local/bin/rh-agent`,
`/etc/rhelper/config.json`; macOS — `/usr/local/bin/rh-agent`,
`/Library/Application Support/RHelper/config.json`.

## Основной ПК: подключение Claude Code

1. На сервере выпустить токен контроллера (один раз):
   ```sh
   sudo -u rhelper /opt/rhelper/bin/rh-relay token new --data /opt/rhelper/data
   ```
   Токен хранится в `relay.json` открыто. Пароль администратора задаётся один
   раз (после этого перезапустить `rh-relay`):
   ```sh
   sudo -u rhelper /opt/rhelper/bin/rh-relay admin-password --data /opt/rhelper/data
   ```
   С этим паролем открываются веб-пульт `https://<ваш-сервер>/admin` (устройства,
   команды, привязка) и страница `/tokens`, где виден сам токен. Пока пароль не
   задан, вход по паролю выключен. Старые токены, сохранённые только как хеш,
   показать нельзя: для них нужно выпустить новый.
2. Скачать `rh-mcp` (`https://rh.indigosmart.ru/dl/rh-mcp-windows-amd64.exe`,
   `rh-mcp-linux-amd64`, `rh-mcp-darwin-arm64` или из GitHub Release), например
   в `%USERPROFILE%\.rhelper\bin\rh-mcp.exe`, и сохранить настройки
   (`%USERPROFILE%\.rhelper\controller.json`):
   ```powershell
   rh-mcp setup --relay https://rh.indigosmart.ru --token <токен>
   ```
3. Зарегистрировать в Claude Code:
   ```powershell
   claude mcp add rhelper -s user -- "%USERPROFILE%\.rhelper\bin\rh-mcp.exe"
   ```
   (подставьте фактический путь к `rh-mcp.exe`).

## Как пользоваться из Claude Code

Просто попросите: «подключи новое устройство, код 482-913», «что со звуком на
ноутбуке», «сделай скриншот». Инструменты:

| Инструмент | Что делает |
|---|---|
| `rh_devices` | список устройств: онлайн/офлайн, пауза, ОС, версия агента |
| `rh_pair` | привязать устройство по 6-значному коду |
| `rh_rename` | переименовать устройство |
| `rh_unpair` | отвязать устройство |
| `rh_exec` | выполнить команду (PowerShell / bash, можно cmd / sh), таймаут до 3600 с, вывод до 1 МиБ на поток |
| `rh_sysinfo` | ОС, архитектура, аптайм, вошедший пользователь, доступен ли рабочий стол |
| `rh_screenshot` | скриншот (PNG, длинная сторона ≤ 1600 px) |
| `rh_click`, `rh_mouse` | клик / движение / перетаскивание / прокрутка в координатах скриншота |
| `rh_type`, `rh_keys` | ввод текста (в т.ч. кириллицы) и сочетания клавиш |
| `rh_push_file`, `rh_pull_file` | передать файл на устройство / с устройства (до 50 МиБ, частями по 2 МиБ; `local_path` — абсолютный путь) |
| `rh_fetch_url` | устройство само скачивает файл по URL |
| `rh_update` | обновить агент до последней версии (`device="all"` — все) |

На Windows в трее значок RHelper: статус, «Пауза» (на час / до перезагрузки),
журнал, «Удалить RHelper…». При первом обращении после 5 минут тишины
показывается уведомление «ИИ подключился к компьютеру».

## Удаление

- Windows: трей → «Удалить RHelper…» (нужны права администратора) или в
  админском PowerShell: `& "C:\Program Files\RHelper\rh-agent.exe" service-uninstall`.
- Linux / macOS: `sudo rh-agent service-uninstall`.

Агент отвязывается от посредника, служба, файлы и исключения Защитника Windows
удаляются. Отвязать устройство можно и из Claude (`rh_unpair`).

## Сервер (первый раз)

Сервер: Ubuntu, nginx, systemd. Сайт `indigosmart.ru` не трогается — только
новый vhost и новый юнит. Файлы в `deploy/`:

- `rh-relay.service` — systemd-юнит (пользователь `rhelper`, `ProtectSystem=strict`,
  запись только в `/opt/rhelper/data`);
- `nginx-rh.conf` — vhost `rh.indigosmart.ru` → `127.0.0.1:8790` (WebSocket,
  таймауты 3700 с, `client_max_body_size 80m`, `X-Real-IP`);
- `server-setup.sh` — идемпотентная настройка от root: пользователь `rhelper`,
  `/opt/rhelper/{bin,data,dl}`, юнит, vhost (`nginx -t` перед reload, откат при
  ошибке), сертификат Let's Encrypt через certbot либо готовый от ISPmanager.

```sh
scp -P 22 deploy/server-setup.sh deploy/rh-relay.service deploy/nginx-rh.conf root@SERVER_IP:/root/rhelper-setup/
ssh -p 22 root@SERVER_IP
sh /root/rhelper-setup/server-setup.sh --help
sh /root/rhelper-setup/server-setup.sh --vhost /etc/nginx/conf.d/rh.indigosmart.ru.conf --certbot you@example.com
#   или --cert/--key с путями сертификата из ISPmanager
```

Каталог для `--vhost` — тот, что nginx подключает внутри `http {}` (посмотреть:
`nginx -T | grep include`). Если сайты слушают конкретный IP (`listen IP:443`),
скрипт ставит такой же `listen` и в наш vhost (иначе запросы к `rh.` ушли бы
сайту по умолчанию).

Затем — первый релиз (ниже), токен (`rh-relay token new`, см. выше) и
`systemctl restart rh-relay`.

## Релиз

CI — `.github/workflows/release.yml`:

- push в `main` / `feat/**` и PR: `go vet` и `go test` на Ubuntu и Windows
  (`CGO_ENABLED=0`), тесты установщиков;
- тег `vX.Y.Z`:
  1. сборка `scripts/build.ps1` → `dist/`: `rh-agent` для windows/linux/darwin ×
     amd64/arm64, `rh-relay` linux amd64/arm64, `rh-mcp` windows/amd64,
     linux/amd64, darwin/arm64, `manifest.json` (`cmd/rh-manifest`),
     `install.ps1`, `install.sh`, `SHA256SUMS`;
  2. проверка: `version` бинарников и версия в `manifest.json` равны тегу без
     `v` (иначе агенты обновлялись бы по кругу);
  3. GitHub Release с файлами;
  4. деплой по SSH: `dist/` → `/opt/rhelper/dl/` (`manifest.json` последним),
     `rh-relay-linux-<RELAY_ARCH>` → `/opt/rhelper/bin/rh-relay`,
     `systemctl restart rh-relay`, проверка, что посредник active и его
     `version` = тег, и только потом `manifest.json`; smoke:
     `https://rh.indigosmart.ru/dl/manifest.json` отдаёт новую версию,
     `https://indigosmart.ru/` — 200.

Выпустить версию:

```sh
git tag v0.1.0
git push origin v0.1.0
```

Деплой идёт в окружении GitHub `production`. Нужны секреты (окружения или
репозитория) `SSH_HOST`, `SSH_PORT`, `SSH_USER` (root или пользователь с
беспарольным sudo), `SSH_PRIVATE_KEY` (`gh secret set ...`); без них деплой
пропускается с предупреждением. Ключ сервера закрепляется секретом
`SSH_KNOWN_HOSTS` (`ssh-keyscan -p 22 SERVER_IP | gh secret set SSH_KNOWN_HOSTS`,
сверив отпечаток); без него — ssh-keyscan при каждом деплое и предупреждение.
Переменная `RELAY_ARCH` (`amd64` по умолчанию / `arm64`) — архитектура сервера.

Агенты сами проверяют обновления раз в 6 часов; сразу — `rh_update`.

Локальная сборка того же `dist/`:

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\build.ps1 -Version v0.1.0
```

## Известные ограничения

- **Экран входа / заблокированный экран** — скриншоты и ввод требуют вошедшего
  пользователя; без него доступны только команды (`rh_exec`, файлы, `rh_sysinfo`).
- **Linux и macOS — без экрана в v1**: только команды и файлы.
- **Сторонние антивирусы** могут блокировать или удалять агент (удалённое
  управление похоже на RAT) — добавьте `C:\Program Files\RHelper` и
  `C:\ProgramData\RHelper` в исключения вручную.
- **Сознательный компромисс безопасности на Windows**: установщик добавляет эти
  папки в исключения Защитника Windows и выключает защищённый рабочий стол UAC
  (`PromptOnSecureDesktop=0`), чтобы окна UAC были видны на скриншотах и
  нажимались. Исключения убираются при удалении, `PromptOnSecureDesktop`
  обратно не включается — при желании верните вручную
  (`HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System`, значение 1).
- Команды выполняются от имени службы (SYSTEM / root); stdin пустой —
  интерактивные команды убиваются по таймауту.
- Если связь с посредником обрывается во время команды, команда на устройстве
  продолжает выполняться до своего таймаута, но её результат теряется (Claude
  получает ошибку обрыва связи).
- «Пауза» в трее прерывает и уже идущие вызовы: команды убиваются вместе с
  дочерними процессами.
- **Обновление без автоматического отката.** Перед заменой новый бинарник
  проверяется: SHA-256 из манифеста и пробный запуск `rh-agent version`, который
  должен вывести ровно версию манифеста (иначе обновление отменяется, старый
  агент остаётся). Но если новая версия проходит эту проверку и падает позже,
  уже при работе, агент сам на старую версию не вернётся — служба будет
  перезапускать новую; исправляется следующим релизом или переустановкой.
- Автоматическая проверка обновлений ждёт, пока не закончатся идущие вызовы;
  явный `rh_update` выполняется сразу.
