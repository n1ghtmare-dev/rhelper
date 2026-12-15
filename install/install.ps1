# RHelper — установка агента на Windows одной командой (Windows PowerShell 5.1+):
#
#   irm https://rh.indigosmart.ru/i | iex
#
# Что делает:
#   1. без прав администратора — перезапускается через UAC (снова скачивая
#      себя по тому же адресу, либо из того же файла);
#   2. по /dl/manifest.json скачивает rh-agent для этой архитектуры
#      (windows-amd64 / windows-arm64) в новую папку, доступную только
#      SYSTEM и администраторам, и сверяет sha256;
#   3. PromptOnSecureDesktop=0 и SoftwareSASGeneration=1 (окна UAC и
#      Ctrl+Alt+Del доступны агенту), исключения Defender для
#      C:\Program Files\RHelper и C:\ProgramData\RHelper (не вышло —
#      предупреждение, установка продолжается);
#   4. уже установлен и привязан (есть config.json и служба RHelper) —
#      только обновляет бинарник и перезапускает службу; иначе
#      «rh-agent pair» (показывает код для Claude и ждёт) и «service-install».
#
# RH_RELAY — адрес посредника вместо https://rh.indigosmart.ru (для проверки).
# RH_INSTALL_NOMAIN=1 — только объявить функции (install_test.ps1).
#
# Файл хранится в UTF-8 с BOM: без него PS 5.1, запуская его как файл,
# прочитает кириллицу в кодировке ANSI. Посредник отдаёт его как
# «text/plain; charset=utf-8», так что «irm | iex» тоже читает верно.
#
# Весь код — в функциях: при «irm | iex» скрипт выполняется в сессии
# пользователя, поэтому никаких exit (закрыли бы окно) и глобальных
# $ErrorActionPreference.

$RhScriptPath = $MyInvocation.MyCommand.Path

function Get-RhBase {
    $b = $env:RH_RELAY
    if (-not $b) { $b = 'https://rh.indigosmart.ru' }
    return $b.TrimEnd('/')
}

# Test-RhInsecureBase: посредник по http:// не на этой машине — бинарник,
# который запустится от администратора, едет без TLS.
function Test-RhInsecureBase([string]$Base) {
    $u = $null
    if (-not [Uri]::TryCreate($Base, [UriKind]::Absolute, [ref]$u)) { return $false }
    return $u.Scheme -eq 'http' -and -not $u.IsLoopback
}

# Get-RhPlatform: ключ манифеста для этой Windows. Arch6432 задан, когда
# работает 32-битный PowerShell на 64-битной системе.
function Get-RhPlatform([string]$Arch = $env:PROCESSOR_ARCHITECTURE, [string]$Arch6432 = $env:PROCESSOR_ARCHITEW6432) {
    $a = $Arch
    if ($Arch6432) { $a = $Arch6432 }
    switch ($a.ToUpperInvariant()) {
        'AMD64' { return 'windows-amd64' }
        'ARM64' { return 'windows-arm64' }
        'X86' { throw '32-битная Windows не поддерживается: RHelper работает на 64-битной Windows (x64 или ARM64).' }
        default { throw "Неизвестная архитектура процессора: $a" }
    }
}

# Select-RhManifestFile: из текста manifest.json — версия, полный адрес и
# sha256 сборки для Platform. Файл должен лежать на самом посреднике.
function Select-RhManifestFile([string]$Json, [string]$Platform, [string]$Base) {
    $Base = $Base.TrimEnd('/')
    $m = $Json | ConvertFrom-Json
    $f = $null
    if ($m.files) { $f = $m.files.$Platform }
    if (-not $f) { throw "На посреднике нет сборки RHelper для $Platform (версия $($m.version))." }
    $sha = [string]$f.sha256
    if ($sha -notmatch '^[0-9a-fA-F]{64}$') { throw "В манифесте плохой sha256 для ${Platform}: '$sha'" }
    $u = [string]$f.url
    if ($u.StartsWith('/') -and -not $u.StartsWith('//')) {
        $url = $Base + $u
    } else {
        $abs = $null
        $baseUri = [Uri]$Base
        if (-not [Uri]::TryCreate($u, [UriKind]::Absolute, [ref]$abs) -or $abs.Scheme -ne $baseUri.Scheme -or $abs.Authority -ne $baseUri.Authority) {
            throw "В манифесте плохой url для ${Platform}: '$u' (файл должен быть на $Base)"
        }
        $url = $abs.AbsoluteUri
    }
    return [pscustomobject]@{ Version = [string]$m.version; Url = $url; Sha256 = $sha.ToLowerInvariant() }
}

