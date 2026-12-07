$ErrorActionPreference = 'Stop'
$repo = Split-Path -Parent $PSScriptRoot
$go = & (Join-Path $PSScriptRoot 'npv_go.ps1')
$npm = (Get-Command npm.cmd -CommandType Application | Select-Object -First 1).Source
$tar = (Get-Command tar -CommandType Application | Select-Object -First 1).Source
$artifacts = Join-Path $repo 'artifacts'
$output = Join-Path $artifacts 'npv-server-linux-amd64.tar.gz'
$staging = Join-Path $artifacts ('server-build-' + [guid]::NewGuid().ToString('N'))
$bundle = Join-Path $staging 'npv-server'
New-Item -ItemType Directory -Path $bundle -Force | Out-Null

Push-Location (Join-Path $repo 'admin-web')
try {
    & $npm ci --no-fund
    if ($LASTEXITCODE) { throw 'Installing frontend dependencies failed.' }
    & $npm run build
    if ($LASTEXITCODE) { throw 'Building web files failed.' }
    Copy-Item -LiteralPath 'dist' -Destination (Join-Path $bundle 'web') -Recurse
} finally {
    Pop-Location
}

$previousGoos, $previousGoarch, $previousCgo = $env:GOOS, $env:GOARCH, $env:CGO_ENABLED
Push-Location (Join-Path $repo 'control-plane')
try {
    $env:GOOS = 'linux'
    $env:GOARCH = 'amd64'
    $env:CGO_ENABLED = '0'
    & $go build -mod=readonly -trimpath -o (Join-Path $bundle 'npv-control') .
    if ($LASTEXITCODE) { throw 'Building the Linux executable failed.' }
} finally {
    $env:GOOS, $env:GOARCH, $env:CGO_ENABLED = $previousGoos, $previousGoarch, $previousCgo
    Pop-Location
}

$utf8 = [System.Text.UTF8Encoding]::new($false)
Get-ChildItem -LiteralPath (Join-Path $repo 'deploy') -File | ForEach-Object {
    $content = [IO.File]::ReadAllText($_.FullName).Replace("`r`n", "`n")
    [IO.File]::WriteAllText((Join-Path $bundle $_.Name), $content, $utf8)
}
$manifest = Get-ChildItem -LiteralPath $bundle -Recurse -File | Sort-Object FullName | ForEach-Object {
    $relative = [IO.Path]::GetRelativePath($bundle, $_.FullName).Replace('\', '/')
    $hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $_.FullName).Hash.ToLowerInvariant()
    "$hash  $relative"
}
[IO.File]::WriteAllText((Join-Path $bundle 'SHA256SUMS'), (($manifest -join "`n") + "`n"), $utf8)
$archive = Join-Path $staging 'npv-server-linux-amd64.tar.gz'
& $tar -czf $archive -C $staging npv-server
if ($LASTEXITCODE) { throw 'Packaging failed.' }
Copy-Item -LiteralPath $archive -Destination $output -Force
Write-Output "Package: $output"
