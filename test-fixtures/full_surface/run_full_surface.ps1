param(
  [switch]$NoStartSidecar,
  [switch]$PreserveSageState,
  [switch]$SkipActionLifecycle,
  [int]$PollSeconds = 90,
  [string]$ConfigPath = "",
  [string]$AdminPassword = $env:PG_SAGE_ADMIN_PASS
)

$ErrorActionPreference = "Stop"
if ([string]::IsNullOrEmpty($AdminPassword)) {
  throw "Set PG_SAGE_ADMIN_PASS (or pass -AdminPassword) to a local-only admin password."
}

$Repo = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
$Sidecar = Join-Path $Repo "sidecar"
$Binary = Join-Path $Sidecar "pg_sage_verify_sidecar.exe"
function Resolve-VerificationConfig($Directory, $Requested, $SkipActions) {
  if ($Requested) { return (Resolve-Path -LiteralPath $Requested).Path }
  # The observation-only fixture cannot emit proposals. Keep it for smoke-only runs.
  if ($SkipActions) { return Join-Path $Directory "verify_config.yaml" }
  return Join-Path $Directory "verify_config_approval.yaml"
}

function Reset-VerificationAdmin($ConfigFile, $Password) {
  $priorFile = $env:PG_SAGE_TEST_RESET_CONFIG
  $priorPassword = $env:PG_SAGE_TEST_RESET_PASSWORD
  try {
    $env:PG_SAGE_TEST_RESET_CONFIG = $ConfigFile
    $env:PG_SAGE_TEST_RESET_PASSWORD = $Password
    go run ./cmd/reset_admin_for_test -fixture-env
    if ($LASTEXITCODE -ne 0) { throw "Fixture admin reset failed. Check the primary target." }
  } finally {
    $env:PG_SAGE_TEST_RESET_CONFIG = $priorFile
    $env:PG_SAGE_TEST_RESET_PASSWORD = $priorPassword
  }
}

$Config = Resolve-VerificationConfig $PSScriptRoot $ConfigPath $SkipActionLifecycle
$Reset = Join-Path $PSScriptRoot "reset_sage_state.sql"
$Seed = Join-Path $PSScriptRoot "seed_full_surface.sql"
$Workload = Join-Path $PSScriptRoot "workload_full_surface.sql"
$StdoutLog = Join-Path $PSScriptRoot "verify_sidecar.out.log"
$StderrLog = Join-Path $PSScriptRoot "verify_sidecar.err.log"

$Targets = @(
  @{ Name = "testdb"; Container = "pg_sage-pg-target-1"; Database = "testdb"; User = "postgres" },
  @{ Name = "testdb2"; Container = "pg_sage-pg-target-2-1"; Database = "testdb2"; User = "postgres" },
  @{ Name = "health_test"; Container = "health_pg"; Database = "health_test"; User = "postgres" }
)

function Invoke-PsqlFile($Target, $Path) {
  $remote = "/tmp/" + [IO.Path]::GetFileName($Path)
  docker cp $Path "$($Target.Container):$remote" | Out-Null
  docker exec $Target.Container psql -v ON_ERROR_STOP=1 -U $Target.User -d $Target.Database -f $remote
}

function Invoke-PsqlText($Target, $Sql) {
  docker exec $Target.Container psql -v ON_ERROR_STOP=1 -U $Target.User -d $Target.Database -Atc $Sql
}