function Assert-RhSha256([string]$Path, [string]$Want) {
    $got = (Get-FileHash -Algorithm SHA256 -LiteralPath $Path).Hash
    if ($got -ne $Want) { throw "Контрольная сумма sha256 не совпала (скачано $got, ожидалось $Want) — файл повреждён или подменён." }
}

# Get-RhElevatedCommand: команда для окна администратора. Без файла
# (irm | iex) — скачать установщик заново (с TLS 1.2: на старых Windows
# PS 5.1 сам его не включает), из файла — запустить тот же файл.
function Get-RhElevatedCommand([string]$Base, [string]$ScriptPath) {
    $q = { param($s) "'" + ($s -replace "'", "''") + "'" }
    $cmd = "`$env:RH_RELAY = $(& $q $Base); "
    if ($ScriptPath) { return $cmd + "& $(& $q $ScriptPath)" }
    return $cmd + "[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor 3072; irm $(& $q ($Base + '/i')) | iex"
}

function Test-RhAdmin {
    $p = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
    return $p.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Test-RhInstalled {
    $cfg = Join-Path $env:ProgramData 'RHelper\config.json'
    return (Test-Path -LiteralPath $cfg) -and [bool](Get-Service -Name RHelper -ErrorAction SilentlyContinue)
}

# Папка установщика: владелец — администраторы, доступ только SYSTEM и
# администраторам, без наследования от ProgramData (там обычные
# пользователи могут создавать файлы и стали бы владельцами подложенного
# rh-agent.exe). Права задаются в момент создания, а не после.
$RhSetupPrefix = 'RHelper-setup-'
$RhSetupSddl = 'O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)'
$RhSetupOwners = @('S-1-5-18', 'S-1-5-32-544')

# New-RhProtectedDir: создать папку Path сразу с дескриптором Sddl; если она
# уже есть — ошибка (CreateDirectory молча вернул бы чужую папку).
function New-RhProtectedDir([string]$Path, [string]$Sddl) {
    if (Test-Path -LiteralPath $Path) { throw "Папка $Path уже существует." }
    $sd = New-Object Security.AccessControl.DirectorySecurity
    $sd.SetSecurityDescriptorSddlForm($Sddl)
    [void][IO.Directory]::CreateDirectory($Path, $sd)
}

# Assert-RhProtectedDir: папка пуста, владелец и все разрешения — только из
# Sids, наследование выключено. Ловит и папку, созданную кем-то другим между
# проверкой и CreateDirectory.
function Assert-RhProtectedDir([string]$Path, [string[]]$Sids) {
    $sid = [Security.Principal.SecurityIdentifier]
    $acl = Get-Acl -LiteralPath $Path
    $owner = $acl.GetOwner($sid).Value
    if ($Sids -notcontains $owner) { throw "Папка $Path принадлежит $owner — не доверяю ей." }
    if (-not $acl.AreAccessRulesProtected) { throw "У папки $Path включено наследование прав." }
    foreach ($r in $acl.GetAccessRules($true, $true, $sid)) {
        if ($Sids -notcontains $r.IdentityReference.Value) { throw "У папки $Path лишнее разрешение для $($r.IdentityReference.Value)." }
    }
    if (Get-ChildItem -LiteralPath $Path -Force) { throw "Папка $Path не пуста." }
}

# Remove-RhStaleSetupDirs: убрать папки прошлых установок (прерванных или
# оставленных фоновым service-install) — только принадлежащие Owners.
function Remove-RhStaleSetupDirs([string]$Root, [string[]]$Owners) {
    $sid = [Security.Principal.SecurityIdentifier]
    foreach ($d in @(Get-ChildItem -LiteralPath $Root -Directory -Filter ($RhSetupPrefix + '*') -Force -ErrorAction SilentlyContinue)) {
        try {
            if ($Owners -contains (Get-Acl -LiteralPath $d.FullName).GetOwner($sid).Value) {
                Remove-Item -LiteralPath $d.FullName -Recurse -Force -ErrorAction Stop
            }
        } catch { } # занята (exe ещё работает) или нет доступа — в другой раз
    }
}

function New-RhSetupDir {
    $dir = Join-Path $env:ProgramData ($RhSetupPrefix + [Guid]::NewGuid().ToString('N'))
    New-RhProtectedDir $dir $RhSetupSddl
    Assert-RhProtectedDir $dir $RhSetupOwners
    return $dir
}

# Invoke-RhAgent: запустить rh-agent, вывод — прямо в консоль. Continue: в
# хостах, перехватывающих stderr (ISE, удалённые сессии), PS 5.1 делает из
# каждой его строки ошибку PowerShell, и Stop прервал бы установку.
function Invoke-RhAgent([string]$Exe, [string[]]$Arguments, [string]$What) {
    $ErrorActionPreference = 'Continue'
    & $Exe @Arguments
    if ($LASTEXITCODE) { throw "$What не удалось (rh-agent $($Arguments[0]), код $LASTEXITCODE)." }
}

function Set-RhSystemPolicy {
    $key = 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System'
    # Запрос UAC на обычном рабочем столе — агент его видит и может нажать.
    [void](New-ItemProperty -Path $key -Name PromptOnSecureDesktop -Value 0 -PropertyType DWord -Force)
    # Ctrl+Alt+Del через SendSAS из службы.
    [void](New-ItemProperty -Path $key -Name SoftwareSASGeneration -Value 1 -PropertyType DWord -Force)
}

function Add-RhDefenderExclusion([string[]]$Paths) {
    try {
        Add-MpPreference -ExclusionPath $Paths -ErrorAction Stop
    } catch {
        Write-Warning ("Не удалось добавить исключения Windows Defender ($($_.Exception.Message)). " +
            "Если стоит другой антивирус — добавьте в его исключения папки: $($Paths -join ', ').")
    }
}

function Install-RHelper {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue' # иначе Invoke-WebRequest в PS 5.1 качает в разы медленнее
    $base = Get-RhBase
    if (Test-RhInsecureBase $base) { Write-Warning "Посредник $base без https: файлы скачиваются без шифрования и их можно подменить в сети." }

    if (-not (Test-RhAdmin)) {
        Write-Host 'Для установки нужны права администратора — подтвердите запрос Windows (UAC).'
        $cmd = Get-RhElevatedCommand $base $RhScriptPath
        $enc = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($cmd))
        try {
            Start-Process -FilePath powershell.exe -Verb RunAs -ArgumentList "-NoProfile -ExecutionPolicy Bypass -NoExit -EncodedCommand $enc"
        } catch {
            throw 'Без прав администратора установить RHelper нельзя (запрос UAC отклонён).'
        }
        Write-Host 'Установка продолжается в новом окне администратора — код для Claude появится там.' -ForegroundColor Cyan
        return
    }

    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    $platform = Get-RhPlatform
    Write-Host "RHelper: установка с $base ($platform)"

    $manifest = (Invoke-WebRequest -UseBasicParsing -Uri "$base/dl/manifest.json").Content
    $file = Select-RhManifestFile $manifest $platform $base
    Write-Host "Версия $($file.Version), скачиваю $($file.Url) ..."

    # Исключения — до скачивания (Defender нередко ложно ругается на
    # Go-бинарники): папки, где rh-agent живёт постоянно. Папку установщика
    # не исключаем — проверка Defender для неё остаётся.
    Add-RhDefenderExclusion @((Join-Path $env:ProgramFiles 'RHelper'), (Join-Path $env:ProgramData 'RHelper'))

    Remove-RhStaleSetupDirs $env:ProgramData $RhSetupOwners
    $dir = New-RhSetupDir
    try {
        $exe = Join-Path $dir 'rh-agent.exe'
        Invoke-WebRequest -UseBasicParsing -Uri $file.Url -OutFile $exe
        Assert-RhSha256 $exe $file.Sha256

        Set-RhSystemPolicy

        if (Test-RhInstalled) {
            Write-Host 'RHelper уже установлен и привязан — обновляю и перезапускаю службу.'
        } else {
            Assert-RhSha256 $exe $file.Sha256 # ещё раз — прямо перед запуском
            Invoke-RhAgent $exe @('pair', '--relay', $base) 'Привязка'
        }
        Assert-RhSha256 $exe $file.Sha256
        Invoke-RhAgent $exe @('service-install') 'Установка службы'
    } finally {
        # Из команды агента (обновление по просьбе Claude) service-install
        # может продолжить работу в фоне из этой папки — её не трогаем.
        if ($env:RHELPER_EXEC -ne '1') { Remove-Item -LiteralPath $dir -Recurse -Force -ErrorAction SilentlyContinue }
    }

    Write-Host ''
    Write-Host "Готово. Устройство «$([Net.Dns]::GetHostName())» подключено." -ForegroundColor Green
}

if (-not $env:RH_INSTALL_NOMAIN) {
    try {
        Install-RHelper
    } catch {
        Write-Host "Ошибка установки RHelper: $($_.Exception.Message)" -ForegroundColor Red
        # Запуск файлом — вернуть код ошибки; при «irm | iex» exit закрыл бы окно.
        if ($RhScriptPath) { exit 1 }
    }
}
