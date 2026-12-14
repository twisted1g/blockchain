param([string]$Browser = 'chromium')

$ErrorActionPreference = 'Stop'
if ($Browser -notin @('chromium', 'firefox', 'webkit')) { throw 'Browser must be chromium, firefox or webkit.' }
$projectRoot = Split-Path -Parent $PSScriptRoot
$webProjectName = 'blockchain-web-' + [guid]::NewGuid().ToString('N').Substring(0, 12)
Set-Location -LiteralPath $projectRoot
$env:BC_GENESIS_ADDRESS = ''
$env:BC_RPC_PORT_0 = '0'
$env:BC_RPC_PORT_1 = '0'
$env:BC_RPC_PORT_2 = '0'
$env:BC_RPC_PORT_3 = '0'
$env:BC_API_PORT = '0'
$env:BC_WEB_PORT = '0'
try {
    docker compose -p $webProjectName up --build --wait --wait-timeout 120
    if ($LASTEXITCODE -ne 0) { throw 'Testnet startup failed.' }
    $publishedPort = docker compose -p $webProjectName port web 8080
    if ($LASTEXITCODE -ne 0) { throw 'Cannot determine the web port.' }
    $env:BC_WEB_URL = 'http://' + $publishedPort.Trim()
    $env:BC_WEB_PORT = ([uri]$env:BC_WEB_URL).Port.ToString()
    $env:BC_COMPOSE_PROJECT = $webProjectName
    $env:BC_LIVE = '1'
    Set-Location -LiteralPath (Join-Path $projectRoot 'web')
    npm.cmd run test:browser -- --project=$Browser
    if ($LASTEXITCODE -ne 0) { throw 'Browser test failed.' }
} catch {
    Set-Location -LiteralPath $projectRoot
    docker compose -p $webProjectName logs --tail 30
    throw
} finally {
    Set-Location -LiteralPath $projectRoot
    docker compose -p $webProjectName --profile tools down --volumes --rmi all
    if ($LASTEXITCODE -ne 0) { Write-Error 'Testnet cleanup failed.' }
}
