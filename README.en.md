<div align="center">

**English** · [Русский](README.md)

# RHelper

### Give your AI agents access to your computers by name

Pair a device with a six-digit code. Ask your usual AI assistant to work across your laptop, desktop and server in one conversation.

[**Create an account**](https://rh.indigosmart.ru/signup)　·　[Open dashboard](https://rh.indigosmart.ru/admin)　·　[Self-hosting guide (RU)](docs/self-host.md)

<img src="internal/relay/banner.svg" width="760" alt="RHelper connects an AI agent to a laptop, server and desktop">

**Claude Code　·　Codex　·　Cursor　·　T3 Code**<br>
Windows　/　macOS　/　Linux

</div>

> **You**　Which of my machines has room for a 40 GB archive?
>
> **Agent**　Your work PC has 86 GB free and the server has 2 TB. The laptop has only 12 GB left. Either the work PC or the server will do.

In this example, the agent asks RHelper which machines are online, checks their disks and brings the results back into the conversation. You can leave the IP addresses, terminal sessions and output gathering to the tools.

**Pair each computer once.** Name your next machine “Studio” and every authorized AI client on your account will see it the next time it lists devices. Give each client its own key so you can disconnect one without reconfiguring the others.

## Try it

The hosted dashboard is in Russian. The labels below match the interface.

1. **[Create an account](https://rh.indigosmart.ru/signup).** Enter your email, request a code, enter the eight digits from the email and choose a password.
2. **Add a device** (Добавить устройство). Choose the OS and run the supplied command on the computer you want to connect. Approve the service installation, enter the six digits displayed on that computer in the dashboard and give it a name such as “Home”.
3. **Connect your AI.** Open «Подключить ИИ», copy the instruction and send it to a local agent with terminal access. Return to the same tab, verify the request and approve access. The agent installs the bridge, registers it with the client and checks the device list. The invitation expires after 10 minutes. Some clients require a restart. Manual setup remains available.

Try this in your AI client.

```text
List my RHelper devices. Which ones are online?
Check disk usage on Home and show me the five largest folders.
Don't change or delete anything.
```

Both codes expire in 10 minutes. The email code verifies your address. The pairing code grants access to the computer. Only enter these codes in your own dashboard.

## More things to ask

| Task | Example |
| --- | --- |
| Find the right file | “Compare the presentations in the Project folder on Home and Studio. Which one is newer? How do they differ?” |
| Understand an error | “Look at the error on my Windows desktop and explain it before clicking anything.” |
| Check a backup | “Read the log for the last overnight backup on the server. When did it finish? Were there any errors?” |
| Compare environments | “Check the Python and Node versions on both machines. Which one meets this project’s requirements?” |

## How it works

RHelper gives an existing AI assistant tools through the **Model Context Protocol (MCP)**. The agent requests current data when it needs it. Offline machines stay on the list, but they must reconnect before they can run a task.

| Component | Runs on | Role |
| --- | --- | --- |
| [`rh-mcp`](cmd/rh-mcp) | AI client machine | Exposes a local MCP server over stdio. |
| [`rh-relay`](cmd/rh-relay) | Hosted or self-managed server | Routes calls to the correct device and serves the dashboard. |
| [`rh-agent`](cmd/rh-agent) | Each paired machine | Opens an outbound connection to the relay and handles requests. |

No inbound ports or VPN are required on the paired computer. Other clients that support local MCP servers over stdio can also connect.

<details>
<summary><strong>Platform support and MCP tool names</strong></summary>

| Capability | Windows | macOS | Linux |
| --- | :---: | :---: | :---: |
| Device list and system info · `rh_devices`, `rh_sysinfo` | ✓ | ✓ | ✓ |
| Commands · `rh_exec` | ✓ | ✓ | ✓ |
| File transfers · `rh_push_file`, `rh_pull_file` | ✓ | ✓ | ✓ |
| Screenshots · `rh_screenshot` | ✓ | — | — |
| Mouse and keyboard · `rh_click`, `rh_type`, `rh_keys` | ✓ | — | — |
| A chain of desktop actions in one call · `rh_do`, `rh_look` | ✓ | — | — |
| Telegram Desktop messages · `rh_telegram` | ✓ | — | — |

Windows screen capture and input require an active user session. The Windows agent supports x86 (32-bit), x64 and ARM64. Linux and macOS builds target x64 and ARM64.

Agents update themselves: they compare versions with the relay on every connection, including after a reboot, and every 6 hours.

</details>

## Access and privacy

> [!IMPORTANT]
> The service executes commands as **SYSTEM on Windows** or **root on Linux and macOS**. A personal AI key controls every machine you own on the account, including ones you pair later. Use a relay operator and clients you trust. Enable action approvals in your AI client and check what data it sends to the model provider.

In the [hosted dashboard](https://rh.indigosmart.ru/admin), enable two-factor authentication, review recent activity or revoke a key. Personal keys expire after 90 days. Keep your recovery code somewhere safe.

For temporary help, use **Guests** (Гости) to share one machine for a minute to 24 hours. Guests can request system information and Windows screenshots from the dashboard. They cannot run commands, send input or access the device through MCP.

<details>
<summary><strong>Pause, disconnect or uninstall</strong></summary>

Use the Windows tray icon to pause the agent. Choose **⋯ → Отвязать** in the dashboard to disconnect a device. This leaves the service installed. To remove it, run the appropriate command locally as an administrator.

**Windows PowerShell**

```powershell
& "C:\Program Files\RHelper\rh-agent.exe" service-uninstall
```

**Linux and macOS**

```sh
sudo rh-agent service-uninstall
```

</details>

## Self-hosting and development

All of RHelper is open source: the relay with its dashboard, the agent and the MCP bridge. Your own server can do everything the [hosted service](https://rh.indigosmart.ru/) does. The guides are in Russian for now.

- [A relay just for you](docs/personal-relay.md): one owner, no registration.
- [A relay with accounts](docs/self-host.md): sign-in by email, Google or Telegram, and guest access.

The code is written in Go. Install the version listed in [go.mod](go.mod), then run the checks.

```sh
go test ./...
go vet ./...
```

Have a use case or found a bug? [Open an issue](https://github.com/n1ghtmare-dev/rhelper/issues). To propose a change, see [CONTRIBUTING.md](CONTRIBUTING.md). Please report vulnerabilities [privately](SECURITY.md).

[MIT license](LICENSE)　·　[Русский](README.md)
