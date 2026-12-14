param([string]$Browser = 'chromium')

$ErrorActionPreference = 'Stop'
if ($Browser -notin @('chromium', 'firefox', 'webkit')) { throw 'Browser must be chromium, firefox or webkit.' }
$projectRoot = Split-Path -Parent $PSScriptRoot
$webProjectName = 'blockchain-web-' + [guid]::NewGuid().ToString('N').Substring(0, 12)
$settings = @{
    BC_RPC_PORT_0 = '0'
    BC_RPC_PORT_1 = '0'
    BC_RPC_PORT_2 = '0'
    BC_RPC_PORT_3 = '0'
    BC_API_PORT = '0'
    BC_WEB_PORT = '0'
    BC_GENESIS_ADDRESS = ''
    BC_WEB_URL = $null
    BC_COMPOSE_PROJECT = $webProjectName
    BC_LIVE = '1'
}
$previous = @{}
$testFailed = $false
Push-Location -LiteralPath $projectRoot
try {
    foreach ($name in $settings.Keys) {
        $previous[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
        [Environment]::SetEnvironmentVariable($name, $settings[$name], 'Process')
    }
    docker compose -p $webProjectName up --build --wait --wait-timeout 120
    if ($LASTEXITCODE -ne 0) { throw 'Testnet startup failed.' }
    $publishedPort = docker compose -p $webProjectName port web 8080
    if ($LASTEXITCODE -ne 0) { throw 'Cannot determine the web port.' }
    $env:BC_WEB_URL = 'http://' + $publishedPort.Trim()
    $env:BC_WEB_PORT = ([uri]$env:BC_WEB_URL).Port.ToString()
    Set-Location -LiteralPath (Join-Path $projectRoot 'web')
    npm.cmd run test:browser -- --project=$Browser
    if ($LASTEXITCODE -ne 0) { throw 'Browser test failed.' }
} catch {
    $testFailed = $true
    Set-Location -LiteralPath $projectRoot
    docker compose -p $webProjectName logs --tail 30
    throw
} finally {
    try {
        Set-Location -LiteralPath $projectRoot
        docker compose -p $webProjectName --profile tools down --volumes --rmi all
        if ($LASTEXITCODE -ne 0) {
            if (!$testFailed) { throw 'Testnet cleanup failed.' }
            Write-Warning 'Testnet cleanup also failed.'
        }
    } finally {
        foreach ($name in $previous.Keys) {
            [Environment]::SetEnvironmentVariable($name, $previous[$name], 'Process')
        }
        Pop-Location
    }
}
