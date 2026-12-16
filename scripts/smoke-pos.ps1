$ErrorActionPreference = 'Stop'
$projectRoot = Split-Path -Parent $PSScriptRoot
$smokeProject = 'blockchain-pos-smoke-' + [guid]::NewGuid().ToString('N').Substring(0, 12)
$previous = @{}
$testFailed = $false

function Invoke-Compose {
    # Windows PowerShell turns redirected native stderr into ErrorRecords.
    # Compose writes ordinary progress there; its exit code determines failure.
    $ErrorActionPreference = 'Continue'
    docker compose -f compose.pos.yaml -p $smokeProject @args 2>&1 | ForEach-Object { $_.ToString() }
    if ($LASTEXITCODE -ne 0) { throw "PoS Compose failed: $args" }
}
function Test-Phase([string]$phase) {
    $env:BC_POS_SMOKE_PHASE = $phase
    Invoke-Compose --profile tools run --rm --no-deps check
}

Push-Location -LiteralPath $projectRoot
try {
    foreach ($name in @('BC_POS_RPC_PORT_0','BC_POS_RPC_PORT_1','BC_POS_RPC_PORT_2','BC_POS_RPC_PORT_3','BC_POS_SMOKE_PHASE')) {
        $previous[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
        [Environment]::SetEnvironmentVariable($name, '0', 'Process')
    }
    Invoke-Compose up --build --wait --wait-timeout 240
    Invoke-Compose --profile tools run --rm --no-deps cli status
    Test-Phase equal
    Invoke-Compose stop node3
    Test-Phase three
    Invoke-Compose stop node2
    Test-Phase halt-equal
    Invoke-Compose start node2
    Test-Phase resumed
    Test-Phase weighted
    Invoke-Compose start node3
    Test-Phase recovered
    Invoke-Compose stop node0
    Test-Phase halt-weighted
    Invoke-Compose start node0
    Test-Phase weighted-resumed
    Test-Phase exit
    Invoke-Compose stop node3
    Test-Phase three
    Invoke-Compose start node3
    Test-Phase rejoin
    Invoke-Compose stop node2 node3
    Test-Phase voting
    # Kill after durable votes without a quorum, then reopen every store.
    Invoke-Compose kill node0 node1
    Invoke-Compose up --wait --wait-timeout 240
    Test-Phase verify
} catch {
    $testFailed = $true
    try { Invoke-Compose logs --tail 40 } catch { Write-Warning 'Cannot collect PoS testnet logs.' }
    throw
} finally {
    try {
        # This random project owns all named resources removed here.
        try { Invoke-Compose --profile tools down --volumes --rmi all } catch {
            if (!$testFailed) { throw 'PoS testnet cleanup failed.' }
            Write-Warning 'PoS testnet cleanup also failed.'
        }
    } finally {
        foreach ($name in $previous.Keys) { [Environment]::SetEnvironmentVariable($name, $previous[$name], 'Process') }
        Pop-Location
    }
}
