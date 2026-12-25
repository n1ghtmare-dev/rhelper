# Проверки установщиков без сети и без прав администратора (Windows PowerShell 5.1+):
#   powershell -NoProfile -ExecutionPolicy Bypass -File install\install_test.ps1
# Ничего не устанавливает: install.ps1 подключается с RH_INSTALL_NOMAIN=1
# (только функции), install.sh проверяется через Git Bash (bash -n, sh -n,
# install_test.sh, shellcheck — если есть).
$ErrorActionPreference = 'Stop'
$here = Split-Path -Parent $MyInvocation.MyCommand.Path
$ps1 = Join-Path $here 'install.ps1'
$sh = Join-Path $here 'install.sh'
$script:failed = 0

function Check([string]$name, [scriptblock]$test) {
    try {
        & $test
        Write-Host "ok   $name"
    } catch {
        $script:failed++
        Write-Host "FAIL $name : $($_.Exception.Message)" -ForegroundColor Red
    }
}
function Expect($got, $want) {
    if ($got -ne $want) { throw "получено '$got', ожидалось '$want'" }
}
function ExpectThrow([scriptblock]$sb, [string]$like) {
    try { & $sb } catch {
        if ($like -and $_.Exception.Message -notlike $like) { throw "не та ошибка: $($_.Exception.Message)" }
        return
    }
    throw 'ожидалась ошибка'
}

Check 'install.ps1 существует' { if (-not (Test-Path $ps1)) { throw 'нет файла' } }

Check 'install.ps1 в UTF-8 с BOM (PS 5.1 читает кириллицу из файла)' {
    $b = [IO.File]::ReadAllBytes($ps1)
    if ($b.Length -lt 3 -or $b[0] -ne 0xEF -or $b[1] -ne 0xBB -or $b[2] -ne 0xBF) { throw 'нет BOM' }
}

Check 'install.ps1 парсится без ошибок' {
    $tokens = $null; $errors = $null
    [void][Management.Automation.Language.Parser]::ParseFile($ps1, [ref]$tokens, [ref]$errors)
    if ($errors.Count) { throw ($errors | ForEach-Object { "$($_.Extent.StartLineNumber): $($_.Message)" }) -join '; ' }
    # Так его выполняет irm | iex: строкой.
    [void][ScriptBlock]::Create([IO.File]::ReadAllText($ps1, [Text.Encoding]::UTF8))
}

$env:RH_INSTALL_NOMAIN = '1'
try { . $ps1 } finally { Remove-Item Env:RH_INSTALL_NOMAIN }

Check 'платформа: AMD64 -> windows-amd64' { Expect (Get-RhPlatform 'AMD64' '') 'windows-amd64' }
Check 'платформа: ARM64 -> windows-arm64' { Expect (Get-RhPlatform 'ARM64' '') 'windows-arm64' }
Check 'платформа: 32-битный PowerShell на 64-битной Windows' { Expect (Get-RhPlatform 'x86' 'AMD64') 'windows-amd64' }
Check 'платформа: x86 на ARM64' { Expect (Get-RhPlatform 'x86' 'ARM64') 'windows-arm64' }
Check 'платформа: 32-битная Windows' { Expect (Get-RhPlatform 'x86' '') 'windows-386' }
Check 'платформа: текущая машина' { Expect ((Get-RhPlatform) -like 'windows-*') $true }

$hashA = 'a' * 64
$hashB = '0123456789abcdef' * 4
$manifest = @"
{"version":"1.2.3","files":{
  "linux-amd64":{"url":"/dl/rh-agent-linux-amd64","sha256":"$hashA"},
  "windows-386":{"url":"/dl/rh-agent-windows-386.exe","sha256":"$hashA"},
  "windows-amd64": { "url": "/dl/rh-agent-windows-amd64.exe", "sha256": "$hashB" },
  "windows-arm64":{"sha256":"$hashA","url":"/dl/rh-agent-windows-arm64.exe"}}}
"@

