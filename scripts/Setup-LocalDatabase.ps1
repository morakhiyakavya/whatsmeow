param(
    [string]$PostgresBin = 'C:\Program Files\PostgreSQL\17\bin',
    [string]$AdminHost = 'localhost',
    [string]$AdminUser = 'postgres'
)
$ErrorActionPreference = 'Stop'
$taskRoot = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
$taskEnvPath = Join-Path $taskRoot '.env'
if (Test-Path -LiteralPath $taskEnvPath) { throw '.env already exists; preserved it. See backend/README.md for applying migrations to an existing database.' }
$taskPsql = Join-Path $PostgresBin 'psql.exe'
if (-not (Test-Path -LiteralPath $taskPsql)) { throw "psql not found: $taskPsql" }
function Invoke-LocalSql([string]$Database, [string]$Sql) {
    $Sql | & $taskPsql -X -w -h $AdminHost -U $AdminUser -d $Database -v ON_ERROR_STOP=1 -v "database_name=$Database" -v api_role=ipo_platform_api -q
    if ($LASTEXITCODE -ne 0) { throw 'PostgreSQL setup failed. Existing databases and credentials were preserved.' }
}
function New-LocalSecret {
    $taskBytes = New-Object byte[] 32
    $taskRng = [Security.Cryptography.RandomNumberGenerator]::Create()
    try { $taskRng.GetBytes($taskBytes) } finally { $taskRng.Dispose() }
    return ([Convert]::ToBase64String($taskBytes)).TrimEnd('=').Replace('+','-').Replace('/','_')
}
$taskExisting = & $taskPsql -X -w -h $AdminHost -U $AdminUser -d postgres -Atc "SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname='ipo_platform') OR EXISTS(SELECT 1 FROM pg_roles WHERE rolname IN ('ipo_platform_owner','ipo_platform_api'));"
if ($LASTEXITCODE -ne 0) { throw 'Cannot authenticate to PostgreSQL. Configure your local pgpass.conf or PGPASSWORD first.' }
if ($taskExisting -ne 'f') { throw 'The requested database or roles already exist; no existing resources were changed.' }
$taskOwnerPassword = New-LocalSecret
$taskApiPassword = New-LocalSecret
$taskAdminPassword = New-LocalSecret
# Passwords contain only URL-safe characters. SQL is sent on stdin, not arguments.
Invoke-LocalSql 'postgres' "CREATE ROLE ipo_platform_owner LOGIN PASSWORD '$taskOwnerPassword'; CREATE ROLE ipo_platform_api LOGIN PASSWORD '$taskApiPassword'; CREATE DATABASE ipo_platform OWNER ipo_platform_owner;"
# Save credentials immediately so a migration failure does not lose access.
$taskEnvText = @"
# Local development credentials. Ignored by Git; keep this file private.
DATABASE_URL=postgresql://ipo_platform_api:$taskApiPassword@localhost:5432/ipo_platform?sslmode=disable
MIGRATION_DATABASE_URL=postgresql://ipo_platform_owner:$taskOwnerPassword@localhost:5432/ipo_platform?sslmode=disable
WHATSAPP_DATABASE_URL=postgresql://ipo_platform_owner:$taskOwnerPassword@localhost:5432/ipo_platform?sslmode=disable
API_ADDR=127.0.0.1:8180
APP_ENV=development
ALLOW_PASSWORD_LOGIN=true
BOOTSTRAP_BUSINESS_NAME=Local IPO Business
BOOTSTRAP_ADMIN_NAME=Local Administrator
BOOTSTRAP_ADMIN_PHONE=+919000000001
BOOTSTRAP_ADMIN_PASSWORD=$taskAdminPassword
"@
[IO.File]::WriteAllText($taskEnvPath, $taskEnvText, [Text.UTF8Encoding]::new($false))
# Only the current Windows user and SYSTEM may read the credential file.
$taskAcl = New-Object Security.AccessControl.FileSecurity
$taskAcl.SetAccessRuleProtection($true, $false)
$taskIdentity = [Security.Principal.WindowsIdentity]::GetCurrent().User
$taskAcl.SetOwner($taskIdentity)
$taskAcl.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new($taskIdentity, 'FullControl', 'Allow'))
$taskAcl.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new([Security.Principal.SecurityIdentifier]::new('S-1-5-18'), 'FullControl', 'Allow'))
Set-Acl -LiteralPath $taskEnvPath -AclObject $taskAcl
foreach ($taskMigration in @('001_initial.sql', '002_api.sql', '003_whatsapp_accounts.sql', '004_contact_names.sql', '005_transaction_confirmations.sql', '006_passwordless_sessions.sql', '007_whatsapp_number_checks.sql', '008_signed_transaction_quantity.sql', '009_signed_transaction_rate.sql', '010_development_signup.sql', '011_contact_profile_push.sql', '012_account_recovery.sql', '013_ipo_catalogue.sql', '014_shareholder_form_type.sql', '015_dashboard_assumptions.sql', '016_contact_directory_push.sql', '017_business_data_sync.sql', '018_analytics_calculation_basis.sql', '019_combined_ipo_subscriptions.sql', '020_confirmation_wakeups.sql', '022_ipo_filing_calendar.sql', '023_trade_edit_confirmations.sql', '024_confirmation_retry.sql', '025_shareholder_share_forecast.sql', '026_bid_forecasts.sql', '027_platform_business_viewers.sql', '028_whatsapp_recovery_codes.sql', '029_play_sessions.sql', '030_shareholder_lots.sql', '031_studio_identities.sql')) {
    $taskSql = Get-Content -Raw -LiteralPath (Join-Path $taskRoot "database/$taskMigration")
    Invoke-LocalSql 'ipo_platform' ("SET ROLE ipo_platform_owner;`n" + $taskSql)
}
Invoke-LocalSql 'ipo_platform' @'
REVOKE ALL ON DATABASE ipo_platform FROM PUBLIC;
'@
Invoke-LocalSql 'ipo_platform' (Get-Content -Raw -LiteralPath (Join-Path $taskRoot 'database/api_grants.sql'))
Write-Output "Created ipo_platform, separate migration/API roles, and $taskEnvPath. Passwords were not printed."