function Get-MissingExpectedCases($Target) {
  $expectedCategories = @(
    "duplicate_index",
    "high_total_time",
    "invalid_index",
    "missing_fk_index",
    "query_tuning",
    "sequence_exhaustion",
    "slow_query",
    "sort_without_index",
    "table_bloat",
    "unused_index",
    "xid_wraparound"
  )
  $categoryValues = ($expectedCategories | ForEach-Object { "('$_')" }) -join ","
  $missingCategories = Invoke-PsqlText $Target @"
WITH expected(category) AS (VALUES $categoryValues)
SELECT e.category
  FROM expected e
 WHERE NOT EXISTS (
       SELECT 1 FROM sage.findings f
        WHERE f.status = 'open'
          AND f.category = e.category
 );
"@

  $expectedRuleIds = @(
    "lint_char_usage",
    "lint_fk_type_mismatch",
    "lint_jsonb_in_joins",
    "lint_low_cardinality_index",
    "lint_no_primary_key",
    "lint_nullable_unique",
    "lint_overlapping_index",
    "lint_sequence_overflow",
    "lint_serial_usage",
    "lint_timestamp_no_tz",
    "lint_varchar_255",
    "lint_wide_table"
  )
  $ruleValues = ($expectedRuleIds | ForEach-Object { "('$_')" }) -join ","
  $missingRuleIds = Invoke-PsqlText $Target @"
WITH expected(rule_id) AS (VALUES $ruleValues)
SELECT e.rule_id
  FROM expected e
 WHERE NOT EXISTS (
       SELECT 1 FROM sage.findings f
        WHERE f.status = 'open'
          AND f.rule_id = e.rule_id
 );
"@

  $hintCount = Invoke-PsqlText $Target @"
SELECT count(*) FROM sage.query_hints WHERE status = 'active';
"@

  $missing = @()
  if ($missingCategories) {
    $missing += $missingCategories | ForEach-Object { "category:$($_)" }
  }
  if ($missingRuleIds) {
    $missing += $missingRuleIds | ForEach-Object { "rule_id:$($_)" }
  }
  if ([int]$hintCount -lt 1) {
    $missing += "active_query_hint"
  }
  return $missing
}

function Wait-ExpectedCases($Target, $TimeoutSeconds) {
  $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
  $lastMissing = @()
  do {
    $lastMissing = @(Get-MissingExpectedCases $Target)
    if ($lastMissing.Count -eq 0) {
      Write-Host "  expected cases present for $($Target.Name)"
      return
    }
    Start-Sleep -Seconds 5
  } while ((Get-Date) -lt $deadline)

  throw "Full-surface verification failed for $($Target.Name): missing $($lastMissing -join ', ')"
}

function Invoke-VerificationApi($Method, $Path, $Body = $null) {
  $params = @{
    UseBasicParsing = $true
    Uri = "http://127.0.0.1:18085$Path"
    Method = $Method
    WebSession = $session
    MaximumRedirection = 0
    TimeoutSec = 60
  }
  if ($null -ne $Body) {
    $params.ContentType = "application/json"
    $params.Body = ($Body | ConvertTo-Json -Depth 10)
  }
  $response = Invoke-WebRequest @params
  if ($response.StatusCode -ne 200 -or -not $response.Content) {
    throw "Expected an HTTP 200 response with fixture data"
  }
  return $response.Content | ConvertFrom-Json
}

function Test-FixtureId($Value) {
  return ($Value -is [int] -or $Value -is [long]) -and $Value -gt 0
}

function Get-PendingActions {
  $result = Invoke-VerificationApi "Get" "/api/v1/actions/pending"
  if ($result.pending -isnot [array] -or $result.errors -isnot [array] -or
      $result.errors.Count -or $result.total -ne $result.pending.Count) {
    throw "Incomplete fixture pending queue. Check database connectivity."
  }
  return $result.pending
}

