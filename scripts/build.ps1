# Сборка релиза RHelper в dist/ — та же, что делает CI на тег
# (.github/workflows/release.yml вызывает этот же скрипт через pwsh).
#
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts\build.ps1 -Version v0.1.0
#   pwsh scripts/build.ps1 -Version v0.1.0
#
# Результат (dist/ в .gitignore):
#   rh-agent-{windows,linux,darwin}-{amd64,arm64}[.exe], rh-agent-windows-386.exe
#   rh-relay-linux-{amd64,arm64}
#   rh-mcp для Windows, Linux и macOS, amd64 и arm64
#   manifest.json (cmd/rh-manifest), install.ps1, install.sh, SHA256SUMS
#
# Проверка версии: собранные для этой машины бинарники по «version» должны
# вывести ровно версию тега без «v», а manifest.json — содержать её же.
# Иначе агент после обновления видел бы «есть новее» и обновлялся по кругу.
# Работает в Windows PowerShell 5.1 и в PowerShell 7 (Linux/macOS).
param(
    [string]$Version = 'v0.0.0',
    [string]$Out = ''
)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version 2

$root = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
if (-not $Out) { $Out = Join-Path $root 'dist' }

$ver = $Version.Trim()
if ($ver.StartsWith('v')) { $ver = $ver.Substring(1) }
if ($ver -notmatch '^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$') {
    throw "Версия '$Version' не вида vX.Y.Z"
}

$go = Get-Command go -ErrorAction SilentlyContinue
if ($go) { $go = $go.Source }
elseif (Test-Path 'C:\tools\go\bin\go.exe') { $go = 'C:\tools\go\bin\go.exe' }
else { throw 'go не найден в PATH' }

function Invoke-Go {
    & $go @args
    if ($LASTEXITCODE -ne 0) { throw "go $($args -join ' '): код $LASTEXITCODE" }
}

$hostOS = (& $go env GOOS).Trim()
$hostArch = (& $go env GOARCH).Trim()

$targets = @(
    @{ Cmd = 'rh-agent'; Platforms = @('windows-386', 'windows-amd64', 'windows-arm64', 'linux-amd64', 'linux-arm64', 'darwin-amd64', 'darwin-arm64') },
    @{ Cmd = 'rh-relay'; Platforms = @('linux-amd64', 'linux-arm64') },
    @{ Cmd = 'rh-mcp'; Platforms = @('windows-amd64', 'windows-arm64', 'linux-amd64', 'linux-arm64', 'darwin-arm64', 'darwin-amd64') }
)

if (Test-Path -LiteralPath $Out) { Remove-Item -LiteralPath $Out -Recurse -Force }
New-Item -ItemType Directory -Path $Out | Out-Null
$Out = (Resolve-Path -LiteralPath $Out).Path

$ldflags = "-s -w -X github.com/n1ghtmare-dev/rhelper/internal/version.Version=$ver"
$saved = @{ GOOS = $env:GOOS; GOARCH = $env:GOARCH; CGO_ENABLED = $env:CGO_ENABLED }
Push-Location $root
try {
    $env:CGO_ENABLED = '0'
    foreach ($t in $targets) {
        foreach ($p in $t.Platforms) {
            $os, $arch = $p.Split('-')
            $name = "$($t.Cmd)-$p"
            if ($os -eq 'windows') { $name += '.exe' }
            Write-Host "build $name"
            $env:GOOS = $os
            $env:GOARCH = $arch
            Invoke-Go build -trimpath -ldflags $ldflags -o (Join-Path $Out $name) "./cmd/$($t.Cmd)"
        }
    }
    $env:GOOS = $null
    $env:GOARCH = $null
    Invoke-Go run ./cmd/rh-manifest -dir $Out -version $ver
}
finally {
    foreach ($k in $saved.Keys) {
        if ($null -eq $saved[$k]) { Remove-Item -Path "env:$k" -ErrorAction SilentlyContinue }
        else { Set-Item -Path "env:$k" -Value $saved[$k] }
    }
    Pop-Location
}

Copy-Item -LiteralPath (Join-Path $root 'install/install.ps1') -Destination $Out
Copy-Item -LiteralPath (Join-Path $root 'install/install.sh') -Destination $Out

# Проверка версии (защита от бесконечного самообновления).
$checked = 0
foreach ($t in $targets) {
    if ($t.Platforms -notcontains "$hostOS-$hostArch") { continue }
    $exe = Join-Path $Out "$($t.Cmd)-$hostOS-$hostArch"
    if ($hostOS -eq 'windows') { $exe += '.exe' }
    $got = (& $exe version | Out-String).Trim()
    if ($LASTEXITCODE -ne 0) { throw "$exe version: код $LASTEXITCODE" }
    if ($got -ne $ver) { throw "$exe version выводит '$got', ожидалось '$ver'" }
    Write-Host "ok   $($t.Cmd) version = $got"
    $checked++
}
if ($checked -eq 0) { Write-Warning "Нет сборки для $hostOS-$hostArch — версия бинарников не проверена" }
$manifest = Get-Content -Raw -LiteralPath (Join-Path $Out 'manifest.json') | ConvertFrom-Json
if ($manifest.version -ne $ver) { throw "manifest.json: version '$($manifest.version)', ожидалось '$ver'" }
Write-Host "ok   manifest.json version = $($manifest.version)"

# SHA256SUMS в формате sha256sum (проверка: sha256sum -c SHA256SUMS).
$lines = Get-ChildItem -LiteralPath $Out -File | Where-Object { $_.Name -ne 'SHA256SUMS' } | Sort-Object Name | ForEach-Object {
    '{0}  {1}' -f (Get-FileHash -Algorithm SHA256 -LiteralPath $_.FullName).Hash.ToLowerInvariant(), $_.Name
}
[IO.File]::WriteAllText((Join-Path $Out 'SHA256SUMS'), (($lines -join "`n") + "`n"))

Write-Host "Готово: $Out (версия $ver)"
