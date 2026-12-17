param(
    [string]$Target = "./..."
)

$ErrorActionPreference = "Stop"

function ConvertTo-Bech32Address {
    param([string]$PkgPath)
    $py = @'
import hashlib, sys
CHARSET = 'qpzry9x8gf2tvdw0s3jn54khce6mua7l'
GEN = [0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3]
def polymod(values):
    chk = 1
    for v in values:
        b = chk >> 25
        chk = ((chk & 0x1ffffff) << 5) ^ v
        for i in range(5):
            chk ^= GEN[i] if ((b >> i) & 1) else 0
    return chk
def hrp_expand(hrp):
    return [ord(x) >> 5 for x in hrp] + [0] + [ord(x) & 31 for x in hrp]
hrp = 'g'
digest = hashlib.sha256(('pkgPath:' + sys.argv[1]).encode()).digest()[:20]
bits = int.from_bytes(digest, 'big')
data = [(bits >> (5 * (31 - i))) & 31 for i in range(32)]
pm = polymod(hrp_expand(hrp) + data + [0, 0, 0, 0, 0, 0]) ^ 1
chk = [(pm >> (5 * (5 - i))) & 31 for i in range(6)]
print(hrp + '1' + ''.join(CHARSET[d] for d in data + chk))
'@
    return (python -c $py $PkgPath).Trim()
}

$gnohome = Join-Path $env:TEMP "gnohome-cask"
$gnoroot = (gno env GNOROOT).Trim('"')
$markersDir = Join-Path $gnohome "pkg\mod\.markers"
New-Item -ItemType Directory -Force -Path $markersDir | Out-Null

# Seed core example dependencies into local modcache to avoid Windows path-separator
# bug in remote modcache lookup when running offline tests.
$deps = @("gno.land/p/nt/avl/v0")
foreach ($dep in $deps) {
    $rel = $dep -replace "/", "\"
    $src = Join-Path $gnoroot "examples\$rel"
    $dst = Join-Path $gnohome "pkg\mod\$rel"
    if (!(Test-Path $dst)) {
        New-Item -ItemType Directory -Force -Path $dst | Out-Null
        Copy-Item "$src\*" $dst -Force
    }
    foreach ($key in @($dep, $rel)) {
        $marker = Join-Path $markersDir (ConvertTo-Bech32Address $key)
        if (!(Test-Path $marker)) {
            New-Item -ItemType File -Force -Path $marker | Out-Null
        }
    }
}

$env:GNOHOME = $gnohome
$repoGno = Join-Path $PSScriptRoot "..\gno"
gno test -C $repoGno -root-dir $gnoroot -v -print-events $Target
