# Участие в проекте

[English below](#contributing)

Спасибо, что хотите помочь RHelper.

**Ошибка или идея.** Откройте [issue](https://github.com/n1ghtmare-dev/rhelper/issues). Для ошибки укажите систему, ИИ-клиент, версию (`rh-agent version`), что вы делали и что получилось. Уберите токены, коды привязки, адреса и личные данные. Уязвимости присылайте [закрыто](SECURITY.md).

**Изменение кода.** Для крупной правки сначала откройте issue, чтобы не делать лишнюю работу. Затем:

1. Установите Go версии из [go.mod](go.mod). Компилятор C не нужен, сборка идёт с `CGO_ENABLED=0`.
2. Внесите правку и добавьте тест, который без неё не проходит.
3. Запустите `go vet ./...` и `go test ./...`.
4. Откройте pull request. GitHub повторит проверки на Linux и Windows.

Некоторые проверки Windows показывают окна и значки, поэтому сами не запускаются:

- `RH_LIVE_TRAY=1 go test ./internal/desktop -run TrayIcons` на секунду показывает значки в трее;
- `RH_LIVE_DESKTOP=1 go test ./internal/desktop -run Live` занимает мышь и клавиатуру.

**Где что лежит**

| Папка | Что внутри |
| --- | --- |
| `cmd/rh-agent`, `internal/agent`, `internal/winsvc` | служба на подключённом компьютере |
| `internal/desktop` | экран, мышь, клавиатура и значок в Windows |
| `cmd/rh-mcp`, `internal/mcpserver` | инструменты для ИИ-клиентов |
| `cmd/rh-relay`, `internal/relay` | сервер и кабинет |
| `internal/proto` | сообщения между ними |

# Contributing

Bug reports and ideas are welcome in [issues](https://github.com/n1ghtmare-dev/rhelper/issues), in English or Russian. Include your OS, AI client, version (`rh-agent version`), what you did and what happened. Remove tokens, pairing codes and personal data. Report vulnerabilities [privately](SECURITY.md).

For a larger change, open an issue first. Install the Go version from [go.mod](go.mod), add a test that fails without your change, run `go vet ./...` and `go test ./...`, then open a pull request. No C compiler is needed.
