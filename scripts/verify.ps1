# Real Ollama smoke test using small prompts.
param(
    [string]$BaseUrl = "http://127.0.0.1:8080",
    [string[]]$Models = @("llama3.1:latest", "qwen2.5-coder:latest")
)
$ErrorActionPreference = "Stop"
if (-not $env:RELAY_API_KEY) { throw "Set RELAY_API_KEY to the same key used by Relay in this terminal." }
if (-not (Get-Command curl.exe -ErrorAction SilentlyContinue)) { throw "curl.exe is required for SSE verification." }
$headers = @{ Authorization = "Bearer $env:RELAY_API_KEY" }
$health = Invoke-RestMethod "$BaseUrl/healthz" -TimeoutSec 10
$ready = Invoke-RestMethod "$BaseUrl/readyz" -TimeoutSec 10
if ($health.status -ne "ok" -or $ready.status -ne "ready") { throw "Relay is not healthy and ready." }
$listed = Invoke-RestMethod "$BaseUrl/v1/models" -Headers $headers -TimeoutSec 10
foreach ($model in $Models) {
    if ($model -notin $listed.data.id) { throw "Model not listed: $model" }
    $body = @{model=$model; messages=@(@{role="user"; content="Explain a Go goroutine in one short sentence."}); stream=$false; max_tokens=64} | ConvertTo-Json -Depth 10
    Write-Host "Testing non-streaming: $model"
    $response = Invoke-RestMethod "$BaseUrl/v1/chat/completions" -Method Post -Headers $headers -ContentType "application/json" -Body $body -TimeoutSec 660
    if (-not $response.choices -or -not $response.choices[0].message.content) { throw "No completion from $model" }
    Write-Host $response.choices[0].message.content
    $body = @{model=$model; messages=@(@{role="user"; content="Say hello in five words."}); stream=$true; max_tokens=32} | ConvertTo-Json -Depth 10
    $requestFile = [IO.Path]::GetTempFileName()
    $responseFile = [IO.Path]::GetTempFileName()
    try {
        [IO.File]::WriteAllText($requestFile, $body, (New-Object System.Text.UTF8Encoding($false)))
        Write-Host "Testing SSE: $model"
        & curl.exe --silent --show-error --fail-with-body -N --max-time 660 "$BaseUrl/v1/chat/completions" -H "Authorization: Bearer $env:RELAY_API_KEY" -H "Content-Type: application/json" --data-binary "@$requestFile" --output $responseFile
        if ($LASTEXITCODE -ne 0) { throw "Streaming request failed; inspect Relay/Ollama logs." }
        $events = [IO.File]::ReadAllText($responseFile)
        if (-not $events.Contains("data: [DONE]")) { throw "Stream ended without [DONE] for $model" }
        Write-Host "PASS: SSE completed for $model"
    } finally {
        Remove-Item $requestFile, $responseFile -Force -ErrorAction SilentlyContinue
    }
}
Write-Host "PASS: Relay liveness, readiness, model listing, JSON completions, and SSE for both real models."
Write-Host "Next: follow docs/windows-runbook.md for cancellation, shutdown, rate limit, and failure tests."