Check 'манифест: Windows x86' {
    $f = Select-RhManifestFile $manifest (Get-RhPlatform 'x86' '') 'https://rh.example.ru'
    Expect $f.Url 'https://rh.example.ru/dl/rh-agent-windows-386.exe'
    Expect $f.Sha256 $hashA
}
Check 'манифест: windows-amd64' {
    $f = Select-RhManifestFile $manifest 'windows-amd64' 'https://rh.example.ru'
    Expect $f.Version '1.2.3'
    Expect $f.Url 'https://rh.example.ru/dl/rh-agent-windows-amd64.exe'
    Expect $f.Sha256 $hashB
}
Check 'манифест: windows-arm64 (поля в другом порядке)' {
    $f = Select-RhManifestFile $manifest 'windows-arm64' 'https://rh.example.ru/'
    Expect $f.Url 'https://rh.example.ru/dl/rh-agent-windows-arm64.exe'
    Expect $f.Sha256 $hashA
}
Check 'манифест: нет сборки для платформы' {
    ExpectThrow { Select-RhManifestFile $manifest 'darwin-arm64' 'https://rh.example.ru' } '*darwin-arm64*'
}
Check 'манифест: плохой sha256' {
    ExpectThrow { Select-RhManifestFile '{"version":"1.0.0","files":{"windows-amd64":{"url":"/dl/x.exe","sha256":"zz"}}}' 'windows-amd64' 'https://rh.example.ru' } '*sha256*'
}
Check 'манифест: файл с чужого сервера не берём' {
    ExpectThrow { Select-RhManifestFile ('{"version":"1.0.0","files":{"windows-amd64":{"url":"https://evil.example.com/x.exe","sha256":"' + $hashA + '"}}}') 'windows-amd64' 'https://rh.example.ru' } '*плохой url*evil*'
    ExpectThrow { Select-RhManifestFile ('{"version":"1.0.0","files":{"windows-amd64":{"url":"//evil.example.com/x.exe","sha256":"' + $hashA + '"}}}') 'windows-amd64' 'https://rh.example.ru' } '*плохой url*'
}
Check 'манифест: абсолютный url на том же сервере' {
    $f = Select-RhManifestFile ('{"version":"1.0.0","files":{"windows-amd64":{"url":"https://rh.example.ru/dl/x.exe","sha256":"' + $hashA + '"}}}') 'windows-amd64' 'https://rh.example.ru'
    Expect $f.Url 'https://rh.example.ru/dl/x.exe'
}

Check 'команда перезапуска от администратора (irm | iex)' {
    $cmd = Get-RhElevatedCommand "https://rh.example.ru/it's" ''
    Expect $cmd "`$env:RH_RELAY = 'https://rh.example.ru/it''s'; [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor 3072; irm 'https://rh.example.ru/it''s/i' | iex"
    [void][ScriptBlock]::Create($cmd)
}
Check 'команда перезапуска от администратора (файл)' {
    $cmd = Get-RhElevatedCommand 'https://rh.example.ru' 'C:\Users\a b\install.ps1'
    Expect $cmd "`$env:RH_RELAY = 'https://rh.example.ru'; & 'C:\Users\a b\install.ps1'"
}

Check 'проверка sha256 файла' {
    $tmp = [IO.Path]::GetTempFileName()
    try {
        [IO.File]::WriteAllText($tmp, 'abc')
        # sha256("abc")
        Assert-RhSha256 $tmp 'BA7816BF8F01CFEA414140DE5DAE2223B00361A396177A9CB410FF61F20015AD'
        ExpectThrow { Assert-RhSha256 $tmp $hashA } '*sha256*'
    } finally { Remove-Item $tmp }
}

Check 'http:// не на этой машине — предупреждение' {
    Expect (Test-RhInsecureBase 'http://rh.example.ru') $true
    Expect (Test-RhInsecureBase 'https://rh.example.ru') $false
    Expect (Test-RhInsecureBase 'http://127.0.0.1:8790') $false
    Expect (Test-RhInsecureBase 'http://localhost:8790') $false
    Expect (Test-RhInsecureBase 'http://127.evil.com') $true
}

Check 'SDDL папки установщика: владелец BA, только SYSTEM и администраторы, без наследования' {
    $sd = New-Object Security.AccessControl.DirectorySecurity
    $sd.SetSecurityDescriptorSddlForm($RhSetupSddl)
    $sid = [Security.Principal.SecurityIdentifier]
    Expect $sd.GetOwner($sid).Value 'S-1-5-32-544'
    Expect $sd.AreAccessRulesProtected $true
    $ids = @($sd.GetAccessRules($true, $true, $sid) | ForEach-Object { $_.IdentityReference.Value } | Sort-Object)
    Expect ($ids -join ',') 'S-1-5-18,S-1-5-32-544'
}