function Get-SeededAction($Pending, $Name, $Decision) {
  $create = $Decision -ceq "approve"
  $statement = 'CREATE INDEX CONCURRENTLY ON "sage_verify"."child_bigint_fk" ("parent_id");'
  $drop = '^DROP INDEX CONCURRENTLY "sage_verify"\."idx_verify_orders_status_[ab]";\z'
  $class = if ($create) { "create_index_concurrently" } else { "drop_unused_index" }
  $dbRows = @($Pending | Where-Object { $_.database_name -ceq $Name })
  $rows = @($dbRows | Where-Object {
    $_.proposed_sql -is [string] -and (
      ($create -and $_.proposed_sql -ceq $statement) -or
      (-not $create -and $_.proposed_sql -cmatch $drop))
  })
  if ($rows.Count -eq 0) { return }
  $row = $rows[0]
  if ($rows.Count -ne 1 -or -not (Test-FixtureId $row.id) -or
      -not (Test-FixtureId $row.finding_id) -or $row.status -cne "pending" -or
      $row.action_type -cne $class -or $row.action_risk -cne "moderate" -or
      @($dbRows | Where-Object { $_.id -eq $row.id }).Count -ne 1) {
    throw "Unexpected or ambiguous $Decision proposal for $Name"
  }
  return $row
}

function Wait-PendingActionsForFleet($TimeoutSeconds) {
  $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
  do {
    $pending = @(Get-PendingActions)
    $missing = @()
    foreach ($target in $Targets) {
      foreach ($decision in @("approve", "reject")) {
        if (-not (Get-SeededAction $pending $target.Name $decision)) {
          $missing += "$($target.Name) $decision"
        }
      }
    }
    if (-not $missing.Count) { return $pending }
    if ((Get-Date) -lt $deadline) { Start-Sleep -Seconds 5 }
  } while ((Get-Date) -lt $deadline)
  throw "Expected the seeded actions on each database. Missing $($missing -join ', ')"
}

function Invoke-SeededDecision($Name, $Row, $Decision) {
  if (-not $Row) { throw "Seeded $Decision proposal missing for $Name" }
  $db = [Uri]::EscapeDataString($Name)
  $path = "/api/v1/approvals/$($Row.id)"
  $detail = Invoke-VerificationApi "Get" "$path`?database=$db"
  $card = $detail.card
  $create = $Decision -ceq "approve"
  $category = if ($create) { "missing_fk_index" } else { "duplicate_index" }
  $object = if ($create) { "sage_verify.child_bigint_fk(parent_id)" } else {
    $Row.proposed_sql.Substring('DROP INDEX CONCURRENTLY '.Length).TrimEnd(';').Replace('"','')
  }
  if ($card.database -cne $Name -or -not (Test-FixtureId $card.queue_id) -or
      $card.queue_id -ne $Row.id -or -not (Test-FixtureId $card.finding.id) -or
      $card.finding.id -ne $Row.finding_id -or $card.finding.category -cne $category -or
      $card.finding.object -cne $object -or $card.sql -cne $Row.proposed_sql -or
      $card.status -cne "pending" -or $card.risk.tier -cne $Row.action_risk -or
      $card.action_type -cne $Row.action_type -or $card.card_hash -isnot [string] -or
      $card.card_hash -cnotmatch '^[a-f0-9]{64}\z') {
    throw "Review differs from the seeded $Decision proposal on $Name"
  }
  $body = @{card_hash = $card.card_hash}
  if ($create) {
    if ($detail.eligible -isnot [bool] -or -not $detail.eligible) {
      throw "Fixture approval is not eligible on $Name"
    }
  } else {
    $body.reason = "full-surface verification reject"
  }
  $receipt = Invoke-VerificationApi "Post" "$path/$Decision`?database=$db" $body
  if ($receipt.ok -isnot [bool] -or -not $receipt.ok -or $receipt.database -cne $Name -or
      -not (Test-FixtureId $receipt.queue_id) -or $receipt.queue_id -ne $Row.id) {
    throw "Unconfirmed $Decision receipt for $Name. Inspect the action before retrying."
  }
  if ($create) {
    if ($receipt.status -cne "approved" -or $receipt.executed -isnot [bool] -or
        -not $receipt.executed -or -not (Test-FixtureId $receipt.action_log_id)) {
      throw "Missing execution receipt for $Name. Inspect the action before retrying."
    }
  } elseif ($receipt.status -cne "rejected") {
    throw "Missing rejection receipt for $Name"
  }
  return $receipt
}

