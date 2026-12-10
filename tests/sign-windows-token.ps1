$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot '../sign-windows/token.ps1')

function ConvertFrom-Base64Url([string]$Text) {
    $padded = $Text.Replace('-', '+').Replace('_', '/')
    $padded += '=' * ((4 - $padded.Length % 4) % 4)
    [Convert]::FromBase64String($padded)
}
function gcloud {
    $script:gcloudCalls++
    $global:LASTEXITCODE = $gcloudStatus
    if ($gcloudStatus -eq 0) { 'gcloud-token' }
}
function Invoke-RestMethod {
    param($Method, $Uri, $Body)
    $script:requests.Add(@{ Method = $Method; Uri = $Uri; Body = $Body })
    $response
}

$root = New-Item -ItemType Directory -Path (Join-Path ([IO.Path]::GetTempPath()) ([guid]::NewGuid().ToString()))
$rsa = [Security.Cryptography.RSA]::Create(2048)
try {
    $keyFile = Join-Path $root 'service-account.json'
    $otherFile = Join-Path $root 'external-account.json'
    $foreignFile = Join-Path $root 'foreign-endpoint.json'
    $account = [ordered]@{
        type = 'service_account'
        client_email = 'signer@fixture.iam.gserviceaccount.com'
        private_key_id = 'fixture-kid'
        private_key = $rsa.ExportPkcs8PrivateKeyPem()
        token_uri = 'https://oauth2.googleapis.com/token'
    }
    $account | ConvertTo-Json | Set-Content -LiteralPath $keyFile
    @{ type = 'external_account' } | ConvertTo-Json | Set-Content -LiteralPath $otherFile
    $account.token_uri = 'https://example.invalid/token'
    $account | ConvertTo-Json | Set-Content -LiteralPath $foreignFile

    foreach ($test in @(
        @{ File = $keyFile; Response = @{ access_token = 'minted-token' }; Want = 'minted-token'; Requests = 1; Gcloud = 0 }
        @{ File = $keyFile; Response = @{}; Error = 'The OAuth endpoint returned no token'; Requests = 1; Gcloud = 0 }
        @{ File = $foreignFile; Error = 'Unexpected token endpoint'; Requests = 0; Gcloud = 0 }
        @{ File = $otherFile; Want = 'gcloud-token'; Requests = 0; Gcloud = 1 }
        @{ File = ''; Want = 'gcloud-token'; Requests = 0; Gcloud = 1 }
        @{ File = (Join-Path $root 'missing.json'); Want = 'gcloud-token'; Requests = 0; Gcloud = 1 }
        @{ File = ''; GcloudStatus = 1; Error = 'Could not obtain a Google Cloud token'; Requests = 0; Gcloud = 1 }
    )) {
        $script:requests = [Collections.Generic.List[hashtable]]::new()
        $script:gcloudCalls = 0
        $gcloudStatus = if ($test.GcloudStatus) { $test.GcloudStatus } else { 0 }
        $response = $test.Response
        $got = $null
        $message = ''
        try { $got = Get-KmsToken -CredentialsFile $test.File } catch { $message = $_.Exception.Message }
        if ($test.Error) {
            if (-not $message.StartsWith($test.Error)) { throw "Expected '$($test.Error)', received '$message'." }
        } elseif ($message -or $got -ne $test.Want) {
            throw "Expected token '$($test.Want)', received '$got' ($message)."
        }
        if ($requests.Count -ne $test.Requests -or $gcloudCalls -ne $test.Gcloud) {
            throw "Unexpected calls for '$($test.File)': $($requests.Count) token requests, $gcloudCalls gcloud."
        }
        foreach ($request in $requests) {
            if ($request.Method -ne 'Post' -or $request.Uri -ne 'https://oauth2.googleapis.com/token') {
                throw "Unexpected token request: $($request.Method) $($request.Uri)"
            }
            if ($request.Body.grant_type -ne 'urn:ietf:params:oauth:grant-type:jwt-bearer') { throw 'Unexpected grant type.' }
            $parts = $request.Body.assertion.Split('.')
            if ($parts.Count -ne 3) { throw 'The assertion is not a compact JWT.' }
            $signed = [Text.Encoding]::ASCII.GetBytes($parts[0] + '.' + $parts[1])
            $valid = $rsa.VerifyData($signed, (ConvertFrom-Base64Url $parts[2]),
                [Security.Cryptography.HashAlgorithmName]::SHA256, [Security.Cryptography.RSASignaturePadding]::Pkcs1)
            if (-not $valid) { throw 'The assertion signature does not verify with the service account key.' }
            $header = [Text.Encoding]::UTF8.GetString((ConvertFrom-Base64Url $parts[0])) | ConvertFrom-Json
            $claims = [Text.Encoding]::UTF8.GetString((ConvertFrom-Base64Url $parts[1])) | ConvertFrom-Json
            if ($header.alg -ne 'RS256' -or $header.kid -ne 'fixture-kid') { throw 'Unexpected assertion header.' }
            if ($claims.iss -ne 'signer@fixture.iam.gserviceaccount.com' -or
                $claims.aud -ne 'https://oauth2.googleapis.com/token' -or
                $claims.scope -ne 'https://www.googleapis.com/auth/cloud-platform') {
                throw 'Unexpected assertion claims.'
            }
            $now = [DateTimeOffset]::UtcNow.ToUnixTimeSeconds()
            if ([Math]::Abs($claims.iat - $now) -gt 60 -or $claims.exp -le $claims.iat -or $claims.exp - $claims.iat -gt 3600) {
                throw 'Unexpected assertion lifetime.'
            }
        }
    }
    # The failing gcloud case leaves a nonzero exit code, which the Actions
    # pwsh wrapper would report as this script's result.
    $global:LASTEXITCODE = 0
} finally {
    $rsa.Dispose()
    Remove-Item -LiteralPath $root.FullName -Recurse -Force
}