# Без прав администратора владельцем BA не стать, а папку только для SY/BA
# потом не удалить: тот же код проверяется с SDDL без владельца и с
# разрешением ещё и для текущего пользователя.
#
# Владелец таких папок зависит от того, кто запускает тесты: у обычного
# пользователя — он сам, у администратора с повышенными правами (так на CI) —
# BUILTIN\Administrators. Поэтому «свой» владелец берётся из созданной
# папки ($own), а «чужой» — это владелец не из списка доверенных.
$me = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
$testSddl = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;$me)"
$testTrusted = @('S-1-5-18', 'S-1-5-32-544', $me)
function Get-TestOwner([string]$Path) {
    (Get-Acl -LiteralPath $Path).GetOwner([Security.Principal.SecurityIdentifier]).Value
}

# New-ForeignOwnedDir: папка с владельцем BUILTIN\Users (S-1-5-32-545) — его
# нет среди доверенных ни при каком запуске. Чужого владельца можно назначить
# только с SeRestorePrivilege (есть у администратора, но выключена): без неё
# возвращает причину пропуска, с ней — $null.
function New-ForeignOwnedDir([string]$Path) {
    if (-not (Test-RhAdmin)) { return 'нужны права администратора (SeRestorePrivilege)' }
    if (-not ('RhTestPrivilege' -as [type])) {
        Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
public static class RhTestPrivilege {
    [StructLayout(LayoutKind.Sequential, Pack = 4)]
    struct TokenPrivileges { public int Count; public long Luid; public int Attributes; }
    [DllImport("kernel32.dll")] static extern IntPtr GetCurrentProcess();
    [DllImport("kernel32.dll")] static extern bool CloseHandle(IntPtr h);
    [DllImport("advapi32.dll", SetLastError = true)] static extern bool OpenProcessToken(IntPtr p, uint access, out IntPtr token);
    [DllImport("advapi32.dll", SetLastError = true, CharSet = CharSet.Unicode)] static extern bool LookupPrivilegeValue(string system, string name, out long luid);
    [DllImport("advapi32.dll", SetLastError = true)] static extern bool AdjustTokenPrivileges(IntPtr token, bool disableAll, ref TokenPrivileges state, int len, IntPtr prev, IntPtr retLen);
    public static bool Enable(string name) {
        IntPtr token;
        if (!OpenProcessToken(GetCurrentProcess(), 0x28, out token)) return false; // ADJUST_PRIVILEGES | QUERY
        try {
            TokenPrivileges tp = new TokenPrivileges();
            tp.Count = 1;
            tp.Attributes = 2; // SE_PRIVILEGE_ENABLED
            if (!LookupPrivilegeValue(null, name, out tp.Luid)) return false;
            if (!AdjustTokenPrivileges(token, false, ref tp, 0, IntPtr.Zero, IntPtr.Zero)) return false;
            return Marshal.GetLastWin32Error() == 0; // ERROR_NOT_ALL_ASSIGNED: привилегии нет
        } finally { CloseHandle(token); }
    }
}
'@
    }
    if (-not [RhTestPrivilege]::Enable('SeRestorePrivilege')) { return 'не удалось включить SeRestorePrivilege' }
    New-RhProtectedDir $Path "O:S-1-5-32-545D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;$me)"
    $o = Get-TestOwner $Path
    if ($o -ne 'S-1-5-32-545') { throw "владелец $o, а не S-1-5-32-545" }
    return $null
}
$root = Join-Path ([IO.Path]::GetTempPath()) ('rh-install-test-' + [Guid]::NewGuid().ToString('N'))
[void](New-Item -ItemType Directory -Path $root)
try {
    Check 'защищённая папка: создаётся сразу с правами и проходит проверку' {
        $d = Join-Path $root 'setup'
        New-RhProtectedDir $d $testSddl
        Assert-RhProtectedDir $d @('S-1-5-18', 'S-1-5-32-544', $me)
        $acl = Get-Acl -LiteralPath $d
        Expect $acl.AreAccessRulesProtected $true
    }
    Check 'защищённая папка: уже существующую не берём' {
        ExpectThrow { New-RhProtectedDir (Join-Path $root 'setup') $testSddl } '*уже существует*'
    }
    Check 'защищённая папка: владелец не из доверенных' {
        # Те же права, но собственный владелец папки (я или BA) — не в списке.
        $d = Join-Path $root 'setup'
        $own = Get-TestOwner $d
        $trusted = @($testTrusted | Where-Object { $_ -ne $own })
        ExpectThrow { Assert-RhProtectedDir $d $trusted } "*принадлежит $own*"
    }
    $foreignReason = New-ForeignOwnedDir (Join-Path $root 'foreign-owner')
    if ($foreignReason) {
        Write-Host "skip защищённая папка: чужой владелец BUILTIN\Users — $foreignReason" -ForegroundColor Yellow
    } else {
        Check 'защищённая папка: чужой владелец BUILTIN\Users' {
            ExpectThrow { Assert-RhProtectedDir (Join-Path $root 'foreign-owner') $testTrusted } '*принадлежит S-1-5-32-545*'
        }
    }
    Check 'защищённая папка: наследуемые права (как у подложенной папки)' {
        $d = Join-Path $root 'plain'
        [void](New-Item -ItemType Directory -Path $d)
        ExpectThrow { Assert-RhProtectedDir $d @('S-1-5-18', 'S-1-5-32-544', $me) } '*наследование*'
    }
    Check 'защищённая папка: лишнее разрешение' {
        $d = Join-Path $root 'extra'
        New-RhProtectedDir $d "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;$me)(A;OICI;FA;;;BU)"
        ExpectThrow { Assert-RhProtectedDir $d @('S-1-5-18', 'S-1-5-32-544', $me) } '*лишнее разрешение*'
    }
    Check 'защищённая папка: не пуста' {
        $d = Join-Path $root 'setup'
        [IO.File]::WriteAllText((Join-Path $d 'rh-agent.exe'), 'x')
        ExpectThrow { Assert-RhProtectedDir $d @('S-1-5-18', 'S-1-5-32-544', $me) } '*не пуста*'
    }
    Check 'старые папки установщика: удаляются только свои' {
        $old = Join-Path $root ($RhSetupPrefix + 'old')
        New-RhProtectedDir $old $testSddl
        [IO.File]::WriteAllText((Join-Path $old 'rh-agent.exe'), 'x')
        $own = Get-TestOwner $old # я или BA — смотря кто запускает
        $mine = Join-Path $root ($RhSetupPrefix + 'mine')
        [void](New-Item -ItemType Directory -Path $mine)
        Expect (Get-TestOwner $mine) $own
        $other = Join-Path $root 'other'
        [void](New-Item -ItemType Directory -Path $other)
        $foreign = Join-Path $root ($RhSetupPrefix + 'foreign')
        $haveForeign = -not $foreignReason -and -not (New-ForeignOwnedDir $foreign)
        Remove-RhStaleSetupDirs $root @('S-1-5-18') # чужой список: ничего не трогаем
        Expect (Test-Path $old) $true
        Expect (Test-Path $mine) $true
        Remove-RhStaleSetupDirs $root @($own)
        Expect (Test-Path $old) $false
        Expect (Test-Path $mine) $false
        Expect (Test-Path $other) $true # не наш префикс
        if ($haveForeign) { Expect (Test-Path $foreign) $true } # владелец BUILTIN\Users
    }
} finally {
    Remove-Item -LiteralPath $root -Recurse -Force -ErrorAction SilentlyContinue
}

