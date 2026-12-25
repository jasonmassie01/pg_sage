# No external processes, HTTP or database. Load only the fixture's function definitions.
$ErrorActionPreference = "Stop"
$file = Join-Path $PSScriptRoot "run_full_surface.ps1"
$tokens = $null
$errors = $null
$tree = [Management.Automation.Language.Parser]::ParseFile($file, [ref]$tokens, [ref]$errors)
if ($errors) { throw "PowerShell fixture failed to parse" }
foreach ($node in $tree.EndBlock.Statements) {
  if ($node -is [Management.Automation.Language.FunctionDefinitionAst]) {
    . ([scriptblock]::Create($node.Extent.Text))
  }
}

$Targets = @(@{Name = "testdb"}, @{Name = "testdb2"})
$createSql = 'CREATE INDEX CONCURRENTLY ON "sage_verify"."child_bigint_fk" ("parent_id");'
$dropSql = 'DROP INDEX CONCURRENTLY "sage_verify"."idx_verify_orders_status_b";'
$createClass = "create_index_concurrently"
$dropClass = "drop_unused_index"
$createHash = "b" * 64
$dropHash = "d" * 64
$queue = [long]9007199254740993

function Start-Sleep($Seconds) { }
function Invoke-WebRequest { throw "HTTP forbidden" }
function Invoke-PsqlText { throw "Database forbidden" }

function Get-FakePending {
  $rows = @()
  foreach ($target in $Targets) {
    $db = $target.Name
    $rows += @{database_name=$db; id=1; finding_id=90; action_type=$dropClass
      status="pending"; action_risk="moderate"; proposed_sql='DROP INDEX CONCURRENTLY "unrelated";'}
    if ($script:posts -notcontains "/api/v1/approvals/$queue/approve?database=$db") {
      $rows += @{database_name=$db; id=$queue; finding_id=41; action_type=$createClass
        status="pending"; action_risk="moderate"; proposed_sql=$createSql}
    }
    if ($fault -eq "still-pending" -or
        $script:posts -notcontains "/api/v1/approvals/43/reject?database=$db") {
      $rows += @{database_name=$db; id=43; finding_id=44; action_type=$dropClass
        status="pending"; action_risk="moderate"; proposed_sql=$dropSql}
    }
  }
  if ($fault -eq "duplicate") { $rows += $rows[1] }
  if ($fault -eq "extra-sql") { $rows[1].proposed_sql += " SELECT 1" }
  if ($fault -eq "no-drop") { $rows[2].proposed_sql = $rows[0].proposed_sql }
  if ($fault -eq "wrong-risk") { $rows[1].action_risk = "unknown" }
  $result = @{pending=$rows; total=$rows.Count; errors=@()}
  if ($fault -eq "partial") { $result.errors = @("unreadable") }
  if ($fault -eq "missing-readback" -and $script:posts.Count -ge 3) {
    return @{errors=@("unreadable")}
  }
  return $result
}

function Get-FakeCard($db, $isCreate) {
  $card = @{database=$db; queue_id=43; status="pending"; action_type=$dropClass
    card_hash=$dropHash; risk=@{tier="moderate"}; sql=$dropSql
    finding=@{id=44; category="duplicate_index"; object="sage_verify.idx_verify_orders_status_b"}}
  if ($isCreate) {
    $card.queue_id = $queue
    $card.action_type = $createClass
    $card.sql = $createSql
    $card.card_hash = $createHash
    $card.finding = @{id=41; category="missing_fk_index"
      object="sage_verify.child_bigint_fk(parent_id)"}
  }
  $detail = @{eligible=$isCreate; card=$card}
  switch ($fault) {
    "wrong-db" { $card.database = "Testdb" }
    "wrong-queue" { $card.queue_id = $queue - 1 }
    "wrong-finding" { $card.finding.id = 42 }
    "wrong-object" { $card.finding.object = "other" }
    "wrong-class" { $card.action_type = $dropClass }
    "changed" { $card.sql += " SELECT 1" }
    "risk" { $card.risk.tier = "high_risk" }
    "held" { $detail.eligible = $false }
    "string" { $detail.eligible = "false" }
    "missing-hash" { $card.card_hash = "" }
    "no-reject-hash" { if (-not $isCreate) { $card.card_hash = $null } }
  }
  return $detail
}

function Set-FakeDecision($path, $body, $db) {
  $script:posts += $path
  if ($path -ceq "/api/v1/approvals/$queue/approve?database=$db") {
    if ($body.card_hash -cne $createHash) { throw "Missing approval hash" }
    if ($fault -eq "conflict") { throw "HTTP 409" }
    $reply = @{ok=$true; database=$db; queue_id=$queue; status="approved"
      action_log_id=45; executed=$true}
    switch ($fault) {
      "scheduled" { $reply.status = "scheduled" }
      "ambiguous" { $reply.ok = $false }
      "string-execution" { $reply.executed = "false" }
      "wrong-receipt" { $reply.database = "other" }
      "wrong-id" { $reply.queue_id = $queue - 1 }
    }
    return $reply
  }
  if ($path -cne "/api/v1/approvals/43/reject?database=$db" -or
      $body.card_hash -cne $dropHash -or $body.reason -cne "full-surface verification reject") {
    throw "Wrong rejection or unsupported decision"
  }
  $reply = @{ok=$true; status="rejected"; database=$db; queue_id=43}
  if ($fault -eq "reject-receipt") { $reply.database = "other" }
  return $reply
}

