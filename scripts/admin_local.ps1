param(
    [Parameter(Mandatory)]
    [ValidateSet('CreateAdmin', 'Start')]
    [string] $Action,
    [string] $Email
)

$ErrorActionPreference = 'Stop'
$repo = Split-Path -Parent $PSScriptRoot
$backend = Join-Path $repo 'control-plane'
$frontend = Join-Path $repo 'admin-web'
$goPath = & (Join-Path $PSScriptRoot 'npv_go.ps1')

if ($Action -eq 'CreateAdmin') {
    if (-not $Email) { throw 'Pass -Email with the administrator email.' }
    Push-Location $backend
    try {
        & $goPath run . create-admin --email $Email
        if ($LASTEXITCODE) { throw 'Administrator setup failed.' }
    } finally {
        Pop-Location
    }
    return
}

$node = (Get-Command node -CommandType Application | Select-Object -First 1).Source
$npm = (Get-Command npm.cmd -CommandType Application | Select-Object -First 1).Source
$vite = Join-Path $frontend 'node_modules/vite/bin/vite.js'
Push-Location $frontend
try {
    if (-not (Test-Path -LiteralPath $vite)) {
        & $npm ci --no-fund
        if ($LASTEXITCODE) { throw 'Frontend dependency setup failed.' }
    }
    $build = Join-Path $repo '.build-support'
    New-Item -Path $build -ItemType Directory -Force | Out-Null
    $binary = Join-Path $build 'npv-control.exe'
    Push-Location $backend
    try {
        & $goPath build -o $binary .
        if ($LASTEXITCODE) { throw 'Go build failed.' }
    } finally {
        Pop-Location
    }

    $running = Start-Process -FilePath $binary -ArgumentList 'serve' -WorkingDirectory $backend -WindowStyle Hidden -PassThru
    try {
        $started = $false
        for ($attempt = 0; $attempt -lt 25 -and -not $running.HasExited; $attempt++) {
            try {
                $check = Invoke-RestMethod 'http://127.0.0.1:8080/api/health' -TimeoutSec 1
                if ($check.mode -eq 'simulated') { $started = $true; break }
            } catch {
                Start-Sleep -Milliseconds 150
            }
        }
        if (-not $started -or $running.HasExited) { throw 'The local Go API could not start on port 8080.' }
        & $node ./node_modules/vite/bin/vite.js
        if ($LASTEXITCODE) { throw 'Vite could not start.' }
    } finally {
        if (-not $running.HasExited) { Stop-Process -Id $running.Id -ErrorAction SilentlyContinue }
    }
} finally {
    Pop-Location
}