# --- install.sh через Git Bash ---
$bash = $null
foreach ($c in @("$env:ProgramFiles\Git\bin\bash.exe", "${env:ProgramFiles(x86)}\Git\bin\bash.exe")) {
    if ($c -and (Test-Path $c)) { $bash = $c; break }
}
if (-not $bash) { $bash = (Get-Command bash.exe -ErrorAction SilentlyContinue | Where-Object { $_.Source -notlike '*\System32\*' } | Select-Object -First 1).Source }

if (-not $bash) {
    Write-Host 'skip install.sh: Git Bash не найден' -ForegroundColor Yellow
} else {
    $shUnix = ($sh -replace '\\', '/')
    $testUnix = ((Join-Path $here 'install_test.sh') -replace '\\', '/')
    Check 'install.sh: bash -n' {
        & $bash -n $shUnix
        if ($LASTEXITCODE) { throw "bash -n: $LASTEXITCODE" }
    }
    Check 'install.sh: sh -n' {
        & $bash -c "sh -n '$shUnix'"
        if ($LASTEXITCODE) { throw "sh -n: $LASTEXITCODE" }
    }
    Check 'install_test.sh' {
        & $bash $testUnix
        if ($LASTEXITCODE) { throw "install_test.sh: $LASTEXITCODE" }
    }
    & $bash -c 'command -v shellcheck >/dev/null'
    if ($LASTEXITCODE -eq 0) {
        Check 'install.sh: shellcheck' {
            & $bash -c "shellcheck -s sh '$shUnix'"
            if ($LASTEXITCODE) { throw "shellcheck: $LASTEXITCODE" }
        }
    } else {
        Write-Host 'skip shellcheck: не установлен' -ForegroundColor Yellow
    }
}

if ($script:failed) {
    Write-Host "FAILED: $($script:failed)" -ForegroundColor Red
    exit 1
}
Write-Host 'PASS'
