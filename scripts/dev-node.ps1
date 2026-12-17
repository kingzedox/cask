$ErrorActionPreference = "Stop"

$gnoroot = (gno env GNOROOT).Trim('"')
$env:GNOROOT = $gnoroot
$gnohome = Join-Path $env:TEMP "gnohome-cask"
New-Item -ItemType Directory -Force -Path $gnohome | Out-Null

$repoGno = Join-Path $PSScriptRoot "..\gno"
Write-Host "Starting gnodev local node with GNOROOT=$gnoroot ..."
gnodev local `
    -C $repoGno `
    -root $gnoroot `
    -home $gnohome `
    -interactive=false `
    ./p/cask/wire `
    ./r/cask/directory
