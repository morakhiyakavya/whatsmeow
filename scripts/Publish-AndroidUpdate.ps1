param(
    [Parameter(Mandatory)][string]$Apk,
    [Parameter(Mandatory)][string]$ReleaseDirectory,
    [Parameter(Mandatory)][ValidatePattern('^[0-9a-fA-F]{64}$')][string]$SigningCertificateSha256,
    [Parameter(Mandatory)][string]$AndroidBuildTools
)

$ErrorActionPreference = 'Stop'
$sourceApk = (Resolve-Path -LiteralPath $Apk).Path
$directory = (Resolve-Path -LiteralPath $ReleaseDirectory).Path
$stagingId = [guid]::NewGuid().ToString('N')
$stagedApk = Join-Path $directory "$stagingId.apk.tmp"
$stagedManifest = Join-Path $directory "$stagingId.json.tmp"
$latest = Join-Path $directory 'latest.json'
try {
    Copy-Item -LiteralPath $sourceApk -Destination $stagedApk
    $certificates = & (Join-Path $AndroidBuildTools 'apksigner.bat') verify --print-certs $stagedApk
    $signers = @($certificates | Select-String '^Signer #\d+ certificate SHA-256 digest: ([0-9a-fA-F]{64})$')
    if ($LASTEXITCODE -ne 0 -or $signers.Count -ne 1 -or $signers[0].Matches[0].Groups[1].Value -ne $SigningCertificateSha256) {
        throw 'The APK must be signed with the Venweb release certificate.'
    }
    $badging = & (Join-Path $AndroidBuildTools 'aapt.exe') dump badging $stagedApk
    $package = $badging | Select-String "^package: name='com\.venweb\.app' versionCode='(\d+)'" | Select-Object -First 1
    if ($LASTEXITCODE -ne 0 -or -not $package) { throw 'The APK must be com.venweb.app.' }
    $version = [long]$package.Matches[0].Groups[1].Value
    $size = (Get-Item -LiteralPath $stagedApk).Length
    if ($version -lt 1 -or $version -gt 2100000000 -or $size -lt 1 -or $size -gt 32MB) { throw 'Unsupported APK version or size.' }
    $sha = (Get-FileHash -LiteralPath $stagedApk -Algorithm SHA256).Hash.ToLowerInvariant()
    if (Test-Path -LiteralPath $latest) {
        $previous = Get-Content -LiteralPath $latest -Raw | ConvertFrom-Json
        if ($previous.version_code -ge $version) { throw 'Increase versionCode before publishing a new update.' }
    }
    $filename = "$version-$sha.apk"
    $publishedApk = Join-Path $directory $filename
    [IO.File]::Move($stagedApk, $publishedApk, $true)
    $metadata = @{ version_code = $version; size = $size; sha256 = $sha } | ConvertTo-Json -Compress
    [IO.File]::WriteAllText($stagedManifest, $metadata)
    [IO.File]::Move($stagedManifest, $latest, $true)
    Write-Output "Prepared Venweb update $version ($filename)."
} finally {
    foreach ($stagedFile in @($stagedApk, $stagedManifest)) {
        if (Test-Path -LiteralPath $stagedFile) { Remove-Item -LiteralPath $stagedFile }
    }
}
