# Run from a Windows release. The optional Workspace is initialized once.
param(
    [string]$State = $(if ($env:OI_STATE) { $env:OI_STATE } else { Join-Path $PSScriptRoot 'state' }),
    [ValidateRange(1,65535)][int]$Port = $(if ($env:OI_PORT) { $env:OI_PORT } else { 25100 }),
    [string]$Workspace
)
$ErrorActionPreference = 'Stop'
$State = [IO.Path]::GetFullPath($State)
$server = Join-Path $State 'ois'
$client = Join-Path $State 'oic'
$serverConfig = Join-Path $server 'ois.yaml'
$clientConfig = Join-Path $client 'oic.yaml'
$serverToken = Join-Path $server 'admin.key'
$serverChannel = Join-Path $server 'channel.key'
$clientChannel = Join-Path $client 'channel.key'
$utf8 = [Text.UTF8Encoding]::new($false)

function New-DeploymentKey([string]$Path) {
    $bytes = [byte[]]::new(32)
    $rng = [Security.Cryptography.RandomNumberGenerator]::Create()
    try { $rng.GetBytes($bytes) } finally { $rng.Dispose() }
    [IO.File]::WriteAllText($Path, [BitConverter]::ToString($bytes).Replace('-', ''), $utf8)
}

if ((Test-Path -LiteralPath $serverConfig) -or (Test-Path -LiteralPath $clientConfig)) {
    foreach ($path in @($serverConfig,$clientConfig,$serverToken,$serverChannel,$clientChannel)) {
        if (-not [IO.File]::Exists($path)) { throw "Incomplete existing deployment, missing $path" }
    }
} else {
    $sid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
    foreach ($path in @($server,$client)) {
        if (Test-Path -LiteralPath $path) { throw "Choose a new state directory. Path exists: $path" }
        New-Item -ItemType Directory -Path $path -Force | Out-Null
        & icacls.exe $path '/inheritance:r' '/grant:r' "*${sid}:(OI)(CI)F" '*S-1-5-18:(OI)(CI)F' | Out-Null
        if ($LASTEXITCODE -ne 0) { throw "Cannot restrict access to $path" }
    }
    New-DeploymentKey $serverToken
    New-DeploymentKey $serverChannel
    [IO.File]::Copy($serverChannel,$clientChannel)
    $template = [IO.File]::ReadAllText((Join-Path $PSScriptRoot 'server.yaml.in'))
    $conf = $template.Replace('@PORT@',"$Port").Replace('@LISTEN@',"127.0.0.1:$Port")
    if ($env:OI_REDIS_URL) { $conf += [Environment]::NewLine + 'core: {realm: local, endpoint: ois, redis_url_env: OI_REDIS_URL}' }
    [IO.File]::WriteAllText($serverConfig,$conf,$utf8)
    $template = [IO.File]::ReadAllText((Join-Path $PSScriptRoot 'host.yaml.in'))
    [IO.File]::WriteAllText($clientConfig,$template.Replace('@ENDPOINT@',"http://127.0.0.1:$Port"),$utf8)
}
$oldAdmin = $env:OI_ADMIN_TOKEN
$oldChannel = $env:OI_LOCAL_CHANNEL_TOKEN
$oldRedis = $env:OI_REDIS_URL
try {
    $env:OI_ADMIN_TOKEN = [IO.File]::ReadAllText($serverToken).Trim()
    $env:OI_LOCAL_CHANNEL_TOKEN = [IO.File]::ReadAllText($serverChannel).Trim()
    & (Join-Path $PSScriptRoot 'ois.exe') --config $serverConfig start
    if ($LASTEXITCODE -ne 0) { throw 'OIS startup failed' }
    $env:OI_ADMIN_TOKEN = $null
    $env:OI_LOCAL_CHANNEL_TOKEN = $null
    $env:OI_REDIS_URL = $null
    $oic = Join-Path $PSScriptRoot 'oic.exe'
    & $oic --config $clientConfig start
    if ($LASTEXITCODE -ne 0) { throw 'OIC startup failed' }
    $marker = Join-Path $client 'workspace-installed'
    if ($Workspace -and -not (Test-Path -LiteralPath $marker)) {
        $bundle = Join-Path $PSScriptRoot 'workspace-bundle/bundle.yaml'
        & $oic --config $clientConfig install $bundle --set "root=$([IO.Path]::GetFullPath($Workspace))" --set name=local --set 'apps=filesystem,shell,skills'
        if ($LASTEXITCODE -ne 0) { throw 'Workspace installation failed' }
        [IO.File]::WriteAllText($marker,'installed',$utf8)
    }
} finally {
    $env:OI_ADMIN_TOKEN = $oldAdmin
    $env:OI_LOCAL_CHANNEL_TOKEN = $oldChannel
    $env:OI_REDIS_URL = $oldRedis
}
Write-Output "OIS admin credential file: $serverToken"
Write-Output "OIC config: $clientConfig"
