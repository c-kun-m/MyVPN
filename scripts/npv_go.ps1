$goCommand = Get-Command go -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
if ($goCommand) {
    $goCommand.Source
    return
}

$repo = Split-Path -Parent $PSScriptRoot
$cached = Join-Path $repo '.build-support/go-windows'
$goPath = Get-ChildItem -LiteralPath $cached -Directory -ErrorAction SilentlyContinue |
    Where-Object { $_.Name -match '^go\d+\.\d+\.\d+$' } |
    Sort-Object { [version] $_.Name.Substring(2) } -Descending |
    ForEach-Object { Join-Path $_.FullName 'go/bin/go.exe' } |
    Where-Object { Test-Path -LiteralPath $_ -PathType Leaf } |
    Select-Object -First 1
if (-not $goPath) { throw 'Install the Go toolchain before running this script.' }
$goPath