function Assert-ExecutedAction($DatabaseName, $ActionLogID, $FindingID, $ExpectedSql) {
  $db = [Uri]::EscapeDataString($DatabaseName)
  $actions = Invoke-VerificationApi "Get" "/api/v1/actions?database=$db&limit=100"
  $logs = @($actions.actions | Where-Object {
    $_.database_name -ceq $DatabaseName -and $_.record_kind -ceq "executed" -and
    $_.id -ceq [string]$ActionLogID
  })
  if ($logs.Count -ne 1 -or $logs[0].finding_id -cne [string]$FindingID -or
      $logs[0].outcome -cne "success" -or $logs[0].before_state.covered_by -or
      $logs[0].sql_executed -cne $ExpectedSql) {
    throw "Execution ledger does not confirm action $ActionLogID for $DatabaseName"
  }
}

function Assert-ResolvedFinding($DatabaseName, $FindingID, $ActionLogID) {
  $db = [Uri]::EscapeDataString($DatabaseName)
  $resolved = Invoke-VerificationApi "Get" "/api/v1/findings?status=resolved&database=$db&limit=200"
  $rows = @($resolved.findings | Where-Object {
    $_.database_name -ceq $DatabaseName -and $_.status -ceq "resolved" -and
    $_.id -ceq [string]$FindingID
  })
  if ($rows.Count -ne 1 -or $rows[0].action_log_id -ne $ActionLogID) {
    throw "Missing resolved finding $FindingID for action $ActionLogID on $DatabaseName"
  }
}

function Assert-NoChildBigintIndexNoise($DatabaseName) {
  $db = [Uri]::EscapeDataString($DatabaseName)
  $open = Invoke-VerificationApi "Get" "/api/v1/findings?status=open&database=$db&limit=200"
  if ($open.findings -isnot [array] -or $open.next_cursor) {
    throw "Incomplete open findings for $DatabaseName"
  }
  $residual = @($open.findings | Where-Object {
    ($_.category -eq "missing_fk_index" -or $_.category -eq "duplicate_index") -and
    (($_.category + " " + $_.title + " " + $_.object_identifier + " " +
      ($_.detail | ConvertTo-Json -Compress -Depth 8)).ToLower().Contains("child_bigint_fk"))
  })
  if ($residual.Count -gt 0) {
    $ids = ($residual | ForEach-Object { "$($_.id):$($_.category)" }) -join ", "
    throw "Reopened child_bigint_fk index findings for ${DatabaseName} ($ids)"
  }
}

function Assert-ActionLifecycle($TimeoutSeconds) {
  $pending = @(Wait-PendingActionsForFleet $TimeoutSeconds)
  Write-Host "  seeded actions present across fleet"
  foreach ($target in $Targets) {
    $db = $target.Name
    $create = Get-SeededAction $pending $db "approve"
    $receipt = Invoke-SeededDecision $db $create "approve"
    Assert-ExecutedAction $db $receipt.action_log_id $create.finding_id $create.proposed_sql
    Assert-ResolvedFinding $db $create.finding_id $receipt.action_log_id
    Write-Host "  confirmed create-index action $($create.id) for $db"
  }

  foreach ($target in $Targets) {
    $db = $target.Name
    $reject = Get-SeededAction @(Get-PendingActions) $db "reject"
    $null = Invoke-SeededDecision $db $reject "reject"
    $remaining = @(Get-PendingActions | Where-Object {
      $_.database_name -ceq $db -and $_.id -eq $reject.id
    })
    if ($remaining.Count) { throw "Rejected action $($reject.id) still pending for $db" }
    Write-Host "  confirmed rejection of duplicate-index action $($reject.id) for $db"
  }

  Start-Sleep -Seconds 12
  foreach ($target in $Targets) {
    Assert-NoChildBigintIndexNoise $target.Name
    Write-Host "  no child_bigint_fk missing/duplicate index noise after refresh for $($target.Name)"
  }
}

