# Run from an elevated native PowerShell. The fixture binary must be a build
# of this directory, and its expected digest comes from the build machine.
param(
    [Parameter(Mandatory = $true)][string]$Fixture,
    [Parameter(Mandatory = $true)][ValidatePattern('^[0-9a-fA-F]{64}$')][string]$Sha256
)
$ErrorActionPreference = 'Stop'
$stage = Join-Path $env:ProgramFiles ('Mira-Egress-Fixture-' + [guid]::NewGuid())
$previousZone = $env:MIRA_FIXTURE_DNS
New-Item -Path $stage -ItemType Directory | Out-Null
try {
    $image = Join-Path $stage 'controller.exe'
    Copy-Item -LiteralPath $Fixture -Destination $image
    if ((Get-FileHash -LiteralPath $image).Hash -ne $Sha256) {
        throw 'Fixture digest mismatch'
    }
    $env:MIRA_FIXTURE_DNS = 'mp' + [guid]::NewGuid().ToString('n')
    $rule = Add-DnsClientNrptRule -Namespace ('.' + $env:MIRA_FIXTURE_DNS + '.test') -NameServers '127.0.0.202' -PassThru
    try {
        & $image
        if ($LASTEXITCODE -ne 0) { throw "Fixture exited $LASTEXITCODE" }
    } finally {
        Remove-DnsClientNrptRule -Name $rule.Name -Force
    }
} finally {
    $env:MIRA_FIXTURE_DNS = $previousZone
    Remove-Item -LiteralPath $stage -Force -Recurse
}
