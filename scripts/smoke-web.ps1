param([string]$Browser = 'chromium')

$ErrorActionPreference = 'Stop'
if ($Browser -notin @('chromium', 'firefox', 'webkit')) { throw 'Browser must be chromium, firefox or webkit.' }
$projectRoot = Split-Path -Parent $PSScriptRoot
$webProjectName = 'blockchain-web-' + [guid]::NewGuid().ToString('N').Substring(0, 12)
$settings = @{
    BC_POS_RPC_PORT_0 = '0'
    BC_POS_RPC_PORT_1 = '0'
    BC_POS_RPC_PORT_2 = '0'
    BC_POS_RPC_PORT_3 = '0'
    BC_API_PORT = '0'
    BC_WEB_PORT = '0'
    BC_WEB_URL = $null
    BC_COMPOSE_PROJECT = $webProjectName
    BC_LIVE = '1'
}
$previous = @{}
$testFailed = $false
function Invoke-Compose {
    $ErrorActionPreference = 'Continue'
    docker compose -p $webProjectName @args 2>&1 | ForEach-Object { $_.ToString() }
    if ($LASTEXITCODE -ne 0) { throw "Web Compose failed: $args" }
}
function Test-Browser {
    $ErrorActionPreference = 'Continue'
    npm.cmd run test:browser -- --project=$Browser 2>&1 | ForEach-Object { $_.ToString() }
    if ($LASTEXITCODE -ne 0) { throw 'Browser test failed.' }
}
Push-Location -LiteralPath $projectRoot
try {
    foreach ($name in $settings.Keys) {
        $previous[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
        [Environment]::SetEnvironmentVariable($name, $settings[$name], 'Process')
    }
    Invoke-Compose up --build --wait --wait-timeout 240
    $publishedPort = Invoke-Compose port web 8080
    $env:BC_WEB_URL = 'http://' + $publishedPort.Trim()
    $env:BC_WEB_PORT = ([uri]$env:BC_WEB_URL).Port.ToString()
    Set-Location -LiteralPath (Join-Path $projectRoot 'web')
    Test-Browser
} catch {
    $testFailed = $true
    Set-Location -LiteralPath $projectRoot
    try { Invoke-Compose logs --tail 30 } catch { Write-Warning 'Cannot collect web testnet logs.' }
    throw
} finally {
    try {
        Set-Location -LiteralPath $projectRoot
        try { Invoke-Compose --profile tools down --volumes --rmi all } catch {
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