Write-Host "Applying full-surface schema fixtures..."
foreach ($target in $Targets) {
  if (-not $PreserveSageState) {
    Write-Host "  reset sage state $($target.Name)"
    Invoke-PsqlFile $target $Reset
  }
  Write-Host "  seed $($target.Name)"
  Invoke-PsqlFile $target $Seed
}

if (-not $NoStartSidecar) {
  Write-Host "Building verification sidecar..."
  Push-Location $Sidecar
  try {
    $env:GOCACHE = Join-Path $Repo ".gocache"
    go build -o $Binary ./cmd/pg_sage_sidecar
  } finally {
    Pop-Location
  }

  $existing = Get-NetTCPConnection -LocalPort 18085 -State Listen -ErrorAction SilentlyContinue
  if (-not $existing) {
    Write-Host "Starting verification sidecar on 127.0.0.1:18085..."
    if (Test-Path $StdoutLog) { Remove-Item -LiteralPath $StdoutLog -Force }
    if (Test-Path $StderrLog) { Remove-Item -LiteralPath $StderrLog -Force }
    Start-Process -FilePath $Binary -ArgumentList @("-config", $Config) -WorkingDirectory $Sidecar -WindowStyle Hidden -RedirectStandardOutput $StdoutLog -RedirectStandardError $StderrLog
    Start-Sleep -Seconds 8
  } else {
    Write-Host "Verification sidecar already listening on 18085."
  }
}

Write-Host "Resetting verification admin password..."
Push-Location $Sidecar
try {
  $env:GOCACHE = Join-Path $Repo ".gocache"
  Reset-VerificationAdmin $Config $AdminPassword
} finally {
  Pop-Location
}

Write-Host "Applying query workload and explain-cache seeds..."
foreach ($target in $Targets) {
  Write-Host "  workload $($target.Name)"
  Invoke-PsqlFile $target $Workload
}

Write-Host "Polling for analyzer/linter output for $PollSeconds seconds..."
Start-Sleep -Seconds ([Math]::Min(5, $PollSeconds))

Write-Host ""
Write-Host "Finding summary by database:"
foreach ($target in $Targets) {
  Write-Host "[$($target.Name)]"
  Invoke-PsqlText $target @"
SELECT category || '|' || status || '|' || count(*)
  FROM sage.findings
 WHERE (detail->>'schema_name' = 'sage_verify'
        OR object_identifier LIKE 'sage_verify.%'
        OR category IN ('slow_query','seq_scan_heavy','sort_without_index','query_tuning','high_total_time','high_plan_time','cache_hit_ratio','xid_wraparound','table_bloat','sequence_exhaustion','missing_fk_index','duplicate_index'))
 GROUP BY category, status
 ORDER BY category, status;
"@
}

Write-Host ""
Write-Host "Expected full-surface case assertions:"
foreach ($target in $Targets) {
  Wait-ExpectedCases $target $PollSeconds
}

Write-Host ""
Write-Host "Verification API smoke:"
$body = @{ email = "admin@pg-sage.local"; password = $AdminPassword } | ConvertTo-Json
$session = $null
$login = Invoke-WebRequest -UseBasicParsing -Uri "http://127.0.0.1:18085/api/v1/auth/login" `
  -Method Post -ContentType "application/json" -Body $body -SessionVariable session `
  -TimeoutSec 60 -MaximumRedirection 0
if ($login.StatusCode -ne 200) { throw "Fixture session was not established" }
Write-Host "login=$($login.StatusCode)"
if (-not $SkipActionLifecycle) {
  Assert-ActionLifecycle $PollSeconds
}
$fleet = Invoke-VerificationApi "Get" "/api/v1/databases"
Write-Host "database_count=$($fleet.databases.Count)"
$findings = Invoke-VerificationApi "Get" "/api/v1/findings?status=open"
Write-Host "open_findings_count=$($findings.total)"