function Invoke-VerificationApi($Method, $Path, $Body=$null) {
  if ($Path -eq "/api/v1/actions/pending") { return Get-FakePending }
  if ($Path -notmatch "database=(testdb2?)(?:&|$)") { throw "Missing target" }
  $db = $Matches[1]
  if ($Method -eq "Post") { return Set-FakeDecision $Path $Body $db }
  if ($Path -ceq "/api/v1/approvals/$queue`?database=$db") { return Get-FakeCard $db $true }
  if ($Path -ceq "/api/v1/approvals/43?database=$db") { return Get-FakeCard $db $false }
  if ($Path -ceq "/api/v1/actions?database=$db&limit=100") {
    $log = @{database_name=$db; id="45"; finding_id="41"; outcome="success"
      sql_executed=$createSql; record_kind="executed"}
    if ($fault -eq "ledger") { $log.record_kind = "queued" }
    if ($fault -eq "covered") { $log.before_state = @{covered_by="existing"} }
    if ($fault -eq "ledger-sql") { $log.sql_executed += " SELECT 1" }
    $script:ledger += 1
    return @{actions=@(@{id="45"; record_kind="queued"}, $log)}
  }
  if ($Path -ceq "/api/v1/findings?status=resolved&database=$db&limit=200") {
    $script:resolved += 1
    $row = @{database_name=$db; id="41"; action_log_id=45; status="resolved"}
    if ($fault -eq "resolution") { $row.action_log_id = 46 }
    return @{findings=@($row)}
  }
  if ($Path -ceq "/api/v1/findings?status=open&database=$db&limit=200") {
    $script:noise += 1
    if ($fault -eq "noise") {
      return @{findings=@(@{category="missing_fk_index"; title="child_bigint_fk"})}
    }
    return @{findings=@()}
  }
  throw "Unknown request"
}

function Test-FixtureCase($fault, $count) {
  $script:posts = @()
  $script:ledger = $script:resolved = $script:noise = 0
  $failed = $false
  try {
    Assert-ActionLifecycle 0 6>$null
  } catch [System.Management.Automation.RuntimeException] {
    if ($fault -eq "none") { throw }
    $failed = $true
  }
  if (($fault -ne "none") -ne $failed -or $script:posts.Count -ne $count) {
    throw "$fault expected $count decisions, got $($script:posts.Count), failed=$failed"
  }
  if ($fault -eq "none") {
    if ($script:ledger -ne 2 -or $script:resolved -ne 2 -or $script:noise -ne 2) {
      throw "Execution, resolution and post-refresh checks required for both databases"
    }
    foreach ($db in @("testdb", "testdb2")) {
      if ($script:posts -cnotcontains "/api/v1/approvals/$queue/approve?database=$db" -or
          $script:posts -cnotcontains "/api/v1/approvals/43/reject?database=$db") {
        throw "Queue IDs overlap across databases. Expected distinct decisions on both."
      }
    }
  }
  Write-Output "PASS $fault"
}

Test-FixtureCase "none" 4
foreach ($case in @(
  "partial", "duplicate", "extra-sql", "no-drop", "wrong-risk", "wrong-db", "wrong-queue",
  "wrong-finding", "wrong-object", "wrong-class", "changed", "risk", "held", "string",
  "missing-hash"
)) { Test-FixtureCase $case 0 }
foreach ($case in @(
  "conflict", "scheduled", "ambiguous", "string-execution", "wrong-receipt", "wrong-id",
  "ledger", "ledger-sql", "resolution", "covered"
)) { Test-FixtureCase $case 1 }
Test-FixtureCase "no-reject-hash" 2
Test-FixtureCase "reject-receipt" 3
Test-FixtureCase "still-pending" 3
Test-FixtureCase "missing-readback" 3
Test-FixtureCase "noise" 4


# CLI routing and child process credentials. Never execute a go binary.
function go {
  $script:resetCalls += 1
  if (($args -join " ") -cne 'run ./cmd/reset_admin_for_test -fixture-env') {
    throw "Unexpected reset helper arguments"
  }
  if ($env:PG_SAGE_TEST_RESET_PASSWORD -cne "fixture-sentinel" -or
      $env:PG_SAGE_TEST_RESET_CONFIG -cne $approvalConfig) {
    throw "Fixture environment was not scoped to the child process"
  }
  $global:LASTEXITCODE = $script:mockExit
}

$approvalConfig = Join-Path $PSScriptRoot "verify_config_approval.yaml"
$observationConfig = Join-Path $PSScriptRoot "verify_config.yaml"
if ((Resolve-VerificationConfig $PSScriptRoot "" $false) -cne $approvalConfig -or
    (Resolve-VerificationConfig $PSScriptRoot "" $true) -cne $observationConfig -or
    (Resolve-VerificationConfig $PSScriptRoot $observationConfig $false) -cne $observationConfig) {
  throw "Invalid fixture configuration selection"
}
Write-Output "PASS config-selection"

$env:PG_SAGE_TEST_RESET_PASSWORD = "prior"
$env:PG_SAGE_TEST_RESET_CONFIG = "prior-config"
foreach ($script:mockExit in @(0, 1)) {
  $script:resetCalls = 0
  $errorMessage = ""
  try {
    Reset-VerificationAdmin $approvalConfig "fixture-sentinel"
  } catch [System.Management.Automation.RuntimeException] {
    $errorMessage = $_.Exception.Message
  }
  if ($script:resetCalls -ne 1 -or $env:PG_SAGE_TEST_RESET_PASSWORD -cne "prior" -or
      $env:PG_SAGE_TEST_RESET_CONFIG -cne "prior-config" -or
      [bool]$errorMessage -ne [bool]$script:mockExit -or $errorMessage.Contains("sentinel")) {
    throw "Unexpected reset status, output or stale environment"
  }
  Write-Output "PASS scoped reset exit $script:mockExit"
}
